package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agentflow/internal/auth"
	"agentflow/internal/credcrypt"
	"agentflow/internal/domain"
	"agentflow/internal/feishu"
	"agentflow/internal/repo"
	"github.com/gin-gonic/gin"
)

const fsURL = "https://school.feishu.cn/wiki/Wikidoc"

type fakeFeishu struct {
	authCount, readCount, downloads int
	lastKey, child                  string
	afterRead, afterDownload        func()
}

func (f *fakeFeishu) Authenticate(_ context.Context, app, secret string) (string, error) {
	f.authCount++
	f.lastKey = secret
	if secret == "wrong" {
		return "", errors.New("upstream leaks " + secret)
	}
	return "private-TAT-" + app, nil
}
func (f *fakeFeishu) Read(_ context.Context, token, _ string) (feishu.Result, error) {
	f.readCount++
	if f.afterRead != nil {
		f.afterRead()
	}
	if token != "private-TAT-cli_alpha" {
		return feishu.Result{}, errors.New("do not return " + token)
	}
	return feishu.Result{Title: "Document A", Text: "PRIVATE CONTENT", Partial: true, Items: []feishu.Item{
		{Kind: "image", Name: "image.png", Token: f.child, Status: "available"},
		{Kind: "attachment", Name: "限下载", Status: "denied", Token: "denied-token"},
	}}, nil
}
func (f *fakeFeishu) Download(_ context.Context, token, child string) ([]byte, string, error) {
	f.downloads++
	if f.afterDownload != nil {
		f.afterDownload()
	}
	if token != "private-TAT-cli_alpha" || child != f.child {
		return nil, "", errors.New("wrong token")
	}
	return []byte("private attachment"), "text/html", nil
}

type fsTest struct {
	handler *feishuHandlers
	t       *testing.T
	r       *gin.Engine
	cookies map[int64]string
	client  *fakeFeishu
	db      *repo.Store
	auth    *auth.Client
}

func newFSTest(t *testing.T) *fsTest {
	t.Helper()
	t.Setenv(credcrypt.EnvKeys, "fs:"+base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", 32))))
	db, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	d := &deps{repo: db, authClient: auth.NewClient(auth.Config{SessionSecret: "private access test"})}
	h := newFeishuHandlers(d)
	f := &fsTest{handler: h, t: t, r: gin.New(), cookies: map[int64]string{}, client: &fakeFeishu{child: "private-media-token"}, db: db, auth: d.authClient}
	h.client = f.client
	h.register(f.r)
	f.r.POST("/logout", (&authHandlers{deps: d}).authLogout)
	for _, id := range []int64{42, 43} {
		name := fmt.Sprintf("feishu-user-%d", id)
		if err = db.PutUser(domain.User{ID: id, LoginName: name}); err != nil {
			t.Fatal(err)
		}
		f.login(id)
	}
	return f
}
func (f *fsTest) login(id int64) {
	raw, err := f.auth.SignUser(&auth.User{ID: id, LoginName: fmt.Sprintf("feishu-user-%d", id), AuthTime: time.Now().UTC()})
	if err != nil {
		f.t.Fatal(err)
	}
	f.cookies[id] = raw
}

func (f *fsTest) call(id int64, method, path string, body gin.H, expected int, change ...func(*http.Request)) *httptest.ResponseRecorder {
	f.t.Helper()
	if body != nil && body["ownerUserId"] == nil {
		body["ownerUserId"] = id
	}
	raw, _ := json.Marshal(body)
	if path != "/logout" {
		path = "/api/me/feishu-app" + path
	}
	req := httptest.NewRequest(method, "https://lf.example"+path, strings.NewReader(string(raw)))
	req.Header.Set("Origin", "https://lf.example")
	req.Header.Set("Content-Type", "application/json")
	if token := f.cookies[id]; token != "" {
		req.AddCookie(&http.Cookie{Name: authCookieName, Value: token})
	}
	for _, edit := range change {
		edit(req)
	}
	out := httptest.NewRecorder()
	f.r.ServeHTTP(out, req)
	if out.Code != expected {
		f.t.Fatalf("%s %s got %d want %d, %s", method, path, out.Code, expected, out.Body.String())
	}
	if path != "/logout" && !strings.Contains(out.Header().Get("Cache-Control"), "no-store") {
		f.t.Fatal("cacheable private response")
	}
	for _, s := range []string{"private-TAT", "private-media-token", "private-secret", "denied-token", "upstream leaks"} {
		if strings.Contains(out.Body.String(), s) {
			f.t.Fatalf("response leaked %s", s)
		}
	}
	return out
}
func (f *fsTest) json(id int64, method, path string, body gin.H, code int) gin.H {
	f.t.Helper()
	res := f.call(id, method, path, body, code)
	var v gin.H
	if err := json.Unmarshal(res.Body.Bytes(), &v); err != nil {
		f.t.Fatal(err)
	}
	return v
}
func (f *fsTest) verify(id int64, app, secret string, version int64) string {
	f.t.Helper()
	v := f.json(id, "POST", "/test", gin.H{"appId": app, "appSecret": secret, "version": version}, 200)
	return v["ticket"].(string)
}
func (f *fsTest) bind(id int64, app string) {
	f.t.Helper()
	ticket := f.verify(id, app, "private-secret", 0)
	f.json(id, "PUT", "", gin.H{"ticket": ticket}, 200)
}
func (f *fsTest) media() gin.H {
	f.t.Helper()
	v := f.json(42, "POST", "/read", gin.H{"url": fsURL, "version": 1}, 200)
	if v["text"] != "PRIVATE CONTENT" || v["partial"] != true {
		f.t.Fatal(v)
	}
	items := v["items"].([]any)
	if _, ok := items[1].(map[string]any)["mediaRef"]; ok {
		f.t.Fatal("receipt for blocked media")
	}
	return gin.H{"url": fsURL, "version": v["version"], "index": 0, "mediaRef": items[0].(map[string]any)["mediaRef"]}
}

func TestFeishuHTTPBindingOwnerAndSession(t *testing.T) {
	f := newFSTest(t)
	f.call(0, "GET", "", nil, 401)
	f.call(42, "GET", "", nil, 401, func(r *http.Request) { r.Header.Set("Authorization", "Bearer injected") })
	f.call(42, "POST", "/test", gin.H{}, 403, func(r *http.Request) { r.Header.Set("Origin", "https://unrelated.example") })
	f.call(42, "POST", "/test", gin.H{"ownerUserId": 43}, 403)
	f.call(42, "POST", "/test", gin.H{"appId": "cli_alpha", "appSecret": "wrong"}, 400)
	f.call(42, "POST", "/test", gin.H{"appId": "cli_alpha", "appSecret": "wrong", "endpoint": "https://other.example"}, 400)
	ticket := f.verify(42, "cli_alpha", "private-secret", 0)
	if f.json(42, "GET", "", nil, 200)["configured"] != false {
		t.Fatal("uncommitted app visible")
	}
	f.call(43, "PUT", "", gin.H{"ticket": ticket}, 409)
	f.call(42, "PUT", "", gin.H{"ticket": ticket}, 200)
	f.call(42, "PUT", "", gin.H{"ticket": ticket}, 409)
	n := f.client.authCount
	f.call(43, "POST", "/test", gin.H{"appId": "CLI_alpha", "appSecret": "private-secret"}, 409)
	if f.client.authCount != n {
		t.Fatal("duplicate binding contacted Feishu")
	}
	if f.json(43, "GET", "", nil, 200)["configured"] != false {
		t.Fatal("cross-user binding")
	}
	f.call(43, "POST", "/read", gin.H{"url": fsURL, "version": 1}, 403)
	app, found, err := f.db.FeishuAppByOwner(42)
	if !found || err != nil || !credcrypt.IsSealed(app.SealedSecret) {
		t.Fatal("missing encrypted binding")
	}
	keys, _ := credcrypt.FromEnv()
	if _, err := keys.Open(app.SealedSecret, feishuSecretAAD(42, app.AppID, app.SecretVersion+1)); err == nil {
		t.Fatal("old secret can be substituted at a different version")
	}
	if _, err := keys.Open(app.SealedSecret, feishuSecretAAD(43, app.AppID, app.SecretVersion)); err == nil {
		t.Fatal("credential works with wrong owner")
	}
	f.bind(43, "cli_beta")
	f.call(43, "POST", "/read", gin.H{"url": fsURL, "version": 1}, 403)
	f.call(42, "POST", "/read", gin.H{"url": "https://other.example/docx/X"}, 400)
	f.call(42, "POST", "/read", gin.H{"url": fsURL, "appId": "cli_beta"}, 400)
	f.call(42, "POST", "/read", gin.H{"url": fsURL, "version": 1}, 200)
	f.call(42, "POST", "/read", gin.H{"url": fsURL, "version": 1}, 200)
	before := f.client.authCount
	f.call(42, "POST", "/read", gin.H{"url": fsURL, "version": 99}, 409)
	if f.client.authCount != before {
		t.Fatal("stale page contacted Feishu")
	}
	ref := f.media()
	f.call(42, "POST", "/logout", nil, 200)
	f.call(42, "GET", "", nil, 401)
	f.login(42)
	f.call(42, "POST", "/media", ref, 403)
	f.call(42, "POST", "/read", gin.H{"url": fsURL, "version": 1}, 200)
}

func TestFeishuHTTPPrivateMediaAndRevocation(t *testing.T) {
	f := newFSTest(t)
	f.bind(42, "cli_alpha")
	f.bind(43, "cli_beta")
	ref := f.media()
	out := f.call(42, "POST", "/media", ref, 200)
	if out.Body.String() != "private attachment" || out.Header().Get("Content-Type") != "application/octet-stream" || out.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("unsafe download")
	}
	ref["ownerUserId"] = 43
	f.call(43, "POST", "/media", ref, 403)
	ref["ownerUserId"] = 42
	ref["index"] = 1
	f.call(42, "POST", "/media", ref, 403)
	ref["index"] = 0
	ref["url"] = fsURL + "2"
	f.call(42, "POST", "/media", ref, 403)
	ref["url"] = fsURL
	f.client.child = "replaced"
	f.call(42, "POST", "/media", ref, 403)
	if f.client.downloads != 1 {
		t.Fatal("forged or stale receipt reached download")
	}
	ref = f.media()
	f.client.afterDownload = func() { f.client.child = "changed again" }
	f.call(42, "POST", "/media", ref, 403)
	f.client.afterDownload = nil
	ref = f.media()
	ticket := f.verify(42, "cli_alpha", "private-secret-updated", 1)
	f.call(42, "POST", "/rotate", gin.H{"ticket": ticket}, 200)
	f.call(42, "POST", "/media", ref, 403)
	f.call(42, "POST", "/read", gin.H{"url": fsURL, "version": 2}, 200)
	if f.client.lastKey != "private-secret-updated" {
		t.Fatal("rotation did not take effect")
	}
	f.client.afterRead = func() { f.call(42, "POST", "/disable", gin.H{"version": 2}, 200) }
	if strings.Contains(f.call(42, "POST", "/read", gin.H{"url": fsURL, "version": 2}, 403).Body.String(), "PRIVATE CONTENT") {
		t.Fatal("returned data after revocation")
	}
	f.client.afterRead = nil
	f.call(42, "POST", "/read", gin.H{"url": fsURL, "version": 3}, 403)
	f.call(42, "POST", "/enable", gin.H{"version": 3}, 200)
	f.call(42, "POST", "/read", gin.H{"url": fsURL, "version": 4}, 200)
}

func TestFeishuHTTPKeyMissingAndChangedSession(t *testing.T) {
	f := newFSTest(t)
	ticket := f.verify(42, "cli_alpha", "private-secret", 0)
	f.login(42)
	f.call(42, "PUT", "", gin.H{"ticket": ticket}, 409)
	t.Setenv(credcrypt.EnvKeys, "")
	f.call(42, "POST", "/test", gin.H{"appId": "cli_alpha", "appSecret": "private-secret"}, 503)
}

func (f *fakeFeishu) Catalog(_ context.Context, token, space, parent, cursor string) (feishu.CatalogPage, error) {
	if token != "private-TAT-cli_alpha" {
		return feishu.CatalogPage{}, errors.New("denied")
	}
	return feishu.CatalogPage{Items: []feishu.CatalogItem{{ID: "2026", Title: "课件", Type: "space", HasChild: true}}, Next: "next"}, nil
}
func TestFeishuHTTPCatalogFollowsOwner(t *testing.T) {
	f := newFSTest(t)
	f.bind(42, "cli_alpha")
	f.bind(43, "cli_beta")
	if v := f.json(42, "POST", "/catalog", gin.H{"version": 1}, 200); v["next"] != "next" || len(v["items"].([]any)) != 1 {
		t.Fatal(v)
	}
	f.call(42, "POST", "/catalog", gin.H{"version": 2}, 409)
	f.call(43, "POST", "/catalog", gin.H{"version": 1}, 403)
}

func TestFeishuHTTPGatewayScopesAndSessionRefresh(t *testing.T) {
	f := newFSTest(t)
	t.Setenv("AGENTFLOW_TRUST_IDENTITY_HEADERS", "1")
	t.Setenv("AGENTFLOW_IDENTITY_HEADER_SECRET", "gateway-test")
	gateway := func(login string) func(*http.Request) {
		return func(r *http.Request) {
			r.RemoteAddr = "127.0.0.1:12345"
			r.Header.Set("Staffname", login)
			r.Header.Set(gatewayIdentitySecretHeader, "gateway-test")
		}
	}
	f.call(42, "GET", "", nil, 401, gateway("feishu-user-43"))
	f.call(42, "GET", "", nil, 200, gateway("feishu-user-42"))
	ticket := f.verify(42, "cli_alpha", "private-secret", 0)
	h := &authHandlers{deps: &deps{repo: f.db, authClient: f.auth}}
	f.r.GET("/current", h.authCurrent)
	req := httptest.NewRequest("GET", "https://lf.example/current", nil)
	gateway("feishu-user-42")(req)
	req.AddCookie(&http.Cookie{Name: authCookieName, Value: f.cookies[42]})
	out := httptest.NewRecorder()
	f.r.ServeHTTP(out, req)
	if out.Code != 200 || len(out.Result().Cookies()) == 0 {
		t.Fatal("no refreshed cookie")
	}
	f.cookies[42] = out.Result().Cookies()[0].Value
	f.call(42, "PUT", "", gin.H{"ticket": ticket}, 200)
	// A stale signed payload must not start resolving to another account.
	f.cookies[42], _ = f.auth.SignUser(&auth.User{ID: 43, LoginName: "feishu-user-42", AuthTime: time.Now().UTC()})
	f.call(42, "GET", "", nil, 401)
}

func TestFeishuHTTPThrottleAndLogoutBeforeFirstBinding(t *testing.T) {
	f := newFSTest(t)
	stale := f.cookies[42]
	f.call(42, "POST", "/logout", nil, 200)
	f.login(42)
	f.bind(42, "cli_alpha")
	f.cookies[42] = stale
	f.call(42, "GET", "", nil, 401)
	for i := 0; i < passwordAttemptLimit; i++ {
		f.call(43, "POST", "/test", gin.H{"appId": "cli_check", "appSecret": "wrong"}, 400)
	}
	f.call(43, "POST", "/test", gin.H{"appId": "cli_check", "appSecret": "wrong"}, 429)
}

// Exercise the production router, including the access-token and write guards.
// A project, role or runner is not needed to reach personal settings.
func TestFeishuHTTPProductionRoutes(t *testing.T) {
	t.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	store, handler, _, _ := newKnowledgeTestServer(t)
	user := domain.User{ID: 42, LoginName: "reader42"}
	if err := store.PutUser(user); err != nil {
		t.Fatal(err)
	}
	const path = "/api/me/feishu-app"
	anon := doJSON(t, handler, "GET", path, "", nil)
	if anon.Code != http.StatusUnauthorized {
		t.Fatalf("expected anonymous access to be blocked, status %d", anon.Code)
	}
	resp := doJSONAsUser(t, handler, user, "GET", path, "")
	var state struct {
		Owner      int64 `json:"ownerUserId"`
		Configured bool  `json:"configured"`
	}
	if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &state) != nil || state.Owner != user.ID || state.Configured || !strings.Contains(resp.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("unexpected settings response (status %d, body %s)", resp.Code, resp.Body)
	}
	cookie, err := auth.NewClientFromEnv().SignUser(&auth.User{ID: user.ID, LoginName: user.LoginName, AuthTime: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	headers := map[string]string{"Cookie": (&http.Cookie{Name: authCookieName, Value: cookie}).String(), "Origin": "https://example.com"}
	read := doJSON(t, handler, "POST", path+"/read", `{"ownerUserId":42,"url":"https://test.feishu.cn/docx/Example"}`, headers)
	if read.Code != http.StatusForbidden || !strings.Contains(read.Body.String(), "feishu_denied") {
		t.Fatalf("unbound read did not reach the private gateway: %d %s", read.Code, read.Body)
	}
}
