// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec116_workload_identity_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/license"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
)

// cloudURL is the Dagu Cloud of the tests, where nothing answers. A command goes
// on without it, once it knows that the server is connected.
const cloudURL = "https://127.0.0.1"

// activate signs licenses for issuerServer.
var activate = license.TrustTestLicenses()

// issuerServer is the home of a dagu server that is connected to Dagu Cloud,
// with workload identity on, and the server once it is started.
type issuerServer struct {
	server
	runner *harness.Runner
	home   string
	env    []string
	// issuer is the iss of the server's tokens.
	issuer string
}

func newIssuerServer(t *testing.T) *issuerServer {
	t.Helper()
	require.NoError(t, harness.RequireTestHooks(harness.Binary(t)))
	home := t.TempDir()
	cfg := &config.Config{Paths: config.PathsConfig{DataDir: filepath.Join(home, "data")}}
	serverID, err := license.GetOrCreateServerID(file.LicenseDir(cfg))
	require.NoError(t, err)
	require.NoError(t, file.NewServerStores(cfg).LicenseStore(t.Context()).Save(activate(serverID)))
	key, err := license.PublicKey()
	require.NoError(t, err)
	return &issuerServer{
		runner: harness.NewRunner(t),
		home:   home,
		env: []string{
			"DAGU_HOME=" + home, "DAGU_AUTH_MODE=none", "DAGU_EXPERIMENTAL_WORKLOAD_IDENTITY=true",
			"DAGU_LICENSE_CLOUD_URL=" + cloudURL,
			"DAGU_TEST_LICENSE_PUBLIC_KEY=" + base64.StdEncoding.EncodeToString(key),
		},
		issuer: cloudURL + "/oidc/servers/" + serverID,
	}
}

func (s *issuerServer) identity(args ...string) *harness.Result {
	return s.runner.RunWithEnv(s.env, append([]string{"identity"}, args...)...)
}

// start starts the server, which later commands then call.
func (s *issuerServer) start(t *testing.T) {
	t.Helper()
	s.server = startServer(t, s.env...)
	base, err := url.Parse(s.api)
	require.NoError(t, err)
	s.env = append(s.env, "DAGU_HOST="+base.Hostname(), "DAGU_PORT="+base.Port())
}

// Spec 116 "Key Rotation": the server publishes a next key at once, activates it
// only after Dagu Cloud had it for an hour, and replaces every key at once only
// when told twice. Then it says how to send the new key to the providers that
// trust the old ones.
func TestRotate(t *testing.T) {
	t.Parallel()
	s := newIssuerServer(t)
	s.verifier(t) // It creates the first key.
	s.start(t)
	published := func() []string {
		code, body := s.do(t, http.MethodGet, "/identity", "")
		require.Equal(t, http.StatusOK, code, body)
		var status struct{ Keys []struct{ Kid string } }
		require.NoError(t, json.Unmarshal([]byte(body), &status))
		ids := make([]string, len(status.Keys))
		for i, key := range status.Keys {
			ids[i] = key.Kid
		}
		return ids
	}
	first := published()
	require.Len(t, first, 1)

	s.identity("rotate", "add").ExpectExitCode(0)
	both := published()
	require.Len(t, both, 2)
	assert.Equal(t, first[0], both[0])
	shown := s.identity("show")
	shown.ExpectExitCode(0)
	expectStdout(t, shown, s.issuer, both[0], both[1], "current", "next", "DAG authors can mint a token with any sub")

	early := s.identity("rotate", "activate")
	early.ExpectNonZeroExitCode()
	early.ExpectStderrContains("Dagu Cloud does not have the next key")

	unconfirmed := s.identity("rotate", "replace")
	unconfirmed.ExpectNonZeroExitCode()
	assert.Contains(t, unconfirmed.Stdout(), "Google Cloud and Vault trust the old keys, also a leaked one, until you send them the new key")
	assert.Equal(t, both, published())

	done := s.identity("rotate", "replace", "--yes")
	done.ExpectExitCode(0)
	expectStdout(t, done, "dagu identity setup <gcp|vault> <settings> --format cli --provider-exists >keys.sh", "Dagu Cloud does not have the keys")
	replaced := published()
	require.Len(t, replaced, 1)
	assert.NotContains(t, both, replaced[0])

	// The command that it prints sends the new key alone.
	script := s.identity("setup", "gcp", "--pool-provider", "projects/1/locations/global/workloadIdentityPools/dagu/providers/osaka",
		"--scope", "server", "--format", "cli", "--provider-exists")
	script.ExpectExitCode(0)
	expectStdout(t, script, replaced[0])
	for _, old := range both {
		assert.NotContains(t, script.Stdout(), old)
	}
}
