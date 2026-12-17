// Package feishucli implements the offline, bot-only subset of lark-cli.
// One stdin/stdout exchange produces a gateway read request. The authorized
// link, credentials, private data and session never travel on this channel.
package feishucli

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"sync/atomic"
	"time"
)

const Version = "loopforge-lark/1"
const MaxFrame = 16 << 10
const lifetime = 45 * time.Second

var ErrInvalid = errors.New("受管飞书命令无效、已使用或已过期")
var command = []string{"docs", "+fetch", "--as", "bot"}

type grant struct {
	Version string `json:"version"`
	ID      string `json:"id"`
	Scope   []byte `json:"scope"`
	Media   bool   `json:"media"`
	Expires int64  `json:"expires"`
}

type envelope struct {
	Grant grant  `json:"grant"`
	Key   []byte `json:"key"`
	Tag   []byte `json:"tag"`
}

type request struct {
	ID        string `json:"id"`
	Operation string `json:"operation"`
	Identity  string `json:"identity"`
	Media     bool   `json:"media"`
	Tag       []byte `json:"tag"`
}

// Lease exists only for the originating gateway call, so there is no public
// redemption API, cross-process bearer credential or persistent replay cache.
// HMAC binds the anonymous pipe exchange; the trusted launcher (not HMAC)
// must independently verify the executable, isolation and runner identity.
type Lease struct {
	wire  envelope
	spent atomic.Bool
}

func seal(e envelope, purpose string) []byte {
	payload, _ := json.Marshal(e.Grant)
	hash := hmac.New(sha256.New, e.Key)
	hash.Write([]byte(purpose + "\x00"))
	hash.Write(payload)
	return hash.Sum(nil)
}

func Issue(scope []byte, media bool) (*Lease, []byte) {
	digest := sha256.Sum256(scope)
	e := envelope{Key: make([]byte, 32), Grant: grant{
		Version: Version, ID: rand.Text(), Scope: digest[:], Media: media,
		Expires: time.Now().Add(lifetime).Unix(),
	}}
	rand.Read(e.Key)
	e.Tag = seal(e, "grant")
	payload, _ := json.Marshal(e)
	return &Lease{wire: e}, payload
}

func (l *Lease) ID() string { return l.wire.Grant.ID }

func decode(raw []byte, dst any) bool {
	if len(raw) == 0 || len(raw) > MaxFrame {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(dst) == nil && dec.Decode(&struct{}{}) == io.EOF
}

func (e envelope) valid(now time.Time) bool {
	g := e.Grant
	return g.Version == Version && len(g.ID) == 26 && len(g.Scope) == sha256.Size &&
		len(e.Key) == 32 && now.Unix() < g.Expires && g.Expires <= now.Add(lifetime+5*time.Second).Unix() &&
		hmac.Equal(e.Tag, seal(e, "grant"))
}

// Redeem checks the request against server-owned scope. Consume even a
// malformed reply; transport retries must start a fresh execution.
func (l *Lease) Redeem(raw []byte, scope []byte) error {
	if l == nil || l.spent.Swap(true) {
		return ErrInvalid
	}
	e := l.wire
	defer clear(e.Key)
	digest := sha256.Sum256(scope)
	var r request
	if !e.valid(time.Now()) || !decode(raw, &r) || !hmac.Equal(digest[:], e.Grant.Scope) ||
		r.ID != e.Grant.ID || r.Operation != "docs.fetch" || r.Identity != "bot" ||
		r.Media != e.Grant.Media || !hmac.Equal(r.Tag, seal(e, "bot/docs.fetch")) {
		return ErrInvalid
	}
	return nil
}

// Execute has no access to PATH, configuration, a credential provider, a
// network client or a shell. Unknown flags and unscoped reads are fatal.
func Execute(args []string, input io.Reader, output io.Writer) error {
	if !slices.Equal(args, command) {
		return ErrInvalid
	}
	raw, err := io.ReadAll(io.LimitReader(input, MaxFrame+1))
	if err != nil || len(raw) > MaxFrame {
		return ErrInvalid
	}
	defer clear(raw)
	if bytes.Equal(raw, []byte(`{"probe":true}`)) {
		_, err = io.WriteString(output, `{"ready":true}`)
		return err
	}
	var e envelope
	if !decode(raw, &e) || !e.valid(time.Now()) {
		return ErrInvalid
	}
	defer clear(e.Key)
	return json.NewEncoder(output).Encode(request{
		ID: e.Grant.ID, Operation: "docs.fetch", Identity: "bot", Media: e.Grant.Media, Tag: seal(e, "bot/docs.fetch"),
	})
}
