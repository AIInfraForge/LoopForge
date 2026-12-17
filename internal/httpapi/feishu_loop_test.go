package httpapi

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"

	"agentflow/internal/credcrypt"
	"agentflow/internal/domain"
	"github.com/gin-gonic/gin"
)

type loopRuntimeStub struct {
	scope                 string
	deny                  bool
	duringRun, duringRead func()
}

func (r *loopRuntimeStub) analysisScope(owner int64, in feishuAnalysis) (string, error) {
	if owner != 42 || in.ProjectID != "private-project" || in.URL != fsURL || in.Model != "codex:test" || in.Question != "private question" || in.Version != 1 || in.IncludeMedia || len(in.Paths) > 0 || in.WorkspaceRunID != "" {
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
	in := gin.H{"projectId": "private-project", "url": fsURL, "question": "private question", "model": "codex:test", "version": 1, "intervalMinutes": 60, "expiresAt": time.Now().UTC().Add(2 * time.Hour)}
	return f, h, runtime, in
}

func TestFeishuLoopRejectsObsoleteCreationFields(t *testing.T) {
	f, _, runtime, in := loopFixture(t)
	runtime.duringRead = func() { t.Fatal("unexpected resource access") }
	for key, value := range (gin.H{"runnerId": "", "sandbox": "docker"}) {
		in[key] = value
		f.call(42, "POST", "/loops", in, 400)
		delete(in, key)
	}
	if _, ok, err := f.db.ClaimFeishuLoop(); err != nil || ok {
		t.Fatal("obsolete requests must not create a schedule")
	}
}

func TestFeishuLoopRequiresAccessBeforeCreation(t *testing.T) {
	f, _, runtime, in := loopFixture(t)
	runtime.deny = true
	f.call(42, "POST", "/loops", in, 403)
	if _, ok, err := f.db.ClaimFeishuLoop(); err != nil || ok {
		t.Fatal("unreadable resource must not create a schedule")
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
	if strings.Contains(list, "runnerId") || strings.Contains(list, "sandbox") || !strings.Contains(list, "Private project") || !strings.Contains(list, "private question") || strings.Contains(list, "private reply") {
		t.Fatal("invalid list")
	}
	f.call(43, "POST", path+"/result", gin.H{}, 403)
	out := f.call(42, "POST", path+"/result", gin.H{}, 200).Body.String()
	if strings.Contains(out, "runnerId") || strings.Contains(out, "sandbox") || !strings.Contains(out, "private reply") || strings.Contains(out, "source-hash") || strings.Contains(out, "internal-request") {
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

// Match the original encrypted JSON shape, including its execution target and
// no grant version. The mock deliberately reports an unchanged scope.
func legacyLoopFixture(t *testing.T, f *fsTest) domain.FeishuLoop {
	t.Helper()
	keys, err := credcrypt.FromEnv()
	if err != nil || keys == nil {
		t.Fatal(err)
	}
	v := domain.FeishuLoop{ID: rand.Text(), OwnerUserID: 42, AppVersion: 1, IntervalMinutes: 60, ExpiresAtUS: time.Now().Add(2 * time.Hour).UnixMicro()}
	old := gin.H{"Scope": "configured", "Input": gin.H{"url": fsURL, "question": "private question", "projectId": "private-project", "model": "codex:test", "version": 1, "sandbox": "docker", "runnerId": "previous-target"}}
	v.SealedInput, err = sealLoopData(keys, old, loopGrantAAD(v))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.CreateFeishuLoop(v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestFeishuLoopLegacyGrantRequiresNewConsent(t *testing.T) {
	f, h, runtime, input := loopFixture(t)
	old := legacyLoopFixture(t, f)
	runtime.duringRun = func() { t.Fatal("executed a pre-platform grant") }
	runtime.duringRead = func() { t.Fatal("read using a pre-platform grant") }
	assertRevoked := func() {
		t.Helper()
		list := f.call(42, "GET", "/loops", nil, 200).Body.String()
		if !strings.Contains(list, "revoked") || strings.Contains(list, "unavailable") || strings.Contains(list, "previous-target") || strings.Contains(list, "private question") || strings.Contains(list, "Private project") {
			t.Fatal("legacy grant was not recognized and redacted")
		}
	}
	assertRevoked()
	task, ok, err := f.db.ClaimFeishuLoop()
	if err != nil || !ok || task.ID != old.ID {
		t.Fatal("claim old schedule", err)
	}
	h.executeLoop(context.Background(), task, runtime)
	tasks, err := f.db.FeishuLoops(42)
	if err != nil || len(tasks) != 1 || tasks[0].State != domain.FeishuLoopRevoked || tasks[0].Enabled() || tasks[0].SealedInput != "" {
		t.Fatal("old grant persisted or retried", err)
	}
	assertRevoked()
	f.call(42, "POST", "/loops/"+old.ID+"/delete", gin.H{}, 200)
	runtime.duringRead = nil
	runtime.duringRun = nil
	id := f.json(42, "POST", "/loops", input, 200)["id"].(string)
	next, ok, err := f.db.ClaimFeishuLoop()
	if err != nil || !ok || next.ID != id || next.ID == old.ID {
		t.Fatal("missing newly authorized schedule", err)
	}
	h.executeLoop(context.Background(), next, runtime)
	f.call(42, "POST", "/loops/"+id+"/result", gin.H{}, 200)
}

func TestFeishuLoopLegacyGrantCanBeStoppedAndOldAnswerIsNeverReleased(t *testing.T) {
	f, _, runtime, _ := loopFixture(t)
	first := legacyLoopFixture(t, f)
	f.call(42, "POST", "/loops/"+first.ID+"/stop", gin.H{}, 200)
	f.call(42, "POST", "/loops/"+first.ID+"/delete", gin.H{}, 200)
	old := legacyLoopFixture(t, f)
	task, ok, err := f.db.ClaimFeishuLoop()
	if err != nil || !ok || task.ID != old.ID {
		t.Fatal("claim old schedule", err)
	}
	keys, err := credcrypt.FromEnv()
	if err != nil || keys == nil {
		t.Fatal(err)
	}
	sealed, err := sealLoopData(keys, feishuAnswer{Answer: "old answer", Model: "codex:test", ResourceDigest: "source-hash"}, loopResultAAD(task))
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := f.db.FinishFeishuLoop(task, sealed); !ok || err != nil {
		t.Fatal("old result", err)
	}
	runtime.duringRead = func() { t.Fatal("legacy answer triggered a provider read") }
	out := f.call(42, "POST", "/loops/"+old.ID+"/result", gin.H{}, 403).Body.String()
	if !strings.Contains(out, "feishu_loop_denied") || strings.Contains(out, "old answer") {
		t.Fatal("legacy answer was not blocked")
	}
	f.call(42, "POST", "/loops/"+old.ID+"/delete", gin.H{}, 200)
}
