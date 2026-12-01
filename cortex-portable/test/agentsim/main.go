// agentsim is a stand-in for an AI coding agent, for the end-to-end test.
//
// It does exactly what the real thing does and nothing else: it reads its
// configuration from the ENVIRONMENT, makes one HTTPS request to a model endpoint,
// and reports what it saw. It knows nothing about cortex-portable -- no flags, no
// descriptor, no ports -- which is the point: if this program reaches the model and
// reports a certificate issued by the embedded CA, then the environment that
// `cortex-portable exec` injected is sufficient on its own.
//
// What it prints, one per line, for the test to assert on:
//
//	status=<http status>
//	issuer=<CN of the issuer of the certificate it was served>
//	model=<model name the endpoint reported>
//	body=<response body, single line>
//
// # Why it loads the CA itself
//
// A Node agent gets NODE_EXTRA_CA_CERTS for free, and curl, git and Python read their
// own variables. A GO program reads SSL_CERT_FILE only on Linux: crypto/x509's
// root_unix.go excludes darwin, where the platform verifier reads the keychain and no
// environment variable reaches it. So a Go simulator has to do in-process what those
// tools do natively, or it would pass on Linux and fail on a Mac for a reason that has
// nothing to do with what is being tested. core/tlsbridge/bundle.go documents this at
// length; this is that paragraph, executed.
package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: agentsim <https-url>")
		os.Exit(2)
	}
	target := os.Args[1]

	// The four variables that REPLACE a trust store all name the same bundle; take
	// whichever is set, in the order a mixed toolchain would.
	var caFile string
	for _, k := range []string{"SSL_CERT_FILE", "CURL_CA_BUNDLE", "REQUESTS_CA_BUNDLE", "NODE_EXTRA_CA_CERTS"} {
		if v := os.Getenv(k); v != "" {
			caFile = v
			break
		}
	}
	if caFile == "" {
		fmt.Fprintln(os.Stderr, "agentsim: no CA variable is set, so there is nothing to trust. "+
			"Run me through `cortex-portable exec`.")
		os.Exit(3)
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "agentsim: reading %s: %v\n", caFile, err)
		os.Exit(3)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		fmt.Fprintf(os.Stderr, "agentsim: %s holds no certificates\n", caFile)
		os.Exit(3)
	}

	var issuer, usedProxy string
	client := &http.Client{
		Timeout: 20 * time.Second,
		Transport: &http.Transport{
			// HTTPS_PROXY names a plain-HTTP proxy, and Go sends CONNECT to it for an
			// https:// URL. The agent never learns the model's address itself, which is
			// why its sandbox needs no DNS and no outbound access beyond that one port.
			//
			// This is NOT http.ProxyFromEnvironment, and the reason is a trap worth
			// knowing: Go's proxy resolver (golang.org/x/net/http/httpproxy, useProxy)
			// refuses to proxy a LOOPBACK host, unconditionally, with no way to opt in --
			// not through NO_PROXY, not through an empty NO_PROXY. The simulated LLM in
			// this project's test listens on 127.0.0.1, so ProxyFromEnvironment connected
			// straight to it, and the test read as a bridge failure when nothing was wrong
			// with the bridge at all.
			//
			// Honouring HTTPS_PROXY whenever it is set changes nothing about what is being
			// tested: a real model endpoint is not loopback, so Go would proxy it anyway,
			// and curl, git and Python have no such bypass. It removes an artifact of
			// simulating the model on the same machine, nothing more.
			Proxy: func(r *http.Request) (*url.URL, error) {
				for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
					if v := os.Getenv(k); v != "" {
						usedProxy = v
						return url.Parse(v)
					}
				}
				return http.ProxyFromEnvironment(r)
			},
			TLSClientConfig: &tls.Config{
				RootCAs:    pool,
				MinVersion: tls.VersionTLS12,
				// Record who signed what we were served, as a side effect of the normal
				// verification. If the bridge is working this is the embedded CA, whose CN
				// says DO NOT TRUST; without the bridge it would be the model endpoint's
				// own issuer. Returning nil here does NOT skip verification: the chain has
				// already been built and checked against RootCAs above, because
				// InsecureSkipVerify is false.
				VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
					if len(raw) > 0 {
						if c, perr := x509.ParseCertificate(raw[0]); perr == nil {
							issuer = c.Issuer.CommonName
						}
					}
					return nil
				},
			},
		},
	}

	body := []byte(`{"model":"sim-model-1","max_tokens":16,"messages":[{"role":"user","content":"hello from agentsim"}]}`)
	req, err := http.NewRequest(http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		fmt.Fprintf(os.Stderr, "agentsim: %v\n", err)
		os.Exit(1)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "sim-key-not-a-secret")
	req.Header.Set("anthropic-version", "2023-06-01")
	// A session header, so the proxy files this request under a session of its own
	// rather than the default bucket -- the same mechanism real agents use.
	req.Header.Set("X-Session-Id", "agentsim-session")

	resp, err := client.Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "agentsim: request failed: %v\n", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	model := ""
	var parsed struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(respBody, &parsed) == nil {
		model = parsed.Model
	}
	fmt.Printf("proxy=%s\n", usedProxy)
	fmt.Printf("status=%d\n", resp.StatusCode)
	fmt.Printf("issuer=%s\n", issuer)
	fmt.Printf("model=%s\n", model)
	fmt.Printf("body=%s\n", strings.ReplaceAll(string(respBody), "\n", " "))
}
