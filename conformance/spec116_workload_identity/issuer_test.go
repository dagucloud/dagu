// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec116_workload_identity_test

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

const (
	staticIssuer = "https://keys.example.com/dagu"
	otherIssuer  = "https://other.example.com"
)

// issuerServer is a dagu server's home with workload identity on, and the port
// the server uses once started.
type issuerServer struct {
	runner *harness.Runner
	env    []string
	port   int
}

func newIssuerServer(t *testing.T) *issuerServer {
	t.Helper()
	port := harness.FreePort(t)
	return &issuerServer{
		runner: harness.NewRunner(t),
		port:   port,
		env: []string{
			"DAGU_HOME=" + t.TempDir(), "DAGU_AUTH_MODE=none", "DAGU_EXPERIMENTAL_WORKLOAD_IDENTITY=true",
			"DAGU_HOST=127.0.0.1", fmt.Sprintf("DAGU_PORT=%d", port),
		},
	}
}

func (s *issuerServer) identity(args ...string) *harness.Result {
	return s.runner.RunWithEnv(s.env, append([]string{"identity"}, args...)...)
}

func (s *issuerServer) start(t *testing.T) {
	t.Helper()
	t.Cleanup(s.runner.StartWithEnv(s.env, "server").Stop)
	require.Eventually(t, func() bool {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/api/v1/health", s.port))
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, harness.WaitTimeout(t), 100*time.Millisecond, "the server did not become healthy")
}

// publicKeys is a JWKS with every member of its keys.
type publicKeys struct {
	Keys []map[string]string `json:"keys"`
}

func (k publicKeys) ids() []string {
	ids := make([]string, len(k.Keys))
	for i, key := range k.Keys {
		ids[i] = key["kid"]
	}
	return ids
}

// servedKeys returns the kids of the JWKS that the server answers.
func (s *issuerServer) servedKeys(t *testing.T) []string {
	t.Helper()
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/oidc/jwks.json", s.port))
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var keys publicKeys
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&keys))
	return keys.ids()
}

func readExport(t *testing.T, dir, name string, into any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, into))
}

// exportedIssuer returns the issuer of the discovery document in dir.
func exportedIssuer(t *testing.T, dir string) string {
	t.Helper()
	var discovery struct{ Issuer string }
	readExport(t, dir, ".well-known/openid-configuration", &discovery)
	return discovery.Issuer
}

// Spec 116 "CLI": export works without a server, creates the first key, pins
// the issuer only when none is pinned, and writes public files only.
func TestExport(t *testing.T) {
	t.Parallel()
	s, dir := newIssuerServer(t), t.TempDir()

	refused := s.identity("export", "--out", dir)
	refused.ExpectNonZeroExitCode()
	refused.ExpectStderrContains("no identity issuer", "dagu identity export --issuer <url>")

	s.identity("export", "--issuer", staticIssuer+"/", "--out", dir).ExpectExitCode(0)
	var files []string
	require.NoError(t, filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			rel, _ := filepath.Rel(dir, path)
			files = append(files, filepath.ToSlash(rel))
		}
		return err
	}))
	assert.ElementsMatch(t, []string{".well-known/openid-configuration", "jwks.json", "keys.pem"}, files)
	assert.Equal(t, staticIssuer, exportedIssuer(t, dir))

	var jwks publicKeys
	readExport(t, dir, "jwks.json", &jwks)
	require.Len(t, jwks.Keys, 1)
	key := jwks.Keys[0]
	assert.Len(t, key, 6, "a member beside kty, use, alg, kid, n, and e")
	data, err := os.ReadFile(filepath.Join(dir, "keys.pem"))
	require.NoError(t, err)
	block, rest := pem.Decode(data)
	require.NotNil(t, block)
	assert.Empty(t, rest)
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	require.NoError(t, err)
	assert.Equal(t, key["n"], base64.RawURLEncoding.EncodeToString(parsed.(*rsa.PublicKey).N.Bytes()))

	refused = s.identity("export", "--issuer", otherIssuer, "--out", dir)
	refused.ExpectNonZeroExitCode()
	refused.ExpectStderrContains("pinned to "+staticIssuer, "dagu identity issuer set")
	s.identity("export", "--out", dir).ExpectExitCode(0)
	assert.Equal(t, staticIssuer, exportedIssuer(t, dir))
}

// Spec 116 "CLI": issuer set names what the change breaks, and changes nothing
// unless it is confirmed.
func TestIssuerSet(t *testing.T) {
	t.Parallel()
	s, dir := newIssuerServer(t), t.TempDir()
	s.identity("issuer", "set", staticIssuer).ExpectExitCode(0)

	refused := s.identity("issuer", "set", otherIssuer)
	refused.ExpectNonZeroExitCode()
	refused.ExpectStderrContains("--yes")
	assert.Contains(t, refused.Stdout(), "from "+staticIssuer+" to "+otherIssuer)
	assert.Contains(t, refused.Stdout(), "Every trust that names the old issuer")
	s.identity("export", "--out", dir).ExpectExitCode(0)
	assert.Equal(t, staticIssuer, exportedIssuer(t, dir))

	unlicensed := s.identity("issuer", "set", "cloud", "--yes")
	unlicensed.ExpectNonZeroExitCode()
	unlicensed.ExpectStderrContains("Dagu Cloud")

	s.identity("issuer", "set", otherIssuer, "--yes").ExpectExitCode(0)
	s.identity("export", "--out", dir).ExpectExitCode(0)
	assert.Equal(t, otherIssuer, exportedIssuer(t, dir))
}

// Spec 116 "Key Rotation": the server publishes a next key at once, activates
// it only after an hour, and replaces every key at once only when told twice.
func TestRotate(t *testing.T) {
	t.Parallel()
	s := newIssuerServer(t)
	s.identity("export", "--issuer", staticIssuer, "--out", t.TempDir()).ExpectExitCode(0)
	s.start(t)
	first := s.servedKeys(t)
	require.Len(t, first, 1)

	s.identity("rotate").ExpectExitCode(0)
	both := s.servedKeys(t)
	require.Len(t, both, 2)
	assert.Equal(t, first[0], both[0])
	shown := s.identity("show")
	shown.ExpectExitCode(0)
	for _, text := range []string{staticIssuer, both[0], both[1], "current", "next", "DAG authors can mint a token with any sub"} {
		assert.Contains(t, shown.Stdout(), text)
	}

	early := s.identity("rotate", "--activate")
	early.ExpectNonZeroExitCode()
	early.ExpectStderrContains("it can be activated from")

	unconfirmed := s.identity("rotate", "--activate", "--now")
	unconfirmed.ExpectNonZeroExitCode()
	assert.Contains(t, unconfirmed.Stdout(), "Tokens already signed stop verifying")
	assert.Equal(t, both, s.servedKeys(t))

	s.identity("rotate", "--activate", "--now", "--yes").ExpectExitCode(0)
	replaced := s.servedKeys(t)
	require.Len(t, replaced, 1)
	assert.NotContains(t, both, replaced[0])
}
