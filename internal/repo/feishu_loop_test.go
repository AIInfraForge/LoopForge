package repo

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func privateLoopFixture(t *testing.T) (*Store, domain.FeishuLoop, func(int64)) {
	t.Helper()
	s := cvEStore(t)
	now := time.Now().UTC()
	advance := pinDBClock(t, now.UnixMicro())
	if err := s.PutUser(domain.User{ID: 42, LoginName: "private-loop-user"}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReserveFeishuApp(42, "cli_test", feishuDigest("ticket"), "sealed", 0, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommitFeishuApp(42, feishuDigest("ticket"), false); err != nil {
		t.Fatal(err)
	}
	return s, domain.FeishuLoop{ID: "one", OwnerUserID: 42, AppVersion: 1, SealedInput: "lf1:input", IntervalMinutes: 15, ExpiresAtUS: now.Add(2 * time.Hour).UnixMicro()}, advance
}

func TestFeishuLoopOwnerIsolationAndLease(t *testing.T) {
	s, v, advance := privateLoopFixture(t)
	if err := s.CreateFeishuLoop(v); err != nil {
		t.Fatal(err)
	}
	if tasks, err := s.FeishuLoops(43); err != nil || len(tasks) != 0 {
		t.Fatalf("other user can list schedules: %v", err)
	}
	if ok, err := s.StopFeishuLoop(43, v.ID); err != nil || ok {
		t.Fatalf("other user can stop: %v", err)
	}
	if ok, err := s.DeleteFeishuLoop(43, v.ID); err != nil || ok {
		t.Fatalf("other user can delete: %v", err)
	}
	type claim struct {
		v   domain.FeishuLoop
		ok  bool
		err error
	}
	results := make(chan claim, 2)
	for _, instance := range []*Store{s, newStore(s.DB)} {
		go func() { v, ok, err := instance.ClaimFeishuLoop(); results <- claim{v, ok, err} }()
	}
	a, b := <-results, <-results
	if a.err != nil || b.err != nil || a.ok == b.ok {
		t.Fatalf("two instances should claim once: %v %v", a, b)
	}
	if !a.ok {
		a = b
	}
	if live, err := s.CurrentFeishuLoop(a.v); err != nil || !live {
		t.Fatalf("not live: %v", err)
	}
	advance(FeishuLoopLease.Microseconds())
	if ok, err := s.FinishFeishuLoop(a.v, "lf1:late"); ok || err != nil {
		t.Fatalf("late publish: %v", err)
	}
	retry, ok, err := s.ClaimFeishuLoop()
	if err != nil || !ok || retry.Revision <= a.v.Revision {
		t.Fatalf("lost job after worker crash: %v", err)
	}
	if ok, err := s.FinishFeishuLoop(a.v, "lf1:stale"); ok || err != nil {
		t.Fatalf("stale publish: %v", err)
	}
	if ok, err := s.FinishFeishuLoop(retry, "unsealed"); ok || !errors.Is(err, ErrFeishuConflict) {
		t.Fatalf("plaintext result: %v", err)
	}
	if ok, err := s.FinishFeishuLoop(retry, "lf1:latest"); !ok || err != nil {
		t.Fatalf("publish: %v", err)
	}
	if ok, err := s.FinishFeishuLoop(retry, "lf1:duplicate"); ok || err != nil {
		t.Fatalf("duplicate publish: %v", err)
	}
	if _, ok, err := s.FeishuLoopResult(43, v.ID); ok || err != nil {
		t.Fatalf("foreign answer: %v", err)
	}
	current, ok, err := s.FeishuLoopResult(42, v.ID)
	if !ok || err != nil || current.SealedResult != "lf1:latest" {
		t.Fatalf("missing answer: %v", err)
	}
	if list, err := s.FeishuLoops(42); err != nil || len(list) != 1 || list[0].SealedResult != "" {
		t.Fatalf("leaked answer into list: %v", err)
	}
	if _, ok, err := s.ClaimFeishuLoop(); ok || err != nil {
		t.Fatalf("early claim: %v", err)
	}
	advance((15 * time.Minute).Microseconds())
	run, ok, err := s.ClaimFeishuLoop()
	if !ok || err != nil {
		t.Fatalf("not due: %v", err)
	}
	if live, err := s.CurrentFeishuLoop(current); err != nil || live {
		t.Fatalf("old result still live: %v", err)
	}
	if ok, err := s.StopFeishuLoop(42, v.ID); !ok || err != nil {
		t.Fatalf("stop: %v", err)
	}
	if ok, err := s.FinishFeishuLoop(run, "lf1:late"); ok || err != nil {
		t.Fatalf("publish after stop: %v", err)
	}
	list, err := s.FeishuLoops(42)
	if err != nil || len(list) != 1 || list[0].SealedInput != "" || list[0].State != domain.FeishuLoopStopped {
		t.Fatalf("stop retained input: %v", err)
	}
	if ok, err := s.DeleteFeishuLoop(42, v.ID); !ok || err != nil {
		t.Fatalf("delete: %v", err)
	}
}

func TestFeishuLoopExpiryAndRevocation(t *testing.T) {
	for _, kind := range []string{"expiry", "application", "user", "revoked", "deleted"} {
		t.Run(kind, func(t *testing.T) {
			s, v, advance := privateLoopFixture(t)
			if err := s.CreateFeishuLoop(v); err != nil {
				t.Fatal(err)
			}
			run, ok, err := s.ClaimFeishuLoop()
			if !ok || err != nil {
				t.Fatal("claim", err)
			}
			if ok, err := s.FinishFeishuLoop(run, "lf1:answer"); !ok || err != nil {
				t.Fatal("publish", err)
			}
			answer, ok, err := s.FeishuLoopResult(42, v.ID)
			if !ok || err != nil {
				t.Fatal("missing answer", err)
			}
			switch kind {
			case "expiry":
				advance((2 * time.Hour).Microseconds())
			case "application":
				if _, err := s.SetFeishuAppEnabled(42, 1, false); err != nil {
					t.Fatal(err)
				}
				if _, err := s.SetFeishuAppEnabled(42, 2, true); err != nil {
					t.Fatal(err)
				}
			case "user":
				if err := s.DB.Model(&userRow{}).Where("id = ?", 42).Update("disabled_at", time.Now()).Error; err != nil {
					t.Fatal(err)
				}
			case "revoked":
				if err := s.RevokeFeishuLoop(answer); err != nil {
					t.Fatal(err)
				}
			case "deleted":
				if _, err := s.DeleteFeishuLoop(42, v.ID); err != nil {
					t.Fatal(err)
				}
			}
			if _, ok, err := s.FeishuLoopResult(42, v.ID); ok || err != nil {
				t.Fatalf("stale answer: %v", err)
			}
			if live, err := s.CurrentFeishuLoop(answer); live || err != nil {
				t.Fatalf("revocation not live: %v", err)
			}
			if err := s.SweepFeishuLoops(); err != nil {
				t.Fatal(err)
			}
			if kind == "deleted" {
				return
			}
			var row domain.FeishuLoop
			if err := s.DB.Take(&row, "id = ?", v.ID).Error; err != nil {
				t.Fatal(err)
			}
			if row.Enabled() || row.SealedInput != "" || row.SealedResult != "" {
				t.Fatal("retained private data")
			}
		})
	}
}

func TestFeishuLoopLimits(t *testing.T) {
	s, v, _ := privateLoopFixture(t)
	v.IntervalMinutes = 0
	if err := s.CreateFeishuLoop(v); !errors.Is(err, ErrFeishuLoopTime) {
		t.Fatal("empty interval", err)
	}
	v.IntervalMinutes = 120
	if err := s.CreateFeishuLoop(v); !errors.Is(err, ErrFeishuLoopTime) {
		t.Fatal("deadline too early", err)
	}
	v.IntervalMinutes = 15
	v.AppVersion = 3
	if err := s.CreateFeishuLoop(v); !errors.Is(err, ErrFeishuConflict) {
		t.Fatal("stale credentials", err)
	}
	v.AppVersion = 1
	for i := 0; i < FeishuLoopLimit; i++ {
		v.ID = fmt.Sprint(i)
		if err := s.CreateFeishuLoop(v); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateFeishuLoop(v); !errors.Is(err, ErrFeishuLoopLimit) {
		t.Fatal("unbounded schedule count", err)
	}
}
