package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"github.com/gin-gonic/gin"
)

const analysisModel = "codex:gpt-5.4"

func TestFeishuAnalyzeSelectedWorkspaceCode(t *testing.T) {
	f, in := analysisFixture(t)
	f.handler.engine = engine.New(f.db, runtime.NewManager(t.TempDir()))
	f.handler.runs = &runsHandlers{deps: f.handler.deps}
	run := domain.Run{ID: "fs-code", Kind: domain.RunKindWorkspace, Status: "running",
		ExecutionContext: domain.TelemetryContext{ProjectID: "school"}}
	if err := f.db.PutRun(run); err != nil {
		t.Fatal(err)
	}
	dir := f.handler.engine.RunWorkspace(run.ID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"main.go", "ignored.go"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("package main"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	f.handler.model = func(_ context.Context, _ domain.User, _ string, args feishuModelInput) (string, []string, error) {
		calls++
		if len(args.Code) != 1 || args.Code["main.go"] != "package main" || args.Text != "PRIVATE CONTENT" {
			t.Fatal("unexpected source selection")
		}
		return "analysis output", nil, nil
	}
	in["workspaceRunId"], in["paths"] = run.ID, []string{"main.go"}
	f.json(42, "POST", "/analyze", in, 200)
	in["projectId"] = "books"
	f.call(42, "POST", "/analyze", in, 403)
	in["projectId"], in["paths"] = "school", []string{"link.go"}
	if err := os.Symlink(filepath.Join(dir, "ignored.go"), filepath.Join(dir, "link.go")); err != nil {
		t.Fatal(err)
	}
	f.call(42, "POST", "/analyze", in, 403)
	if calls != 1 {
		t.Fatal("unexpected call for a foreign workspace or symlink")
	}
}

func analysisFixture(t *testing.T) (*fsTest, gin.H) {
	t.Helper()
	f := newFSTest(t)
	f.bind(42, "cli_alpha")
	if _, err := f.db.UpdateUserCredentials(42, repo.UserCredentialUpdate{CodexAPIKey: "personal-model-fixture"}); err != nil {
		t.Fatal(err)
	}
	for i, project := range []string{"school", "books", "other"} {
		owner := int64(42)
		if i == 2 {
			owner = 43
		}
		if err := f.db.PutProject(domain.Project{ID: project, Name: project, OwnerID: owner}); err != nil {
			t.Fatal(err)
		}
	}
	f.handler.model = func(ctx context.Context, u domain.User, model string, args feishuModelInput) (string, []string, error) {
		if u.ID != 42 || model != analysisModel || args.Text != "PRIVATE CONTENT" || args.Question != "summarize" || len(args.Code) != 0 {
			t.Fatal("incorrect private model context")
		}
		return "analysis output", nil, nil
	}
	return f, gin.H{"url": fsURL, "projectId": "school", "question": "summarize", "model": analysisModel, "version": 1}
}

func TestFeishuAnalyzeProjectsAndScopes(t *testing.T) {
	f, in := analysisFixture(t)
	for _, project := range []string{"books", "school"} {
		in["projectId"] = project
		out := f.json(42, "POST", "/analyze", in, 200)
		if out["ownerUserId"] != float64(42) || out["answer"] != "analysis output" || out["resourceDigest"] != nil || out["appId"] != "cli_alpha" || out["partial"] != true || out["driver"] != nil || out["requestId"] == "" {
			t.Fatal("wrong delivery")
		}
	}
	if f.client.downloads != 0 {
		t.Fatal("downloaded media without opt-in")
	}
	hits := f.client.readCount
	for _, change := range []gin.H{{"ownerUserId": 43}, {"projectId": "other"}, {"projectId": "deleted"}, {"projectId": ""}, {"question": " "}, {"runnerId": "not-mine"}, {"sandbox": "host"}, {"version": 2}, {"model": "codebuddy:raw"}, {"paths": []string{"a.go"}}, {"workspaceRunId": "unknown"}, {"url": "https://other.example/docx/doc"}} {
		item := gin.H{}
		for key, value := range in {
			item[key] = value
		}
		for key, value := range change {
			item[key] = value
		}
		want := 403
		if change["version"] != nil {
			want = 409
		}
		if change["sandbox"] != nil || change["runnerId"] != nil {
			want = 400
		}
		f.call(42, "POST", "/analyze", item, want)
	}
	in["appId"] = "cli_beta"
	f.call(42, "POST", "/analyze", in, 400)
	if f.client.readCount != hits {
		t.Fatal("denied request contacted Feishu")
	}
}

func TestFeishuAnalysisIgnoresHostIdentityAndOnlyUsesOwnersApp(t *testing.T) {
	f, in := analysisFixture(t)
	t.Setenv("LARKSUITE_CLI_APP_SECRET", "unused-host-app")
	t.Setenv("LARKSUITE_CLI_TENANT_ACCESS_TOKEN", "unused-host-login")
	f.bind(43, "cli_beta")
	if _, err := f.db.UpdateUserCredentials(43, repo.UserCredentialUpdate{CodexAPIKey: "other-user-model-key"}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.PutProject(domain.Project{ID: "public", Name: "Public"}); err != nil {
		t.Fatal(err)
	}
	in["projectId"] = "public"
	f.json(42, "POST", "/analyze", in, 200)
	in["ownerUserId"] = 43
	// The document fixture only grants access to user 42's app. User 43
	// cannot use a previously successful read, or a host login, as fallback.
	before := f.client.readCount
	f.call(43, "POST", "/analyze", in, 403)
	if f.client.readCount != before+1 {
		t.Fatal("expected one read as the second app")
	}
	f.call(42, "POST", "/analyze", in, 403)
	if f.client.readCount != before+1 {
		t.Fatal("stale tab reached Feishu")
	}
	in["ownerUserId"] = 42
	t.Setenv("PATH", t.TempDir())
	f.json(42, "POST", "/analyze", in, 200)
}

// A browser never supplies a job lease or selects the server identity.
func TestFeishuAnalyzeRequiresLiveOrigin(t *testing.T) {
	f, input := analysisFixture(t)
	raw, _ := json.Marshal(input)
	var in feishuAnalysis
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{"", "runner", "browser", "loop"} {
		in.IncludeMedia = true
		ctx := withFeishuOrigin(t.Context(), source, "session")
		if _, err := f.handler.analyzePrivate(ctx, 42, in, func() bool { return source != "browser" }); err == nil {
			t.Fatalf("accepted an invalid %q authorization", source)
		}
	}
	if f.client.readCount != 0 {
		t.Fatal("read without an active browser or valid job")
	}
}

func TestFeishuAnalyzeRevocationAndMedia(t *testing.T) {
	for _, change := range []string{"logout", "disable", "remove", "model", "media"} {
		t.Run(change, func(t *testing.T) {
			f, in := analysisFixture(t)
			in["includeMedia"] = true
			wanted := 409
			if change == "logout" {
				wanted = 401
			}
			if change == "media" {
				wanted = 403
			}
			f.handler.model = func(ctx context.Context, u domain.User, model string, args feishuModelInput) (string, []string, error) {
				if len(args.Files) != 1 || string(args.Files[0].Data) != "private attachment" {
					t.Fatal("unverified media")
				}
				switch change {
				case "logout":
					f.call(42, "POST", "/logout", nil, 200)
				case "disable":
					f.call(42, "POST", "/disable", gin.H{"version": 1}, 200)
				case "remove":
					if err := f.db.PutProject(domain.Project{ID: "school", Name: "school", OwnerID: 43}); err != nil {
						t.Fatal(err)
					}
				case "model":
					if _, err := f.db.UpdateUserCredentials(42, repo.UserCredentialUpdate{CodexAPIKey: "other-model-fixture"}); err != nil {
						t.Fatal(err)
					}
				case "media":
					f.client.child = "different-token"
				}
				return "do not return this", nil, nil
			}
			out := f.call(42, "POST", "/analyze", in, wanted)
			if strings.Contains(out.Body.String(), "do not return this") {
				t.Fatal("delivered revoked result")
			}
		})
	}
}

func TestFeishuAnalyzeSourcePaths(t *testing.T) {
	for _, p := range []string{"../reader.go", "src/../reader.go", "main.go/../reader.go", "src//a.go", ".ssh/key.go", "a/.git/files.go", ".env", "C:/code.go", `src\foo.go`, "/secret.go", "docs/secret.pem", "code.go\x00.py", "config.json"} {
		if feishuCodePath(p) {
			t.Errorf("unexpected path %q", p)
		}
	}
	for _, p := range []string{"src/server.go", "项目/目录.tsx", "README.md"} {
		if !feishuCodePath(p) {
			t.Errorf("rejected %q", p)
		}
	}
}

// Even with no engine, Runner, Docker, executable search path or host
// account, both interactive analysis and recurring jobs use the platform.
func TestFeishuPlatformAnalysisAndSchedule(t *testing.T) {
	f, in := analysisFixture(t)
	t.Setenv(approvalEgressAllowCIDRsEnv, "127.0.0.1/32")
	var calls atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer personal-model-fixture" ||
			!bytes.Contains(raw, []byte("PRIVATE CONTENT")) || !bytes.Contains(raw, []byte("summarize")) || bytes.Contains(raw, []byte("private-TAT")) || bytes.Contains(raw, []byte(fsURL)) || bytes.Contains(raw, []byte("private-secret")) {
			t.Error("wrong model request")
		}
		calls.Add(1)
		io.WriteString(w, `{"output":[{"type":"message","content":[{"type":"output_text","text":"private result"}]}]}`)
	}))
	defer model.Close()
	base := model.URL + "/v1"
	if _, e := f.db.UpdateUserCredentials(42, repo.UserCredentialUpdate{CodexBaseURL: &base}); e != nil {
		t.Fatal(e)
	}
	t.Setenv("PATH", t.TempDir())
	if f.handler.engine != nil || f.handler.runs != nil {
		t.Fatal("expected platform-only test")
	}
	f.handler.model = runFeishuModel

	out := f.json(42, "POST", "/analyze", in, 200)
	if out["answer"] != "private result" || calls.Load() != 1 {
		t.Fatal("wrong model response")
	}
	in["intervalMinutes"] = 60
	in["expiresAt"] = time.Now().UTC().Add(3 * time.Hour)
	created := f.json(42, "POST", "/loops", in, 200)
	task, ok, e := f.db.ClaimFeishuLoop()
	if !ok || e != nil || created["id"] != task.ID {
		t.Fatal("failed to claim private schedule", e)
	}
	f.handler.executeLoop(t.Context(), task, f.handler)
	resp := f.call(42, "POST", "/loops/"+task.ID+"/result", gin.H{}, 200)
	var m map[string]any
	if json.Unmarshal(resp.Body.Bytes(), &m) != nil || !strings.Contains(resp.Body.String(), "private result") || calls.Load() != 2 {
		t.Fatal("no private schedule result")
	}
	f.client.child = "revoked"
	f.call(42, "POST", "/loops/"+task.ID+"/result", gin.H{}, 403)
}
