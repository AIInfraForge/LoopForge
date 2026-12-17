package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"agentflow/internal/auth"
	"agentflow/internal/credcrypt"
	"agentflow/internal/domain"
	"agentflow/internal/feishu"
	"agentflow/internal/repo"
	"github.com/gin-gonic/gin"
)

// No project chooses an app. Only an authenticated browser session can use
// this API, never the model's local invoker, CLI environment or runner token.
type feishuHandlers struct {
	*deps
	controls     *runnerControlHub
	launch       func(context.Context, int64, string, string, []byte) ([]byte, error)
	model        func(context.Context, domain.User, string, feishuModelInput) (string, []string, error)
	client       feishuClient
	slots        chan struct{}
	verification *passwordLimiter
}

type feishuClient interface {
	Authenticate(context.Context, string, string) (string, error)
	Read(context.Context, string, string) (feishu.Result, error)
	Catalog(context.Context, string, string, string, string) (feishu.CatalogPage, error)
	Download(context.Context, string, string) ([]byte, string, error)
}

func newFeishuHandlers(d *deps) *feishuHandlers {
	h := &feishuHandlers{deps: d, client: feishu.NewClient(), slots: make(chan struct{}, 12), verification: newPasswordLimiter(), model: runFeishuModel}
	h.launch = h.runFeishuCLI
	return h
}

func (h *feishuHandlers) register(r gin.IRouter) {
	g := r.Group("/api/me/feishu-app")
	g.GET("/audit", h.recentAudit)
	g.GET("", h.status)
	g.POST("/test", h.test)
	g.POST("/analyze", h.analyze)
	h.registerRunnerChecks(g)
	h.registerLoops(g)
	g.PUT("", h.commit(false))
	g.POST("/rotate", h.commit(true))
	g.POST("/enable", h.toggle(true))
	g.POST("/disable", h.toggle(false))
	for _, op := range []string{"read", "media", "catalog"} {
		g.POST("/"+op, h.read(op))
	}
}

// Expiry is always enforced by the database, even before the next sweep.
// Purge abandoned verification ciphertext even if nobody tests another app.
func sweepFeishuReservations(ctx context.Context, store *repo.FeishuRepo) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := store.SweepFeishuAudit(); err != nil {
				log.Print("feishu audit cleanup failed")
			}
			if err := store.CleanupFeishuReservations(); err != nil {
				log.Print("feishu verification cleanup failed")
			}
		}
	}
}

type feishuActor struct {
	id      int64
	session string
}

func feishuHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// Use the signed ID and original sign-in time, so refreshing a display name
// cannot change ownership or revive an already revoked session.
func (d *deps) feishuCookie(r *http.Request) *auth.User {
	if d == nil || d.repo == nil {
		return nil
	}
	cookie, err := r.Cookie(authCookieName)
	if err != nil {
		return nil
	}
	user, err := d.getAuthClient().ParseSignedUser(cookie.Value)
	if err != nil || user == nil || user.ID <= 0 || user.IsGuest || user.AuthTime.IsZero() || authSessionExpired(user) || user.LoginName == "" {
		return nil
	}
	return user
}

func feishuSessionID(user *auth.User) string {
	return feishuHash(fmt.Sprintf("feishu-session/%d/%d", user.ID, user.AuthTime.UnixNano()))
}

func (d *deps) feishuBrowser(r *http.Request) (feishuActor, bool) {
	if _, ok := bearerToken(r); ok {
		return feishuActor{}, false
	}
	user := d.feishuCookie(r)
	if user == nil {
		return feishuActor{}, false
	}
	if login := gatewayLoginName(r); login != "" && !strings.EqualFold(login, user.LoginName) {
		return feishuActor{}, false
	}
	stored, ok := d.repo.User(user.ID)
	if !ok || !strings.EqualFold(stored.LoginName, user.LoginName) || stored.Disabled() {
		return feishuActor{}, false
	}
	return feishuActor{stored.ID, feishuSessionID(user)}, true
}

func (d *deps) revokeFeishuBrowser(r *http.Request) error {
	user := d.feishuCookie(r)
	if user == nil {
		return nil
	}
	// Revoke even when the owner has no app yet. An old cookie must not
	// become useful again after a future binding.
	return d.repo.RevokeFeishuSession(feishuSessionID(user), user.AuthTime.Add(authSessionTTL))
}

func (h *feishuHandlers) authorize(c *gin.Context) (feishuActor, bool) {
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	actor, ok := h.feishuBrowser(c.Request)
	if ok {
		revoked, err := h.repo.FeishuSessionRevoked(actor.session)
		if err != nil {
			feishuStoreError(c, err)
			return feishuActor{}, false
		}
		ok = !revoked
	}
	if !ok {
		feishuError(c, 401, "feishu_session", "请使用本人登录的 LoopForge 浏览器会话。")
		return feishuActor{}, false
	}
	if c.Request.Method != http.MethodGet {
		if !requireWriteOrigin(c) {
			return feishuActor{}, false
		}
		if c.ContentType() != "application/json" || c.GetHeader("Sec-Fetch-Site") == "cross-site" {
			feishuError(c, 403, "feishu_origin", "请在 LoopForge 页面中操作。")
			return feishuActor{}, false
		}
	}
	return actor, true
}

func feishuError(c *gin.Context, status int, code, msg string) {
	c.AbortWithStatusJSON(status, gin.H{"error": msg, "code": code})
}

func feishuStoreError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, repo.ErrFeishuConflict):
		feishuError(c, 409, "feishu_conflict", "App ID 已被绑定，或当前应用状态已经变化。请刷新后重试。")
	case errors.Is(err, repo.ErrFeishuVerification):
		feishuError(c, 409, "feishu_verification_expired", "连接验证已失效，请重新测试连接。")
	default:
		feishuError(c, 503, "feishu_unavailable", "飞书应用配置暂不可用，请稍后重试。")
	}
}

func feishuConfigError(c *gin.Context) {
	feishuError(c, 503, "feishu_key_unavailable", "服务端凭据加密密钥不可用，请联系平台管理员检查配置。")
}

// The expected owner guards against stale tabs submitting one user's secret
// under the next user's cookie. It is never trusted as a credential selector.
type feishuOwner struct {
	Owner int64 `json:"ownerUserId"`
}

func feishuInput(c *gin.Context, actor feishuActor, dst any, owner *feishuOwner) bool {
	return feishuBoundedInput(c, actor, dst, owner, 8192)
}
func feishuBoundedInput(c *gin.Context, actor feishuActor, dst any, owner *feishuOwner, limit int64) bool {
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, limit))
	dec.DisallowUnknownFields()
	if dec.Decode(dst) != nil || dec.Decode(&struct{}{}) != io.EOF {
		feishuError(c, 400, "feishu_input", "飞书请求格式不正确。")
		return false
	}
	if owner.Owner != actor.id {
		feishuError(c, 403, "feishu_account_changed", "当前登录账号已变更，请刷新页面。")
		return false
	}
	return true
}

func (h *feishuHandlers) acquire(c *gin.Context) bool {
	select {
	case h.slots <- struct{}{}:
		return true
	default:
		feishuError(c, 429, "feishu_busy", "飞书请求较多，请稍后再试。")
		return false
	}
}

func feishuStatus(c *gin.Context, app domain.FeishuApp) {
	c.JSON(200, gin.H{"configured": app.Version > 0, "enabled": app.Enabled, "ownerUserId": app.OwnerUserID, "appId": app.AppID, "version": app.Version, "updatedAt": app.UpdatedAt})
}

func (h *feishuHandlers) status(c *gin.Context) {
	actor, ok := h.authorize(c)
	if !ok {
		return
	}
	app, found, err := h.repo.FeishuAppByOwner(actor.id)
	if err != nil {
		feishuStoreError(c, err)
		return
	}
	if !found {
		app = domain.FeishuApp{OwnerUserID: actor.id}
	}
	feishuStatus(c, app)
}

var feishuAppIDPattern = regexp.MustCompile(`^cli_[a-z0-9]{4,124}$`)

func feishuSecretAAD(owner int64, appID string, version int64) string {
	return fmt.Sprintf("feishu-app/v1/%d/%s/%d", owner, appID, version)
}

func (h *feishuHandlers) test(c *gin.Context) {
	actor, ok := h.authorize(c)
	if !ok {
		return
	}
	var input struct {
		feishuOwner
		AppID   string `json:"appId"`
		Secret  string `json:"appSecret"`
		Version int64  `json:"version"`
	}
	if !feishuInput(c, actor, &input, &input.feishuOwner) {
		return
	}
	input.AppID = strings.ToLower(strings.TrimSpace(input.AppID))
	input.Secret = strings.TrimSpace(input.Secret)
	if !feishuAppIDPattern.MatchString(input.AppID) || input.Secret == "" || len(input.Secret) > 1024 || input.Version < 0 {
		feishuError(c, 400, "feishu_input", "请填写同一企业自建应用的 App ID 和 App Secret。")
		return
	}
	event := newFeishuAudit(actor.id, "test")
	event.AppHash, event.Version = feishuAuditHash(input.AppID), input.Version
	defer h.finishAudit(c, &event)
	if !h.verification.allow(fmt.Sprint(actor.id)) {
		feishuError(c, 429, "feishu_busy", "连接测试过于频繁，请稍后重试。")
		return
	}
	if !h.acquire(c) {
		return
	}
	defer func() { <-h.slots }()
	keys, err := credcrypt.FromEnv()
	if err != nil || keys == nil {
		feishuConfigError(c)
		return
	}
	sealed, err := keys.Seal([]byte(input.Secret), feishuSecretAAD(actor.id, input.AppID, input.Version+1))
	if err != nil {
		feishuConfigError(c)
		return
	}
	ticket := rand.Text()
	digest := feishuHash(actor.session + "/" + ticket)
	expiry := time.Now().UTC().Add(5 * time.Minute)
	if err = h.repo.ReserveFeishuApp(actor.id, input.AppID, digest, sealed, input.Version, expiry); err != nil {
		feishuStoreError(c, err)
		return
	}
	// No app or user scopes are requested by the internal-application token exchange.
	token, err := h.client.Authenticate(c.Request.Context(), input.AppID, input.Secret)
	if err != nil || token == "" {
		_ = h.repo.CancelFeishuReservation(actor.id, digest)
		feishuError(c, 400, "feishu_credentials", feishu.PublicError(err))
		return
	}
	if _, ok = h.authorize(c); !ok {
		_ = h.repo.CancelFeishuReservation(actor.id, digest)
		return
	}
	c.JSON(200, gin.H{"ticket": ticket, "expiresAt": expiry, "ownerUserId": actor.id})
}

func (h *feishuHandlers) commit(rotate bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		actor, ok := h.authorize(c)
		if !ok {
			return
		}
		var input struct {
			feishuOwner
			Ticket string `json:"ticket"`
		}
		if !feishuInput(c, actor, &input, &input.feishuOwner) {
			return
		}
		event := newFeishuAudit(actor.id, "bind")
		if rotate {
			event.Action = "rotate"
		}
		defer h.finishAudit(c, &event)
		app, err := h.repo.CommitFeishuApp(actor.id, feishuHash(actor.session+"/"+input.Ticket), rotate)
		if err != nil {
			feishuStoreError(c, err)
			return
		}
		event.AppHash, event.Version = feishuAuditHash(app.AppID), app.Version
		log.Printf("feishu binding owner=%d version=%d rotate=%t", actor.id, app.Version, rotate)
		feishuStatus(c, app)
	}
}

func (h *feishuHandlers) toggle(enable bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		actor, ok := h.authorize(c)
		if !ok {
			return
		}
		var input struct {
			feishuOwner
			Version int64 `json:"version"`
		}
		if !feishuInput(c, actor, &input, &input.feishuOwner) {
			return
		}
		event := newFeishuAudit(actor.id, "disable")
		if enable {
			event.Action = "enable"
		}
		defer h.finishAudit(c, &event)
		app, err := h.repo.SetFeishuAppEnabled(actor.id, input.Version, enable)
		if err != nil {
			feishuStoreError(c, err)
			return
		}
		event.AppHash, event.Version = feishuAuditHash(app.AppID), app.Version
		log.Printf("feishu binding owner=%d version=%d enabled=%t", actor.id, app.Version, app.Enabled)
		feishuStatus(c, app)
	}
}
