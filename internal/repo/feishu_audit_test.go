package repo

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestFeishuAuditRejectsInvalidMetadata(t *testing.T) {
	s := cvEStore(t)
	for name, mutate := range map[string]func(*domain.FeishuAuditEvent){
		"id":       func(v *domain.FeishuAuditEvent) { v.ID = "raw request" },
		"alphabet": func(v *domain.FeishuAuditEvent) { v.ID = strings.Repeat("0", 26) },
		"owner":    func(v *domain.FeishuAuditEvent) { v.OwnerUserID = 0 },
		"version":  func(v *domain.FeishuAuditEvent) { v.Version = -1 },
		"action":   func(v *domain.FeishuAuditEvent) { v.Action = "download" },
		"source":   func(v *domain.FeishuAuditEvent) { v.Source = "runner" },
		"stage":    func(v *domain.FeishuAuditEvent) { v.Stage = "upstream response" },
		"sandbox":  func(v *domain.FeishuAuditEvent) { v.Sandbox = "host" },
		"project":  func(v *domain.FeishuAuditEvent) { v.ProjectHash = "short" },
		"resource": func(v *domain.FeishuAuditEvent) { v.ResourceHash = "https://example.feishu.cn/wiki/abc" },
		"runner":   func(v *domain.FeishuAuditEvent) { v.RunnerHash = strings.Repeat("F", 16) },
		"app":      func(v *domain.FeishuAuditEvent) { v.AppHash = "cli_abcdefghijkl" },
	} {
		v := domain.FeishuAuditEvent{ID: rand.Text(), OwnerUserID: 42, Action: "read", Source: "browser"}
		mutate(&v)
		if err := s.RecordFeishuAudit(v); !errors.Is(err, ErrFeishuAuditInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	var count int64
	if err := s.DB.Model(&domain.FeishuAuditEvent{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("invalid row saved: %v", err)
	}
	if events, err := s.RecentFeishuAudit(0); len(events) != 0 || !errors.Is(err, ErrFeishuAuditInvalid) {
		t.Fatal("guest lookup", err)
	}
}

func TestFeishuAuditOwnerLimitAndClock(t *testing.T) {
	s := cvEStore(t)
	start := time.Now().UTC().UnixMicro()
	advance := pinDBClock(t, start)
	actions := []string{"test", "bind", "rotate", "enable", "disable", "read", "media", "catalog", "runner-check", "analyze", "loop-create", "loop-stop", "loop-delete", "loop-result"}
	stages := []string{"", "authorize", "isolation", "read", "model", "delivery", "complete"}
	sandboxes := []string{"", "native", "docker"}
	hash := "0123456789abcdef"
	v := domain.FeishuAuditEvent{OwnerUserID: 42, Source: "browser", ProjectHash: hash, ResourceHash: hash, RunnerHash: hash, AppHash: hash, CreatedUS: 1}
	for i := 0; i < 53; i++ {
		v.ID, v.Version, v.Success = rand.Text(), int64(i), i%2 == 0
		v.Action, v.Stage, v.Sandbox = actions[i%len(actions)], stages[i%len(stages)], sandboxes[i%len(sandboxes)]
		if err := s.RecordFeishuAudit(v); err != nil {
			t.Fatal(err)
		}
		advance(1)
	}
	v.ID, v.OwnerUserID, v.Source = strings.ToLower(rand.Text()), 43, "loop"
	if err := s.RecordFeishuAudit(v); err != nil {
		t.Fatal(err)
	}
	items, err := s.RecentFeishuAudit(42)
	if err != nil || len(items) != 50 {
		t.Fatalf("wrong count %d: %v", len(items), err)
	}
	for i, item := range items {
		want := int64(52 - i)
		if item.OwnerUserID != 42 || item.Version != want || item.CreatedUS != start+want || item.Success != (want%2 == 0) || item.ID != strings.ToLower(item.ID) {
			t.Fatalf("wrong owner, time or order at %d", i)
		}
	}
	other, err := s.RecentFeishuAudit(43)
	if err != nil || len(other) != 1 || other[0].ID != v.ID {
		t.Fatal("owner history", err)
	}
	encoded, err := json.Marshal(other[0])
	if err != nil || strings.Contains(strings.ToLower(string(encoded)), "owner") || !strings.Contains(string(encoded), `"createdUs"`) {
		t.Fatal("unexpected public audit fields", err)
	}
}

func TestFeishuAuditRetention(t *testing.T) {
	s := cvEStore(t)
	advance := pinDBClock(t, time.Now().UnixMicro())
	v := domain.FeishuAuditEvent{ID: rand.Text(), OwnerUserID: 42, Action: "loop-result", Source: "browser"}
	if err := s.RecordFeishuAudit(v); err != nil {
		t.Fatal(err)
	}
	advance(1)
	v.ID = rand.Text()
	if err := s.RecordFeishuAudit(v); err != nil {
		t.Fatal(err)
	}
	advance((30 * 24 * time.Hour).Microseconds())
	history, err := s.RecentFeishuAudit(42)
	if err != nil || len(history) != 1 || history[0].ID != strings.ToLower(v.ID) {
		t.Fatal("pre-sweep visibility", err)
	}
	if err := s.SweepFeishuAudit(); err != nil {
		t.Fatal(err)
	}
	var rows []domain.FeishuAuditEvent
	if err := s.DB.Find(&rows).Error; err != nil || len(rows) != 1 || rows[0].ID != history[0].ID {
		t.Fatal("30-day boundary", err)
	}
}
