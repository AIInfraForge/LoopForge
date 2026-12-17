package repo

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func feishuDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func TestFeishuAppLifecycle(t *testing.T) {
	s := cvEStore(t)
	expires := time.Now().Add(5 * time.Minute)
	first, another := feishuDigest("first"), feishuDigest("another")
	if err := s.ReserveFeishuApp(0, "cli_a", first, "sealed", 0, expires); !errors.Is(err, ErrFeishuConflict) {
		t.Fatalf("guest reservation: %v", err)
	}
	if err := s.ReserveFeishuApp(1, "cli_a", "unhashed", "sealed", 0, expires); !errors.Is(err, ErrFeishuVerification) {
		t.Fatalf("plaintext verification token: %v", err)
	}
	if err := s.ReserveFeishuApp(1, " CLI_A ", first, "sealed-v1", 0, expires); err != nil {
		t.Fatal(err)
	}
	if found, err := s.HasFeishuAppClaim(1); err != nil || !found {
		t.Fatalf("missing pending claim: %v", err)
	}
	if _, ok, err := s.FeishuAppByOwner(1); err != nil || ok {
		t.Fatalf("pending claim visible: %v", err)
	}
	if err := s.ReserveFeishuApp(2, "cli_a", another, "foreign", 0, expires); !errors.Is(err, ErrFeishuConflict) {
		t.Fatalf("other account could test a reserved app: %v", err)
	}
	if _, err := s.CommitFeishuApp(2, first, false); !errors.Is(err, ErrFeishuVerification) {
		t.Fatalf("foreign reference: %v", err)
	}
	if _, err := s.CommitFeishuApp(1, first, true); !errors.Is(err, ErrFeishuConflict) {
		t.Fatalf("rotate before binding: %v", err)
	}
	got, err := s.CommitFeishuApp(1, first, false)
	if err != nil || got.OwnerUserID != 1 || got.AppID != "cli_a" || got.SealedSecret != "sealed-v1" || got.SecretVersion != 1 || got.Version != 1 || !got.Enabled || got.UpdatedAt.IsZero() {
		t.Fatalf("invalid first commit: %v", err)
	}
	raw, err := json.Marshal(got)
	if err != nil || strings.Contains(strings.ToLower(string(raw)), "secret") || strings.Contains(string(raw), "sealed-v1") {
		t.Fatal("serialized application exposed credential")
	}
	if _, err := s.CommitFeishuApp(1, first, false); !errors.Is(err, ErrFeishuVerification) {
		t.Fatalf("ticket replay: %v", err)
	}
	if _, ok, err := s.FeishuAppByOwner(2); err != nil || ok {
		t.Fatalf("foreign lookup: %v", err)
	}
	if err := s.ReserveFeishuApp(1, "cli_b", another, "other", 1, expires); !errors.Is(err, ErrFeishuConflict) {
		t.Fatalf("app id changed: %v", err)
	}
	if err := s.ReserveFeishuApp(1, "cli_a", another, "sealed-v2", 0, expires); !errors.Is(err, ErrFeishuConflict) {
		t.Fatalf("stale binding version: %v", err)
	}
	if err := s.ReserveFeishuApp(1, "cli_a", another, "sealed-v2", 1, expires); err != nil {
		t.Fatal(err)
	}
	if live, ok, err := s.FeishuAppByOwner(1); err != nil || !ok || live != got {
		t.Fatalf("pending rotation changed live binding: %v", err)
	}
	off, err := s.SetFeishuAppEnabled(1, 1, false)
	if err != nil || off.Enabled || off.Version != 2 {
		t.Fatalf("disable: %v", err)
	}
	if _, err := s.CommitFeishuApp(1, another, true); !errors.Is(err, ErrFeishuVerification) {
		t.Fatalf("stale rotation survived disable: %v", err)
	}
	if err := s.ReserveFeishuApp(2, "CLI_A", another, "foreign", 0, expires); !errors.Is(err, ErrFeishuConflict) {
		t.Fatalf("disabled binding was released: %v", err)
	}
	if _, err := s.SetFeishuAppEnabled(1, 1, true); !errors.Is(err, ErrFeishuConflict) {
		t.Fatalf("stale enable: %v", err)
	}
	rotation := feishuDigest("rotation")
	if err := s.ReserveFeishuApp(1, "cli_a", rotation, "sealed-v2", 2, expires); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommitFeishuApp(1, rotation, false); !errors.Is(err, ErrFeishuConflict) {
		t.Fatalf("binding over existing app: %v", err)
	}
	rotated, err := s.CommitFeishuApp(1, rotation, true)
	if err != nil || rotated.Enabled || rotated.SealedSecret != "sealed-v2" || rotated.SecretVersion != 3 || rotated.Version != 3 {
		t.Fatalf("rotation lost disabled state: %v", err)
	}
	enabled, err := s.SetFeishuAppEnabled(1, 3, true)
	if err != nil || !enabled.Enabled || enabled.SealedSecret != "sealed-v2" || enabled.SecretVersion != 3 || enabled.Version != 4 {
		t.Fatalf("enable: %v", err)
	}
}

func TestFeishuReservationExpiryAndCancellation(t *testing.T) {
	s := cvEStore(t)
	start := time.Now().UTC()
	advance := pinDBClock(t, start.UnixMicro())
	ticket, next := feishuDigest("first"), feishuDigest("next")
	if err := s.ReserveFeishuApp(1, "cli_a", ticket, "candidate", 0, start); !errors.Is(err, ErrFeishuVerification) {
		t.Fatalf("already expired: %v", err)
	}
	if err := s.ReserveFeishuApp(1, "cli_a", ticket, "candidate", 0, start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	advance(time.Minute.Microseconds())
	if _, err := s.CommitFeishuApp(1, ticket, false); !errors.Is(err, ErrFeishuVerification) {
		t.Fatalf("expired ticket: %v", err)
	}
	if found, err := s.HasFeishuAppClaim(1); found || err != nil {
		t.Fatalf("expired provisional owner: %v", err)
	}
	expiry := start.Add(2 * time.Minute)
	if err := s.ReserveFeishuApp(2, "cli_a", ticket, "candidate", 0, expiry); err != nil {
		t.Fatal(err)
	}
	if err := s.CancelFeishuReservation(2, ticket); err != nil {
		t.Fatal(err)
	}
	if err := s.ReserveFeishuApp(3, "cli_a", ticket, "old", 0, expiry); err != nil {
		t.Fatal(err)
	}
	if err := s.ReserveFeishuApp(3, "cli_a", next, "active", 0, expiry); err != nil {
		t.Fatal(err)
	}
	if err := s.CancelFeishuReservation(3, ticket); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommitFeishuApp(3, ticket, false); !errors.Is(err, ErrFeishuVerification) {
		t.Fatalf("superseded ticket: %v", err)
	}
	live, err := s.CommitFeishuApp(3, next, false)
	if err != nil || live.SealedSecret != "active" {
		t.Fatalf("latest ticket: %v", err)
	}
	for _, cancel := range []bool{true, false} {
		if err := s.ReserveFeishuApp(3, "cli_a", ticket, "pending", 1, expiry); err != nil {
			t.Fatal(err)
		}
		if cancel {
			if err := s.CancelFeishuReservation(3, ticket); err != nil {
				t.Fatal(err)
			}
		} else {
			advance(time.Minute.Microseconds())
			if err := s.CleanupFeishuReservations(); err != nil {
				t.Fatal(err)
			}
		}
		var row feishuAppRow
		if err := s.DB.Take(&row, 3).Error; err != nil || row.PendingSecret != "" || row.TicketHash != "" || row.ExpiresAtUS != 0 || row.binding() != live {
			t.Fatalf("pending state not removed independently: %v", err)
		}
	}
}

func TestFeishuAppOwnershipContention(t *testing.T) {
	s := cvEStore(t)
	other := newStore(s.DB)
	const app = "cli_contested"
	expires := time.Now().Add(time.Minute)
	start := make(chan struct{})
	results := make(chan error, 2)
	for i, store := range []*Store{s, other} {
		go func() {
			<-start
			results <- store.ReserveFeishuApp(int64(i+1), app, feishuDigest("try"), "sealed", 0, expires)
		}()
	}
	close(start)
	a, b := <-results, <-results
	if !(a == nil && errors.Is(b, ErrFeishuConflict) || b == nil && errors.Is(a, ErrFeishuConflict)) {
		t.Fatalf("want one reservation, got %v and %v", a, b)
	}
	var winner int64
	if ok, err := s.HasFeishuAppClaim(1); err != nil {
		t.Fatal(err)
	} else if ok {
		winner = 1
	} else {
		winner = 2
	}
	for _, store := range []*Store{s, other} {
		go func() { _, err := store.CommitFeishuApp(winner, feishuDigest("try"), false); results <- err }()
	}
	a, b = <-results, <-results
	if !(a == nil && errors.Is(b, ErrFeishuVerification) || b == nil && errors.Is(a, ErrFeishuVerification)) {
		t.Fatalf("want a single commit, got %v and %v", a, b)
	}
}

func TestFeishuAppRejectsConflictingKnowledgeConnectors(t *testing.T) {
	s := cvEStore(t)
	reserve := func(owner int64) error {
		return s.ReserveFeishuApp(owner, "cli_example", feishuDigest("example"), "sealed", 0, time.Now().Add(time.Minute))
	}
	if err := s.PutKnowledgeConnector(domain.KnowledgeConnector{ID: "legacy", OwnerUserID: 1, Type: domain.ConnectorTypeFeishu, Config: domain.KnowledgeConnectorConfig{Extra: map[string]string{"appId": " CLI_example "}}}); err != nil {
		t.Fatal(err)
	}
	if err := reserve(2); !errors.Is(err, ErrFeishuConflict) {
		t.Fatalf("foreign legacy connector: %v", err)
	}
	if err := reserve(1); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Create(&knowledgeConnectorRow{ID: "other", OwnerUserID: 3, Type: "feishu", ConfigJSON: []byte(`{"app_id":"cli_example"}`)}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommitFeishuApp(1, feishuDigest("example"), false); !errors.Is(err, ErrFeishuConflict) {
		t.Fatalf("concurrent legacy connector: %v", err)
	}
}

func TestFeishuSessionRevocation(t *testing.T) {
	s := cvEStore(t)
	other := newStore(s.DB)
	now := time.Now()
	advance := pinDBClock(t, now.UnixMicro())
	if err := s.RevokeFeishuSession("plain cookie", now.Add(time.Hour)); !errors.Is(err, ErrFeishuVerification) {
		t.Fatalf("plaintext hash input: %v", err)
	}
	hash := feishuDigest("logout session")
	if err := s.RevokeFeishuSession(hash, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := other.RevokeFeishuSession(hash, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	advance(time.Minute.Microseconds())
	if revoked, err := other.FeishuSessionRevoked(hash); err != nil || !revoked {
		t.Fatalf("revocation lost: %v", err)
	}
	if revoked, err := s.FeishuSessionRevoked(feishuDigest("new session")); err != nil || revoked {
		t.Fatalf("unrelated session affected: %v", err)
	}
	advance((59 * time.Minute).Microseconds())
	if revoked, err := other.FeishuSessionRevoked(hash); err != nil || revoked {
		t.Fatalf("expired revocation: %v", err)
	}
	if err := s.CleanupFeishuReservations(); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := s.DB.Model(&feishuRevokedSessionRow{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("revocations not collected: %v", err)
	}
}
