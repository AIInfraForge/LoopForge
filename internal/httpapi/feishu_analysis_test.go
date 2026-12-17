package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"agentflow/internal/feishucli"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"github.com/gin-gonic/gin"
)

const analysisModel = "codex:gpt-5.4"

func TestFeishuAnalyzeSelectedWorkspaceCode(t *testing.T) {
	f, in := analysisFixture(t)
	f.handler.engine = engine.New(f.db, runtime.NewManager(t.TempDir()))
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
	f.handler.launch = func(ctx context.Context, owner int64, runner, mode string, b []byte) ([]byte, error) {
		if owner != 42 || runner != "" || mode != "native" || !feishucli.ValidGrant(b) {
			t.Fatal("wrong runner or grant")
		}
		for _, secret := range []string{fsURL, "school", "private-secret", "personal-model-fixture", "summarize"} {
			if bytes.Contains(b, []byte(secret)) {
				t.Fatal("disclosed private information in runner request")
			}
		}
		var out bytes.Buffer
		if err := feishucli.Execute([]string{"docs", "+fetch", "--as", "bot"}, bytes.NewReader(b), &out); err != nil {
			return nil, err
		}
		return out.Bytes(), nil
	}
	f.handler.model = func(ctx context.Context, u domain.User, model string, args feishuModelInput) (string, []string, error) {
		if u.ID != 42 || model != analysisModel || args.Text != "PRIVATE CONTENT" || args.Question != "summarize" || len(args.Code) != 0 {
			t.Fatal("incorrect private model context")
		}
		return "analysis output", nil, nil
	}
	return f, gin.H{"url": fsURL, "projectId": "school", "question": "summarize", "model": analysisModel, "sandbox": "native", "version": 1}
}

func TestFeishuAnalyzeProjectsAndScopes(t *testing.T) {
	f, in := analysisFixture(t)
	for _, project := range []string{"books", "school"} {
		in["projectId"] = project
		out := f.json(42, "POST", "/analyze", in, 200)
		if out["ownerUserId"] != float64(42) || out["answer"] != "analysis output" || out["resourceDigest"] != nil || out["appId"] != "cli_alpha" || out["partial"] != true || out["driver"] != "native" || out["requestId"] == "" {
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
			want = 503
		}
		f.call(42, "POST", "/analyze", item, want)
	}
	in["appId"] = "cli_beta"
	f.call(42, "POST", "/analyze", in, 400)
	if f.client.readCount != hits {
		t.Fatal("denied request contacted Feishu")
	}
}

func TestFeishuAnalyzeNoFallback(t *testing.T) {
	f, in := analysisFixture(t)
	original := f.handler.launch
	var old []byte
	f.handler.launch = func(ctx context.Context, id int64, r, m string, b []byte) ([]byte, error) {
		if old == nil {
			old, _ = original(ctx, id, r, m, b)
		}
		return old, nil
	}
	f.call(42, "POST", "/analyze", in, 200)
	hits := f.client.authCount
	f.call(42, "POST", "/analyze", in, 503)
	f.handler.launch = func(context.Context, int64, string, string, []byte) ([]byte, error) {
		return nil, errors.New("upstream leaks")
	}
	f.call(42, "POST", "/analyze", in, 503)
	if hits != f.client.authCount {
		t.Fatal("isolation failure reached provider")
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

// With LOOPFORGE_TEST_ANALYSIS_BOX=native,docker this drives actual isolated
// processes and the guarded HTTP model transport, with synthetic data only.
func TestFeishuAnalyzeRealSandbox(t *testing.T) {
	modes := os.Getenv("LOOPFORGE_TEST_ANALYSIS_BOX")
	if modes == "" {
		t.Skip("requires a managed CLI or an immutable local Docker image")
	}
	for _, mode := range strings.Split(modes, ",") {
		t.Run(mode, func(t *testing.T) {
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
			f.handler.launch = f.handler.runFeishuCLI
			f.handler.model = runFeishuModel
			in["sandbox"] = mode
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
		})
	}
}
