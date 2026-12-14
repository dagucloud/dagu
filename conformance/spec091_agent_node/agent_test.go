// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package spec091_agent_node holds black-box conformance tests for the
// action agent.run of Spec 091.
package spec091_agent_node_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
)

// fakeCLI builds the fake CLI name from the files sources of testdata, once
// for every test.
func fakeCLI(name string, sources ...string) func() ([]byte, error) {
	return sync.OnceValues(func() ([]byte, error) {
		dir, err := os.MkdirTemp("", "spec091-"+name+"-")
		if err != nil {
			return nil, err
		}
		defer func() { _ = fileutil.RemoveAll(dir) }()
		path := filepath.Join(dir, name)
		args := []string{"build", "-o", path}
		for _, source := range sources {
			args = append(args, "testdata/"+source)
		}
		output, err := exec.Command("go", args...).CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("build the fake %s: %w\n%s", name, err, output)
		}
		return fileutil.ReadFile(path)
	})
}

// skipCodexLaunch skips a case that starts the codex CLI on Windows, where
// this version refuses a codex step before its CLI starts (Spec 091
// §Status). TestCodexRefusedOnWindows covers the refusal there.
func skipCodexLaunch(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip(`this version does not run the provider "codex" on Windows`)
	}
}

// fakeCLIs are the fake CLIs of the agent providers, each with the MCP client
// of the tool bridge that every fake shares.
var fakeCLIs = map[string]func() ([]byte, error){
	"claude": fakeCLI("claude", "claude.go", "bridge_client.go"),
	"codex":  fakeCLI("codex", "codex.go", "bridge_client.go"),
}

// project is a project with the fake claude and codex first in the PATH of
// dagu, and in workspace ops of its own home the model connections
// anthropic-main, which serves anthropic-messages, and openai-main, which
// serves openai-responses. The model API of the connections is a stub that
// fails the test when called: the fake CLIs never call it.
type project struct {
	t    *testing.T
	dagu *harness.Runner
	home string
	env  []string
}

func newProject(t *testing.T) *project {
	t.Helper()
	return newProjectOn(t, "127.0.0.1")
}

// newProjectOn is newProject with the stub of the model API on the address
// host. A run on a worker needs one that is not local to the coordinator.
func newProjectOn(t *testing.T, host string) *project {
	t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	require.NoError(t, err)
	stub := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the model API got %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	_ = stub.Listener.Close()
	stub.Listener = listener
	stub.Start()
	t.Cleanup(stub.Close)

	ctx := context.Background()
	home := t.TempDir()
	cfg := &config.Config{Paths: config.PathsConfig{DataDir: filepath.Join(home, "data")}}
	store, err := file.NewServerStores(cfg).ConnectionStore()
	require.NoError(t, err)
	for name, endpoint := range map[string]connection.Protocol{
		"anthropic-main": connection.ProtocolAnthropicMessages,
		"openai-main":    connection.ProtocolOpenAIResponses,
	} {
		auth := connection.AuthXAPIKey
		if endpoint == connection.ProtocolOpenAIResponses {
			auth = connection.AuthBearer
		}
		endpoints := map[connection.Protocol]connection.ModelEndpoint{endpoint: {BaseURL: stub.URL, Auth: auth}}
		conn, err := store.Create(ctx, &connection.Connection{
			Workspace: "ops", Name: name, Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
			Model: &connection.ModelSettings{Preset: "custom", Protocols: connection.ModelProtocols(endpoints)},
		})
		require.NoError(t, err)
		_, err = store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
			st.Status = connection.TokenStatusConnected
			st.ModelCredential = &connection.ModelCredential{Key: "sk-ant-conformance-agent-key", Endpoints: endpoints}
			return nil
		})
		require.NoError(t, err)
	}

	dagu := harness.NewRunner(t)
	require.NoError(t, os.MkdirAll(dagu.ProjectPath("bin"), 0o750))
	for name, build := range fakeCLIs {
		data, err := build()
		require.NoError(t, err)
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		require.NoError(t, os.WriteFile(dagu.ProjectPath(filepath.Join("bin", name)), data, 0o755)) //nolint:gosec // the fake CLI runs
	}
	return &project{t: t, dagu: dagu, home: home, env: []string{
		"DAGU_HOME=" + home, "DAGU_DATA_DIR=" + cfg.Paths.DataDir, "DAGU_EXPERIMENTAL_CONNECTIONS=true",
		// The skills directory is the folder skills of the DAGs directory.
		"DAGU_DAGS_DIR=" + dagu.ProjectPath("."),
		"PATH=" + dagu.ProjectPath("bin") + string(os.PathListSeparator) + os.Getenv("PATH"),
	}}
}

// start runs dagu start on fixture with params.
func (p *project) start(fixture string, params ...string) *harness.Result {
	p.t.Helper()
	args := []string{"start", fixture}
	if len(params) > 0 {
		args = append(append(args, "--"), params...)
	}
	return p.dagu.RunWithEnv(p.env, args...)
}

// attempts returns the number of runs of the fake CLIs.
func (p *project) attempts() int {
	p.t.Helper()
	data, err := fileutil.ReadFile(p.dagu.ProjectPath("calls.txt"))
	if errors.Is(err, fs.ErrNotExist) {
		return 0
	}
	require.NoError(p.t, err)
	return strings.Count(string(data), "\n")
}

// argv returns the arguments of attempt n of the fake CLI.
func (p *project) argv(n int) []string {
	p.t.Helper()
	var args []string
	require.NoError(p.t, json.Unmarshal([]byte(p.file(fmt.Sprintf("argv.%d.json", n))), &args))
	return args
}

// file returns the text of a file of the project.
func (p *project) file(name string) string {
	p.t.Helper()
	data, err := fileutil.ReadFile(p.dagu.ProjectPath(name))
	require.NoError(p.t, err)
	return string(data)
}

// flagValue returns the argument after flag in args.
func flagValue(t *testing.T, args []string, flag string) string {
	t.Helper()
	for i, arg := range args {
		if arg == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	t.Fatalf("no flag %s in %q", flag, args)
	return ""
}

// toolFlags returns the tool flags of args: from --tools up to the MCP
// flags.
func toolFlags(t *testing.T, args []string) []string {
	t.Helper()
	from, to := slices.Index(args, "--tools"), slices.Index(args, "--strict-mcp-config")
	require.True(t, from >= 0 && to > from, "the tool flags in %q", args)
	return args[from:to]
}

// node returns the saved node of step in the run of the DAG dag.
func (p *project) node(dag, step string) *ir.Node {
	p.t.Helper()
	var found *ir.Node
	require.NoError(p.t, filepath.WalkDir(filepath.Join(p.home, "data"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != filedagrun.JSONLStatusFile {
			return err
		}
		status, err := filedagrun.ParseStatusFile(path)
		if err != nil || status.Name != dag {
			return err
		}
		for _, node := range status.Nodes {
			if node.Step.Name == step {
				found = node
			}
		}
		return nil
	}))
	require.NotNil(p.t, found, "the saved node of %s in %s", step, dag)
	return found
}

// stream returns the stream file of node, next to its stdout log.
func (p *project) stream(node *ir.Node) string {
	p.t.Helper()
	data, err := fileutil.ReadFile(node.Stdout + ".stream.jsonl")
	require.NoError(p.t, err)
	return string(data)
}

// expectNotInFiles fails when a file of the project or of the home holds
// text.
func (p *project) expectNotInFiles(text string) {
	p.t.Helper()
	require.NotEmpty(p.t, text)
	expectNotInDirs(p.t, text, p.home, p.dagu.ProjectPath("."))
}

// expectNotInDirs fails when a file under one of dirs holds text.
func expectNotInDirs(t *testing.T, text string, dirs ...string) {
	t.Helper()
	for _, dir := range dirs {
		eachFile(t, dir, func(path, data string) {
			require.NotContains(t, data, text, path)
		})
	}
}

// eachFile calls visit with each file under dir and its text. It passes over
// a file that a running service removes during the walk, and lock files,
// which Windows does not let others read while a service holds the lock.
func eachFile(t *testing.T, dir string, visit func(path, text string)) {
	t.Helper()
	require.NoError(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || d.IsDir() || strings.HasSuffix(path, ".flock") {
			return err
		}
		data, err := fileutil.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		require.NoError(t, err)
		visit(path, string(data))
		return nil
	}))
}
