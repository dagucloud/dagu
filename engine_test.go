// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagu_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/migration"
	"github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/stretchr/testify/require"
)

func engineTestTimeout(timeout time.Duration) time.Duration {
	if runtime.GOOS == "windows" {
		return timeout * 3
	}
	return timeout
}

func TestEngineRunFile(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), engineTestTimeout(20*time.Second))
	defer cancel()

	home := t.TempDir()
	dagFile := filepath.Join(home, "embedded-file.yaml")
	testBinary, err := os.Executable()
	require.NoError(t, err, "Executable()")
	writeDAG(t, dagFile, fmt.Sprintf(`
name: embedded-file
params:
  - FOO
steps:
  - name: check-param
    exec:
      command: %q
      args:
        - -test.run=TestEngineRunFileParamHelper
    env:
      DAGU_ENGINE_PARAM_HELPER: "1"
`, testBinary))

	engine, err := dagu.New(ctx, dagu.Options{HomeDir: home})
	require.NoError(t, err, "New()")
	defer func() {
		require.NoError(t, engine.Close(context.Background()))
	}()

	run, err := engine.RunFile(ctx, dagFile, dagu.WithParams(map[string]string{"FOO": "bar"}))
	require.NoError(t, err, "RunFile()")
	status, err := run.Wait(ctx)
	require.NoError(t, err, "Wait()")
	require.Equal(t, "succeeded", status.Status)
	require.Equal(t, "embedded-file", status.Name)
	require.NotEmpty(t, status.RunID)
}

func TestEngineRunFileParamHelper(t *testing.T) {
	if os.Getenv("DAGU_ENGINE_PARAM_HELPER") != "1" {
		return
	}
	require.Equal(t, "bar", os.Getenv("FOO"))
}

func TestEngineRunYAML(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), engineTestTimeout(20*time.Second))
	defer cancel()

	originalWorkingDir, err := os.Getwd()
	require.NoError(t, err, "Getwd()")

	engine, err := dagu.New(ctx, dagu.Options{HomeDir: t.TempDir()})
	require.NoError(t, err, "New()")
	defer func() {
		require.NoError(t, engine.Close(context.Background()))
	}()

	run, err := engine.RunYAML(ctx, []byte(`
name: embedded-yaml
steps:
  - name: hello
    action: noop
`))
	require.NoError(t, err, "RunYAML()")
	status, err := run.Wait(ctx)
	require.NoError(t, err, "Wait()")
	require.Equal(t, "succeeded", status.Status)
	require.Equal(t, "embedded-yaml", status.Name)
	currentWorkingDir, err := os.Getwd()
	require.NoError(t, err, "Getwd() after run")
	require.Equal(t, originalWorkingDir, currentWorkingDir)
}

func TestEngineDistributedRequiresCoordinator(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), engineTestTimeout(20*time.Second))
	defer cancel()

	engine, err := dagu.New(ctx, dagu.Options{HomeDir: t.TempDir()})
	require.NoError(t, err, "New()")
	defer func() {
		require.NoError(t, engine.Close(context.Background()))
	}()

	_, err = engine.RunYAML(ctx, []byte(`
name: embedded-distributed
steps:
  - name: hello
    command: echo hello
`), dagu.WithMode(dagu.ExecutionModeDistributed))
	require.Error(t, err)
	require.Contains(t, err.Error(), "coordinator")
}

// An embedded run checks the connections its DAG declares before its first
// step, as a local run of the CLI does. While connections are off, the
// check refuses every connection.
func TestEngineRunChecksConnections(t *testing.T) {
	for _, tc := range []struct {
		name          string
		connectionsOn bool
		wantErr       string
	}{
		{name: "On", connectionsOn: true, wantErr: `connection not found: "missing"`},
		{name: "Off", wantErr: `connection "missing": connections are not enabled`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), engineTestTimeout(20*time.Second))
			defer cancel()

			home := t.TempDir()
			configFile := filepath.Join(home, "config.yaml")
			require.NoError(t, os.WriteFile(configFile, fmt.Appendf(nil, "experimental_connections: %t\n", tc.connectionsOn), 0o600))
			engine, err := dagu.New(ctx, dagu.Options{HomeDir: home, ConfigFile: configFile})
			require.NoError(t, err, "New()")
			defer func() {
				require.NoError(t, engine.Close(context.Background()))
			}()

			marker := filepath.Join(home, "executed.txt")
			run, err := engine.RunYAML(ctx, []byte(fmt.Sprintf(`
name: embedded-connection
steps:
  - name: first
    action: file.write
    with: {path: %q, content: executed}
  - name: unread
    action: mcp.call
    with: {connection: missing, server: gmail, tool: search_threads}
`, marker)))
			require.NoError(t, err, "RunYAML()")
			_, err = run.Wait(ctx)
			require.ErrorContains(t, err, tc.wantErr, "Wait()")
			require.NoFileExists(t, marker)
		})
	}
}

// An embedded engine loads a sandbox whose range of restricted users holds
// the user ID of the process. A dry run in this process starts no step and
// runs. A run, and a dry run that goes to a coordinator by WithMode or by
// the default mode of the engine, check the sandbox before the load of
// their DAG evaluates a parameter, and fail (Spec 103).
func TestEngineChecksSandboxAtRun(t *testing.T) {
	own := os.Getuid()
	if own < 1 {
		t.Skip("the test needs a process whose user ID can be a sandbox.uid")
	}
	ctx, cancel := context.WithTimeout(context.Background(), engineTestTimeout(20*time.Second))
	defer cancel()

	home := t.TempDir()
	configFile := filepath.Join(home, "config.yaml")
	require.NoError(t, os.WriteFile(configFile, fmt.Appendf(nil, "sandbox:\n  mode: user\n  uid: %d\n", own), 0o600))
	engine, err := dagu.New(ctx, dagu.Options{HomeDir: home, ConfigFile: configFile})
	require.NoError(t, err, "New()")
	defer func() {
		require.NoError(t, engine.Close(context.Background()))
	}()

	dag := []byte("name: embedded-sandbox\nsteps:\n  - name: hello\n    action: noop\n")
	_, err = engine.RunYAML(ctx, dag, dagu.WithDryRun(true))
	require.NoError(t, err, "RunYAML() dry")

	marker := filepath.Join(home, "evaluated")
	evalDAG := fmt.Appendf(nil, "name: embedded-sandbox-eval\nparams:\n  - name: stamp\n    eval: $(touch %s)\nsteps:\n  - name: hello\n    action: noop\n", marker)
	rangeErr := fmt.Sprintf("the range of restricted user IDs %d-%d (sandbox.uid %d, sandbox.size 128) holds %d, a user ID of the process", own, own+127, own, own)
	_, err = engine.RunYAML(ctx, evalDAG)
	require.ErrorContains(t, err, rangeErr)
	_, err = engine.RunYAML(ctx, evalDAG, dagu.WithDryRun(true), dagu.WithMode(dagu.ExecutionModeDistributed))
	require.ErrorContains(t, err, rangeErr)

	distributed, err := dagu.New(ctx, dagu.Options{HomeDir: home, ConfigFile: configFile, DefaultMode: dagu.ExecutionModeDistributed})
	require.NoError(t, err, "New() distributed")
	defer func() {
		require.NoError(t, distributed.Close(context.Background()))
	}()
	_, err = distributed.RunYAML(ctx, evalDAG, dagu.WithDryRun(true))
	require.ErrorContains(t, err, rangeErr)
	require.NoFileExists(t, marker, "no parameter was evaluated")
}

// The engine keeps v2's layout, so an embedded run finds connections as a
// v2 run does: a DAG without a workspace label those of .global, and a DAG
// labelled with a workspace that workspace's own, with no fallback to
// .global.
func TestEngineRunResolvesV2Connections(t *testing.T) {
	for _, tc := range []struct {
		name       string
		label      string
		connection string
		wantErr    string
	}{
		{name: "Global", connection: "shared"},
		{name: "Workspace", label: "labels: [workspace=ops]\n", connection: "work"},
		{name: "NoFallback", label: "labels: [workspace=ops]\n", connection: "shared", wantErr: `connection not found: "shared" in workspace "ops"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), engineTestTimeout(20*time.Second))
			defer cancel()

			home := t.TempDir()
			dataDir := filepath.Join(home, "data")
			seedEngineConnection(t, dataDir, secret.GlobalWorkspace, "shared")
			seedEngineConnection(t, dataDir, "ops", "work")
			configFile := filepath.Join(home, "config.yaml")
			require.NoError(t, os.WriteFile(configFile, []byte("experimental_connections: true\n"), 0o600))
			engine, err := dagu.New(ctx, dagu.Options{HomeDir: home, DataDir: dataDir, ConfigFile: configFile})
			require.NoError(t, err, "New()")
			defer func() {
				require.NoError(t, engine.Close(context.Background()))
			}()

			marker := filepath.Join(home, "executed.txt")
			run, err := engine.RunYAML(ctx, []byte(fmt.Sprintf(`
name: embedded-connection
%ssteps:
  - name: first
    action: file.write
    with: {path: %q, content: executed}
  - name: call
    action: mcp.call
    with: {connection: %s, server: gmail, tool: search_threads}
`, tc.label, marker, tc.connection)))
			require.NoError(t, err, "RunYAML()")
			_, err = run.Wait(ctx)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr, "Wait()")
				require.NoFileExists(t, marker)
				return
			}
			// The connection is admitted, so the run starts; the call fails
			// later, as the connection has no token.
			require.FileExists(t, marker)
			if err != nil {
				require.NotContains(t, err.Error(), "not found")
			}
		})
	}
}

// seedEngineConnection creates the Google connection name of workspace, on
// an app that MCP steps may use, in the connection store of dataDir as v2
// keeps it.
func seedEngineConnection(t *testing.T, dataDir, workspace, name string) {
	t.Helper()
	ctx := context.Background()
	cfg := &config.Config{}
	cfg.Paths.DataDir = dataDir
	store, err := file.V2ConnectionStore(cfg, workspace)
	require.NoError(t, err)
	app, err := store.CreateApp(ctx, &connection.App{
		Name: "google-" + name, Provider: connection.ProviderGoogle, Kind: connection.AppKindBYO,
		ClientID: name + "-client", ClientType: connection.ClientTypeWeb, Agent: true,
	})
	require.NoError(t, err)
	_, err = store.Create(ctx, &connection.Connection{
		Project: project.DefaultName, Name: name, Provider: connection.ProviderGoogle, App: app.ID,
		Grant: connection.GrantAuthorizationCode, Services: []connection.Service{{Name: "gmail", Access: connection.AccessRead}},
	})
	require.NoError(t, err)
}

// An embedded run sends the requests of a step that names a model
// connection through the gateway of its run, to the connection's model API.
func TestEngineRunModelConnection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), engineTestTimeout(20*time.Second))
	defer cancel()

	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}]}`)
	}))
	defer model.Close()
	home := t.TempDir()
	dataDir := filepath.Join(home, "data")
	cfg := &config.Config{}
	cfg.Paths.DataDir = dataDir
	store, err := file.V2ConnectionStore(cfg, secret.GlobalWorkspace)
	require.NoError(t, err)
	endpoints := map[connection.Protocol]connection.ModelEndpoint{
		connection.ProtocolOpenAIChat: {BaseURL: model.URL, Auth: connection.AuthBearer},
	}
	conn, err := store.Create(ctx, &connection.Connection{
		Project: project.DefaultName, Name: "llm", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "custom", Protocols: connection.ModelProtocols(endpoints)},
	})
	require.NoError(t, err)
	_, err = store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.ModelCredential = &connection.ModelCredential{Key: "sk-test", Endpoints: endpoints}
		return nil
	})
	require.NoError(t, err)
	configFile := filepath.Join(home, "config.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte("experimental_connections: true\n"), 0o600))
	engine, err := dagu.New(ctx, dagu.Options{HomeDir: home, DataDir: dataDir, ConfigFile: configFile})
	require.NoError(t, err, "New()")
	defer func() {
		require.NoError(t, engine.Close(context.Background()))
	}()

	run, err := engine.RunYAML(ctx, []byte(`
name: embedded-model
steps:
  - name: ask
    action: chat.completion
    with: {connection: llm, model: local-model, stream: false, prompt: Hi.}
`))
	require.NoError(t, err, "RunYAML()")
	status, err := run.Wait(ctx)
	require.NoError(t, err, "Wait()")
	require.Equal(t, "succeeded", status.Status)
}

// An embedded run reads the secret and profile default of the engine's own
// settings, as a run of a project does, never those of the workspace its
// DAG's label names.
func TestEngineRunProjectSettings(t *testing.T) {
	testBinary, err := os.Executable()
	require.NoError(t, err, "Executable()")
	ctx, cancel := context.WithTimeout(context.Background(), engineTestTimeout(20*time.Second))
	defer cancel()

	home := t.TempDir()
	dataDir := filepath.Join(home, "data")
	seedEngineSettings(t, dataDir)
	engine, err := dagu.New(ctx, dagu.Options{HomeDir: home, DataDir: dataDir})
	require.NoError(t, err, "New()")
	defer func() {
		require.NoError(t, engine.Close(context.Background()))
	}()

	run, err := engine.RunYAML(ctx, fmt.Appendf(nil, `
name: embedded-settings
labels: [workspace=ops]
secrets:
  - name: TOKEN
    ref: api/token
steps:
  - name: check
    exec:
      command: %q
      args:
        - -test.run=TestEngineRunProjectSettingsHelper
    env:
      DAGU_ENGINE_SETTINGS_HELPER: project
`, testBinary))
	require.NoError(t, err, "RunYAML()")
	status, err := run.Wait(ctx)
	require.NoError(t, err, "Wait()")
	require.Equal(t, "succeeded", status.Status, "a step read a value from the wrong settings")
}

// An engine refuses a data directory that a Dagu server migrated to
// projects, since a server would not see the runs it records there, and
// names the option that gives it a directory of its own.
func TestEngineRefusesProjectsDataDir(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), engineTestTimeout(20*time.Second))
	defer cancel()

	home := t.TempDir()
	dataDir := filepath.Join(home, "data")
	cfg := &config.Config{}
	cfg.Paths.DataDir = dataDir
	noRuns := migration.StopRuns(func(context.Context) ([]string, []string, error) { return nil, nil, nil })
	require.NoError(t, migration.New(cfg, file.NewServiceRegistry(cfg), noRuns).Run(ctx))

	_, err := dagu.New(ctx, dagu.Options{HomeDir: home, DataDir: dataDir})
	require.ErrorContains(t, err, "Options.DataDir")

	engine, err := dagu.New(ctx, dagu.Options{HomeDir: home, DataDir: filepath.Join(home, "engine")})
	require.NoError(t, err, "New() with a data directory of its own")
	require.NoError(t, engine.Close(context.Background()))
}

// TestEngineRunProjectSettingsHelper is the step of
// TestEngineRunProjectSettings. It fails unless the secret and the profile
// default come from the scope the test names.
func TestEngineRunProjectSettingsHelper(t *testing.T) {
	scope := os.Getenv("DAGU_ENGINE_SETTINGS_HELPER")
	if scope == "" {
		return
	}
	require.Equal(t, scope+"-token", os.Getenv("TOKEN"))
	require.Equal(t, scope, os.Getenv("TIER"))
}

// seedEngineSettings gives the global scope, which is the engine's own, and
// workspace ops the secret api/token and the profile default TIER, each with
// a value that names its scope.
func seedEngineSettings(t *testing.T, dataDir string) {
	t.Helper()
	ctx := context.Background()
	cfg := &config.Config{}
	cfg.Paths.DataDir = dataDir
	backend := file.NewBackend(cfg.Paths)
	secrets := file.NewSecretStore(ctx, cfg, backend.Collection(persis.CollectionSecrets))
	require.NotNil(t, secrets)
	profiles := file.NewProfileStore(ctx, cfg, backend.Collection(persis.CollectionProfiles))
	require.NotNil(t, profiles)
	opsRef, err := profile.WorkspaceInheritedRef("ops")
	require.NoError(t, err)
	for _, layer := range []struct {
		workspace string
		defaults  profile.InheritedRef
		scope     string
	}{
		{workspace: secret.GlobalWorkspace, defaults: profile.GlobalInheritedRef(), scope: "project"},
		{workspace: "ops", defaults: opsRef, scope: "workspace"},
	} {
		sec, err := secret.New(secret.CreateInput{Workspace: layer.workspace, Ref: "api/token", ProviderType: secret.ProviderDaguManaged}, time.Now())
		require.NoError(t, err)
		require.NoError(t, secrets.Create(ctx, sec, &secret.WriteValueInput{Value: layer.scope + "-token"}))
		defaults, err := profile.NewInherited(layer.defaults, profile.InheritedCreateInput{}, time.Now())
		require.NoError(t, err)
		require.NoError(t, defaults.SetVariable("TIER", layer.scope, "test", time.Now()))
		require.NoError(t, profiles.Create(ctx, defaults))
	}
}

func writeDAG(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.TrimSpace(content)+"\n"), 0o600); err != nil {
		t.Fatalf("write DAG: %v", err)
	}
}
