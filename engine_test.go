// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagu_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/connection"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/persis/file/migration"
	"github.com/dagucloud/dagu/v3/internal/profile"
	"github.com/dagucloud/dagu/v3/internal/secret"
	"github.com/dagucloud/dagu/v3/internal/service/coordinator"
	"github.com/dagucloud/dagu/v3/internal/spec"
	coordinatorv1 "github.com/dagucloud/dagu/v3/proto/coordinator/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

func engineTestTimeout(timeout time.Duration) time.Duration {
	if runtime.GOOS == "windows" {
		return timeout * 3
	}
	return timeout
}

// engineRunFileParam is the param value that TestEngineRunFile gives its run.
const engineRunFileParam = `a b="c"`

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

	run, err := engine.RunFile(ctx, dagFile, dagu.WithParams(map[string]string{"FOO": engineRunFileParam}))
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
	require.Equal(t, engineRunFileParam, os.Getenv("FOO"))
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

// dispatchedCoordinator refuses every dispatch that reaches it, for good, and
// keeps its task.
type dispatchedCoordinator struct {
	coordinatorv1.UnimplementedCoordinatorServiceServer
	task *coordinatorv1.Task
}

func (c *dispatchedCoordinator) Dispatch(_ context.Context, req *coordinatorv1.DispatchRequest) (*coordinatorv1.DispatchResponse, error) {
	c.task = req.GetTask()
	return nil, status.Error(codes.FailedPrecondition, "the dispatch arrived")
}

// newDispatchingEngine returns an engine with home as its home directory and
// selector as its worker selector that dispatches its runs to the returned
// coordinator.
func newDispatchingEngine(t *testing.T, home string, selector map[string]string, opts ...grpc.ServerOption) (*dagu.Engine, *dispatchedCoordinator) {
	t.Helper()

	service := &dispatchedCoordinator{}
	server := grpc.NewServer(opts...)
	coordinatorv1.RegisterCoordinatorServiceServer(server, service)
	grpc_health_v1.RegisterHealthServer(server, health.NewServer())
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	engine, err := dagu.New(context.Background(), dagu.Options{
		HomeDir:     home,
		DefaultMode: dagu.ExecutionModeDistributed,
		Distributed: &dagu.DistributedOptions{
			Coordinators:   []string{listener.Addr().String()},
			TLS:            dagu.TLSOptions{Insecure: true},
			WorkerSelector: selector,
		},
	})
	require.NoError(t, err, "New()")
	t.Cleanup(func() { require.NoError(t, engine.Close(context.Background())) })
	return engine, service
}

// A worker that loads the dispatched definition gets the params that the run was
// given, however the caller wrote them, and computes the others itself.
func TestEngineDistributedParams(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), engineTestTimeout(20*time.Second))
	defer cancel()

	home := t.TempDir()
	definition := []byte(`
name: embedded-params
params:
  - name: DIR
    default: /srv
  - name: QUERY
    default: none
  - name: LIMIT
    type: integer
    default: 10
steps:
  - run: echo
`)
	file := filepath.Join(home, "embedded-params.yaml")
	require.NoError(t, os.WriteFile(file, definition, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(home, "base.yaml"), []byte("params:\n  - REGION: eu\n"), 0o600))
	engine, received := newDispatchingEngine(t, home, nil)

	for name, tc := range map[string]struct {
		opts       []dagu.RunOption
		want       []string
		wantJSON   string
		wantParams string
	}{
		"None": {
			want: []string{"REGION=eu", "DIR=/srv", "QUERY=none", "LIMIT=10"},
		},
		"Map": {
			opts:       []dagu.RunOption{dagu.WithParams(map[string]string{"DIR": "/tmp/a b", "QUERY": `a=b "c"`})},
			want:       []string{"REGION=eu", "DIR=/tmp/a b", `QUERY=a=b "c"`, "LIMIT=10"},
			wantParams: `DIR="/tmp/a b" QUERY="a=b \"c\""`,
		},
		"List": {
			opts:       []dagu.RunOption{dagu.WithParamsList([]string{`DIR="/tmp/a b"`, `QUERY="a=b \"c\""`})},
			want:       []string{"REGION=eu", "DIR=/tmp/a b", `QUERY=a=b "c"`, "LIMIT=10"},
			wantParams: `DIR="/tmp/a b" QUERY="a=b \"c\""`,
		},
		"JSON": {
			opts:       []dagu.RunOption{dagu.WithParamsList([]string{`{"DIR": "/tmp/a b", "LIMIT": 5}`})},
			want:       []string{"REGION=eu", "DIR=/tmp/a b", "QUERY=none", "LIMIT=5"},
			wantJSON:   `{"DIR": "/tmp/a b", "LIMIT": 5}`,
			wantParams: `{"DIR": "/tmp/a b", "LIMIT": 5}`,
		},
		"JSONAndEntry": {
			opts:       []dagu.RunOption{dagu.WithParamsList([]string{`{"DIR": "/tmp/a b"}`, "LIMIT=5"})},
			want:       []string{"REGION=eu", "DIR=/tmp/a b", "QUERY=none", "LIMIT=5"},
			wantParams: `DIR="/tmp/a b" LIMIT="5"`,
		},
	} {
		for source, run := range map[string]func() (*dagu.Run, error){
			"File": func() (*dagu.Run, error) { return engine.RunFile(ctx, file, tc.opts...) },
			"YAML": func() (*dagu.Run, error) { return engine.RunYAML(ctx, definition, tc.opts...) },
		} {
			t.Run(name+"/"+source, func(t *testing.T) {
				_, err := run()
				require.ErrorContains(t, err, "the dispatch arrived")
				require.Equal(t, tc.wantParams, received.task.Params)

				dag, err := spec.LoadYAML(ctx, []byte(received.task.Definition),
					spec.WithParams(received.task.Params), spec.WithBaseConfigContent([]byte(received.task.BaseConfig)))
				require.NoError(t, err)
				require.Equal(t, tc.want, dag.Params)
				if tc.wantJSON != "" {
					require.Equal(t, tc.wantJSON, dag.ParamsJSON)
				}
			})
		}
	}
}

// A distributed run goes to the workers that its own option names, else to those
// of the engine's option, else to those of the DAG.
func TestEngineDistributedWorkerSelector(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), engineTestTimeout(20*time.Second))
	defer cancel()

	const unrestricted = `
steps:
  - run: echo
`
	const restricted = `
params:
  - POOL: cpu
worker_selector:
  pool: ${params.POOL}
` + unrestricted
	engineSelector := map[string]string{"pool": "engine"}
	runSelector := dagu.WithWorkerSelector(map[string]string{"pool": "run"})

	for name, tc := range map[string]struct {
		definition string
		engine     map[string]string
		opts       []dagu.RunOption
		want       map[string]string
	}{
		"None":                 {definition: unrestricted},
		"DAG":                  {definition: restricted, want: map[string]string{"pool": "cpu"}},
		"DAGWithParams":        {definition: restricted, opts: []dagu.RunOption{dagu.WithParams(map[string]string{"POOL": "gpu"})}, want: map[string]string{"pool": "gpu"}},
		"EngineOverDAG":        {definition: restricted, engine: engineSelector, want: engineSelector},
		"RunOverDAG":           {definition: restricted, opts: []dagu.RunOption{runSelector}, want: map[string]string{"pool": "run"}},
		"RunOverEngine":        {definition: restricted, engine: engineSelector, opts: []dagu.RunOption{runSelector}, want: map[string]string{"pool": "run"}},
		"EmptyReplacesNothing": {definition: restricted, engine: map[string]string{}, opts: []dagu.RunOption{dagu.WithWorkerSelector(map[string]string{})}, want: map[string]string{"pool": "cpu"}},
		"EngineWithoutDAG":     {definition: unrestricted, engine: engineSelector, want: engineSelector},
	} {
		t.Run(name, func(t *testing.T) {
			engine, received := newDispatchingEngine(t, t.TempDir(), tc.engine)
			_, err := engine.RunYAML(ctx, []byte("name: embedded-selector\n"+tc.definition), tc.opts...)
			require.ErrorContains(t, err, "the dispatch arrived")
			require.Equal(t, tc.want, received.task.WorkerSelector)
		})
	}
}

// An embedded engine with peer.token reaches a coordinator that requires it.
func TestEngineDistributedPeerToken(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), engineTestTimeout(20*time.Second))
	defer cancel()

	const token = "configured"
	homeDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(homeDir, "config.yaml"), []byte("peer:\n  token: "+token+"\n"), 0o600))
	engine, _ := newDispatchingEngine(t, homeDir, nil,
		grpc.ChainUnaryInterceptor(coordinator.NewPeerTokenAuth(token, true, true).UnaryInterceptor()))

	_, err := engine.RunYAML(ctx, []byte(`
name: embedded-distributed
steps:
  - name: hello
    command: echo hello
`))
	require.ErrorContains(t, err, "the dispatch arrived")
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

// An embedded run signs its own identity tokens, so it checks that it can
// before its first step.
func TestEngineRunChecksIdentities(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), engineTestTimeout(20*time.Second))
	defer cancel()

	home := t.TempDir()
	engine, err := dagu.New(ctx, dagu.Options{HomeDir: home})
	require.NoError(t, err, "New()")
	defer func() {
		require.NoError(t, engine.Close(context.Background()))
	}()

	marker := filepath.Join(home, "executed.txt")
	run, err := engine.RunYAML(ctx, fmt.Appendf(nil, `
name: embedded-identity
steps:
  - action: file.write
    with: {path: %q, content: executed}
  - run: echo ok
    identity: {oidc: inventory}
`, marker))
	require.NoError(t, err, "RunYAML()")
	_, err = run.Wait(ctx)
	require.ErrorContains(t, err, "not connected to Dagu Cloud", "Wait()")
	require.NoFileExists(t, marker)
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
		Namespace: namespace.DefaultName, Name: name, Provider: connection.ProviderGoogle, App: app.ID,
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
		Namespace: namespace.DefaultName, Name: "llm", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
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
// settings, as a run of a namespace does, never those of the workspace its
// DAG's label names.
func TestEngineRunNamespaceSettings(t *testing.T) {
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
        - -test.run=TestEngineRunNamespaceSettingsHelper
    env:
      DAGU_ENGINE_SETTINGS_HELPER: namespace
`, testBinary))
	require.NoError(t, err, "RunYAML()")
	status, err := run.Wait(ctx)
	require.NoError(t, err, "Wait()")
	require.Equal(t, "succeeded", status.Status, "a step read a value from the wrong settings")
}

// An engine refuses a data directory that a Dagu server migrated to
// namespaces, since a server would not see the runs it records there, and
// names the option that gives it a directory of its own.
func TestEngineRefusesNamespacesDataDir(t *testing.T) {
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

// An engine uses a data directory that dagu migrate undo gave back to v2,
// whose runs are where the engine keeps them, and refuses one while the
// undo runs.
func TestEngineUsesReturnedDataDir(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), engineTestTimeout(20*time.Second))
	defer cancel()

	home := t.TempDir()
	dataDir := filepath.Join(home, "data")
	status := filepath.Join(dataDir, "migration", "status.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(status), 0o750))
	require.NoError(t, os.WriteFile(status, []byte(`{"phase": "undoing"}`), 0o600))

	_, err := dagu.New(ctx, dagu.Options{HomeDir: home, DataDir: dataDir})
	require.ErrorContains(t, err, "To finish going back, run: dagu migrate undo")

	require.NoError(t, os.WriteFile(status, []byte(`{"phase": "undone"}`), 0o600))
	engine, err := dagu.New(ctx, dagu.Options{HomeDir: home, DataDir: dataDir})
	require.NoError(t, err, "New() on data that went back to v2")
	require.NoError(t, engine.Close(context.Background()))
}

// TestEngineRunNamespaceSettingsHelper is the step of
// TestEngineRunNamespaceSettings. It fails unless the secret and the profile
// default come from the scope the test names.
func TestEngineRunNamespaceSettingsHelper(t *testing.T) {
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
		{workspace: secret.GlobalWorkspace, defaults: profile.GlobalInheritedRef(), scope: "namespace"},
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
