package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"time"

	"agentflow/internal/credcrypt"
	"agentflow/internal/domain"
	"agentflow/internal/feishu"
	"github.com/gin-gonic/gin"
)

type feishuRequest struct {
	SpaceID string `json:"spaceId"`
	Parent  string `json:"parent"`
	Cursor  string `json:"cursor"`
	feishuOwner
	URL      string `json:"url"`
	Version  int64  `json:"version"`
	Index    *int   `json:"index"`
	MediaRef string `json:"mediaRef"`
}

func (r feishuRequest) validFor(op string) bool {
	hasCatalog := r.SpaceID != "" || r.Parent != "" || r.Cursor != ""
	hasMedia := r.Index != nil || r.MediaRef != ""
	switch op {
	case "catalog":
		return r.URL == "" && !hasMedia
	case "read":
		return !hasMedia && !hasCatalog
	case "media":
		return !hasCatalog
	}
	return false
}

type feishuPublicItem struct {
	feishu.Item
	MediaRef string `json:"mediaRef,omitempty"`
}

// A read receipt only identifies a specific child of this document. It never
// supplies a token to Feishu: the parent is read again on every download.
type feishuReceipt struct {
	Fingerprint string `json:"f"`
	Expires     int64  `json:"exp"`
}

func (r feishuRequest) mediaAAD(actor feishuActor, version int64, index int) string {
	return fmt.Sprintf("feishu-media/%s/%d/%d/%s/%d", actor.session, actor.id, version, feishuHash(r.URL), index)
}
func mediaFingerprint(item feishu.Item) string {
	if item.Status != "available" || item.Token == "" || (item.Kind != "image" && item.Kind != "attachment") {
		return ""
	}
	return feishuHash(item.Kind + "\x00" + item.Token + "\x00" + item.Name)
}

func (h *feishuHandlers) live(c *gin.Context, actor feishuActor, version int64) bool {
	if c.Request.Context().Err() != nil {
		return false
	}
	current, ok := h.authorize(c)
	if !ok {
		return false
	}
	app, found, err := h.repo.FeishuAppByOwner(actor.id)
	if err != nil {
		feishuStoreError(c, err)
		return false
	}
	if actor != current || !found || !app.Enabled || app.Version != version {
		feishuError(c, 403, "feishu_denied", "应用已停用或发生变化，请重新读取。")
		return false
	}
	return true
}

func (h *feishuHandlers) read(op string) gin.HandlerFunc {
	media := op == "media"
	return func(c *gin.Context) {
		actor, ok := h.authorize(c)
		if !ok {
			return
		}
		var req feishuRequest
		if !feishuInput(c, actor, &req, &req.feishuOwner) {
			return
		}
		if !req.validFor(op) {
			feishuError(c, 400, "feishu_input", "无效的读取参数。")
			return
		}
		if op != "catalog" {
			if err := feishu.ValidateURL(req.URL); err != nil {
				feishuError(c, 400, "feishu_input", feishu.PublicError(err))
				return
			}
		}
		event := newFeishuAudit(actor.id, op)
		event.ResourceHash, event.Stage = feishuAuditHash(req.URL), "read"
		defer h.finishAudit(c, &event)
		app, found, err := h.repo.FeishuAppByOwner(actor.id)
		if err != nil {
			feishuStoreError(c, err)
			return
		}
		if !found || !app.Enabled {
			feishuError(c, 403, "feishu_denied", "请先绑定并启用自己的飞书应用。")
			return
		}
		event.AppHash, event.Version = feishuAuditHash(app.AppID), app.Version
		if req.Version != app.Version {
			if media {
				mediaChanged(c)
			} else {
				feishuError(c, 409, "feishu_version", "应用配置已更新，请刷新页面。")
			}
			return
		}
		if !h.acquire(c) {
			return
		}
		defer func() { <-h.slots }()
		defer func() {
			log.Printf("feishu read owner=%d version=%d op=%s status=%d", actor.id, app.Version, op, c.Writer.Status())
		}()
		keys, err := credcrypt.FromEnv()
		if err != nil || keys == nil || !credcrypt.IsSealed(app.SealedSecret) {
			feishuConfigError(c)
			return
		}
		var receipt feishuReceipt
		if media {
			if req.Index == nil || *req.Index < 0 || !credcrypt.IsSealed(req.MediaRef) {
				mediaChanged(c)
				return
			}
			raw, err := keys.Open(req.MediaRef, req.mediaAAD(actor, app.Version, *req.Index))
			if err != nil || json.Unmarshal(raw, &receipt) != nil || receipt.Fingerprint == "" || time.Now().Unix() >= receipt.Expires {
				mediaChanged(c)
				return
			}
		}
		secret, err := keys.Open(app.SealedSecret, feishuSecretAAD(actor.id, app.AppID, app.SecretVersion))
		if err != nil || len(secret) == 0 {
			feishuConfigError(c)
			return
		}
		defer clear(secret)
		ctx, cancel := context.WithTimeout(c.Request.Context(), 60*time.Second)
		defer cancel()
		for attempt := 0; attempt < 2; attempt++ {
			if attempt > 0 && !h.live(c, actor, app.Version) {
				return
			}
			token, err := h.client.Authenticate(ctx, app.AppID, string(secret))
			if err != nil || token == "" {
				feishuError(c, 403, "feishu_credentials", feishu.PublicError(err))
				return
			}
			if !h.live(c, actor, app.Version) {
				return
			}
			if op == "catalog" {
				page, err := h.client.Catalog(ctx, token, req.SpaceID, req.Parent, req.Cursor)
				if feishu.IsTokenExpired(err) && attempt == 0 {
					continue
				}
				if err != nil {
					feishuError(c, 403, "feishu_denied", feishu.PublicError(err))
					return
				}
				if h.live(c, actor, app.Version) {
					c.JSON(200, gin.H{"ownerUserId": actor.id, "appId": app.AppID, "version": app.Version, "items": page.Items, "next": page.Next})
				}
				return
			}
			result, err := h.client.Read(ctx, token, req.URL)
			if feishu.IsTokenExpired(err) && attempt == 0 {
				continue
			}
			if err != nil {
				feishuError(c, 403, "feishu_denied", feishu.PublicError(err))
				return
			}
			if !h.live(c, actor, app.Version) {
				return
			}
			if !media {
				sendFeishuResult(c, keys, app, actor, req, result)
				return
			}
			i := *req.Index
			if i >= len(result.Items) || mediaFingerprint(result.Items[i]) != receipt.Fingerprint || time.Now().Unix() >= receipt.Expires {
				mediaChanged(c)
				return
			}
			file, _, err := h.client.Download(ctx, token, result.Items[i].Token)
			if feishu.IsTokenExpired(err) && attempt == 0 {
				continue
			}
			if err != nil {
				feishuError(c, 403, "feishu_denied", feishu.PublicError(err))
				return
			}
			if !h.live(c, actor, app.Version) {
				return
			}
			// Permissions or parent content can change during a slow download.
			parent, err := h.client.Read(ctx, token, req.URL)
			if err != nil || i >= len(parent.Items) || mediaFingerprint(parent.Items[i]) != receipt.Fingerprint || time.Now().Unix() >= receipt.Expires {
				mediaChanged(c)
				return
			}
			if !h.live(c, actor, app.Version) {
				return
			}
			// The provider's MIME header and filename are not trusted browser input.
			typ := "application/octet-stream"
			if result.Items[i].Kind == "image" {
				switch mime := http.DetectContentType(file); mime {
				case "image/jpeg", "image/png", "image/gif", "image/webp":
					typ = mime
				}
			}
			c.Header("Content-Disposition", `attachment; filename="feishu-file"`)
			c.Header("Content-Security-Policy", "default-src 'none'; sandbox")
			c.Data(200, typ, file)
			return
		}
	}
}

func mediaChanged(c *gin.Context) {
	feishuError(c, 403, "feishu_denied", "文件已变化或读取凭证已失效，请重新打开原文档。")
}

func sendFeishuResult(c *gin.Context, keys *credcrypt.Keyring, app domain.FeishuApp, actor feishuActor, req feishuRequest, result feishu.Result) {
	items := make([]feishuPublicItem, len(result.Items))
	expires := time.Now().Add(10 * time.Minute).Unix()
	for i, item := range result.Items {
		items[i].Item = item
		if fingerprint := mediaFingerprint(item); fingerprint != "" {
			payload, _ := json.Marshal(feishuReceipt{fingerprint, expires})
			ref, err := keys.Seal(payload, req.mediaAAD(actor, app.Version, i))
			if err != nil {
				feishuConfigError(c)
				return
			}
			items[i].MediaRef = ref
		}
	}
	c.JSON(200, gin.H{"ownerUserId": actor.id, "appId": app.AppID, "version": app.Version, "title": result.Title, "text": result.Text, "items": items, "partial": result.Partial})
}
