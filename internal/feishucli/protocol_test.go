package feishucli

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestReadBoundToInvocation(t *testing.T) {
	scope := []byte("user+task+runner+session+version+https://example.feishu.cn/docx/ABC")
	t.Setenv("LARKSUITE_CLI_APP_SECRET", "must-not-appear")
	t.Setenv("LARKSUITE_CLI_CONFIG_DIR", "/no-such-directory")
	for _, media := range []bool{true, false} {
		lease, raw := Issue(scope, media)
		var output bytes.Buffer
		if err := Execute(command, bytes.NewReader(raw), &output); err != nil {
			t.Fatal(err)
		}
		for _, b := range [][]byte{raw, output.Bytes()} {
			if bytes.Contains(b, []byte("feishu.cn")) || bytes.Contains(b, []byte("must-not-appear")) {
				t.Fatal("private dependency in frame")
			}
		}
		var wg sync.WaitGroup
		var accepted atomic.Int32
		for range 20 {
			wg.Go(func() {
				if lease.Redeem(output.Bytes(), scope) == nil {
					accepted.Add(1)
				}
			})
		}
		wg.Wait()
		if accepted.Load() != 1 {
			t.Fatal("concurrent replay")
		}
	}
}

func TestNoOverridesOrReplays(t *testing.T) {
	scope := []byte("original")
	for _, what := range []string{"identity", "operation", "media", "scope", "tag", "request", "expired", "extra"} {
		t.Run(what, func(t *testing.T) {
			lease, raw := Issue(scope, false)
			var output bytes.Buffer
			if err := Execute(command, bytes.NewReader(raw), &output); err != nil {
				t.Fatal(err)
			}
			var r request
			if err := json.Unmarshal(output.Bytes(), &r); err != nil {
				t.Fatal(err)
			}
			context := scope
			switch what {
			case "identity":
				r.Identity = "user"
			case "operation":
				r.Operation = "docs.update"
			case "media":
				r.Media = true
			case "scope":
				context = []byte("other-run")
			case "tag":
				r.Tag[0] ^= 1
			case "request":
				lease, _ = Issue(scope, false)
			case "expired":
				lease.wire.Grant.Expires = time.Now().Add(-time.Minute).Unix()
			}
			reply, _ := json.Marshal(r)
			if what == "extra" {
				reply = append(reply, []byte("{}")...)
			}
			if !errors.Is(lease.Redeem(reply, context), ErrInvalid) || lease.Redeem(output.Bytes(), scope) == nil {
				t.Fatal("accepted forgery or reused lease")
			}
		})
	}
}

func TestRejectLocalModesAndSecrets(t *testing.T) {
	var output bytes.Buffer
	if Execute(command, strings.NewReader(`{"probe":true}`), &output) != nil || output.String() != `{"ready":true}` {
		t.Fatal("invalid isolation probe")
	}
	for _, args := range [][]string{nil, {"login"}, {"docs", "+fetch"}, {"docs", "+fetch", "--as", "user"}, {"docs", "+fetch", "--as", "auto"}, append(command, "--as", "bot"), append(command, "--url", "https://example.feishu.cn")} {
		_, raw := Issue(nil, false)
		output.Reset()
		if Execute(args, bytes.NewReader(raw), &output) == nil || output.Len() > 0 {
			t.Fatal("accepted unsupported argv")
		}
	}
	_, valid := Issue([]byte("one"), true)
	for _, s := range []string{"", string(valid) + "{}", strings.Repeat("a", MaxFrame+1), strings.Replace(string(valid), "true", "false", 1), `{"probe":true,"token":"x"}`} {
		output.Reset()
		if Execute(command, strings.NewReader(s), &output) == nil || output.Len() > 0 {
			t.Fatal("accepted invalid grant")
		}
	}
}
