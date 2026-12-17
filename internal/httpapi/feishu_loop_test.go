package httpapi

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"github.com/gin-gonic/gin"
)

type loopRuntimeStub struct {
	scope                 string
	deny                  bool
	isolationUnavailable  bool
	duringRun, duringRead func()
}

func (r *loopRuntimeStub) checkFeishuIsolation(_ context.Context, owner int64, runner, sandbox string) domain.RunnerFeishuCheck {
	return domain.RunnerFeishuCheck{Ready: !r.isolationUnavailable && owner == 42 && runner == "" && sandbox == "docker"}
}

func (r *loopRuntimeStub) analysisScope(owner int64, in feishuAnalysis) (string, error) {
	if owner != 42 || in.ProjectID != "private-project" || in.URL != fsURL || in.Model != "codex:test" || in.Sandbox != "docker" || in.Question != "private question" || in.Version != 1 || in.IncludeMedia || len(in.Paths) > 0 || in.WorkspaceRunID != "" {
		return "", errors.New("wrong scope")
	}
	return r.scope, nil
}

func (r *loopRuntimeStub) verifyResource(_ context.Context, _ int64, _ feishuAnalysis, expected ...string) error {
	if r.deny || len(expected) > 0 && expected[0] != "source-hash" {
		return errors.New("private denial")
	}
	if r.duringRead != nil {
		r.duringRead()
	}
	return nil
}

func (r *loopRuntimeStub) analyzePrivate(ctx context.Context, owner int64, in feishuAnalysis, live func() bool) (feishuAnswer, error) {
	origin, _ := ctx.Value(feishuOriginKey{}).(feishuOrigin)
	if origin.source != "loop" || origin.instance == "" || owner != 42 || in.Question != "private question" || !live() {
		return feishuAnswer{}, errors.New("invalid execution")
	}
	if r.duringRun != nil {
		r.duringRun()
	}
	return feishuAnswer{Answer: "private reply", Model: in.Model, ResourceDigest: "source-hash", RequestID: "internal-request"}, nil
}

func loopFixture(t *testing.T) (*fsTest, *feishuHandlers, *loopRuntimeStub, gin.H) {
	t.Helper()
	f := newFSTest(t)
	f.bind(42, "cli_alpha")
	if err := f.db.PutProject(domain.Project{ID: "private-project", Name: "Private project", OwnerID: 42}); err != nil {
		t.Fatal(err)
	}
	h := newFeishuHandlers(&deps{repo: f.db, authClient: f.auth})
	runtime := &loopRuntimeStub{scope: "configured"}
	f.r = gin.New()
	h.registerLoopRoutes(f.r.Group("/api/me/feishu-app"), runtime)
	in := gin.H{"projectId": "private-project", "url": fsURL, "question": "private question", "model": "codex:test", "version": 1, "sandbox": "docker", "intervalMinutes": 60, "expiresAt": time.Now().UTC().Add(2 * time.Hour)}
	return f, h, runtime, in
}

func TestFeishuLoopRequiresIsolationBeforeReading(t *testing.T) {
	f, _, runtime, in := loopFixture(t)
	runtime.isolationUnavailable = true
	runtime.duringRead = func() { t.Fatal("read before verifying isolation") }
	f.call(42, "POST", "/loops", in, 503)
	if _, ok, err := f.db.ClaimFeishuLoop(); err != nil || ok {
		t.Fatal("unavailable isolation must not create a schedule")
	}
}

func TestFeishuLoopPrivateLifecycle(t *testing.T) {
	f, h, runtime, in := loopFixture(t)
	in["paths"] = []string{"README.md"}
	f.call(42, "POST", "/loops", in, 400)
	delete(in, "paths")
	in["includeMedia"] = true
	f.call(42, "POST", "/loops", in, 400)
	delete(in, "includeMedia")
	in["ownerUserId"] = 43
	f.call(42, "POST", "/loops", in, 403)
	in["ownerUserId"] = 42
	id := f.json(42, "POST", "/loops", in, 200)["id"].(string)
	path := "/loops/" + id
	if list := f.json(43, "GET", "/loops", nil, 200)["items"].([]any); len(list) != 0 {
		t.Fatal("foreign list")
	}
	f.call(43, "POST", path+"/delete", gin.H{}, 404)
	f.call(43, "POST", path+"/stop", gin.H{}, 404)
	f.call(42, "POST", path+"/result", gin.H{}, 403)
	task, ok, err := f.db.ClaimFeishuLoop()
	if !ok || err != nil || strings.Contains(task.SealedInput, "private question") || strings.Contains(task.SealedInput, fsURL) {
		t.Fatalf("claim: %v", err)
	}
	h.executeLoop(context.Background(), task, runtime)
	record, ok, err := f.db.FeishuLoopResult(42, id)
	if !ok || err != nil || strings.Contains(record.SealedResult, "private reply") {
		t.Fatalf("result not encrypted: %v", err)
	}
	list := f.call(42, "GET", "/loops", nil, 200).Body.String()
	if !strings.Contains(list, "Private project") || !strings.Contains(list, "private question") || strings.Contains(list, "private reply") {
		t.Fatal("invalid list")
	}
	f.call(43, "POST", path+"/result", gin.H{}, 403)
	out := f.call(42, "POST", path+"/result", gin.H{}, 200).Body.String()
	if !strings.Contains(out, "private reply") || strings.Contains(out, "source-hash") || strings.Contains(out, "internal-request") {
		t.Fatal("unexpected public answer")
	}
	runtime.deny = true
	f.call(42, "POST", path+"/result", gin.H{}, 403)
	runtime.deny = false
	runtime.duringRead = func() { f.call(42, "POST", path+"/stop", gin.H{}, 200) }
	f.call(42, "POST", path+"/result", gin.H{}, 403)
	f.call(42, "POST", path+"/delete", gin.H{}, 200)
}

func TestFeishuLoopScopeChangeFencesWorker(t *testing.T) {
	f, h, runtime, in := loopFixture(t)
	id := f.json(42, "POST", "/loops", in, 200)["id"].(string)
	task, ok, err := f.db.ClaimFeishuLoop()
	if !ok || err != nil {
		t.Fatal("claim", err)
	}
	runtime.duringRun = func() { runtime.scope = "changed" }
	h.executeLoop(context.Background(), task, runtime)
	f.call(42, "POST", "/loops/"+id+"/result", gin.H{}, 403)
	list := f.call(42, "GET", "/loops", nil, 200).Body.String()
	if !strings.Contains(list, "revoked") || strings.Contains(list, "Private project") || strings.Contains(list, "private question") {
		t.Fatal("revoked task disclosed project or private data")
	}
}
