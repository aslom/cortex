package e2e

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// simLLM is a stand-in for a model provider: an HTTPS server with its own private CA,
// answering in the shape of the Anthropic Messages API.
//
// It exists so the end-to-end test is hermetic. Talking to a real provider would test
// the same code path but add an account, a key, a network and a rate limit to every
// run, and a 401 cannot show that a RESPONSE was parsed. This one returns real usage
// numbers, so the test can assert that the proxy read them.
//
// Its CA is passed to the proxy with --upstream-ca, which ADDS to the system roots
// (tlsbridge.NewUpstreamClient appends to x509.SystemCertPool), so the proxy still
// verifies this upstream properly rather than skipping verification. upstream_insecure
// is deliberately not used: skipping verification would hide a bridge that re-originates
// TLS incorrectly, which is part of what this test is for.
type simLLM struct {
	// URL is what the simulated agent is pointed at. The host is "localhost", not
	// 127.0.0.1: the PROXY resolves the name, and a DNS name is the path a real
	// request takes through the bridge, which mints its leaf for the name it was
	// asked to CONNECT to.
	URL string
	// Port is the TCP port, which the proxy must be told to terminate TLS on
	// (--bridge-port): the bridge's default ports are 443 and 8443.
	Port int
	// CAPath is the PEM file to hand the proxy as --upstream-ca.
	CAPath string
	// Requests counts how many requests actually arrived here. If the bridge
	// swallowed the request, or the agent went somewhere else, this stays at zero.
	Requests atomic.Int64
	// SawAuthHeader records whether the request arrived with the agent's own API key
	// header intact, which is what shows the proxy relayed rather than rewrote it.
	SawAuthHeader atomic.Bool
}

// startSimLLM mints a CA and a leaf for "localhost", serves on 127.0.0.1:0, and
// registers cleanup.
func startSimLLM(t *testing.T) *simLLM {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "cortex-portable test upstream CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}

	caPath := filepath.Join(t.TempDir(), "upstream-ca.pem")
	if err := os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600); err != nil {
		t.Fatal(err)
	}

	s := &simLLM{CAPath: caPath}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		s.Requests.Add(1)
		s.SawAuthHeader.Store(r.Header.Get("x-api-key") != "")
		var req struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		// The Anthropic Messages response shape, with usage, so the proxy's
		// inference-parser has something real to read and record.
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":          "msg_sim_1",
			"type":        "message",
			"role":        "assistant",
			"model":       req.Model,
			"content":     []map[string]string{{"type": "text", "text": "hello from the simulated LLM"}},
			"stop_reason": "end_turn",
			"usage":       map[string]int{"input_tokens": 11, "output_tokens": 7},
		})
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.Port = ln.Addr().(*net.TCPAddr).Port
	s.URL = fmt.Sprintf("https://localhost:%d/v1/messages", s.Port)
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		TLSConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			Certificates: []tls.Certificate{{
				Certificate: [][]byte{leafDER},
				PrivateKey:  leafKey,
			}},
		},
	}
	go func() { _ = srv.ServeTLS(ln, "", "") }()
	t.Cleanup(func() { _ = srv.Close() })
	return s
}
