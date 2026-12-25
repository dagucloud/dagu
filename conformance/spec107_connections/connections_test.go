// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec107_connections_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
)

// opsNamespace is the namespace that holds the connections of Spec 107's
// examples.
const opsNamespace = "ops"

const missingConnection = `connection not found: "missing" in namespace "ops"`

// inOps returns the arguments of the dagu command that runs in namespace ops.
func inOps(command string, args ...string) []string {
	return append([]string{command, "--namespace", opsNamespace}, args...)
}

// connections stores the records of Spec 107's examples in a new home: in
// namespace ops, work-google on an app with the agent flag and ops-mail on
// one without, and shared-google in the default namespace. It returns the
// environment that points dagu at that home, and the store.
func connections(t *testing.T) ([]string, connection.Store) {
	t.Helper()

	ctx := context.Background()
	_, env, store := newHome(t, opsNamespace)
	newApp := func(name string, agent bool) string {
		app, err := store.CreateApp(ctx, &connection.App{
			Name:       name,
			Provider:   connection.ProviderGoogle,
			Kind:       connection.AppKindBYO,
			ClientID:   name + "-client",
			ClientType: connection.ClientTypeWeb,
			Agent:      agent,
		})
		require.NoError(t, err)
		return app.ID
	}
	agentApp, stdApp := newApp("google-agent", true), newApp("google-std", false)
	gmail := []connection.Service{{Name: "gmail", Access: connection.AccessRead}}
	for _, conn := range []connection.Connection{
		{Workspace: opsNamespace, Name: "work-google", App: agentApp, Services: gmail},
		{Workspace: opsNamespace, Name: "ops-mail", App: stdApp, Services: []connection.Service{
			{Name: "gmail", Access: connection.AccessWrite},
			{Name: "mailbox", Access: connection.AccessWrite},
		}},
		{Workspace: namespace.DefaultName, Name: "shared-google", App: agentApp, Services: gmail},
	} {
		conn.Provider = connection.ProviderGoogle
		conn.Grant = connection.GrantAuthorizationCode
		_, err := store.Create(ctx, &conn)
		require.NoError(t, err)
	}
	mcpApp, err := store.CreateApp(ctx, &connection.App{
		Name: "tracker", Provider: connection.ProviderMCP, Kind: connection.AppKindBYO, ClientID: "tracker-client",
		ClientType: connection.ClientTypeWeb,
		Endpoints:  &connection.Endpoints{Authorize: "https://auth.example.com/authorize", Token: "https://auth.example.com/token"},
	})
	require.NoError(t, err)
	_, err = store.Create(ctx, &connection.Connection{
		Workspace: opsNamespace, Name: "tracker", Provider: connection.ProviderMCP, App: mcpApp.ID,
		Grant: connection.GrantAuthorizationCode, Resource: "https://mcp.example.com/mcp",
	})
	require.NoError(t, err)
	return env, store
}

// newHome returns a new dagu home with namespaces registered beside the
// default one, the environment that points dagu at it with connections on,
// and its connection store.
func newHome(t *testing.T, namespaces ...string) (string, []string, connection.Store) {
	t.Helper()

	home := t.TempDir()
	cfg := &config.Config{Paths: config.PathsConfig{DataDir: filepath.Join(home, "data")}}
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	for _, name := range namespaces {
		_, err := registry.Create(context.Background(), namespace.CreateInput{Name: name})
		require.NoError(t, err)
	}
	store, err := file.NewServerStores(cfg).ConnectionStore()
	require.NoError(t, err)
	return home, []string{"DAGU_HOME=" + home, "DAGU_DATA_DIR=" + cfg.Paths.DataDir, "DAGU_EXPERIMENTAL_CONNECTIONS=true"}, store
}

// A run whose connection check fails stops before its first step, and the
// error names the connection.
func TestAdmissionFailures(t *testing.T) {
	t.Parallel()

	tests := []struct {
		file   string
		stderr string
		// inDefault runs the DAG in the default namespace instead of ops.
		inDefault bool
	}{
		{file: "missing.yaml", stderr: missingConnection},
		{file: "no_agent.yaml", stderr: `connection "ops-mail": app "google-std" lacks the agent flag`},
		{file: "not_a_service.yaml", stderr: `connection "work-google": server "drive" is not one of its services`},
		{file: "no_mcp_server.yaml", stderr: `connection "ops-mail": service "mailbox" has no MCP server`},
		// An mcp connection calls its one MCP server.
		{file: "mcp_server.yaml", stderr: `connection "tracker": an mcp connection calls its one MCP server and takes no server (gmail)`},
		{file: "http_request_not_https.yaml", stderr: `connection "ops-mail": http.request URL http://gmail.googleapis.com is not HTTPS`},
		{file: "http_request_unbound.yaml", stderr: `connection "ops-mail": http.request URL host api.example.com is not one of its bound hosts`},
		// The default namespace's connection is no fallback for a run in
		// another namespace.
		{file: "shared_google.yaml", stderr: `connection not found: "shared-google" in namespace "ops"`},
		// Namespace ops's connection never serves a run in the default
		// namespace, and the DAG's workspace=ops label chooses no namespace.
		{file: "workspace_label.yaml", stderr: `connection not found: "work-google" in namespace "default"`, inDefault: true},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			t.Parallel()

			env, _ := connections(t)
			dagu := harness.NewRunner(t)
			args := inOps("start", tt.file)
			if tt.inDefault {
				args = []string{"start", tt.file}
			}
			result := dagu.RunWithEnv(env, args...)
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(tt.stderr)
			dagu.ExpectNoFile("executed.txt")
			// The run status holds the reason too, so the run page shows it.
			quoted, err := json.Marshal(tt.stderr)
			require.NoError(t, err)
			expectRecorded(t, strings.Trim(string(quoted), `"`), dataDir(env))
		})
	}
}

// dataDir returns the data directory that env points dagu at.
func dataDir(env []string) string {
	for _, entry := range env {
		if dir, ok := strings.CutPrefix(entry, "DAGU_DATA_DIR="); ok {
			return dir
		}
	}
	return ""
}

// An mcp connection's token is only for its MCP server, so an http.request,
// a mail account, or a failure notification through smtp that names one
// fails before sending the token, naming the field, and the run's other
// steps run.
func TestMCPConnectionElsewhere(t *testing.T) {
	t.Parallel()

	const refusal = `mcp connection; its token is only for its MCP server, which mcp.call calls`
	tests := []struct {
		file string
		want string
	}{
		{"http_request_mcp.yaml", `http.request: connection "tracker": with.connection cannot use an ` + refusal},
		{"mail_account_mcp.yaml", `mail account "ops@example.com": connection "tracker": mail cannot use an ` + refusal},
		{"smtp_notification_mcp.yaml", `smtp: connection "tracker": mail cannot use an ` + refusal},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			t.Parallel()

			env, _ := connections(t)
			dagu := harness.NewRunner(t)
			result := dagu.RunWithEnv(env, inOps("start", tt.file)...)
			result.ExpectNonZeroExitCode()
			dagu.ExpectFileContains("executed.txt", "executed")
			// Run status and logs store the error quoted.
			quoted, err := json.Marshal(tt.want)
			require.NoError(t, err)
			expectRecorded(t, strings.Trim(string(quoted), `"`), homeOf(env), dagu.ProjectPath("."))
		})
	}
}

// While experimental_connections is off, a run that declares a connection
// stops before its first step, also when the connection would pass the
// checks, and the error says connections are not enabled.
func TestAdmissionWhileOff(t *testing.T) {
	t.Parallel()

	env, _ := connections(t)
	// The later entry overrides the switch that newHome turns on.
	env = append(env, "DAGU_EXPERIMENTAL_CONNECTIONS=false")
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(env, inOps("start", "admitted.yaml")...)
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains(`connection "work-google": connections are not enabled`)
	dagu.ExpectNoFile("executed.txt")
}

// A run whose connections pass the checks reaches its first step: one in
// namespace ops with ops's connection, and one in the default namespace with
// the default namespace's.
func TestAdmitted(t *testing.T) {
	t.Parallel()

	for name, args := range map[string][]string{
		"Ops":     inOps("start", "admitted.yaml"),
		"Default": {"start", "shared_google.yaml"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			env, _ := connections(t)
			dagu := harness.NewRunner(t)
			dagu.RunWithEnv(env, args...)
			dagu.ExpectFileContains("executed.txt", "executed")
		})
	}
}

// A retry checks the connections again before its first step.
func TestRetryChecksConnections(t *testing.T) {
	t.Parallel()

	env, _ := connections(t)
	dagu := harness.NewRunner(t)
	dagu.RunWithEnv(env, inOps("start", "--run-id=admission-retry", "missing.yaml")...).ExpectNonZeroExitCode()

	retry := dagu.RunWithEnv(env, inOps("retry", "--run-id=admission-retry", "missing.yaml")...)
	retry.ExpectNonZeroExitCode()
	retry.ExpectStderrContains(missingConnection)
	dagu.ExpectNoFile("executed.txt")
}

// A restarted run checks its connections again, so one removed while the
// first run was active stops the new run before its first step.
func TestRestartChecksConnections(t *testing.T) {
	t.Parallel()

	env, store := connections(t)
	dagu := harness.NewRunner(t)
	proc := dagu.StartWithEnv(env, inOps("start", "restart.yaml")...)
	defer proc.Stop()
	waitForFile(t, dagu, proc, "marks.txt")

	require.NoError(t, store.Delete(context.Background(), connection.Key{Workspace: opsNamespace, Name: "work-google"}))
	restart := dagu.RunWithEnv(env, inOps("restart", "restart")...)
	restart.ExpectStderrContains(`connection not found: "work-google" in namespace "ops"`)

	select {
	case <-proc.Done():
	case <-time.After(harness.WaitTimeout(t)):
		t.Fatalf("the restarted run's original did not stop: %s", proc.FailureOutput())
	}
	dagu.ExpectTextFileContent("marks.txt", "started\n")
}

// A dry run reports a failed connection check as a check that may fail on
// this host.
func TestDryRunReportsConnections(t *testing.T) {
	t.Parallel()

	env, _ := connections(t)
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(env, inOps("dry", "missing.yaml")...)
	result.ExpectExitCode(0)
	// The warning is a logfmt line, which escapes the quotes in the error.
	result.ExpectStderrContains("Dry run: run may fail on this host", `connection not found: \"missing\" in namespace \"ops\"`)
}

// A sub-DAG that runs in the parent's process checks its own connections,
// in the parent's namespace, before its first step.
func TestSubDAGChecksConnections(t *testing.T) {
	t.Parallel()

	env, _ := connections(t)
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(env, inOps("start", "sub_dag.yaml")...)
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains(missingConnection)
	dagu.ExpectNoFile("executed.txt")
}

// A connection name must be a literal, so a DAG that takes it from a
// parameter fails validation.
func TestNameFromParameter(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.Run("validate", "reference.yaml")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains("steps.unread.with.connection", "must be a literal name, not a reference")
}

// waitForFile waits until proc's run writes name in the project.
func waitForFile(t *testing.T, dagu *harness.Runner, proc *harness.Process, name string) {
	t.Helper()

	deadline := time.Now().Add(harness.WaitTimeout(t))
	for {
		if _, err := os.Stat(dagu.ProjectPath(name)); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never appeared: %s", name, proc.FailureOutput())
		}
		select {
		case <-proc.Done():
			t.Fatalf("process exited before %s appeared: %s", name, proc.FailureOutput())
		case <-time.After(50 * time.Millisecond):
		}
	}
}
