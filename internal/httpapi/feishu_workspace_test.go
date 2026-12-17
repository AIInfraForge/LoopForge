package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/runtime"
	"github.com/gin-gonic/gin"
)

func TestFeishuAnalysisUsesOrdinaryWorkspaceFilesOnlyWhenSelected(t *testing.T) {
	f, in := analysisFixture(t)
	hub := quietRunnerHub()
	f.handler.engine = engine.New(f.db, runtime.NewManager(t.TempDir()))
	f.handler.runs = &runsHandlers{deps: f.handler.deps, runnerControls: hub}
	machine := domain.Runner{ID: "project-machine", OwnerUserID: 42, Status: domain.RunnerStatusOnline}
	if err := f.db.PutRunner(machine); err != nil {
		t.Fatal(err)
	}
	run := domain.Run{ID: "project-checkout", Kind: domain.RunKindWorkspace, Status: "running",
		ExecutionContext: domain.TelemetryContext{ProjectID: "school", ExecutionMode: domain.ExecutionModeRunner,
			ExecutionRunnerID: machine.ID, RunnerWorkspaceLayout: domain.RunnerWorkspaceLayoutShared}}
	if err := f.db.PutRun(run); err != nil {
		t.Fatal(err)
	}

	// No socket. A document is still available, a specifically requested
	// remote file must not fall back to a local checkout or a different host.
	f.json(42, "POST", "/analyze", in, 200)
	in["paths"], in["workspaceRunId"] = []string{"service.go"}, run.ID
	before := f.client.readCount
	f.call(42, "POST", "/analyze", in, 403)
	if f.client.readCount != before {
		t.Fatal("read the document despite a missing requested file")
	}

	conn := testRunnerConn(machine.ID)
	conn.ownerUserID = machine.OwnerUserID
	registerTestConn(hub, conn)
	defer conn.close()
	const source = "package service"
	modelCalls := 0
	f.handler.model = func(_ context.Context, _ domain.User, _ string, args feishuModelInput) (string, []string, error) {
		modelCalls++
		if len(args.Code) != 1 || args.Code["service.go"] != source || args.Text != "PRIVATE CONTENT" {
			t.Fatal("unexpected model inputs")
		}
		return "review", nil, nil
	}
	for _, tc := range []struct {
		path, sha    string
		status, want int
	}{
		{"service.go", runtime.WorkspaceContentSHA(source), 200, 200},
		{"different.go", runtime.WorkspaceContentSHA(source), 200, 403},
		{"service.go", "changed", 200, 403},
		{"service.go", runtime.WorkspaceContentSHA(source), 403, 403},
	} {
		payload, _ := json.Marshal(gin.H{"path": tc.path, "content": source, "size": len(source), "sha256": tc.sha})
		request := make(chan *domain.RunnerWorkspaceRequest, 1)
		go func() {
			select {
			case msg := <-conn.send:
				request <- msg.WorkspaceRequest
				hub.resolveWorkspace(conn, msg.RequestID, domain.RunnerWorkspaceResponse{Status: tc.status, Payload: payload})
			case <-conn.done:
			case <-time.After(5 * time.Second):
				conn.close()
			}
		}()
		f.call(42, http.MethodPost, "/analyze", in, tc.want)
		select {
		case req := <-request:
			if req == nil || req.RunID != run.ID || req.Operation != domain.RunnerWorkspaceOperationFile ||
				req.Path != "service.go" || req.Ref != "" || req.WorkspaceLayout != domain.RunnerWorkspaceLayoutShared {
				t.Fatal("expected ordinary single-file request")
			}
			wire, _ := json.Marshal(req)
			for _, value := range []string{fsURL, "PRIVATE CONTENT", "summarize", "private-TAT", "private-secret", "personal-model-fixture", analysisModel} {
				if bytes.Contains(wire, []byte(value)) {
					t.Fatal("private data in workspace request")
				}
			}
		default:
			t.Fatal("missing workspace request")
		}
	}
	if modelCalls != 1 {
		t.Fatal("model received a rejected response")
	}
}
