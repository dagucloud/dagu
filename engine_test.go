// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagu_test

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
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

// dispatchedCoordinator refuses every dispatch that reaches it.
type dispatchedCoordinator struct {
	coordinatorv1.UnimplementedCoordinatorServiceServer
}

func (dispatchedCoordinator) Dispatch(context.Context, *coordinatorv1.DispatchRequest) (*coordinatorv1.DispatchResponse, error) {
	return nil, status.Error(codes.InvalidArgument, "the dispatch arrived")
}

// An embedded engine reaches a coordinator that requires a credential with the
// configured peer token, or with the one in the data directory they share.
func TestEngineDistributedPeerToken(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), engineTestTimeout(20*time.Second))
	defer cancel()

	dataDir := t.TempDir()
	token, err := coordinator.LoadOrCreatePeerToken(config.PeerTokenFile(dataDir))
	require.NoError(t, err)
	configured := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(configured, "config.yaml"), []byte("peer:\n  token: "+token+"\n"), 0o600))

	server := grpc.NewServer(grpc.ChainUnaryInterceptor(coordinator.NewPeerTokenAuth(token, false, true).UnaryInterceptor()))
	coordinatorv1.RegisterCoordinatorServiceServer(server, dispatchedCoordinator{})
	healthServer := health.NewServer()
	grpc_health_v1.RegisterHealthServer(server, healthServer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()

	for name, tc := range map[string]struct {
		opts dagu.Options
		want string
	}{
		"Configured":    {opts: dagu.Options{HomeDir: configured}, want: "the dispatch arrived"},
		"DataDirectory": {opts: dagu.Options{HomeDir: t.TempDir(), DataDir: dataDir}, want: "the dispatch arrived"},
		"None":          {opts: dagu.Options{HomeDir: t.TempDir()}, want: "the coordinator requires a credential"},
	} {
		t.Run(name, func(t *testing.T) {
			tc.opts.DefaultMode = dagu.ExecutionModeDistributed
			tc.opts.Distributed = &dagu.DistributedOptions{
				Coordinators: []string{listener.Addr().String()},
				TLS:          dagu.TLSOptions{Insecure: true},
			}
			engine, err := dagu.New(ctx, tc.opts)
			require.NoError(t, err, "New()")
			defer func() {
				require.NoError(t, engine.Close(context.Background()))
			}()

			_, err = engine.RunYAML(ctx, []byte(`
name: embedded-distributed
steps:
  - name: hello
    command: echo hello
`))
			require.ErrorContains(t, err, tc.want)
		})
	}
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
	configFile := filepath.Join(home, "config.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte("experimental_workload_identity: true\n"), 0o600))
	engine, err := dagu.New(ctx, dagu.Options{HomeDir: home, ConfigFile: configFile})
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

// An embedded run reads the secret and profile default of the workspace its
// DAG's label names, as in v2. With namespaces on, the engine refuses to
// start, since it would keep runs where a server with namespaces on does not
// read them.
func TestEngineRunNamespaceSettings(t *testing.T) {
	testBinary, err := os.Executable()
	require.NoError(t, err, "Executable()")
	for _, tc := range []struct {
		name         string
		namespacesOn bool
		scope        string
	}{
		{name: "NamespacesOn", namespacesOn: true},
		{name: "NamespacesOff", namespacesOn: false, scope: "workspace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), engineTestTimeout(20*time.Second))
			defer cancel()

			home := t.TempDir()
			dataDir := filepath.Join(home, "data")
			seedEngineSettings(t, dataDir)
			configFile := filepath.Join(home, "config.yaml")
			require.NoError(t, os.WriteFile(configFile, fmt.Appendf(nil, "experimental_namespaces: %t\n", tc.namespacesOn), 0o600))

			engine, err := dagu.New(ctx, dagu.Options{HomeDir: home, ConfigFile: configFile, DataDir: dataDir})
			if tc.namespacesOn {
				require.ErrorContains(t, err, "does not support namespaces")
				return
			}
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
      DAGU_ENGINE_SETTINGS_HELPER: %q
`, testBinary, tc.scope))
			require.NoError(t, err, "RunYAML()")
			status, err := run.Wait(ctx)
			require.NoError(t, err, "Wait()")
			require.Equal(t, "succeeded", status.Status, "a step read a value from the wrong settings")
		})
	}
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

// seedEngineSettings gives the global scope, which is the default
// namespace's with namespaces on, and workspace ops the secret api/token
// and the profile default TIER, each with a value that names its scope.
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
