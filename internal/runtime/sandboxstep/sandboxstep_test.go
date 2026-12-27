// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandboxstep

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/builtin/docker"
	"github.com/dagucloud/dagu/v3/internal/sandbox"
	"github.com/dagucloud/dagu/v3/internal/sandbox/client"
	"github.com/dagucloud/dagu/v3/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v3/internal/sandbox/image"
	"github.com/dagucloud/dagu/v3/internal/sandbox/storage"
	"github.com/dagucloud/dagu/v3/internal/tools"
)

// A sandbox without an image keeps none: the defaults of the host give one
// to a sandbox that Dagu makes, and one that exists is used as it is.
// Without exclude, a sandbox has the default of this host, and an empty
// exclude stays empty. An image or a name that resolves to nothing fails.
func TestResolve(t *testing.T) {
	dag := &ir.DAG{Name: "resolve", Env: []string{"EMPTY="}}
	ctx := runtime.NewContext(context.Background(), dag, "run-1", "")
	ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, ir.Step{Name: "build"}))

	sb, err := Resolve(ctx, ir.Sandbox{})
	require.NoError(t, err)
	assert.Empty(t, sb.Image)
	assert.Equal(t, sandbox.DefaultExclude(), sb.Exclude)
	sb, err = Resolve(ctx, ir.Sandbox{Name: "dev", Exclude: []string{}})
	require.NoError(t, err)
	assert.Empty(t, sb.Image)
	assert.Equal(t, []string{}, sb.Exclude)

	_, err = Resolve(ctx, ir.Sandbox{Image: "${EMPTY}"})
	require.EqualError(t, err, `sandbox.image "${EMPTY}" is empty once its references resolve`)
	_, err = Resolve(ctx, ir.Sandbox{Name: "${EMPTY}"})
	require.ErrorContains(t, err, `sandbox.name "${EMPTY}": the sandbox name "" must have 1 to 63`)
}

// The variables of the step come after those of the image, and IS_SANDBOX
// comes after both, since the last entry for a name applies.
func TestCommandEnv(t *testing.T) {
	env := commandEnv(
		[]string{"PATH=/usr/bin", "HOME=/root"},
		map[string]string{"PATH": "/opt/bin", "A": "1", "IS_SANDBOX": "0"},
	)
	assert.Equal(t, []string{"PATH=/usr/bin", "HOME=/root", "A=1", "IS_SANDBOX=0", "PATH=/opt/bin", "IS_SANDBOX=1"}, env)
}

// A command of a sandbox gets the variables of the DAG, but none of the tools
// of the DAG or of the Dagu process, which belong to this host.
func TestStepVariables(t *testing.T) {
	t.Setenv("SANDBOX_TEST_HOST_VAR", "from-the-host")
	dag := &ir.DAG{Name: "variables", Env: []string{"PATH=/dag/bin", "FROM_DAG=dag-value"}}
	ctx := runtime.NewContext(context.Background(), dag, "run-1", "",
		runtime.WithToolEnvs("PATH=/worker/bin", "TOOL_HOME=/worker"))

	got := stepVariables(runtime.NewEnv(ctx, ir.Step{Name: "build"}).Scope)
	assert.Equal(t, "/dag/bin", got["PATH"])
	assert.Equal(t, "dag-value", got["FROM_DAG"])
	assert.NotContains(t, got, "TOOL_HOME")
	assert.NotContains(t, got, "SANDBOX_TEST_HOST_VAR")
}

// The Node.js that Dagu adds for the installer of skills from GitHub runs on
// this host, so a step with such skills does not get its variables in a
// sandbox either.
func TestSkillToolsStayOnHost(t *testing.T) {
	ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "skills", Env: []string{"PATH=/dag/bin"}}, "run-1", "",
		runtime.WithToolEnvs(tools.HarnessSkillEnvPrefix+"PATH=/node/bin", tools.HarnessSkillEnvPrefix+tools.EnvManifest+"=/node/manifest.json"))
	scope := runtime.NewEnv(ctx, ir.Step{
		Name: "agent", InheritsSandbox: true,
		ExecutorConfig: ir.ExecutorConfig{Type: "harness", Config: map[string]any{"skills": []any{
			map[string]any{"source": "owner/repo", "name": "notes"},
		}}},
	}).Scope

	got := stepVariables(scope)
	assert.Equal(t, "/dag/bin", got["PATH"])
	assert.NotContains(t, got, tools.EnvManifest)
	assert.Equal(t, "/node/bin", scope.AllBySource(cmnvalue.EnvSourceTools)["PATH"])
}

// The shared paths come from Dagu. A step, or a .env file that a sandbox
// writes, can set the variables that name them, but not what is shared. The
// files of the attempt's identities are read-only.
func TestSharesOf(t *testing.T) {
	identity, err := runtime.NewIdentityDir()
	require.NoError(t, err)
	t.Cleanup(func() { _ = identity.Remove() })
	attempt := filepath.Join(identity.Path(), "step-1")
	outputDir := filepath.Join(t.TempDir(), "build.0.output")
	env := runtime.Env{
		Context: runtime.Context{RunWorkDir: "/data/work/run-1", RunArtifactDir: "/data/artifacts/run-1"},
		Scope: cmnvalue.NewEnvScope(nil, false).WithEntries(map[string]string{
			runenv.EnvKeyDAGRunArtifactsDir: "/home/user",
			runenv.EnvKeyDAGRunWorkDir:      "/etc",
			runenv.EnvKeyDAGUOutputFile:     "/root/.ssh/output",
		}, cmnvalue.EnvSourceDotEnv),
		WorkingDir: "/repo",
		OutputFile: filepath.Join(outputDir, "output"),
		Identity:   &runtime.StepIdentity{Dir: identity, AttemptDir: attempt, ConfigDir: filepath.Join(identity.ConfigPath(), "step-1")},
	}

	assert.ElementsMatch(t, []client.Share{
		{Path: "/data/artifacts/run-1"}, {Path: "/data/work/run-1"}, {Path: "/repo"}, {Path: outputDir},
		{Path: attempt, ReadOnly: true}, {Path: identity.ConfigPath()},
	}, sharesOf(env))
}

func TestLogin(t *testing.T) {
	const ref = "registry.example.com/team/tool:1"
	login := func(t *testing.T, auth *ir.AuthConfig) (image.Login, error) {
		t.Helper()
		t.Setenv("DOCKER_AUTH_CONFIG", "")
		ctx := context.Background()
		if auth != nil {
			ctx = docker.WithRegistryAuth(ctx, map[string]*ir.AuthConfig{"registry.example.com": auth})
		}
		return loginFor(ctx, ref)
	}

	t.Run("Anonymous", func(t *testing.T) {
		got, err := login(t, nil)
		require.NoError(t, err)
		assert.Equal(t, image.Login{}, got)
	})
	t.Run("Password", func(t *testing.T) {
		got, err := login(t, &ir.AuthConfig{Username: "ci", Password: "secret"})
		require.NoError(t, err)
		assert.Equal(t, image.Login{Username: "ci", Password: "secret"}, got)
	})
	t.Run("Auth", func(t *testing.T) {
		auth := base64.StdEncoding.EncodeToString([]byte("ci:se:cret"))
		got, err := login(t, &ir.AuthConfig{Auth: auth})
		require.NoError(t, err)
		assert.Equal(t, image.Login{Username: "ci", Password: "se:cret"}, got)
	})
	t.Run("DockerAuthConfig", func(t *testing.T) {
		auth := base64.StdEncoding.EncodeToString([]byte("bot:token"))
		t.Setenv("DOCKER_AUTH_CONFIG", fmt.Sprintf(`{"auths":{"registry.example.com":{"auth":%q}}}`, auth))
		got, err := loginFor(context.Background(), ref)
		require.NoError(t, err)
		assert.Equal(t, image.Login{Username: "bot", Password: "token"}, got)
	})
	t.Run("AuthWithoutPassword", func(t *testing.T) {
		_, err := login(t, &ir.AuthConfig{Auth: base64.StdEncoding.EncodeToString([]byte("ci"))})
		require.ErrorContains(t, err, "auth is not a user and a password")
	})
}

// The command by which a person signs a CLI in inside a named sandbox runs
// the CLI there, with the namespace of a sandbox outside the default one. A
// sandbox of a run, which ends with the run, has none.
func TestShellCommand(t *testing.T) {
	assert.Equal(t, "dagu sandbox shell dev -- copilot", (&Sandbox{namespace: storage.Namespace{Name: namespace.DefaultName}, name: "dev"}).shellCommand("copilot"))
	assert.Equal(t, "dagu sandbox shell --namespace ops dev -- gemini", (&Sandbox{namespace: storage.Namespace{Name: "ops"}, name: "dev"}).shellCommand("gemini"))
	assert.Empty(t, (&Sandbox{namespace: storage.Namespace{Name: namespace.DefaultName}}).shellCommand("copilot"))
}

// A run on a worker has its sandbox, and the sign-ins of its CLIs, on the
// host of the worker.
func TestWorker(t *testing.T) {
	assert.Equal(t, "gpu-1", (&Sandbox{run: runtime.Context{WorkerID: "gpu-1"}}).Worker())
	assert.Empty(t, (&Sandbox{run: runtime.Context{WorkerID: "local"}}).Worker())
}

// The sandboxes of a run on this host are in the namespace of the run. Those
// of a run on a worker are in the namespace that the worker gives, which is
// remote when the registry of the worker's host does not hold it, and a run
// on a worker without one has none: the namespace of the worker's own runs,
// the default one, is not that of the run. A registry that cannot be read
// fails the sandbox.
func TestSandboxNamespace(t *testing.T) {
	const id = "0b6f8f53-6f0e-4c34-9d43-8d5b1c1c6b6e"
	ctx := context.Background()
	dag := &ir.DAG{Name: "build"}
	ops := storage.Namespace{ID: id, Name: "ops"}
	onWorker := runtime.NewContext(ctx, dag, "run-1", "", runtime.WithWorkerID("gpu-1"))
	separate := namespaceregistry.New(t.TempDir())
	// The registry of a worker that shares the data directory of the server.
	shared := namespaceregistry.New(t.TempDir())
	_, err := shared.Create(ctx, namespace.CreateInput{ID: id, Name: "ops"})
	require.NoError(t, err)
	brokenDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(brokenDir, "namespaces.json"), []byte("{"), 0o600))
	broken := namespaceregistry.New(brokenDir)
	for name, tc := range map[string]struct {
		ctx  context.Context
		want storage.Namespace
		err  string
	}{
		"this host": {
			ctx:  runtime.NewContext(ctx, dag, "run-1", "", runtime.WithNamespace("ops"), runtime.WithNamespaceID(id)),
			want: ops,
		},
		"namespaces off": {
			ctx:  runtime.NewContext(ctx, dag, "run-1", ""),
			want: storage.Namespace{Name: namespace.DefaultName},
		},
		"worker": {
			ctx:  WithNamespace(onWorker, id, "ops", separate),
			want: storage.Namespace{ID: id, Name: "ops", Remote: true},
		},
		"worker sharing the data directory of the server": {
			ctx:  WithNamespace(onWorker, id, "ops", shared),
			want: ops,
		},
		"worker, default namespace": {
			ctx:  WithNamespace(onWorker, "", "", separate),
			want: storage.Namespace{Name: namespace.DefaultName},
		},
		// As from a coordinator of an older release.
		"worker, namespace without a name": {
			ctx: WithNamespace(onWorker, id, "", separate),
			err: errNoNamespace.Error(),
		},
		"worker without a namespace": {
			ctx: onWorker,
			err: errNoNamespace.Error(),
		},
		"worker whose registry cannot be read": {
			ctx: WithNamespace(onWorker, id, "ops", broken),
			err: "look up namespace ops in the registry of this host: ",
		},
	} {
		got, err := sandboxNamespace(tc.ctx)
		if tc.err != "" {
			require.ErrorContains(t, err, tc.err, name)
			continue
		}
		require.NoError(t, err, name)
		assert.Equal(t, tc.want, got, name)
	}
}

// An error of the sandbox of a run on a worker, here a name that resolves to
// nothing, names the worker, on whose host the commands and the host that
// it names are.
func TestOpenOnWorker(t *testing.T) {
	ctx := config.WithConfig(context.Background(), &config.Config{})
	ctx = runtime.NewContext(ctx, &ir.DAG{Name: "build", Env: []string{"EMPTY="}}, "run-1", "", runtime.WithWorkerID("gpu-1"))
	ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, ir.Step{Name: "test", Sandbox: &ir.Sandbox{Name: "${EMPTY}"}}))

	_, err := Open(ctx, io.Discard, "")
	assert.EqualError(t, err, `on the host of the worker gpu-1: sandbox.name "${EMPTY}": `+sandbox.CheckName("").Error())
}

// The log names each refused destination once, and at most
// runtime.MaxSandboxRefusals of them.
func TestLogRefusal(t *testing.T) {
	var log bytes.Buffer
	s := &Sandbox{log: &log, refused: map[string]bool{}}

	s.logRefusal(guest.Refusal{Host: "169.254.169.254", Port: 80, Reason: sandbox.ErrHostAddress})
	s.logRefusal(guest.Refusal{Host: "169.254.169.254", Port: 80, Reason: sandbox.ErrHostAddress})
	s.logRefusal(guest.Refusal{Host: "2001:db8::1", Port: 443, Reason: sandbox.ErrNotListed})
	assert.Equal(t, "The sandbox refused a connection to 169.254.169.254:80: "+sandbox.ErrHostAddress.Error()+"\n"+
		"The sandbox refused a connection to [2001:db8::1]:443: "+sandbox.ErrNotListed.Error()+"\n", log.String())

	for port := range runtime.MaxSandboxRefusals {
		s.logRefusal(guest.Refusal{Host: "10.0.0.1", Port: port + 1, Reason: sandbox.ErrPrivateAddress})
	}
	assert.Equal(t, runtime.MaxSandboxRefusals, strings.Count(log.String(), "\n"))
}

// The DNS of the sandbox gives a refused host name in lower case, so a secret
// of the run with upper case letters is masked in it whatever its case.
func TestLogRefusalMasksSecrets(t *testing.T) {
	ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "masked"}, "run-1", "",
		runtime.WithSecrets([]string{"DB_HOST=MyDb-Prod"}))
	var log bytes.Buffer
	s := &Sandbox{log: &log, run: runtime.GetDAGContext(ctx), refused: map[string]bool{}}

	s.logRefusal(guest.Refusal{Host: "mydb-prod.database.example.com", Port: 1433, Reason: sandbox.ErrNotListed})
	s.logRefusal(guest.Refusal{Host: "MYDB-PROD.database.example.com", Port: 1433, Reason: sandbox.ErrNotListed})

	assert.Equal(t, "The sandbox refused a connection to *******.database.example.com:1433: "+
		sandbox.ErrNotListed.Error()+"\n", log.String())
}

// A refused destination keeps the entry that allows it only where no secret
// of the run is masked in it or in the entry, since the entry goes into the
// YAML as it is.
func TestMaskRefusal(t *testing.T) {
	ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "masked"}, "run-1", "",
		runtime.WithSecrets([]string{"DB_HOST=MyDb-Prod", "DB_ADDR=db.corp-secret.example:443"}))
	run := runtime.GetDAGContext(ctx)

	for _, tc := range []struct {
		name, dest, entry, wantDest, wantEntry string
	}{
		{"no secret", "api.example.com:443", "api.example.com", "api.example.com:443", "api.example.com"},
		{"secret in the host", "mydb-prod.example.com:443", "mydb-prod.example.com", "*******.example.com:443", ""},
		// The entry leaves out port 443, and with it the end of the secret.
		{"secret with its port", "db.corp-secret.example:443", "db.corp-secret.example", "*******", ""},
		// An entry of host.internal takes only the port, which can be a
		// part of the secret too.
		{"secret that leads to this host", "mydb-prod:5432", "host.internal:5432", "*******:5432", ""},
		{"no entry", "169.254.169.254:80", "", "169.254.169.254:80", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dest, entry := maskRefusal(run, tc.dest, tc.entry)
			assert.Equal(t, tc.wantDest, dest)
			assert.Equal(t, tc.wantEntry, entry)
		})
	}
}
