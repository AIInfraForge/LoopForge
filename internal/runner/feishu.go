package runner

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/feishubox"
	"agentflow/internal/feishucli"
)

// Bind the capability and every request to this exact control connection.
// A reconnect gets a fresh challenge even if the runner ID is unchanged.
type feishuSessionKey struct{}

func newFeishuSession(ctx context.Context, endpoint string) context.Context {
	// A loopback HTTP proxy must not turn a remote plaintext endpoint into a
	// trusted local endpoint. Check both the authority and the connected peer.
	session := ""
	u, err := url.Parse(endpoint)
	if err == nil && u.Hostname() != "" && u.User == nil {
		local := net.ParseIP(u.Hostname()).IsLoopback() || strings.EqualFold(u.Hostname(), "localhost")
		if u.Scheme == "https" || (u.Scheme == "http" && local) {
			session = feishucli.Version + " " + rand.Text()
		}
	}
	return context.WithValue(ctx, feishuSessionKey{}, session)
}

func feishuSession(ctx context.Context) string {
	session, _ := ctx.Value(feishuSessionKey{}).(string)
	return session
}

func secureFeishuSocket(conn net.Conn) bool {
	if stream, ok := conn.(*tls.Conn); ok {
		state := stream.ConnectionState()
		return state.HandshakeComplete && state.Version >= tls.VersionTLS12 && len(state.VerifiedChains) > 0
	}
	remote, ok := conn.RemoteAddr().(*net.TCPAddr)
	return ok && remote.IP.IsLoopback()
}

// The daemon keeps nonces across reconnects. The retention interval exceeds
// the maximum validity of both the CLI grant and the control message.
type feishuReplayCache struct {
	mu    sync.Mutex
	spent map[string]time.Time
}

func (c *feishuReplayCache) consume(nonce string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.spent == nil {
		c.spent = make(map[string]time.Time)
	}
	for id, expires := range c.spent {
		if !expires.After(now) {
			delete(c.spent, id)
		}
	}
	if _, used := c.spent[nonce]; used || len(c.spent) >= 4096 {
		return false
	}
	c.spent[nonce] = now.Add(90 * time.Second)
	return true
}

func (d *Daemon) feishuCLI(ctx context.Context, input *domain.RunnerFeishuRequest) domain.RunnerWorkspaceResponse {
	reject := domain.RunnerWorkspaceResponse{Status: http.StatusForbidden}
	now := time.Now()
	if input == nil || ctx.Err() != nil || input.Session == "" || input.Session != feishuSession(ctx) ||
		!domain.ValidFeishuMode(input.Mode) || len(input.Nonce) != 26 ||
		input.Expires <= now.Unix() || input.Expires > now.Add(45*time.Second).Unix() {
		return reject
	}
	if input.Check {
		if len(input.Input) != 0 {
			return reject
		}
	} else if feishucli.GrantID(input.Input) != input.Nonce {
		return reject
	}
	if !d.feishuReplay.consume(input.Nonce, now) {
		return reject
	}
	if input.Check {
		err := feishubox.Check(input.Mode)
		return runnerWorkspacePayload(domain.RunnerFeishuCheck{
			Version: feishucli.Version, Ready: err == nil, Reason: feishubox.CheckReason(err),
		})
	}
	output, err := feishubox.Run(ctx, input.Mode, input.Input)
	if err != nil || ctx.Err() != nil || !feishucli.ValidReply(output, input.Nonce) {
		return domain.RunnerWorkspaceResponse{Status: http.StatusBadGateway}
	}
	return domain.RunnerWorkspaceResponse{Status: http.StatusOK, Payload: output}
}
