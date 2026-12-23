// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

// identityToken is longer than what the error of a step quotes of its output.
var identityToken = "header." + strings.Repeat("identity-payload", 100) + ".signature"

type identitySource struct{ target ir.IdentityTarget }

func (s identitySource) Token(context.Context, identity.TokenRequest) (*identity.Token, error) {
	return &identity.Token{Value: identityToken, Lifetime: 15 * time.Minute, ID: "jti", Target: s.target}, nil
}

// nodeRun runs a step as the runner does.
type nodeRun struct {
	executor.Executor
	node *runtime.Node
}

func (r nodeRun) Run(ctx context.Context) error {
	return runtime.NewStepExecutor().Execute(ctx, r.node)
}

// The agent of an agent.run step gets the token file, unlike a secret of the
// run, and a token that it prints is masked in the stream and in the log.
func TestAgentRunIdentity(t *testing.T) {
	target := ir.IdentityTarget{Provider: ir.IdentityProviderOIDC, Audience: "https://api.example.com"}
	step := agentRunStep(ir.AgentRun{Connection: "anthropic-main", Model: "claude-sonnet-4-6", Prompt: "Review."})
	step.Identities = []ir.Identity{{Target: &target}}
	run, err := setUpStep(t, "claude", step, nil, runtime.WithIdentitySource(identitySource{target}))
	require.NoError(t, err)
	node := runtime.NewNode(step, runtime.NodeState{})
	require.NoError(t, node.Prepare(run.ctx, t.TempDir(), "run-1"))
	run.exec = nodeRun{node: node}

	env, done := run.start(t, run.ctx)
	content, err := os.ReadFile(env["DAG_RUN_IDENTITY_TOKEN_FILE"])
	require.NoError(t, err)
	assert.Equal(t, identityToken, string(content))
	run.finish(t, `{"type":"result","subtype":"success","is_error":false,"result":"got `+identityToken+`"}`, "0")
	require.NoError(t, <-done)
	require.NoError(t, node.Teardown())

	for _, path := range []string{node.GetStdout(), node.GetStdout() + ".stream.jsonl"} {
		output, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Contains(t, string(output), "got *******", path)
		assert.NotContains(t, string(output), identityToken, path)
	}
}

// A token that a CLI prints reaches neither the error of its step, which quotes
// the end of the output, nor the prompt that asks for a correction, which is an
// argument of a process.
func TestIdentityCLIOutput(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the fake CLI is a shell script")
	}
	run := func(t *testing.T, script string, schema map[string]any) (dir, stderr string, err error) {
		binary := writeHarnessTestBinary(t, "agent", "#!/bin/sh\n"+script)
		step := ir.Step{
			Name: "ask", OutputSchema: schema,
			ExecutorConfig: ir.ExecutorConfig{Type: "harness", Config: map[string]any{"provider": "agent"}},
			Commands:       []ir.CommandEntry{{CmdWithArgs: "Do the work"}},
		}
		stderr, err = runWithIdentity(t, step, &ir.HarnessDefinition{
			Binary: binary, PromptMode: ir.HarnessPromptModeArg, FlagStyle: ir.HarnessFlagStyleGNULong,
		})
		return filepath.Dir(binary), stderr, err
	}
	t.Run("Failure", func(t *testing.T) {
		_, stderr, err := run(t, `cat "$DAG_RUN_IDENTITY_TOKEN_FILE"; echo " denied"; exit 1`, nil)
		for _, text := range []string{stderr, err.Error()} {
			assert.Contains(t, text, "******* denied")
			assert.NotContains(t, text, "payload")
		}
	})
	const record = `printf '%s\n' "$1" >> "$(dirname "$0")/prompts"; `
	for name, tc := range map[string]struct {
		script string
		// corrected is what the prompt of the correction holds.
		corrected string
	}{
		"CorrectedText": {script: `cat "$DAG_RUN_IDENTITY_TOKEN_FILE"`, corrected: "## Reply\n\n*******"},
		// The error of the check quotes the value that the schema refuses.
		"CorrectedJSON": {script: `printf '{"status":"%s"}' "$(cat "$DAG_RUN_IDENTITY_TOKEN_FILE")"`, corrected: `{"status":"*******"}`},
	} {
		t.Run(name, func(t *testing.T) {
			dir, _, err := run(t, record+tc.script, statusSchema)
			require.Error(t, err)
			prompts, err := os.ReadFile(filepath.Join(dir, "prompts"))
			require.NoError(t, err)
			assert.Contains(t, string(prompts), "The reply below was rejected")
			assert.Contains(t, string(prompts), tc.corrected)
			assert.NotContains(t, string(prompts), "payload")
		})
	}
}

// statusSchema is an output_schema that refuses a token as the status.
var statusSchema = map[string]any{
	"type": "object", "properties": map[string]any{"status": map[string]any{"type": "string", "enum": []any{"ok"}}},
}

// runWithIdentity runs step, whose provider is agent, with an identity, and
// returns its log and its error.
func runWithIdentity(t *testing.T, step ir.Step, agent *ir.HarnessDefinition) (stderr string, err error) {
	t.Helper()
	target := ir.IdentityTarget{Provider: ir.IdentityProviderOIDC, Audience: "https://api.example.com"}
	step.Identities = []ir.Identity{{Target: &target}}
	dag := &ir.DAG{Name: "etl", WorkingDir: t.TempDir(), Steps: []ir.Step{step}, Harnesses: ir.HarnessDefinitions{"agent": agent}}
	ctx := runtime.NewContext(t.Context(), dag, "run-1", "", runtime.WithIdentitySource(identitySource{target}))
	ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))
	node := runtime.NewNode(step, runtime.NodeState{})
	require.NoError(t, node.Prepare(ctx, t.TempDir(), "run-1"))
	err = runtime.NewStepExecutor().Execute(ctx, node)
	require.NoError(t, node.Teardown())
	log, readErr := os.ReadFile(node.GetStderr())
	require.NoError(t, readErr)
	return string(log), err
}

// A reply of an ACP agent of agent.run that holds a token gets no correction,
// as one that holds a secret of the run gets none.
func TestAgentRunACPIdentity(t *testing.T) {
	step := agentRunStepOf("agent", ir.AgentRun{Prompt: "Review."})
	step.OutputSchema = statusSchema
	stderr, err := runWithIdentity(t, step, acpMCPDAG(t, "identity").Harnesses["agent"])
	assert.ErrorContains(t, err, "*******")
	assert.NotContains(t, stderr, "asking for a correction")
}

// The managed host of OpenCode has one environment for every session, so a
// step that needs that host cannot use its identity there.
func TestManagedOpenCodeRefusesIdentity(t *testing.T) {
	exec := &harnessExecutor{prompt: "Do the work", workDir: t.TempDir()}
	ctx := runtime.WithEnv(t.Context(), runtime.Env{Identity: &runtime.StepIdentity{}})
	cfg := providerConfig{}
	cfg.mode.Managed, cfg.mode.Required = true, true
	_, err := exec.runOnce(ctx, cfg)
	require.EqualError(t, err, "harness: managed OpenCode cannot use the identity of a step")
	assert.Equal(t, 1, exec.ExitCode())
}
