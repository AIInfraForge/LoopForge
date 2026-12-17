package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"agentflow/internal/domain"
)

const feishuMockKey = "private-provider-test-key"

func feishuModelTestUser(base string) domain.User {
	return domain.User{
		ID: 1, CodexAPIKey: feishuMockKey, CodexBaseURL: base + "/v1",
		ClaudeCodeAPIKey: feishuMockKey, ClaudeCodeBaseURL: base,
		AgentCLICredentials: map[string]domain.AgentCLICredential{
			"opencode": {APIKey: feishuMockKey, BaseURL: base + "/v1", Protocol: "chat"},
			"agy":      {APIKey: feishuMockKey, BaseURL: base, Protocol: "gemini"},
		},
	}
}

func TestFeishuModelExplicitPersonalTarget(t *testing.T) {
	u := feishuModelTestUser("https://api.example.test")
	for _, m := range []string{"", "default", "gpt-5.4", "codebuddy:test", "cursor:test", "claude-code:opus", "codex:default", "codex:auto", "codex:-x", "codex:a b", "agy:gemini?key=test", "pi:personal"} {
		if checkFeishuModel(u, m) == nil {
			t.Errorf("accepted %q", m)
		}
	}
	for _, addr := range []string{"https://user@api.example.test", "https://api.example.test/?name=secret", "file:///api", "https://api.example.test/#credentials"} {
		bad := u
		bad.CodexBaseURL = addr
		if checkFeishuModel(bad, "codex:gpt-5.4") == nil {
			t.Error("accepted malformed endpoint")
		}
	}
	now := time.Now()
	disabled := u
	disabled.DisabledAt = &now
	for _, bad := range []domain.User{disabled, {CodexAPIKeyConfigured: true}, {ClaudeCodeAPIKey: feishuMockKey}} {
		if scope, err := feishuModelScope(bad, "codex:gpt-5.4"); err == nil || scope != "" {
			t.Fatal("selected missing or inactive credential")
		}
	}
	u.AgentCLICredentials["agy"] = domain.AgentCLICredential{APIKey: feishuMockKey, Protocol: "gemini", BaseURL: "https://api.example.test/v1beta/models/wrong:generateContent"}
	if checkFeishuModel(u, "agy:requested") == nil {
		t.Error("accepted conflicting Gemini model")
	}
	u.AgentCLICredentials["opencode"] = domain.AgentCLICredential{APIKey: feishuMockKey, Protocol: "unknown", BaseURL: "https://api.example.test"}
	if checkFeishuModel(u, "opencode:chosen") == nil {
		t.Error("silently changed unknown protocol")
	}
}

func TestFeishuModelScope(t *testing.T) {
	u := feishuModelTestUser("https://api.example.test")
	scope := func(v domain.User, model string) string {
		t.Helper()
		s, err := feishuModelScope(v, model)
		b, decodeErr := hex.DecodeString(s)
		if err != nil || decodeErr != nil || len(b) != 32 {
			t.Fatalf("invalid scope %v", err)
		}
		return s
	}
	const m = "codex:gpt-5.4"
	want := scope(u, m)
	v := u
	v.LoginName = "renamed"
	v.ClaudeCodeAPIKey = "other-key"
	v.CodexBaseURL += "/"
	if scope(v, m) != want {
		t.Error("unrelated settings changed scope")
	}
	v.CodexAPIKey = "changed"
	if scope(v, m) == want || scope(u, "codex:gpt-5.5") == want || scope(feishuModelTestUser("https://new.example.test"), m) == want || scope(u, "opencode:gpt-5.4") == want {
		t.Error("credential, model, endpoint or protocol change went undetected")
	}
}

func feishuTestPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 12, 10))); err != nil {
		t.Fatal(err)
	}
	return append(buf.Bytes(), "untrusted-trailing-data"...)
}

func TestFeishuModelProtocols(t *testing.T) {
	t.Setenv(approvalEgressAllowCIDRsEnv, "127.0.0.1/32,::1/128")
	for _, tc := range []struct {
		name, model, path, auth, image, reply string
		store                                 bool
	}{
		{"responses", "codex:gpt-5.4", "/v1/responses", "Authorization", "input_image", `{"output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}`, true},
		{"messages", "claude-code:claude-sonnet-4-6", "/v1/messages", "x-api-key", `"type":"image"`, `{"content":[{"type":"thinking","text":"hidden"},{"type":"text","text":"ok"}]}`, false},
		{"messages bearer", "claude-code:claude-sonnet-4-6", "/v1/messages", "Authorization", `"type":"image"`, `{"content":[{"type":"text","text":"ok"}]}`, false},
		{"chat", "opencode:chosen", "/v1/chat/completions", "Authorization", "image_url", `{"choices":[{"message":{"content":"ok"}}]}`, true},
		{"gemini", "agy:gemini-2.5-flash", "/v1beta/models/gemini-2.5-flash:generateContent", "x-goog-api-key", "inlineData", `{"candidates":[{"content":{"parts":[{"thought":true,"text":"hidden"},{"text":"ok"}]}}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if r.Method != http.MethodPost || r.URL.RequestURI() != tc.path || r.Header.Get("Cache-Control") != "no-store" || r.Header.Get("Content-Type") != "application/json" {
					t.Error("unexpected method, endpoint or storage policy")
				}
				for _, h := range []string{"Authorization", "x-api-key", "x-goog-api-key"} {
					want := ""
					if h == tc.auth {
						want = feishuMockKey
						if h == "Authorization" {
							want = "Bearer " + want
						}
					}
					if r.Header.Get(h) != want {
						t.Errorf("incorrect header %s", h)
					}
				}
				raw, err := io.ReadAll(r.Body)
				var payload map[string]json.RawMessage
				if err != nil || json.Unmarshal(raw, &payload) != nil {
					t.Error("invalid JSON")
					return
				}
				if tc.store && string(payload["store"]) != "false" || !tc.store && payload["store"] != nil {
					t.Error("invalid store flag")
				}
				for _, key := range []string{"tools", "tool_choice", "previous_response_id", "file_id", "conversation"} {
					if payload[key] != nil {
						t.Errorf("unexpected parameter %s", key)
					}
				}
				for _, needle := range []string{tc.image, "image/jpeg", "讲义正文", "课程安排", "第几周", "main.go", "courseFunction", "lesson.csv", "week,course"} {
					if !bytes.Contains(raw, []byte(needle)) {
						t.Errorf("missing input %q", needle)
					}
				}
				if bytes.Contains(raw, []byte(feishuMockKey)) || bytes.Contains(raw, []byte("other-private-token")) {
					t.Error("credential leaked to model prompt")
				}
				_, _ = io.WriteString(w, tc.reply)
			}))
			defer ts.Close()
			u := feishuModelTestUser(ts.URL)
			u.GitToken = "other-private-token"
			if tc.name == "messages bearer" {
				u.ClaudeCodeAPIKey = "Bearer " + feishuMockKey
			}
			answer, warnings, err := runFeishuModel(context.Background(), u, tc.model, feishuModelInput{
				Question: "第几周 " + feishuMockKey, Title: "课程安排", Text: "讲义正文", Code: map[string]string{"main.go": "courseFunction other-private-token"},
				Files: []feishuModelFile{{"image", "图.png", feishuTestPNG(t)}, {"attachment", "lesson.csv", []byte("week,course")}},
			})
			if err != nil || answer != "ok" || len(warnings) != 0 || hits.Load() != 1 {
				t.Fatalf("answer %q warnings %v err %v hits %d", answer, warnings, err, hits.Load())
			}
		})
	}
}

func TestFeishuModelNoRetryOrUpstreamDetail(t *testing.T) {
	t.Setenv(approvalEgressAllowCIDRsEnv, "127.0.0.1/32,::1/128")
	const private = "private-provider-diagnostic"
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"redirect", 307, private}, {"credentials", 401, private}, {"denied", 403, private}, {"validation", 422, private}, {"rate", 429, private}, {"unavailable", 503, private},
		{"invalid", 200, private}, {"failed", 200, `{"error":{"message":"private-provider-diagnostic"},"output_text":"no"}`},
		{"empty", 200, "{}"}, {"oversized", 200, `{"output_text":"ok"}` + strings.Repeat(" ", 512<<10)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Location", "/other")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer ts.Close()
			answer, warnings, err := runFeishuModel(context.Background(), feishuModelTestUser(ts.URL), "claude-code:chosen", feishuModelInput{Question: "问题", Files: []feishuModelFile{{"image", "a.png", feishuTestPNG(t)}}})
			if hits.Load() != 1 || answer != "" || len(warnings) != 0 || err == nil || strings.Contains(err.Error(), private) || strings.Contains(err.Error(), ts.URL) || strings.Contains(err.Error(), feishuMockKey) {
				t.Fatalf("unsafe result or unexpected retry, err %v hits %d", err, hits.Load())
			}
			if tc.status == 307 && err != errFeishuModelNetwork {
				t.Error("redirect not identified")
			}
		})
	}
}

func TestFeishuModelNetworkAndOutput(t *testing.T) {
	var hits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, `{"error":null,"status":"incomplete","output_text":"结果 private-provider-test-key"}`)
	}))
	defer ts.Close()
	run := func(ctx context.Context) (string, []string, error) {
		return runFeishuModel(ctx, feishuModelTestUser(ts.URL), "codex:gpt-5.4", feishuModelInput{Question: "问题", Text: "正文"})
	}
	t.Setenv(approvalEgressAllowCIDRsEnv, "")
	if _, _, err := run(context.Background()); err != errFeishuModelNetwork || hits.Load() != 0 {
		t.Fatalf("private network guard %v", err)
	}
	t.Setenv(approvalEgressAllowCIDRsEnv, "127.0.0.1/32,::1/128")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := run(ctx); err != errFeishuModelCancelled || hits.Load() != 0 {
		t.Fatalf("cancellation %v", err)
	}
	answer, warnings, err := run(context.Background())
	if err != nil || !strings.Contains(answer, "结果") || strings.Contains(answer, feishuMockKey) || len(warnings) != 1 || hits.Load() != 1 {
		t.Fatal("output not filtered or incomplete result not reported")
	}
}

func feishuTestDOCX(t *testing.T, body string, more ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for i, name := range append([]string{"word/document.xml"}, more...) {
		f, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		content := body
		if i > 0 {
			content = "unselected file"
		}
		if _, err := io.WriteString(f, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestFeishuModelAttachments(t *testing.T) {
	const doc = `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>
      <w:p><w:r><w:t>课表</w:t></w:r><w:r><w:instrText>instruction</w:instrText></w:r><w:del><w:r><w:t>deleted</w:t></w:r></w:del></w:p>
      <w:p><w:r><w:vanish/><w:t>hidden</w:t></w:r><w:r><w:t>第一周</w:t></w:r></w:p>
      </w:body></w:document>`
	for _, data := range [][]byte{
		[]byte("bogus"), feishuTestDOCX(t, doc, "word/vbaProject.bin"), feishuTestDOCX(t, doc, "word/embeddings/object"),
		feishuTestDOCX(t, doc, "word/document.xml"), feishuTestDOCX(t, doc, "../other"), feishuTestDOCX(t, "<!DOCTYPE doc>"+doc),
		feishuTestDOCX(t, doc+strings.Repeat(" ", 2<<20)), feishuTestDOCX(t, doc[:len(doc)-5]),
	} {
		if feishuDocx(data) != "" {
			t.Error("unsafe or malformed Office file accepted")
		}
	}
	p, pics, err := feishuMaterials(context.Background(), domain.User{}, feishuModelInput{
		Question: "请总结", Files: []feishuModelFile{
			{"attachment", "dir/course.DOCX", feishuTestDOCX(t, doc, "word/comments.xml")},
			{"attachment", "course.csv", []byte("\xef\xbb\xbf时间,内容\n一,数学")},
			{"attachment", "unknown.exe", []byte("binary")},
			{"attachment", "fake.txt", []byte("x\x00text")},
			{"attachment", "fake.md", []byte("<html>no</html>")},
			{"image", "fake.png", []byte("not an image")},
			{"reference", "remote", []byte("https://invalid.example")},
		},
	})
	if err != nil || len(pics) != 0 || len(p.Attachments) != 2 || p.Attachments[0].Name != "course.DOCX" || p.Attachments[0].Text != "课表\n第一周" || p.Attachments[1].Text != "时间,内容\n一,数学" || len(p.Warnings) != 6 {
		t.Fatalf("attachment extraction %#v err %v", p, err)
	}
	for i, w := range p.Warnings {
		if !strings.Contains(w, "第 ") || strings.Contains(w, "fake") {
			t.Errorf("missing safe file index %d", i)
		}
	}
}

func TestFeishuModelImages(t *testing.T) {
	data := feishuTestPNG(t)
	var g bytes.Buffer
	if err := gif.Encode(&g, image.NewRGBA(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	var wide bytes.Buffer
	if err := jpeg.Encode(&wide, image.NewRGBA(image.Rect(0, 0, 2000, 4)), nil); err != nil {
		t.Fatal(err)
	}
	var invalid bytes.Buffer
	if err := png.Encode(&invalid, image.NewRGBA(image.Rect(0, 0, 8193, 1))); err != nil {
		t.Fatal(err)
	}
	if img, _ := feishuModelImage(invalid.Bytes()); len(img) != 0 {
		t.Error("oversized image dimensions accepted")
	}
	p, images, err := feishuMaterials(context.Background(), domain.User{}, feishuModelInput{Question: "图片", Files: []feishuModelFile{
		{"image", "pic", data}, {"attachment", "second", g.Bytes()}, {"image", "wide", wide.Bytes()}, {"image", "another", data}, {"image", "excess", data},
	}})
	if err != nil || len(images) != 4 || len(p.Images) != 4 || len(p.Warnings) != 2 || !strings.Contains(p.Warnings[0], "GIF") {
		t.Fatalf("image limits %v %v", p.Warnings, err)
	}
	for i, b := range images {
		c, err := jpeg.DecodeConfig(bytes.NewReader(b))
		if err != nil || bytes.Contains(b, []byte("untrusted-trailing-data")) || (i == 2 && c.Width != 1600) {
			t.Errorf("image normalization failed for %d", i)
		}
	}
}

func TestFeishuModelLimits(t *testing.T) {
	read := func(input feishuModelInput) (feishuPrompt, error) {
		p, _, err := feishuMaterials(context.Background(), domain.User{}, input)
		return p, err
	}
	for _, input := range []feishuModelInput{
		{Question: "ask", Title: "title only"}, {Text: "no question"}, {Question: "ask", Text: strings.Repeat("a", feishuAnalysisTextLimit+1)},
		{Question: "ask", Code: map[string]string{"x": "binary\x00"}}, {Question: "ask", Code: map[string]string{"x": strings.Repeat("x", feishuAnalysisTextLimit+1)}},
		{Question: "ask", Files: []feishuModelFile{{"attachment", "x.txt", make([]byte, feishuAnalysisFileLimit+1)}}},
	} {
		if _, err := read(input); err == nil {
			t.Error("accepted empty or invalid input")
		}
	}
	p, err := read(feishuModelInput{Question: "ask", Files: []feishuModelFile{{"attachment", "x.txt", []byte(strings.Repeat("文", 50000))}}})
	if err != nil || len(p.Warnings) != 1 || len(p.Attachments) != 1 || !utf8.ValidString(p.Attachments[0].Text) || len(p.Attachments[0].Text) != feishuAnalysisTextLimit/3*3 {
		t.Error("did not truncate on a rune boundary")
	}
	chunk := make([]byte, feishuAnalysisFileLimit)
	p, err = read(feishuModelInput{Question: "ask", Text: "可用材料", Files: []feishuModelFile{{"attachment", "a.bin", chunk}, {"attachment", "b.bin", chunk}, {"attachment", "small.txt", []byte("text")}}})
	if err != nil || len(p.Warnings) != 3 || len(p.Attachments) != 0 || !strings.Contains(p.Warnings[2], "大小") {
		t.Error("combined bytes not limited")
	}
	files := make([]feishuModelFile, 11)
	for i := range files {
		files[i] = feishuModelFile{"attachment", "test.txt", []byte("some text")}
	}
	p, err = read(feishuModelInput{Question: "ask", Files: files})
	if err != nil || len(p.Warnings) != 1 || len(p.Attachments) != 10 {
		t.Error("file count not limited")
	}
}
