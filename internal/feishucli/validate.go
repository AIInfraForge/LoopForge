package feishucli

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"time"
)

// ValidGrant limits the runner channel to the canonical opaque frames issued
// here. Reject the local readiness probe, extra fields and duplicate keys.
func ValidGrant(raw []byte) bool { return GrantID(raw) != "" }

// GrantID returns the nonce burned by the runner before executing a request.
// This does not redeem the grant. Only the issuing gateway holds its lease.
func GrantID(raw []byte) string {
	var e envelope
	if !decode(raw, &e) {
		return ""
	}
	defer clear(e.Key)
	if !e.valid(time.Now()) {
		return ""
	}
	canonical, err := json.Marshal(e)
	defer clear(canonical)
	if err != nil || !bytes.Equal(canonical, raw) {
		return ""
	}
	return e.Grant.ID
}

// ValidReply checks only the transport schema. Lease.Redeem must still check
// the MAC, original scope and single-use lifetime before any data is accessed.
func ValidReply(raw []byte, nonce string) bool {
	var r request
	if !decode(raw, &r) || len(nonce) != 26 || r.ID != nonce || r.Operation != "docs.fetch" ||
		r.Identity != "bot" || len(r.Tag) != sha256.Size {
		return false
	}
	canonical, err := json.Marshal(r)
	return err == nil && bytes.Equal(bytes.TrimSpace(raw), canonical)
}
