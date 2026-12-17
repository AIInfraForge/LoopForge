package feishutls

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type identity struct {
	cert *x509.Certificate
	key  ed25519.PrivateKey
}

func issue(t *testing.T, issuer *identity, until time.Time, purpose x509.ExtKeyUsage, identities ...string) *identity {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "runner-a"},
		NotBefore:    time.Now().Add(-time.Hour), NotAfter: until,
		KeyUsage: x509.KeyUsageDigitalSignature, BasicConstraintsValid: true,
	}
	if issuer == nil {
		tpl.IsCA = true
		tpl.KeyUsage |= x509.KeyUsageCertSign
		issuer = &identity{tpl, key}
	} else {
		tpl.ExtKeyUsage = []x509.ExtKeyUsage{purpose}
	}
	for _, name := range identities {
		u, err := url.Parse(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(name, "URN:") {
			u.Scheme = "URN"
		}
		tpl.URIs = append(tpl.URIs, u)
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, issuer.cert, pub, issuer.key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &identity{cert, key}
}

func setPEM(t *testing.T, env, kind string, raw []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fixture.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(env, path)
	return path
}

func setClient(t *testing.T, leaf *identity) {
	t.Helper()
	if leaf == nil {
		t.Setenv(certEnv, "")
		t.Setenv(keyEnv, "")
		return
	}
	setPEM(t, certEnv, "CERTIFICATE", leaf.cert.Raw)
	raw, err := x509.MarshalPKCS8PrivateKey(leaf.key)
	if err != nil {
		t.Fatal(err)
	}
	setPEM(t, keyEnv, "PRIVATE KEY", raw)
}

func TestOptionalRunnerCertificateHandshake(t *testing.T) {
	// Use a real local TLS listener. The HTTP exchange succeeds even when a
	// Runner's additional Feishu grant is refused.
	now := time.Now().UTC().Truncate(time.Second)
	ca := issue(t, nil, now.Add(time.Hour), 0)
	other := issue(t, nil, now.Add(time.Hour), 0)
	setPEM(t, caEnv, "CERTIFICATE", ca.cert.Raw)
	cfg, err := ServerConfig()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if until, ok := Authorize(r.TLS, "runner-a", now); ok {
			w.Header().Set("Expires", until.UTC().Format(http.TimeFormat))
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.TLS = cfg
	server.StartTLS()
	defer server.Close()
	host, _, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	base := server.Client().Transport.(*http.Transport).TLSClientConfig
	expiry := now.Add(2 * time.Hour)
	const runnerURI = "urn:loopforge:runner:runner-a"
	const client = x509.ExtKeyUsageClientAuth
	good := issue(t, ca, expiry, client, runnerURI)
	for _, tc := range []struct {
		name  string
		leaf  *identity
		until time.Time
	}{
		{"valid, CA expires first", good, ca.cert.NotAfter},
		{"valid, leaf expires first", issue(t, ca, now.Add(time.Minute), client, runnerURI), now.Add(time.Minute)},
		{"anonymous browser", nil, time.Time{}},
		{"common name only", issue(t, ca, expiry, client), time.Time{}},
		{"another runner", issue(t, ca, expiry, client, runnerURI+"-other"), time.Time{}},
		{"nonexact URI scheme", issue(t, ca, expiry, client, "URN:loopforge:runner:runner-a"), time.Time{}},
		{"ambiguous SAN", issue(t, ca, expiry, client, runnerURI, runnerURI+"-other"), time.Time{}},
		{"server only", issue(t, ca, expiry, x509.ExtKeyUsageServerAuth, runnerURI), time.Time{}},
		{"wrong issuer with same name", issue(t, other, expiry, client, runnerURI), time.Time{}},
		{"expired", issue(t, ca, now.Add(-time.Minute), client, runnerURI), time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setClient(t, tc.leaf)
			clientCfg, err := RunnerConfig(base, host)
			if err != nil {
				t.Fatal(err)
			}
			tr := &http.Transport{TLSClientConfig: clientCfg}
			defer tr.CloseIdleConnections()
			resp, err := (&http.Client{Transport: tr, Timeout: 3 * time.Second}).Get(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusNoContent {
				t.Fatal("ordinary request failed")
			}
			want := ""
			if !tc.until.IsZero() {
				want = tc.until.Format(http.TimeFormat)
			}
			if got := resp.Header.Get("Expires"); got != want {
				t.Fatalf("authorization deadline=%q, want %q", got, want)
			}
			if len(base.Certificates) > 0 || base.GetClientCertificate != nil {
				t.Fatal("shared TLS configuration was modified")
			}
		})
	}
	setClient(t, good)
	unsafeBase := base.Clone()
	unsafeBase.InsecureSkipVerify = true
	badName, err := RunnerConfig(unsafeBase, "untrusted.invalid")
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{TLSClientConfig: badName}
	defer transport.CloseIdleConnections()
	if resp, err := (&http.Client{Transport: transport, Timeout: 3 * time.Second}).Get(server.URL); err == nil {
		resp.Body.Close()
		t.Fatal("accepted incorrect server identity")
	}
}

func TestNoFeishuDowngradeOrPathLeak(t *testing.T) {
	t.Setenv(caEnv, "")
	if config, err := ServerConfig(); config != nil || err != nil {
		t.Fatal("unexpected TLS policy without a CA")
	}
	if until, ok := Authorize(nil, "runner-a", time.Now()); !ok || !until.IsZero() {
		t.Fatal("legacy policy changed")
	}
	t.Setenv(caEnv, filepath.Join(t.TempDir(), "missing-secret-path"))
	if cfg, err := ServerConfig(); cfg != nil || err != errFile {
		t.Fatal("missing CA was not rejected safely")
	}
	if _, ok := Authorize(nil, "runner-a", time.Now()); ok {
		t.Fatal("downgraded to plaintext")
	}
	ca := issue(t, nil, time.Now().Add(time.Hour), 0)
	setPEM(t, caEnv, "CERTIFICATE", ca.cert.Raw)
	if _, ok := Authorize(nil, "runner-a", time.Now()); ok {
		t.Fatal("allowed loopback bypass of mandatory client authentication")
	}
	setClient(t, issue(t, ca, time.Now().Add(time.Minute), x509.ExtKeyUsageClientAuth, "urn:loopforge:runner:runner-a"))
	if runtime.GOOS != "windows" {
		if err := os.Chmod(os.Getenv(keyEnv), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := RunnerConfig(nil, "localhost"); err != errFile {
			t.Fatal("accepted readable private key")
		}
	}
	t.Setenv(keyEnv, "")
	if _, err := RunnerConfig(nil, "localhost"); err != errFile {
		t.Fatal("incomplete credential pair accepted")
	}
}
