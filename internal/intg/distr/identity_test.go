// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package distr_test

import (
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/test"
)

// identityVault is a Vault server that takes every identity token and keeps
// it.
type identityVault struct {
	address, caCert string

	mu sync.Mutex
	// tokens and roles are those of the logins.
	tokens, roles []string
}

func newIdentityVault(t *testing.T, secret string) *identityVault {
	t.Helper()
	v := &identityVault{caCert: filepath.Join(t.TempDir(), "ca.pem")}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/jwt/login":
			var login struct {
				JWT  string `json:"jwt"`
				Role string `json:"role"`
			}
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&login))
			v.mu.Lock()
			v.tokens, v.roles = append(v.tokens, login.JWT), append(v.roles, login.Role)
			v.mu.Unlock()
			_, _ = io.WriteString(w, `{"auth": {"client_token": "vault-session"}}`)
		case "/v1/auth/token/revoke-self":
			w.WriteHeader(http.StatusNoContent)
		default:
			_, _ = io.WriteString(w, `{"data": {"data": {"password": "`+secret+`"}}}`)
		}
	}))
	t.Cleanup(server.Close)
	v.address = server.URL
	require.NoError(t, os.WriteFile(v.caCert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600))
	return v
}

// withIdentity connects the servers to Dagu Cloud, without which they sign no
// identity token.
func withIdentity(t *testing.T) fixtureOption {
	return withConfigMutator(func(c *config.Config) { test.ConnectToCloud(t, c) })
}

// A run on a worker reads its secret with an identity whose token the
// coordinator signs, and so does a child DAG in the same process. Each token
// names the DAG that uses it and the root run, and no file of the server or
// the worker holds a token (Spec 116, "Tokens on Workers").
func TestIdentity_SecretsOnWorker(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS == "windows" {
		t.Skip("uses POSIX shell steps")
	}
	const secret = "db-password-xyz123"
	vault := newIdentityVault(t, secret)
	reading := fmt.Sprintf(`
identity:
  vault: {address: %q, role: etl, audience: vault, ca_cert: %q}
secrets:
  - {name: DB_PASSWORD, provider: vault, key: kv/data/db/password}
`, vault.address, vault.caCert)
	f := newTestFixture(t, reading+`
worker_selector:
  test: "true"
steps:
  - name: read
    run: test "$DB_PASSWORD" = `+secret+`
    identity: false
  - name: child
    action: dag.run
    with: {dag: identity-child}
`, withLogPersistence(), withIsolatedWorker(), withIdentity(t))
	f.coord.CreateDAGFile(t, f.coord.Config.Paths.DAGsDir, "identity-child", []byte(reading+`
steps:
  - name: read
    run: test "$DB_PASSWORD" = `+secret+`
    identity: false
`))

	_, err := f.dispatchDirect(executor.WithSourceFile(f.dagWrapper.SourceFile, ""))
	require.NoError(t, err)
	status := f.waitForStatusIn([]ir.Status{ir.Succeeded, ir.Failed}, executionStatusTimeout())
	require.Equal(t, ir.Succeeded, status.Status, status.Error)

	vault.mu.Lock()
	defer vault.mu.Unlock()
	require.Len(t, vault.tokens, 2)
	childRunID := status.Nodes[1].SubRuns[0].DAGRunID
	for i, want := range []struct{ dag, runID string }{{status.Name, status.DAGRunID}, {"identity-child", childRunID}} {
		claims := jwt.MapClaims{}
		_, _, err := jwt.NewParser().ParseUnverified(vault.tokens[i], claims)
		require.NoError(t, err)
		assert.Equal(t, fmt.Sprintf("%s/oidc/servers/%s", test.CloudURL, claims["server_id"]), claims["iss"])
		assert.Equal(t, fmt.Sprintf("server:%s:namespace:default:dag:%s", claims["server_id"], want.dag), claims["sub"])
		assert.Equal(t, want.runID, claims["run_id"])
		assert.Equal(t, status.DAGRunID, claims["root_run_id"])
		assert.Equal(t, "dag:"+status.Name, claims["root_dag"])
	}

	require.NotEmpty(t, f.workerDataDirs)
	files := 0
	for _, dir := range append([]string{filepath.Dir(f.coord.Config.Paths.DataDir), f.logDir()}, f.workerDataDirs...) {
		require.NoError(t, filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			// The coordinator still runs, so a lock can go away during the walk.
			if path != dir && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil || !entry.Type().IsRegular() {
				return err
			}
			content, err := os.ReadFile(path) //nolint:gosec // a file of the test's own run
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			files++
			for _, token := range vault.tokens {
				assert.NotContains(t, string(content), token, path)
			}
			return err
		}))
	}
	require.Positive(t, files)
}

// A handler that runs after the steps on a worker gets a token for each of its
// attempts, while the final status of the run waits for it (Spec 013,
// "Retries of a handler").
func TestIdentity_HandlerRetryOnWorker(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS == "windows" {
		t.Skip("uses POSIX shell steps")
	}
	vault := newIdentityVault(t, "pw")
	tries := filepath.Join(t.TempDir(), "tries")
	f := newTestFixture(t, fmt.Sprintf(`
identity:
  vault: {address: %q, role: etl, audience: vault, ca_cert: %q}
worker_selector:
  test: "true"
steps:
  - name: ok
    run: "true"
    identity: false
handler_on:
  exit:
    run: echo try >> %[3]q; test "$(grep -c try %[3]q)" -ge 2
    retry_policy: {limit: 1, interval_sec: 0}
`, vault.address, vault.caCert, tries), withLogPersistence(), withIsolatedWorker(), withIdentity(t))

	_, err := f.dispatchDirect(executor.WithSourceFile(f.dagWrapper.SourceFile, ""))
	require.NoError(t, err)
	status := f.waitForStatusIn([]ir.Status{ir.Succeeded, ir.Failed}, executionStatusTimeout())
	require.Equal(t, ir.Succeeded, status.Status, status.Error)
	require.NotNil(t, status.OnExit)
	assert.Equal(t, 1, status.OnExit.RetryCount)

	vault.mu.Lock()
	defer vault.mu.Unlock()
	assert.Len(t, vault.tokens, 2)
}

// A child run on a worker logs in as its own file, whatever name another DAG
// that the parent calls has (Spec 116, "Tokens on Workers").
func TestIdentity_ChildFileOnWorker(t *testing.T) {
	t.Parallel()
	const noop = "\nsteps:\n  - name: noop\n    run: \"true\"\n    identity: false\n"
	const read = "\nsteps:\n  - name: read\n    run: \"true\"\n    identity: false\n"
	call := func(names ...string) string {
		yaml := "\nworker_selector: {test: \"true\"}\ntype: graph\nsteps:\n"
		for i, name := range names {
			yaml += fmt.Sprintf("  - name: s%d\n    action: dag.run\n    with: {dag: %s}\n", i, name)
			if i > 0 {
				yaml += fmt.Sprintf("    depends: s%d\n", i-1)
			}
		}
		return yaml
	}
	role := func(path string) string { return strings.ReplaceAll(path, "/", "-") }
	type file struct{ path, name, steps string }
	for _, test := range []struct {
		name      string
		sharedDir bool
		parent    string
		files     []file
		// want are the files that the logins name.
		want []string
	}{
		{
			name: "SameStem", sharedDir: true, parent: call("team-a/deploy", "team-b/deploy"),
			files: []file{{"team-a/deploy", "", read}, {"team-b/deploy", "", noop}},
			want:  []string{"team-a/deploy", "team-b/deploy"},
		},
		{
			// The parent names prod too, and does not run it.
			name: "NameOfAnotherFile",
			parent: "\nworker_selector: {test: \"true\"}\nsteps:\n" +
				"  - {name: a, action: dag.run, with: {dag: prod}, preconditions: [{condition: a, expected: b}], continue_on: {skipped: true}}\n" +
				"  - {name: b, action: dag.run, with: {dag: deploy}}\n",
			files: []file{{"prod", "deploy", noop}, {"deploy", "", read}},
			want:  []string{"deploy"},
		},
		{
			name: "NameDiffersFromFile", sharedDir: true, parent: call("report"),
			files: []file{{"report", "nightly-report", read}},
			want:  []string{"report"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			vault := newIdentityVault(t, "pw")
			options := []fixtureOption{withLogPersistence(), withIdentity(t)}
			if !test.sharedDir {
				options = append(options, withIsolatedWorker())
			}
			f := newTestFixture(t, test.parent, options...)
			for _, dag := range test.files {
				definition := fmt.Sprintf(`
identity:
  vault: {address: %q, role: %q, audience: vault, ca_cert: %q}
secrets:
  - {name: PW, provider: vault, key: kv/data/db/password}
`, vault.address, role(dag.path), vault.caCert) + dag.steps
				if dag.name != "" {
					definition = "name: " + dag.name + definition
				}
				path := filepath.Join(f.coord.Config.Paths.DAGsDir, filepath.FromSlash(dag.path)+".yaml")
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
				require.NoError(t, os.WriteFile(path, []byte(definition), 0o600))
			}

			_, err := f.dispatchDirect(executor.WithSourceFile(f.dagWrapper.SourceFile, ""))
			require.NoError(t, err)
			status := f.waitForStatusIn([]ir.Status{ir.Succeeded, ir.Failed}, executionStatusTimeout())
			require.Equal(t, ir.Succeeded, status.Status, status.Error)
			vault.mu.Lock()
			defer vault.mu.Unlock()
			require.Len(t, vault.tokens, len(test.want))
			for i, want := range test.want {
				claims := jwt.MapClaims{}
				_, _, err := jwt.NewParser().ParseUnverified(vault.tokens[i], claims)
				require.NoError(t, err)
				assert.Equal(t, "dag:"+want, claims["dag"])
				assert.Equal(t, role(want), vault.roles[i])
			}
		})
	}
}

// A run on a worker gets the subject of the file whose step called it, or no
// token, never the subject of another file with the same local DAG.
func TestIdentity_CallerOnWorker(t *testing.T) {
	t.Parallel()
	const (
		skipped  = ", preconditions: [{condition: a, expected: b}], continue_on: {skipped: true}"
		selector = ", worker_selector: {test: \"true\"}"
		params   = "params: [TARGET=none]\n"
		computed = params + "steps:\n  - {name: b, action: dag.run, with: {dag: \"${TARGET}\"}%s}\n"
		spelled  = "steps:\n  - {name: b, action: dag.run, with: {dag: b}%s}\n"
		root     = "worker_selector: {test: \"true\"}\nsteps:\n%s  - {name: y, action: dag.run, with: {dag: y, params: \"TARGET=b\"}}\n"
		callsB   = "  - {name: b, action: dag.run, with: {dag: b}" + skipped + "}\n"
	)
	for _, test := range []struct {
		name    string
		root, y string
		// want is the file in the subject of b, or empty for no token.
		want string
		// crlf gives y the line ends of Windows.
		crlf bool
	}{
		{name: "Computed", root: fmt.Sprintf(root, callsB), y: fmt.Sprintf(computed, "")},
		{name: "ComputedDispatched", root: fmt.Sprintf(root, ""), y: fmt.Sprintf(computed, selector)},
		{name: "Spelled", root: fmt.Sprintf(root, callsB), y: params + fmt.Sprintf(spelled, ""), want: "y"},
		{name: "SpelledDispatched", root: fmt.Sprintf(root, callsB), y: params + fmt.Sprintf(spelled, selector), want: "y"},
		{
			// The worker reads b from a copy of a copy of the file, and each
			// copy writes a multi-line command anew.
			name: "ThreeLevels", root: fmt.Sprintf(root, callsB), want: "y",
			y: params + "steps:\n  - {name: a, action: dag.run, with: {dag: a}}\n---\nname: a\n" + fmt.Sprintf(spelled, ""),
		},
		{
			name: "ThreeLevelsCRLF", root: fmt.Sprintf(root, callsB), want: "y", crlf: true,
			y: params + "steps:\n  - {name: a, action: dag.run, with: {dag: a}}\n---\nname: a\n" + fmt.Sprintf(spelled, ""),
		},
		{
			name: "ThreeLevelsDispatched", root: fmt.Sprintf(root, callsB), want: "y",
			y: params + "steps:\n  - {name: a, action: dag.run, with: {dag: a}}\n---\nname: a\n" + fmt.Sprintf(spelled, selector),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			vault := newIdentityVault(t, "pw")
			b := fmt.Sprintf(`---
name: b
identity:
  vault: {address: %q, role: b, audience: vault, ca_cert: %q}
secrets:
  - {name: PW, provider: vault, key: kv/data/db/password}
steps:
  - identity: false
    run: |
      echo one
      echo two
    env: [A: b]
`, vault.address, vault.caCert)
			f := newTestFixture(t, test.root+b, withLogPersistence(), withIsolatedWorker(), withIdentity(t))
			y := test.y + b
			if test.crlf {
				y = strings.ReplaceAll(y, "\n", "\r\n")
			}
			require.NoError(t, os.WriteFile(filepath.Join(f.coord.Config.Paths.DAGsDir, "y.yaml"), []byte(y), 0o600))

			_, err := f.dispatchDirect(executor.WithSourceFile(f.dagWrapper.SourceFile, ""))
			require.NoError(t, err)
			status := f.waitForStatusIn([]ir.Status{ir.Succeeded, ir.Failed}, executionStatusTimeout())
			vault.mu.Lock()
			defer vault.mu.Unlock()
			if test.want == "" {
				assert.Equal(t, ir.Failed, status.Status)
				assert.Empty(t, vault.tokens)
				return
			}
			require.Equal(t, ir.Succeeded, status.Status, status.Error)
			require.Len(t, vault.tokens, 1)
			claims := jwt.MapClaims{}
			_, _, err = jwt.NewParser().ParseUnverified(vault.tokens[0], claims)
			require.NoError(t, err)
			assert.Equal(t, "dag:"+test.want, claims["dag"])
		})
	}
}
