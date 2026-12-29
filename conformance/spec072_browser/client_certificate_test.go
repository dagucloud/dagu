// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec072_browser_test

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"software.sslmate.com/src/go-pkcs12"
)

// mtlsHost names the site that requires a client certificate. Chrome never
// resolves it: requests reach it through the upstream proxy, which maps it
// to the local server. Loopback addresses would bypass every proxy.
const mtlsHost = "mtls.test"

const certificatePassphrase = "conformance-passphrase"

// startMTLSSite serves a page greeting the client certificate's common name,
// and refuses connections without a certificate clientCA issued.
func startMTLSSite(t *testing.T, serverCA, clientCA *harness.TestCA) string {
	t.Helper()
	return startSite(t, serverCA, clientCA, mtlsHost, tls.RequireAndVerifyClientCert)
}

// startSite serves host with a certificate serverCA issued, asking for a
// client certificate clientCA issued as auth says. Its page greets the
// certificate's common name, or "anonymous".
func startSite(t *testing.T, serverCA, clientCA *harness.TestCA, host string, auth tls.ClientAuthType) string {
	t.Helper()
	cert, key := serverCA.Issue(t, host, x509.ExtKeyUsageServerAuth, host)
	pool := x509.NewCertPool()
	pool.AddCert(clientCA.Cert)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := "anonymous"
		if len(r.TLS.PeerCertificates) > 0 {
			name = r.TLS.PeerCertificates[0].Subject.CommonName
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<!doctype html><title>Portal</title><h1>Hello "+name+"</h1>")
	}))
	server.TLS = &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{cert.Raw}, PrivateKey: key, Leaf: cert}},
		ClientAuth:   auth,
		ClientCAs:    pool,
	}
	server.StartTLS()
	t.Cleanup(server.Close)
	return server.Listener.Addr().String()
}

// upstreamProxy is a CONNECT proxy that sends each site's host to the local
// server for it, and records the targets it accepted and challenged.
type upstreamProxy struct {
	mu         sync.Mutex
	targets    []string
	challenges []string
}

// startUpstreamProxy starts an upstream proxy for sites, which maps host
// names to local addresses. With signIn, it asks for credentials from a
// client other than a browser, as a proxy wanting a Windows sign-in does
// from a program that cannot give one.
func startUpstreamProxy(t *testing.T, sites map[string]string, signIn bool) (*upstreamProxy, string) {
	t.Helper()
	proxy := &upstreamProxy{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		// A challenge stops the guard for every site. A background request
		// from Chrome must not stop it before the step opens its own site.
		host, _, _ := net.SplitHostPort(r.Host)
		siteAddr, ok := sites[host]
		if !ok {
			http.Error(w, "unknown host", http.StatusBadGateway)
			return
		}
		if signIn && !strings.Contains(r.Header.Get("User-Agent"), "Mozilla") {
			proxy.mu.Lock()
			proxy.challenges = append(proxy.challenges, r.Host)
			proxy.mu.Unlock()
			w.Header().Set("Proxy-Authenticate", "Negotiate")
			http.Error(w, "sign in", http.StatusProxyAuthRequired)
			return
		}
		proxy.mu.Lock()
		proxy.targets = append(proxy.targets, r.Host)
		proxy.mu.Unlock()
		upstream, err := net.Dial("tcp", siteAddr)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		client, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		_, _ = io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go func() { _, _ = io.Copy(upstream, client); _ = upstream.Close() }()
		_, _ = io.Copy(client, upstream)
		_ = client.Close()
	}))
	t.Cleanup(server.Close)
	return proxy, server.URL
}

func (p *upstreamProxy) connects() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.targets...)
}

func (p *upstreamProxy) challenged() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.challenges...)
}

// Hosts the upstream proxies map to local sites.
const (
	// requiredHost requires a client certificate no entry names.
	requiredHost = "required.test"
	// optionalHost asks for a client certificate and opens without one.
	optionalHost = "optional.test"
	// otherHost asks for none and is reached through the proxy that asks
	// every client but a browser to sign in.
	otherHost = "other.test"
)

// certificateEnv sets up, behind an upstream proxy, mtls.test, which
// requires a certificate the client CA issued, and the two sites no
// certificate names, and, behind a proxy that asks every client but a
// browser to sign in, otherHost. It writes into the project client.p12,
// which the client CA issued, other.p12, which another CA issued, and the
// sites' CA.
func certificateEnv(t *testing.T, b *browserEnv) (upstream, signIn *upstreamProxy) {
	t.Helper()
	serverCA, clientCA := harness.NewTestCA(t, "Conformance Server CA"), harness.NewTestCA(t, "Conformance Client CA")
	upstream, upstreamURL := startUpstreamProxy(t, map[string]string{
		mtlsHost:     startMTLSSite(t, serverCA, clientCA),
		requiredHost: startSite(t, serverCA, clientCA, requiredHost, tls.RequireAndVerifyClientCert),
		optionalHost: startSite(t, serverCA, clientCA, optionalHost, tls.VerifyClientCertIfGiven),
	}, false)
	signIn, signInURL := startUpstreamProxy(t, map[string]string{
		otherHost: startSite(t, serverCA, clientCA, otherHost, tls.NoClientCert),
	}, true)
	writePKCS12(t, b, "client.p12", clientCA)
	writePKCS12(t, b, "other.p12", harness.NewTestCA(t, "Other CA"))
	b.dagu.WriteFile("ca.pem", serverCA.PEM())
	b.env = append(b.env, "UPSTREAM_PROXY="+upstreamURL, "SIGN_IN_PROXY="+signInURL, "CERT_PASSPHRASE="+certificatePassphrase)
	return upstream, signIn
}

// writePKCS12 writes into the project a PKCS#12 file of a client
// certificate issuer issued.
func writePKCS12(t *testing.T, b *browserEnv, name string, issuer *harness.TestCA) {
	t.Helper()
	cert, key := issuer.Issue(t, "client-1", x509.ExtKeyUsageClientAuth)
	data, err := pkcs12.Modern.Encode(key, cert, []*x509.Certificate{issuer.Cert}, certificatePassphrase)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(b.dagu.ProjectPath(name), data, 0o600))
}

// One run's steps open sites through the proxy each sets. A site that
// requires a client certificate opens with the one the step names, and a
// certificate the site does not accept fails the step with the site's
// refusal. While the browser presents certificates it guards other sites:
// one that requires a certificate no entry names fails at once, saying so,
// instead of leaving the browser waiting on the system's certificate
// prompt, and one that asks for a certificate but opens without one opens.
// When the device's proxy asks the certificate proxy for credentials it
// cannot give, the browser falls back to reaching other sites itself.
func TestBrowserClientCertificate(t *testing.T) {
	t.Parallel()

	b := newBrowserEnv(t)
	upstream, signIn := certificateEnv(t, b)
	began := time.Now()
	result := b.dagu.RunWithEnv(b.env, "start", "client_certificate.yaml")
	result.ExpectNonZeroExitCode()
	out := summary(result)
	require.FileExists(t, b.dagu.ProjectPath("opened.out"), "portal, optional, and fallback open their sites:\n%s", out)
	assert.Contains(t, upstream.connects(), mtlsHost+":443")
	assert.Contains(t, out, mtlsHost+" rejected the client certificate")
	assert.Contains(t, out, requiredHost+" asks for a TLS client certificate, and none is configured for it")
	// The goto to requiredHost would wait out its default two minutes.
	assert.Less(t, time.Since(began), 2*time.Minute, "the required site fails without waiting out the goto")
	assert.Contains(t, signIn.challenged(), otherHost+":443", "the device's proxy asked the guard to sign in for this site")
	assert.Contains(t, signIn.connects(), otherHost+":443", "the browser reached the site through the device's proxy")
	assert.Zero(t, b.model.total())
}

// A wrong passphrase fails the step before a browser starts, without
// revealing the passphrase given.
func TestBrowserClientCertificateWrongPassphrase(t *testing.T) {
	t.Parallel()

	b := newLaunchlessEnv(t)
	upstream, signIn := certificateEnv(t, b)
	b.env = append(b.env, "CERT_PASSPHRASE=not-the-passphrase")
	result := b.dagu.RunWithEnv(b.env, "start", "client_certificate.yaml")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains("with.browser.client_certificates[0]")
	result.ExpectStderrNotContains("not-the-passphrase")
	result.ExpectStdoutNotContains("not-the-passphrase")
	require.Empty(t, upstream.connects())
	require.Empty(t, signIn.challenged())
	require.Empty(t, signIn.connects())
}
