// Package feishutls authenticates the optional managed Runner identity on
// LoopForge's existing control socket. Ordinary API traffic stays anonymous
// at the TLS client-certificate layer.
package feishutls

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	caEnv   = "LOOPFORGE_FEISHU_RUNNER_CA"
	certEnv = "LOOPFORGE_FEISHU_RUNNER_CERT"
	keyEnv  = "LOOPFORGE_FEISHU_RUNNER_KEY"
)

var errFile = errors.New("飞书 Runner 证书文件无效或不安全")

// ServerConfig asks for a certificate without rejecting clients that do not
// have one. Runner authentication happens only after the bearer token has
// identified the Runner, never via proxy-supplied headers.
func ServerConfig() (*tls.Config, error) {
	path := os.Getenv(caEnv)
	if path == "" {
		return nil, nil
	}
	roots, err := readRoots(path)
	if err != nil {
		return nil, err
	}
	return &tls.Config{ClientAuth: tls.RequestClientCert, ClientCAs: roots, MinVersion: tls.VersionTLS12}, nil
}

// Authorize checks an additional condition on an otherwise trusted control
// session. A zero deadline is permitted only when the managed CA is absent.
func Authorize(state *tls.ConnectionState, runnerID string, now time.Time) (time.Time, bool) {
	path := os.Getenv(caEnv)
	if path == "" {
		return time.Time{}, true
	}
	if state == nil || !state.HandshakeComplete || state.Version < tls.VersionTLS12 || len(state.PeerCertificates) == 0 || runnerID == "" {
		return time.Time{}, false
	}
	leaf := state.PeerCertificates[0]
	if leaf.IsCA || !exactRunnerURI(leaf, runnerID) {
		return time.Time{}, false
	}
	// Revalidate against the configured CA even on a resumed TLS session.
	// Missing, replaced or invalid CA material must never enable a downgrade.
	roots, err := readRoots(path)
	if err != nil {
		return time.Time{}, false
	}
	intermediates := x509.NewCertPool()
	for _, cert := range state.PeerCertificates[1:] {
		intermediates.AddCert(cert)
	}
	chains, err := leaf.Verify(x509.VerifyOptions{
		Roots: roots, Intermediates: intermediates, CurrentTime: now,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})
	if err != nil {
		return time.Time{}, false
	}
	until := leaf.NotAfter
	for _, cert := range chains[0] {
		if cert.NotAfter.Before(until) {
			until = cert.NotAfter
		}
	}
	return until, now.Before(until)
}

// Compare the actual SAN, not a URL normalized by net/url (which folds
// the scheme to lowercase and drops an empty fragment).
func exactRunnerURI(cert *x509.Certificate, id string) bool {
	if len(cert.URIs) != 1 {
		return false
	}
	for _, ext := range cert.Extensions {
		if !ext.Id.Equal(asn1.ObjectIdentifier{2, 5, 29, 17}) {
			continue
		}
		var names []asn1.RawValue
		if rest, err := asn1.Unmarshal(ext.Value, &names); err != nil || len(rest) != 0 {
			return false
		}
		for _, name := range names {
			if name.Class == asn1.ClassContextSpecific && name.Tag == 6 {
				return !name.IsCompound && string(name.Bytes) == "urn:loopforge:runner:"+id
			}
		}
	}
	return false
}

// RunnerConfig must be used only on the Feishu control dial. Clone all TLS
// settings so shared HTTP, preview and WebSocket clients never get this key.
func RunnerConfig(base *tls.Config, hostname string) (*tls.Config, error) {
	certPath, keyPath := os.Getenv(certEnv), os.Getenv(keyEnv)
	if certPath == "" && keyPath == "" {
		return base, nil
	}
	if hostname == "" || certPath == "" || keyPath == "" {
		return nil, errFile
	}
	cert, err := readFile(certPath, false)
	if err != nil {
		return nil, err
	}
	key, err := readFile(keyPath, true)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		return nil, errFile
	}
	cfg := &tls.Config{}
	if base != nil {
		cfg = base.Clone()
	}
	cfg.MinVersion = max(cfg.MinVersion, tls.VersionTLS12)
	cfg.ServerName = hostname
	cfg.InsecureSkipVerify = false
	cfg.GetClientCertificate = nil
	cfg.ClientSessionCache = nil
	cfg.Certificates = []tls.Certificate{pair}
	return cfg, nil
}

func readRoots(path string) (*x509.CertPool, error) {
	data, err := readFile(path, false)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	for len(bytes.TrimSpace(data)) > 0 {
		var block *pem.Block
		block, data = pem.Decode(data)
		if block == nil || block.Type != "CERTIFICATE" {
			return nil, errFile
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil || !cert.IsCA {
			return nil, errFile
		}
		roots.AddCert(cert)
	}
	if len(roots.Subjects()) == 0 {
		return nil, errFile
	}
	return roots, nil
}

// Reject links and non-regular files, check the opened file's identity and
// keep all filesystem and PEM decoder diagnostics out of logs.
func readFile(path string, private bool) ([]byte, error) {
	const limit = 1 << 20
	if !filepath.IsAbs(path) || filepath.Clean(path) != path ||
		(runtime.GOOS == "windows" && (len(filepath.VolumeName(path)) != 2 || strings.Contains(path[2:], ":"))) {
		return nil, errFile
	}
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() {
		return nil, errFile
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errFile
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > limit {
		return nil, errFile
	}
	if runtime.GOOS != "windows" && (info.Mode().Perm()&0022 != 0 || private && info.Mode().Perm()&0077 != 0) {
		return nil, errFile
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) != info.Size() {
		return nil, errFile
	}
	return data, nil
}
