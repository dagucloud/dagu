// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec079_browser_session_test

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"software.sslmate.com/src/go-pkcs12"
)

// A session's browser presents the client certificate the host config
// names, in every command, since the proxy presenting it runs as long as the
// browser.
func TestSessionPresentsHostClientCertificate(t *testing.T) {
	t.Parallel()

	s := newSessionEnv(t)
	clientCA, serverCA := harness.NewTestCA(t, "Conformance Client CA"), harness.NewTestCA(t, "Conformance Server CA")
	proxy, proxyURL := startHostProxy(t, map[string]string{mtlsHost + ":443": startMTLSSite(t, serverCA, clientCA)})
	cert, key := clientCA.Issue(t, "client-1", x509.ExtKeyUsageClientAuth)
	data, err := pkcs12.Modern.Encode(key, cert, nil, certificatePassphrase)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(s.dagu.ProjectPath("client.p12"), data, 0o600))
	s.dagu.WriteFile("client.passphrase", certificatePassphrase+"\n")
	s.dagu.WriteFile("ca.pem", serverCA.PEM())
	writeBrowserConfig(t, s.env, `browser:
  client_certificates:
    - hosts: [`+mtlsHost+`]
      pfx_file: `+s.dagu.ProjectPath("client.p12")+`
      passphrase_file: `+s.dagu.ProjectPath("client.passphrase")+`
      ca_file: `+s.dagu.ProjectPath("ca.pem")+`
`)

	id, opened := openSession(t, s, "https://"+mtlsHost+"/", "--proxy", proxyURL)
	assert.Contains(t, fmt.Sprint(opened["outline"]), "Hello client-1")

	s.session(`{"goto": "https://`+mtlsHost+`/again"}`, "do", id).ExpectExitCode(0)
	s.session(`{"expect": {"text": "Hello client-1"}}`, "do", id).ExpectExitCode(0)
	assert.GreaterOrEqual(t, strings.Count(strings.Join(proxy.requests(), " "), mtlsHost), 1)
}

// A trusted authority verifies only the hosts it names, and a browser keeps
// the trust it started with: a redirect the authority also signed, to
// another host, is not verified, and once the configuration drops the
// authority the open browser still verifies its host while a new one does
// not.
func TestSessionScopedAuthorities(t *testing.T) {
	t.Parallel()

	s := newSessionEnv(t)
	ca := harness.NewTestCA(t, "Scoped server CA")
	cert, key := ca.Issue(t, mtlsHost, x509.ExtKeyUsageServerAuth, mtlsHost, "outside.test")
	site := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "https://outside.test/", http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "<html><head><title>Scoped authority</title></head><body>Secure portal</body></html>")
	}))
	site.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{cert.Raw}, PrivateKey: key}}}
	site.StartTLS()
	t.Cleanup(site.Close)
	_, proxyURL := startHostProxy(t, map[string]string{mtlsHost + ":443": site.Listener.Addr().String()})
	s.dagu.WriteFile("ca.pem", ca.PEM())
	writeConfig := func(authorities bool) {
		text := "browser:\n  guard_client_certificates: true\n"
		if authorities {
			text += "  trusted_cas:\n    - hosts: [" + mtlsHost + "]\n      ca_file: " + s.dagu.ProjectPath("ca.pem") + "\n"
		}
		writeBrowserConfig(t, s.env, text)
	}
	writeConfig(true)
	id, opened := openSession(t, s, "https://"+mtlsHost+"/", "--proxy", proxyURL)
	assert.Equal(t, true, opened["tls_verified"])
	assert.Equal(t, "Scoped authority", opened["title"])

	// A redirect signed by the same authority gets no trust outside its scope.
	s.session("", "open", "https://"+mtlsHost+"/redirect", "--proxy", proxyURL).ExpectExitCode(1)
	writeConfig(false)
	s.session(`{"goto":"https://`+mtlsHost+`/again"}`, "do", id).ExpectExitCode(0)
	s.session("", "open", "https://"+mtlsHost+"/", "--proxy", proxyURL).ExpectExitCode(1)
}

// mtlsHost names the site that requires a client certificate. Chrome never
// resolves it: requests reach it through the upstream proxy, which maps it
// to the local server. Loopback addresses would bypass every proxy.
const mtlsHost = "mtls.test"

const certificatePassphrase = "conformance-passphrase"

// startMTLSSite serves a page greeting the client certificate's common name,
// and refuses connections without a certificate clientCA issued.
func startMTLSSite(t *testing.T, serverCA, clientCA *harness.TestCA) string {
	t.Helper()
	cert, key := serverCA.Issue(t, mtlsHost, x509.ExtKeyUsageServerAuth, mtlsHost)
	pool := x509.NewCertPool()
	pool.AddCert(clientCA.Cert)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<!doctype html><title>Portal</title><h1>Hello "+r.TLS.PeerCertificates[0].Subject.CommonName+"</h1>")
	}))
	server.TLS = &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{cert.Raw}, PrivateKey: key, Leaf: cert}},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    pool,
	}
	server.StartTLS()
	t.Cleanup(server.Close)
	return server.Listener.Addr().String()
}
