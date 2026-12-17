package feishu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

const (
	docURL     = "https://class.feishu.cn/docx/Doc123"
	docPathAPI = "/open-apis/docs_ai/v1/documents/Doc123/fetch"
	identity   = "t-test-app"
)

type mockTransport func(*http.Request) (*http.Response, error)

func (f mockTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Replace the transport, not the endpoint resolver: every request must first
// target Feishu over HTTPS. Never allow an actual outbound request in a test.
func server(t *testing.T, handle http.HandlerFunc) *Client {
	t.Helper()
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal" {
			if r.Header.Get("Authorization") != "" {
				t.Error("authentication sent a bearer")
			}
		} else if r.Header.Get("Authorization") != "Bearer "+identity {
			t.Error("wrong app identity")
		}
		handle(w, r)
	}))
	t.Cleanup(s.Close)
	base, _ := url.Parse(s.URL)
	c := NewClient()
	c.http.Transport = mockTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Scheme != "https" || req.URL.Host != "open.feishu.cn" || !strings.HasPrefix(req.URL.Path, "/open-apis/") {
			t.Errorf("request escaped expected host or prefix")
			return nil, errors.New("unexpected host")
		}
		r := req.Clone(req.Context())
		r.URL.Host = base.Host
		r.Host = base.Host
		return s.Client().Transport.RoundTrip(r)
	})
	return c
}

func reply(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
}
func docResponse(w http.ResponseWriter, content string) {
	reply(w, map[string]any{"document": map[string]any{"document_id": "Doc123", "content": content}})
}

func TestValidateURL(t *testing.T) {
	for _, u := range []string{docURL, docURL + "?from=from_copylink#block12", "HTTPS://ACME.feishu.cn/wiki/AbcD/", "https://feishu.cn/sheets/SHEET-ID?sheet=abc&range=Z7%3AAA10", "https://a.feishu.cn/wiki/ABC?sheet=xy&range=b2"} {
		if err := ValidateURL(u); err != nil {
			t.Errorf("rejected %q: %v", u, err)
		}
	}
	for _, u := range []string{
		"", "docx/abc", "http://class.feishu.cn/docx/abc", "https://class.feishu.cn:443/docx/abc",
		"https://class.feishu.cn.invalid/docx/abc", "https://name@class.feishu.cn/docx/abc", "https://class.feishu.cn@invalid/docx/abc",
		"https://notfeishu.cn/wiki/Test", "https://class.feishu.cn/doc/abc",
		docURL + "/../../x", docURL + "%2Fother", docURL + "?next=https://example.com", docURL + "?from=https%3A%2F%2Fbad", docURL + "#https://bad", docURL + "?sheet=abc", docURL + "?from=1&from=2",
		"https://class.feishu.cn/sheets/Doc?range=B1", "https://class.feishu.cn/sheets/Doc?sheet=s&range=C1:A3", "https://class.feishu.cn/sheets/Doc?sheet=a&range=B2!C4", "https://class.feishu.cn/sheets/Doc?sheet=x&range=A0",
	} {
		if ValidateURL(u) == nil {
			t.Errorf("accepted %q", u)
		}
	}
}

func TestCredentialsOnly(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/open-apis/auth/v3/tenant_access_token/internal" || r.URL.RawQuery != "" {
			t.Errorf("wrong authentication request")
		}
		var body map[string]string
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 2 || body["app_id"] != "cli_test" {
			t.Error("bad app payload")
		}
		if body["app_secret"] != "synthetic" {
			fmt.Fprint(w, `{"code":10014,"msg":"sensitive upstream message"}`)
			return
		}
		fmt.Fprint(w, `{"code":0,"tenant_access_token":"t-test-app","expire":7200}`)
	})
	if tk, err := c.Authenticate(t.Context(), "cli_test", "synthetic"); tk != identity || err != nil {
		t.Fatal("app authentication failed", err)
	}
	for _, p := range [][2]string{{"cli_test", "wrong"}, {"bad", "unused"}, {"cli_", "bad"}, {"cli_test", " "}} {
		if tk, err := c.Authenticate(t.Context(), p[0], p[1]); tk != "" || err != badCredentials || strings.Contains(PublicError(err), "sensitive") {
			t.Fatal("credential failure not sanitized")
		}
	}
	if err := PublicError(fmt.Errorf("private: %w", denied)); err != string(denied) {
		t.Error("error leaked wrapper")
	}
	if strings.Contains(PublicError(errors.New("private")), "private") {
		t.Error("error leaked upstream details")
	}
}

func TestWikiDocumentWithResources(t *testing.T) {
	const content = `<title>课程 &amp; 任务</title><h2>章节</h2><p>介绍 <b>页面</b></p>
	<ol><li>阅读</li><li>填表</li></ol><pre><code>a &lt; b</code></pre>
	<table><tr><th colspan="2"><p>课时</p></th></tr><tr><td><p>一</p></td><td><p>二</p></td></tr></table>
	<img token="privateMediaKey" name="插图"/><source token="privateFileKey" name="题目.pdf"/>
	<p>&lt;img token="not-a-resource"/&gt;</p><a href="https://elsewhere.invalid">外链</a>`
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /open-apis/wiki/v2/spaces/get_node?token=Node":
			reply(w, map[string]any{"node": map[string]string{"obj_type": "docx", "obj_token": "Doc123", "node_token": "Node"}})
		case "POST " + docPathAPI:
			var body struct {
				Format  string
				Options map[string]bool `json:"export_option"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Format != "xml" || !body.Options["export_style_attrs"] {
				t.Error("did not request structured content")
			}
			docResponse(w, content)
		case "GET /open-apis/drive/v1/permissions/privateMediaKey/members/auth?type=file&action=export":
			reply(w, map[string]bool{"auth_result": true})
		case "GET /open-apis/drive/v1/permissions/privateFileKey/members/auth?type=file&action=export":
			reply(w, map[string]bool{"auth_result": false})
		default:
			t.Errorf("unexpected endpoint %s", r.URL)
		}
	})
	got, err := c.Read(t.Context(), identity, "https://class.feishu.cn/wiki/Node")
	if err != nil || !got.Partial || got.Title != "课程 & 任务" || len(got.Items) != 3 {
		t.Fatalf("unexpected result %#v, %v", got, err)
	}
	for _, s := range []string{"## 章节", "介绍 页面", "1. 阅读", "2. 填表", "a < b", "colspan=2", "| 一 | 二 |", "[插图]", "[题目.pdf]", "外链"} {
		if !strings.Contains(got.Text, s) {
			t.Errorf("missing %q in %q", s, got.Text)
		}
	}
	if got.Items[0].Kind != "table" || got.Items[1].Token != "privateMediaKey" || got.Items[1].Status != "available" || got.Items[2].Token != "" || got.Items[2].Status != "denied" {
		t.Errorf("incorrect resource statuses")
	}
	encoded, _ := json.Marshal(got)
	if strings.Contains(string(encoded), "private") || !strings.Contains(string(encoded), `"partial":true`) {
		t.Error("media references or wrong JSON casing")
	}
}

func TestNeverFollowContentOrFallbackFromWiki(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RequestURI() {
		case docPathAPI:
			docResponse(w, `<p>内容</p><html5-block><img token="outside"/></html5-block><img href="https://example.org/x" token="t"/><source token="../path"/><sheet sheet-id="tab" token="other"/><bitable/><whiteboard/>`)
		case "/open-apis/wiki/v2/spaces/get_node?token=Gone":
			fmt.Fprint(w, `{"code":131006,"msg":"private"}`)
		case "/open-apis/wiki/v2/spaces/get_node?token=Unsupported":
			reply(w, map[string]any{"node": map[string]string{"obj_type": "bitable", "obj_token": "Book"}})
		default:
			t.Errorf("followed unrelated resource: %s", r.URL)
		}
	})
	got, err := c.Read(t.Context(), identity, docURL)
	if err != nil || !got.Partial || len(got.Items) != 6 || !strings.Contains(got.Text, "内容") {
		t.Fatalf("got %#v, %v", got, err)
	}
	for _, it := range got.Items {
		if it.Token != "" {
			t.Error("unauthorized resource token")
		}
	}
	for node, want := range map[string]error{"Gone": denied, "Unsupported": unsupported} {
		if _, err := c.Read(t.Context(), identity, "https://class.feishu.cn/wiki/"+node); err != want {
			t.Errorf("node %s got %v", node, err)
		}
	}
}

func TestReadBudgetsAndInvalidResponses(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       error
		partial    bool
	}{
		{"malformed", `<p>open`, invalidResponse, false},
		{"missing code", "{}", invalidResponse, false},
		{"XML directive", `<!DOCTYPE x><p>test</p>`, invalidResponse, false},
		{"deep", strings.Repeat("<p>", 100), invalidResponse, false},
		{"long text", "<p>" + strings.Repeat("字", maxText) + "</p>", nil, true},
		{"many items", strings.Repeat(`<img token="img"/>`, 128), nil, true},
		{"partial", `<fragment><p>only part</p></fragment>`, nil, true},
		{"single", `<p>正常</p>`, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var count atomic.Int32
			c := server(t, func(w http.ResponseWriter, r *http.Request) {
				count.Add(1)
				if r.URL.Path == docPathAPI {
					if tc.body == "{}" {
						fmt.Fprint(w, tc.body)
						return
					}
					docResponse(w, tc.body)
				} else {
					reply(w, map[string]bool{"auth_result": true})
				}
			})
			got, err := c.Read(t.Context(), identity, docURL)
			if err != tc.want || got.Partial != tc.partial || len(got.Text) > maxText || !utf8.ValidString(got.Text) || len(got.Items) > maxItems+1 || count.Load() > 1+maxLookups {
				t.Errorf("error=%v partial=%t length=%d count=%d", err, got.Partial, len(got.Text), count.Load())
			}
		})
	}
}

func TestDownloadRechecksExport(t *testing.T) {
	var downloads atomic.Int32
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("unexpected method")
		}
		switch r.URL.Path {
		case "/open-apis/drive/v1/permissions/good/members/auth":
			reply(w, map[string]bool{"auth_result": true})
		case "/open-apis/drive/v1/permissions/false/members/auth":
			reply(w, map[string]bool{"auth_result": false})
		case "/open-apis/drive/v1/permissions/unknown/members/auth":
			reply(w, map[string]any{})
		case "/open-apis/drive/v1/permissions/badscope/members/auth":
			fmt.Fprint(w, `{"code":99991672,"msg":"secret","data":{"auth_result":true}}`)
		case "/open-apis/drive/v1/medias/good/download":
			downloads.Add(1)
			w.Header().Set("Content-Type", "image/png")
			io.WriteString(w, "\x89PNG\r\n\x1a\nabc")
		default:
			t.Errorf("unapproved download %s", r.URL)
		}
	})
	for id, want := range map[string]error{"false": exportDenied, "unknown": exportUnknown, "badscope": exportUnknown, "invalid/path": exportUnknown} {
		b, m, err := c.Download(t.Context(), identity, id)
		if err != want || len(b) > 0 || m != "" {
			t.Errorf("download %s should be blocked, got %v", id, err)
		}
	}
	data, m, err := c.Download(t.Context(), identity, "good")
	if err != nil || string(data) != "\x89PNG\r\n\x1a\nabc" || m != "image/png" || downloads.Load() != 1 {
		t.Errorf("approved download failed: %v", err)
	}
}

func TestUpstreamGuardrails(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   error
	}{
		{302, "", unavailable}, {403, "", denied}, {401, "", expired}, {429, "", throttled}, {503, "", unavailable},
		{400, `{"code":99991663,"msg":"private"}`, expired}, {200, `{"code":1770032,"msg":"private"}`, denied},
		{200, `{"code":0,"data":{"document":{"document_id":"Wrong","content":"<p>private</p>"}}}`, invalidResponse},
		{200, "overflow", tooLarge},
	} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			c := server(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.status == 302 {
					w.Header().Set("Location", "https://elsewhere.invalid")
				}
				if tc.body == "overflow" {
					w.Header().Set("Content-Length", fmt.Sprint(maxJSON+1))
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			})
			out, err := c.Read(t.Context(), identity, docURL)
			if err != tc.want || out.Text != "" || strings.Contains(PublicError(err), "private") || IsTokenExpired(err) != (tc.want == expired) {
				t.Errorf("got %v, wanted %v", err, tc.want)
			}
		})
	}
	c := server(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected request") })
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := c.Read(ctx, identity, docURL); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("timeout returned %v", err)
	}
}

func TestMediaNotReleasedOnFailure(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/members/auth") {
			reply(w, map[string]bool{"auth_result": true})
			return
		}
		switch r.URL.Path {
		case "/open-apis/drive/v1/medias/revoked/download":
			fmt.Fprint(w, ` {"code":99991672,"msg":"private"}`)
		case "/open-apis/drive/v1/medias/expired/download":
			w.WriteHeader(http.StatusUnauthorized)
		case "/open-apis/drive/v1/medias/large/download":
			w.Header().Set("Content-Length", fmt.Sprint(maxMedia+1))
			w.WriteHeader(http.StatusOK)
		case "/open-apis/drive/v1/medias/redirect/download":
			http.Redirect(w, r, "https://elsewhere.invalid", http.StatusTemporaryRedirect)
		default:
			t.Error("unexpected download")
		}
	})
	for id, want := range map[string]error{"expired": expired, "large": tooLarge, "redirect": unavailable, "revoked": denied} {
		if data, mime, err := c.Download(t.Context(), identity, id); err != want || data != nil || mime != "" {
			t.Errorf("download %s returned %v", id, err)
		}
	}
}

func TestRateLimitStopsLookupsButKeepsText(t *testing.T) {
	var count atomic.Int32
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == docPathAPI {
			docResponse(w, `<img token="one"/><p>正文</p><source token="two"/><sheet token="Book" sheet-id="tab" range="A1:B2"/>`)
			return
		}
		count.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	})
	got, err := c.Read(t.Context(), identity, docURL)
	if err != nil || !got.Partial || !strings.Contains(got.Text, "正文") || count.Load() != 1 || len(got.Items) != 3 {
		t.Fatalf("unexpected throttle result %#v, %v", got, err)
	}
	for _, it := range got.Items {
		if it.Detail != string(throttled) || it.Token != "" {
			t.Error("unexpected rate-limit detail")
		}
	}
}
