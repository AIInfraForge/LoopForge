package feishucli

import (
	"bytes"
	"testing"
)

func TestFeishuRunnerFrameSchema(t *testing.T) {
	lease, raw := Issue([]byte("private link"), true)
	if !ValidGrant(raw) || GrantID(raw) != lease.ID() {
		t.Fatal("canonical grant rejected")
	}
	if ValidGrant([]byte(`{"probe":true}`)) || ValidGrant(append([]byte(`{"url":"private link",`), raw[1:]...)) {
		t.Fatal("unexpected frame accepted")
	}
	// A duplicate key decodes to the last value in Go and must be rejected.
	if ValidGrant(append([]byte(`{"tag":null,`), raw[1:]...)) {
		t.Fatal("duplicate fields accepted")
	}
	var out bytes.Buffer
	if err := Execute(command, bytes.NewReader(raw), &out); err != nil {
		t.Fatal(err)
	}
	if !ValidReply(out.Bytes(), lease.ID()) || ValidReply(out.Bytes(), "wrong") || ValidReply(raw, lease.ID()) {
		t.Fatal("invalid reply schema")
	}
	if err := lease.Redeem(out.Bytes(), []byte("private link")); err != nil {
		t.Fatal(err)
	}
}
