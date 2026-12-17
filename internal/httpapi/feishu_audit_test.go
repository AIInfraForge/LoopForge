package httpapi

import (
	"encoding/json"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"github.com/gin-gonic/gin"
)

func TestFeishuAuditTracksOwnerAndRedactsData(t *testing.T) {
	f, in := analysisFixture(t)
	f.media()
	result := f.json(42, "POST", "/analyze", in, 200)
	in["projectId"] = "other"
	f.call(42, "POST", "/analyze", in, 403)
	raw := f.call(42, "GET", "/audit", nil, 200).Body.String()
	for _, private := range []string{fsURL, "cli_alpha", "school", "summarize", "PRIVATE CONTENT", "analysis output", "personal-model-fixture", analysisModel} {
		if strings.Contains(raw, private) {
			t.Fatal("audit exposed a private value")
		}
	}
	var data struct {
		Owner  int64                     `json:"ownerUserId"`
		Events []domain.FeishuAuditEvent `json:"events"`
	}
	if err := json.Unmarshal([]byte(raw), &data); err != nil || data.Owner != 42 || len(data.Events) != 5 {
		t.Fatal("incomplete personal history")
	}
	seen := map[string]int{}
	for _, event := range data.Events {
		seen[event.Action]++
		if event.CreatedUS <= 0 || event.OwnerUserID != 0 {
			t.Fatal("invalid audit projection")
		}
		if event.Action == "analyze" && event.Success {
			if event.ID != result["requestId"] || event.Source != "browser" || event.Sandbox != "" || event.RunnerHash != "" ||
				event.Stage != "delivery" || event.ResourceHash != feishuAuditHash(fsURL) || event.ProjectHash != feishuAuditHash("school") ||
				event.AppHash != feishuAuditHash("cli_alpha") {
				t.Fatal("analysis audit does not match the delivered answer")
			}
		} else if event.Action == "analyze" && event.Stage != "authorize" || event.Action != "analyze" && !event.Success {
			t.Fatal("wrong audit status")
		}
	}
	if seen["analyze"] != 2 || seen["bind"] != 1 || seen["test"] != 1 || seen["read"] != 1 {
		t.Fatal("missing operation")
	}
	other := f.json(43, "GET", "/audit?ownerUserId=42", nil, 200)
	if other["ownerUserId"] != float64(43) || len(other["events"].([]any)) != 0 {
		t.Fatal("history crossed accounts")
	}
	f.call(42, "POST", "/logout", gin.H{}, 200)
	f.call(42, "GET", "/audit", nil, 401)
}
