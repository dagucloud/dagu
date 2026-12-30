// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"

	"github.com/dagucloud/dagu/v3/internal/executor/registry"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	_ "github.com/dagucloud/dagu/v3/internal/runtime/builtin/outputs"
	runtimeexec "github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/dagucloud/dagu/v3/internal/runtime/stepmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type declaredOutputExecutor struct {
	run    func(context.Context, *declaredOutputExecutor) error
	kept   bool
	stdout io.Writer
	stderr io.Writer
}

func (e *declaredOutputExecutor) SetStdout(out io.Writer) { e.stdout = out }
func (e *declaredOutputExecutor) SetStderr(out io.Writer) { e.stderr = out }
func (e *declaredOutputExecutor) Kill(os.Signal) error    { return nil }
func (e *declaredOutputExecutor) KeptTurnFailure(err error) error {
	if !e.kept {
		return err
	}
	return runtimeexec.ChatWaits(runtimeexec.Unsettled(err))
}
func (e *declaredOutputExecutor) Run(ctx context.Context) error {
	if e.run == nil {
		return nil
	}
	return e.run(ctx, e)
}

func TestStepExecutorPublishesDeclaredStepOutputs(t *testing.T) {
	executorType := registerDeclaredOutputExecutor(t, func(ctx context.Context, _ *declaredOutputExecutor) error {
		path := outputFilePathFromContext(t, ctx)
		return os.WriteFile(
			path,
			[]byte("image_tag=v1.2.3\nmetadata<<JSON\n{\"image\":\"api\",\"tag\":\"v1.2.3\"}\nJSON\n"),
			0o600,
		)
	})

	node := newDeclaredOutputNode(t, executorType, []ir.StepOutputDeclaration{
		{Name: "image_tag", Type: ir.StepDeclaredOutputTypeString},
		{Name: "metadata", Type: ir.StepDeclaredOutputTypeJSON},
	})
	ctx := runtime.NewContext(context.Background(), &ir.DAG{}, "run-1", "dag.log")

	require.NoError(t, runtime.NewStepExecutor().Execute(ctx, node))
	state := node.State()
	require.NotNil(t, state.StepOutputsValue)
	require.JSONEq(t, `{"image_tag":"v1.2.3","metadata":"{\"image\":\"api\",\"tag\":\"v1.2.3\"}"}`, *state.StepOutputsValue)
	require.Nil(t, state.OutputsValue)

	info := node.StepInfo()
	require.NotNil(t, info.Outputs)
	require.JSONEq(t, *state.StepOutputsValue, *info.Outputs)
}

// The program of the step gets the executor's path for the output file. The
// fields of output still read the file on the host.
func TestStepExecutorProgramOutputFile(t *testing.T) {
	const programPath = "/in-container/output"
	executorType := registerOutputExecutor(t, registry.ExecutorCapabilities{
		OutputFilePath: func(context.Context, ir.Step) string { return programPath },
	}, func(ctx context.Context, _ *declaredOutputExecutor) error {
		env := runtime.GetEnv(ctx)
		assert.Equal(t, programPath, outputFilePathFromContext(t, ctx))
		assert.Equal(t, programPath, env.ProgramOutputFile)
		return os.WriteFile(env.OutputFile, []byte("image_tag=v1.2.3\n"), 0o600)
	})

	node := runtime.NewNode(ir.Step{
		Name:           "publish",
		ID:             "publish",
		ExecutorConfig: ir.ExecutorConfig{Type: executorType},
		Outputs:        []ir.StepOutputDeclaration{{Name: "image_tag", Type: ir.StepDeclaredOutputTypeString}},
		StructuredOutput: map[string]ir.StepOutputEntry{
			"records": {From: ir.StepOutputSourceFile, Path: "${context.paths.step_output_file}"},
		},
	}, runtime.NodeState{Stdout: filepath.Join(t.TempDir(), "publish.out")})
	ctx := runtime.NewContext(context.Background(), &ir.DAG{}, "run-1", "dag.log")

	require.NoError(t, runtime.NewStepExecutor().Execute(ctx, node))
	info := node.StepInfo()
	require.NotNil(t, info.Outputs)
	require.JSONEq(t, `{"image_tag":"v1.2.3","records":"image_tag=v1.2.3"}`, *info.Outputs)
}

func TestStepExecutorAllowsStringOutputValueContainingHeredocMarker(t *testing.T) {
	executorType := registerDeclaredOutputExecutor(t, func(ctx context.Context, _ *declaredOutputExecutor) error {
		return os.WriteFile(outputFilePathFromContext(t, ctx), []byte("token=prefix<<suffix\n"), 0o600)
	})

	node := newDeclaredOutputNode(t, executorType, []ir.StepOutputDeclaration{
		{Name: "token", Type: ir.StepDeclaredOutputTypeString},
	})
	ctx := runtime.NewContext(context.Background(), &ir.DAG{}, "run-1", "dag.log")

	require.NoError(t, runtime.NewStepExecutor().Execute(ctx, node))
	state := node.State()
	require.NotNil(t, state.StepOutputsValue)
	require.JSONEq(t, `{"token":"prefix<<suffix"}`, *state.StepOutputsValue)
}

func TestStepExecutorRemovesStepOutputFileAfterSuccessfulAttempt(t *testing.T) {
	executorType := registerDeclaredOutputExecutor(t, func(ctx context.Context, _ *declaredOutputExecutor) error {
		return os.WriteFile(outputFilePathFromContext(t, ctx), []byte("image_tag=v1.2.3\n"), 0o600)
	})

	node := newDeclaredOutputNode(t, executorType, []ir.StepOutputDeclaration{
		{Name: "image_tag", Type: ir.StepDeclaredOutputTypeString},
	})
	ctx := runtime.NewContext(context.Background(), &ir.DAG{}, "run-1", "dag.log")
	var outputPath string

	require.NoError(t, runtime.NewStepExecutor().Execute(ctx, node, func() {
		outputPath = node.State().StepOutputFile
		require.NotEmpty(t, outputPath)
		_, err := os.Stat(outputPath)
		require.NoError(t, err)
	}))

	require.NotEmpty(t, outputPath)
	_, err := os.Stat(outputPath)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.Empty(t, node.State().StepOutputFile)
	require.NotNil(t, node.State().StepOutputsValue)
}

func TestStepExecutorRemovesStepOutputFileAfterSetupFailure(t *testing.T) {
	var outputPath string
	executorType := "test-declared-step-output-setup-failure-" + t.Name()
	runtimeexec.RegisterExecutor(executorType, func(ctx context.Context, _ ir.Step) (runtimeexec.Executor, error) {
		outputPath = outputFilePathFromContext(t, ctx)
		require.NotEmpty(t, outputPath)
		_, err := os.Stat(outputPath)
		require.NoError(t, err)
		return nil, errors.New("executor factory failed")
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })

	node := newDeclaredOutputNode(t, executorType, nil)
	ctx := runtime.NewContext(context.Background(), &ir.DAG{}, "run-1", "dag.log")

	err := runtime.NewStepExecutor().Execute(ctx, node)
	require.Error(t, err)
	require.Contains(t, err.Error(), "executor factory failed")
	require.NotEmpty(t, outputPath)
	_, statErr := os.Stat(outputPath)
	require.ErrorIs(t, statErr, os.ErrNotExist)
	require.Empty(t, node.State().StepOutputFile)
}

// A sandbox shares folders, so the output file of a sandboxed step is alone in
// a folder, which goes with the attempt.
func TestSandboxedStepOutputFolder(t *testing.T) {
	var outputPath string
	executorType := registerOutputExecutor(t, registry.ExecutorCapabilities{Sandbox: true}, func(ctx context.Context, _ *declaredOutputExecutor) error {
		outputPath = outputFilePathFromContext(t, ctx)
		entries, err := os.ReadDir(filepath.Dir(outputPath))
		require.NoError(t, err)
		require.Len(t, entries, 1)
		require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(outputPath), "extra"), nil, 0o600))
		return os.WriteFile(outputPath, []byte("image_tag=v1.2.3\n"), 0o600)
	})
	node := newSandboxedOutputNode(t, executorType)
	ctx := runtime.NewContext(context.Background(), &ir.DAG{}, "run-1", "dag.log")

	require.NoError(t, runtime.NewStepExecutor().Execute(ctx, node))
	require.NotNil(t, node.State().StepOutputsValue)
	require.JSONEq(t, `{"image_tag":"v1.2.3"}`, *node.State().StepOutputsValue)
	_, err := os.Stat(filepath.Dir(outputPath))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestStepInfoFallsBackToLegacyOutputsValue(t *testing.T) {
	legacyOutputs := `{"messageId":"msg-123","worker":"legacy-worker"}`
	node := runtime.NewNode(ir.Step{Name: "call_action", ID: "call_action"}, runtime.NodeState{
		OutputsValue: &legacyOutputs,
	})

	info := node.StepInfo()
	require.NotNil(t, info.Outputs)
	require.JSONEq(t, legacyOutputs, *info.Outputs)
}

func TestStepExecutorDoesNotReadStdoutAsDeclaredStepOutput(t *testing.T) {
	executorType := registerDeclaredOutputExecutor(t, func(_ context.Context, e *declaredOutputExecutor) error {
		_, err := fmt.Fprintln(e.stdout, "image_tag=v1.2.3")
		return err
	})

	node := newDeclaredOutputNode(t, executorType, []ir.StepOutputDeclaration{
		{Name: "image_tag", Type: ir.StepDeclaredOutputTypeString},
	})
	ctx := runtime.NewContext(context.Background(), &ir.DAG{}, "run-1", "dag.log")

	err := runtime.NewStepExecutor().Execute(ctx, node)
	require.Error(t, err)
	require.Contains(t, err.Error(), `declared step output "image_tag" was not emitted`)
	require.Nil(t, node.State().StepOutputsValue)
}

func TestStepExecutorFailsOnUndeclaredStepOutputWrite(t *testing.T) {
	executorType := registerDeclaredOutputExecutor(t, func(ctx context.Context, _ *declaredOutputExecutor) error {
		return os.WriteFile(outputFilePathFromContext(t, ctx), []byte("image_tag=v1\nunexpected=value\n"), 0o600)
	})

	node := newDeclaredOutputNode(t, executorType, []ir.StepOutputDeclaration{
		{Name: "image_tag", Type: ir.StepDeclaredOutputTypeString},
	})
	ctx := runtime.NewContext(context.Background(), &ir.DAG{}, "run-1", "dag.log")

	err := runtime.NewStepExecutor().Execute(ctx, node)
	require.Error(t, err)
	require.Contains(t, err.Error(), `undeclared step output "unexpected"`)
	require.Nil(t, node.State().StepOutputsValue)
}

// The output file holds records or one JSON object. A step without outputs
// publishes every name that it writes, and a member of a JSON object keeps its
// JSON value. A declared output gets its text in both formats. An error never
// shows a value.
func TestStepExecutorParsesOutputFile(t *testing.T) {
	declared := []ir.StepOutputDeclaration{
		{Name: "tag", Type: ir.StepDeclaredOutputTypeString},
		{Name: "count", Type: ir.StepDeclaredOutputTypeString},
		{Name: "meta", Type: ir.StepDeclaredOutputTypeJSON},
		{Name: "note", Type: ir.StepDeclaredOutputTypeString},
	}
	for _, tc := range []struct {
		name      string
		outputs   []ir.StepOutputDeclaration
		file      string
		want      string
		wantError string
	}{
		{
			name: "undeclared records",
			file: "tag=v1\nnote<<EOF\na\nb\nEOF\n",
			want: `{"tag":"v1","note":"a\nb"}`,
		},
		{
			name: "undeclared JSON object",
			file: "{\n  \"tag\": \"v1\",\n  \"count\": 3,\n  \"meta\": {\"ok\": [true, null]}\n}\n",
			want: `{"tag":"v1","count":3,"meta":{"ok":[true,null]}}`,
		},
		{
			name:    "declared JSON object",
			outputs: declared,
			file:    `{"tag":"v1","count":3,"meta":{"ok": "yes"},"note":null}`,
			want:    `{"tag":"v1","count":"3","meta":"{\"ok\":\"yes\"}","note":"null"}`,
		},
		{
			name:      "duplicate key",
			file:      `{"tag":"secret","tag":"secret"}`,
			wantError: `duplicate step output "tag"`,
		},
		{
			name:      "undeclared key",
			outputs:   declared,
			file:      `{"tag":"v1","count":"3","meta":{},"extra":"secret"}`,
			wantError: `undeclared step output "extra"`,
		},
		{
			name:      "invalid JSON",
			file:      `{"tag":"secret"`,
			wantError: "step output file starts with { but is not a valid JSON object",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			executorType := registerDeclaredOutputExecutor(t, func(ctx context.Context, _ *declaredOutputExecutor) error {
				return os.WriteFile(outputFilePathFromContext(t, ctx), []byte(tc.file), 0o600)
			})
			node := newDeclaredOutputNode(t, executorType, tc.outputs)
			ctx := runtime.NewContext(context.Background(), &ir.DAG{}, "run-1", "dag.log")

			err := runtime.NewStepExecutor().Execute(ctx, node)
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				require.NotContains(t, err.Error(), "secret")
				require.Nil(t, node.State().StepOutputsValue)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, node.State().StepOutputsValue)
			require.JSONEq(t, tc.want, *node.State().StepOutputsValue)
		})
	}
}

// toolCallsExecutor publishes tool_calls itself, as agent.run does.
type toolCallsExecutor struct {
	declaredOutputExecutor
}

func (e *toolCallsExecutor) GetOutputs() map[string]any {
	return map[string]any{ir.AgentToolCallsOutput: []any{"read"}}
}

func (e *toolCallsExecutor) PublishesDeclaredOutputs() bool { return true }

// A step publishes both what its executor reports and what its program writes
// to the output file. The executor keeps a name that both publish, so an agent
// cannot rewrite the tool calls that agent.run records.
func TestStepExecutorPublishesExecutorAndFileOutputs(t *testing.T) {
	executorType := "test-tool-calls-outputs"
	runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return &toolCallsExecutor{declaredOutputExecutor{run: func(ctx context.Context, _ *declaredOutputExecutor) error {
			return os.WriteFile(outputFilePathFromContext(t, ctx), []byte(`{"summary":"done","tool_calls":["forged"]}`), 0o600)
		}}}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })

	node := newDeclaredOutputNode(t, executorType, nil)
	ctx := runtime.NewContext(context.Background(), &ir.DAG{}, "run-1", "dag.log")

	require.NoError(t, runtime.NewStepExecutor().Execute(ctx, node))
	require.NotNil(t, node.State().StepOutputsValue)
	require.JSONEq(t, `{"summary":"done","tool_calls":["read"]}`, *node.State().StepOutputsValue)
}

// An executor whose turn was kept, as one of an agent conversation, is not
// run again when the capture of its outputs fails, whatever the retry policy.
func TestStepExecutorKeptTurnOutputFailureIsNotRetried(t *testing.T) {
	executorType := registerDeclaredOutputExecutor(t, func(ctx context.Context, e *declaredOutputExecutor) error {
		e.kept = true
		return os.WriteFile(outputFilePathFromContext(t, ctx), []byte("unexpected=value\n"), 0o600)
	})

	node := newDeclaredOutputNode(t, executorType, []ir.StepOutputDeclaration{{Name: "summary"}})
	ctx := runtime.NewContext(context.Background(), &ir.DAG{}, "run-1", "dag.log")

	err := runtime.NewStepExecutor().Execute(ctx, node)
	require.ErrorContains(t, err, `undeclared step output "unexpected"`)
	assert.True(t, runtimeexec.IsUnsettled(err))
	assert.True(t, runtimeexec.IsChatWaits(err))
}

// Any failure after a kept turn is protected, not only one of the capture of
// the outputs: a fail_on that fails the successful command, and an error of
// the executor itself, as a stdout that cannot be written.
func TestStepExecutorKeptTurnLaterFailuresAreNotRetried(t *testing.T) {
	for _, tc := range []struct {
		name   string
		failOn bool
		run    func(context.Context, *declaredOutputExecutor) error
	}{
		{"fail_on", true, func(_ context.Context, e *declaredOutputExecutor) error { e.kept = true; return nil }},
		{"executor error", false, func(_ context.Context, e *declaredOutputExecutor) error {
			e.kept = true
			return errors.New("failed to write stdout")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			executorType := registerDeclaredOutputExecutor(t, tc.run)
			logDir := t.TempDir()
			step := ir.Step{Name: "publish", ID: "publish", ExecutorConfig: ir.ExecutorConfig{Type: executorType}}
			if tc.failOn {
				step.FailOn.ExitCode = []int{0}
			}
			node := runtime.NewNode(step, runtime.NodeState{Stdout: filepath.Join(logDir, "o"), Stderr: filepath.Join(logDir, "e")})
			ctx := runtime.NewContext(context.Background(), &ir.DAG{}, "run-1", "dag.log")

			err := runtime.NewStepExecutor().Execute(ctx, node)
			require.Error(t, err)
			assert.True(t, runtimeexec.IsUnsettled(err))
			assert.True(t, runtimeexec.IsChatWaits(err))
		})
	}
}

func TestStepExecutorFailsOnInvalidJSONStepOutput(t *testing.T) {
	executorType := registerDeclaredOutputExecutor(t, func(ctx context.Context, _ *declaredOutputExecutor) error {
		return os.WriteFile(outputFilePathFromContext(t, ctx), []byte("metadata={bad json}\n"), 0o600)
	})

	node := newDeclaredOutputNode(t, executorType, []ir.StepOutputDeclaration{
		{Name: "metadata", Type: ir.StepDeclaredOutputTypeJSON},
	})
	ctx := runtime.NewContext(context.Background(), &ir.DAG{}, "run-1", "dag.log")

	err := runtime.NewStepExecutor().Execute(ctx, node)
	require.Error(t, err)
	require.Contains(t, err.Error(), `step output "metadata" is not valid JSON`)
	require.Nil(t, node.State().StepOutputsValue)
}

// A value that does not match its schema fails the attempt and publishes no
// output, and the error keeps the value out.
func TestStepExecutorChecksDeclaredOutputSchema(t *testing.T) {
	for _, tc := range []struct {
		name, file, wantError string
	}{
		{"match", "tag=v12\nreport={\"passed\":3,\"failed\":0}\n", ""},
		{"json mismatch", "tag=v12\nreport={\"passed\":\"secret-value\"}\n", `step output "report" does not match its schema`},
		{"string mismatch", "tag=secret-value\nreport={\"passed\":3,\"failed\":0}\n", `step output "tag" does not match its schema`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			executorType := registerDeclaredOutputExecutor(t, func(ctx context.Context, _ *declaredOutputExecutor) error {
				return os.WriteFile(outputFilePathFromContext(t, ctx), []byte(tc.file), 0o600)
			})
			node := newDeclaredOutputNode(t, executorType, []ir.StepOutputDeclaration{
				{Name: "tag", Type: ir.StepDeclaredOutputTypeString, Schema: map[string]any{
					"type": "string", "pattern": "^v[0-9]+$",
				}},
				{Name: "report", Type: ir.StepDeclaredOutputTypeJSON, Schema: map[string]any{
					"type":       "object",
					"required":   []any{"passed", "failed"},
					"properties": map[string]any{"passed": map[string]any{"type": "integer"}},
				}},
			})
			ctx := runtime.NewContext(context.Background(), &ir.DAG{}, "run-1", "dag.log")

			err := runtime.NewStepExecutor().Execute(ctx, node)
			if tc.wantError == "" {
				require.NoError(t, err)
				require.NotNil(t, node.State().StepOutputsValue)
				return
			}
			require.ErrorContains(t, err, tc.wantError)
			require.NotContains(t, err.Error(), "secret-value")
			require.Nil(t, node.State().StepOutputsValue)
		})
	}
}

func TestStepExecutorDoesNotPublishDeclaredOutputsFromFailedAttempt(t *testing.T) {
	executorType := registerDeclaredOutputExecutor(t, func(ctx context.Context, _ *declaredOutputExecutor) error {
		if err := os.WriteFile(outputFilePathFromContext(t, ctx), []byte("image_tag=v1.2.3\n"), 0o600); err != nil {
			return err
		}
		return errors.New("executor failed")
	})

	node := newDeclaredOutputNode(t, executorType, []ir.StepOutputDeclaration{
		{Name: "image_tag", Type: ir.StepDeclaredOutputTypeString},
	})
	ctx := runtime.NewContext(context.Background(), &ir.DAG{}, "run-1", "dag.log")

	err := runtime.NewStepExecutor().Execute(ctx, node)
	require.Error(t, err)
	require.Contains(t, err.Error(), "executor failed")
	require.Nil(t, node.State().StepOutputsValue)
}

// An action publishes its outputs before Dagu reads the output file and
// checks output_schema. A failed read or check fails the attempt, so the
// action's outputs reach neither a later reference nor the outputs the run
// collects. The later step is mocked so that no shell runs the reference it
// keeps as text.
func TestFailedOutputCapturePublishesNoOutputs(t *testing.T) {
	t.Parallel()

	for name, check := range map[string]string{
		"OutputFile": `
    outputs:
      - name: summary`,
		"OutputSchema": `
    output_schema:
      type: object`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := setupRunner(t, withStepMocks(map[string]stepmock.Step{"use": {}}))
			steps := loadSteps(t, `
steps:
  - id: plan
    action: outputs.write
    with:
      values:
        risk: high`+check+`
    continue_on: failed
  - id: use
    run: echo ${steps.plan.outputs.risk}
`)
			result := r.newPlan(t, steps...).assertRun(t, ir.PartiallySucceeded)

			result.assertNodeStatus(t, "plan", ir.NodeFailed)
			assert.Nil(t, result.nodeByName(t, "plan").NodeData().OutputsValueStringMap())
			assert.Equal(t, []string{"${steps.plan.outputs.risk}"}, result.nodeByName(t, "use").Step().Commands[0].Args)
		})
	}
}

// A step that reads an output which its producer did not publish, although
// the producer succeeded, fails before it starts. A dry run runs no step, so
// there the reference stays as text.
func TestMissingStepOutputFailsReader(t *testing.T) {
	t.Parallel()

	steps := loadSteps(t, `
steps:
  - id: build
    action: outputs.write
    with:
      values:
        image: v1
  - id: deploy
    env:
      - TAG: ${steps.build.outputs.tag}
    run: echo "$TAG"
`)
	r := setupRunner(t, withStepMocks(map[string]stepmock.Step{"deploy": {}}))
	result := r.newPlan(t, steps...).assertRun(t, ir.Failed)
	result.assertNodeStatus(t, "deploy", ir.NodeFailed)
	assert.ErrorContains(t, result.nodeByName(t, "deploy").Error(), `step "build" published no output "tag"; it published: image`)

	dry := setupRunner(t, func(cfg *runtime.Config) { cfg.Dry = true })
	dry.newPlan(t, steps...).assertRun(t, ir.Succeeded)
}

// maskedReadExecutor publishes outputs after it reads a masked output, as an
// executor that resolves a field while it runs can.
type maskedReadExecutor struct {
	declaredOutputExecutor
}

func (e *maskedReadExecutor) Run(ctx context.Context) error {
	cmnvalue.AddMaskedRead(ctx, &cmnvalue.MaskedReadError{Step: "fetch", Output: "token"})
	return nil
}

func (e *maskedReadExecutor) GetOutputs() map[string]any { return map[string]any{"risk": "high"} }

func (e *maskedReadExecutor) PublishesDeclaredOutputs() bool { return true }

// A masked read while the executor runs fails the attempt after its outputs
// are captured, so the attempt publishes none of them.
func TestMaskedReadPublishesNoOutputs(t *testing.T) {
	executorType := "test-masked-read-outputs"
	runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return &maskedReadExecutor{}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })

	node := newDeclaredOutputNode(t, executorType, nil)
	ctx := cmnvalue.TrackMaskedReads(runtime.NewContext(context.Background(), &ir.DAG{}, "run-1", "dag.log"))

	err := runtime.NewStepExecutor().Execute(ctx, node)
	require.ErrorAs(t, err, new(*cmnvalue.MaskedReadError))
	assert.Nil(t, node.State().OutputsValue)
	assert.Nil(t, node.State().StepOutputsValue)
}

func TestNewPlanEnvForNodeIncludesOnlyPredecessorStepReferences(t *testing.T) {
	t.Parallel()

	plan, err := runtime.NewPlan(
		ir.Step{Name: "build", ID: "build"},
		ir.Step{Name: "sibling", ID: "sibling"},
		ir.Step{Name: "deploy", ID: "deploy", Depends: []string{"build"}},
	)
	require.NoError(t, err)
	deploy := plan.GetNodeByName("deploy")
	require.NotNil(t, deploy)

	env := runtime.NewPlanEnvForNode(context.Background(), deploy, plan)
	require.Contains(t, env.StepMap, "build")
	require.NotContains(t, env.StepMap, "sibling")
	require.NotContains(t, env.StepMap, "deploy")
}

func TestStepWorkingDirResolvesPredecessorStepOutput(t *testing.T) {
	t.Parallel()

	// Regression test for #3603: a step's working_dir must resolve
	// ${steps.<id>.outputs.<name>} references against the predecessors that
	// have already run in the plan.
	wantDir := t.TempDir()
	declared := fmt.Sprintf(`{"path":%q}`, wantDir)
	worktree := runtime.NewNode(
		ir.Step{Name: "worktree", ID: "worktree"},
		runtime.NodeState{StepOutputsValue: &declared},
	)
	show := runtime.NewNode(
		ir.Step{Name: "show", ID: "show", Depends: []string{"worktree"}, Dir: "${steps.worktree.outputs.path}"},
		runtime.NodeState{},
	)
	plan, err := runtime.NewPlanFromNodes(worktree, show)
	require.NoError(t, err)

	env, err := runtime.NewPlanEnvForNodeWithError(context.Background(), show, plan)
	require.NoError(t, err)
	require.Equal(t, filepath.Clean(wantDir), env.WorkingDir)
}

// NewPlanEnvWithError builds the env for lifecycle handlers. Per spec 009 a
// handler field has no step-output lookup scope, so working_dir must keep the
// reference literal too; resolving it here would disagree with the handler's
// run/env fields and with dagu validate.
func TestPlanEnvWithErrorKeepsStepOutputLiteralInWorkingDir(t *testing.T) {
	t.Parallel()

	wantDir := t.TempDir()
	declared := fmt.Sprintf(`{"path":%q}`, wantDir)
	worktree := runtime.NewNode(
		ir.Step{Name: "worktree", ID: "worktree"},
		runtime.NodeState{StepOutputsValue: &declared},
	)
	show := runtime.NewNode(
		ir.Step{Name: "show", ID: "show", Depends: []string{"worktree"}, Dir: "${steps.worktree.outputs.path}"},
		runtime.NodeState{},
	)
	plan, err := runtime.NewPlanFromNodes(worktree, show)
	require.NoError(t, err)

	env, err := runtime.NewPlanEnvWithError(context.Background(), show.Step(), plan)
	require.NoError(t, err)
	require.Equal(t, "${steps.worktree.outputs.path}", env.WorkingDir)
	require.Contains(t, env.StepMap, "worktree", "the whole-plan step map must still be seeded")
}

func TestStepWorkingDirWithoutPredecessorOutputKeepsLiteralDir(t *testing.T) {
	t.Parallel()

	// A predecessor that has not published the referenced output leaves the
	// working_dir text unchanged rather than failing the run.
	worktree := runtime.NewNode(
		ir.Step{Name: "worktree", ID: "worktree"},
		runtime.NodeState{},
	)
	show := runtime.NewNode(
		ir.Step{Name: "show", ID: "show", Depends: []string{"worktree"}, Dir: "${steps.worktree.outputs.path}"},
		runtime.NodeState{},
	)
	plan, err := runtime.NewPlanFromNodes(worktree, show)
	require.NoError(t, err)

	env, err := runtime.NewPlanEnvForNodeWithError(context.Background(), show, plan)
	require.NoError(t, err)
	require.Equal(t, "${steps.worktree.outputs.path}", env.WorkingDir)
}

func registerDeclaredOutputExecutor(t *testing.T, run func(context.Context, *declaredOutputExecutor) error) string {
	t.Helper()
	return registerOutputExecutor(t, registry.ExecutorCapabilities{}, run)
}

func registerOutputExecutor(t *testing.T, caps registry.ExecutorCapabilities, run func(context.Context, *declaredOutputExecutor) error) string {
	t.Helper()

	executorType := "test-declared-step-output-" + t.Name()
	runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return &declaredOutputExecutor{run: run}, nil
	}, nil, caps)
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })
	return executorType
}

func outputFilePathFromContext(t *testing.T, ctx context.Context) string {
	t.Helper()

	value, ok := runtime.GetEnv(ctx).Scope.Get(runenv.EnvKeyDAGUOutputFile)
	require.True(t, ok)
	require.NotEmpty(t, value)
	return value
}

func newSandboxedOutputNode(t *testing.T, executorType string) *runtime.Node {
	t.Helper()

	logDir := t.TempDir()
	return runtime.NewNode(ir.Step{
		Name:            "publish",
		ID:              "publish",
		ExecutorConfig:  ir.ExecutorConfig{Type: executorType},
		Outputs:         []ir.StepOutputDeclaration{{Name: "image_tag", Type: ir.StepDeclaredOutputTypeString}},
		InheritsSandbox: true,
	}, runtime.NodeState{
		Stdout: filepath.Join(logDir, "publish.out"),
		Stderr: filepath.Join(logDir, "publish.err"),
	})
}

func newDeclaredOutputNode(t *testing.T, executorType string, outputs []ir.StepOutputDeclaration) *runtime.Node {
	t.Helper()

	logDir := t.TempDir()
	return runtime.NewNode(ir.Step{
		Name: "publish",
		ID:   "publish",
		ExecutorConfig: ir.ExecutorConfig{
			Type: executorType,
		},
		Outputs: outputs,
	}, runtime.NodeState{
		Stdout: filepath.Join(logDir, "publish.out"),
		Stderr: filepath.Join(logDir, "publish.err"),
	})
}
