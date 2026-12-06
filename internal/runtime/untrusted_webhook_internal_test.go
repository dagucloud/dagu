// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	runtimeexec "github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/untrusted"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRemapUntrustedWebhookPayloadEnv(t *testing.T) {
	t.Parallel()

	const workerPayload = "/tmp/dagu-webhook-1/payload"

	t.Run("RemapsBoundWorkerPayloadPath", func(t *testing.T) {
		t.Parallel()

		scope := cmnvalue.NewEnvScope(nil, false).
			WithEntry(webhookPayloadFileEnv, workerPayload, cmnvalue.EnvSourceDAGEnv).
			WithEntry("OTHER", "kept", cmnvalue.EnvSourceDAGEnv)

		var gotName, gotPath string
		updated, changed, err := remapUntrustedWebhookPayloadEnv(Env{Scope: scope}, workerPayload, func(name, path string) (string, error) {
			gotName, gotPath = name, path
			return "/tmp/dagu-untrusted-1/webhook-payload", nil
		})
		require.NoError(t, err)
		assert.True(t, changed)
		assert.Equal(t, webhookPayloadCopyName, gotName)
		assert.Equal(t, workerPayload, gotPath)

		got, ok := updated.Scope.Get(webhookPayloadFileEnv)
		require.True(t, ok)
		assert.Equal(t, "/tmp/dagu-untrusted-1/webhook-payload", got)
		assert.Contains(t, updated.AllEnvs(), "WEBHOOK_PAYLOAD_FILE=/tmp/dagu-untrusted-1/webhook-payload")
		assert.NotContains(t, updated.AllEnvs(), "WEBHOOK_PAYLOAD_FILE="+workerPayload)
		assert.Contains(t, updated.AllEnvs(), "OTHER=kept")
	})

	t.Run("RejectsUnboundOrOverriddenPaths", func(t *testing.T) {
		t.Parallel()

		failIfCalled := func(_, _ string) (string, error) {
			return "", errors.New("should not share")
		}

		cases := map[string]struct {
			scope      *cmnvalue.EnvScope
			workerPath string
		}{
			"nil scope": {scope: nil, workerPath: workerPayload},
			"no worker binding": {
				scope:      cmnvalue.NewEnvScope(nil, false).WithEntry(webhookPayloadFileEnv, "/etc/passwd", cmnvalue.EnvSourceStepEnv),
				workerPath: "",
			},
			"step env spoofing with worker binding": {
				scope:      cmnvalue.NewEnvScope(nil, false).WithEntry(webhookPayloadFileEnv, "/etc/passwd", cmnvalue.EnvSourceStepEnv),
				workerPath: workerPayload,
			},
			"dag env mismatch": {
				scope:      cmnvalue.NewEnvScope(nil, false).WithEntry(webhookPayloadFileEnv, "/home/worker/.ssh/id_rsa", cmnvalue.EnvSourceDAGEnv),
				workerPath: workerPayload,
			},
			"step output override": {
				scope:      cmnvalue.NewEnvScope(nil, false).WithEntry(webhookPayloadFileEnv, "/etc/passwd", cmnvalue.EnvSourceOutput),
				workerPath: workerPayload,
			},
			"missing env entry": {
				scope:      cmnvalue.NewEnvScope(nil, false),
				workerPath: workerPayload,
			},
		}
		for name, tc := range cases {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				_, changed, err := remapUntrustedWebhookPayloadEnv(Env{Scope: tc.scope}, tc.workerPath, failIfCalled)
				require.NoError(t, err)
				assert.False(t, changed)
			})
		}
	})

	t.Run("ReturnsShareErrorWithoutMutatingScope", func(t *testing.T) {
		t.Parallel()

		scope := cmnvalue.NewEnvScope(nil, false).
			WithEntry(webhookPayloadFileEnv, workerPayload, cmnvalue.EnvSourceDAGEnv)
		shareErr := errors.New("copy failed")

		updated, changed, err := remapUntrustedWebhookPayloadEnv(Env{Scope: scope}, workerPayload, func(_, _ string) (string, error) {
			return "", shareErr
		})
		require.ErrorIs(t, err, shareErr)
		assert.False(t, changed)
		got, _ := updated.Scope.Get(webhookPayloadFileEnv)
		assert.Equal(t, workerPayload, got)
	})
}

func TestShareUntrustedWebhookPayloadNoOpWithoutIsolation(t *testing.T) {
	t.Parallel()

	session, err := untrusted.Begin(context.Background(), untrusted.Request{
		StepName: "verify",
		Config:   config.UntrustedConfig{IsolationOff: true},
		Log:      io.Discard,
	})
	require.NoError(t, err)
	defer func() { _ = session.End(context.Background()) }()

	const workerPayload = "/tmp/dagu-webhook-1/payload"
	ctx := NewContext(context.Background(), &ir.DAG{Name: "test"}, "run-1", "run.log",
		WithEnvVars(webhookPayloadFileEnv+"="+workerPayload),
		WithWebhookPayloadFile(workerPayload),
	)
	require.Equal(t, workerPayload, GetDAGContext(ctx).WebhookPayloadFile)
	ctx = WithEnv(ctx, NewEnv(ctx, ir.Step{Name: "verify"}))

	gotCtx, err := shareUntrustedWebhookPayload(ctx, session)
	require.NoError(t, err)
	got, ok := GetEnv(gotCtx).Scope.Get(webhookPayloadFileEnv)
	require.True(t, ok)
	assert.Equal(t, workerPayload, got)

	// DAG-level WEBHOOK_PAYLOAD_FILE env alone does not bind WebhookPayloadFile.
	dagOnlyCtx := NewContext(context.Background(), &ir.DAG{
		Name: "dag-env-only",
		Env:  []string{webhookPayloadFileEnv + "=/etc/passwd"},
	}, "run-2", "run.log")
	assert.Empty(t, GetDAGContext(dagOnlyCtx).WebhookPayloadFile)
}

type retryArgsCaptureExecutor struct {
	step     ir.Step
	attempts *[][]string
}

func (e *retryArgsCaptureExecutor) SetStdout(io.Writer)  {}
func (e *retryArgsCaptureExecutor) SetStderr(io.Writer)  {}
func (e *retryArgsCaptureExecutor) Kill(os.Signal) error { return nil }
func (e *retryArgsCaptureExecutor) Run(context.Context) error {
	attempt := len(*e.attempts) + 1
	var args []string
	if len(e.step.Commands) > 0 {
		args = append([]string(nil), e.step.Commands[0].Args...)
	}
	*e.attempts = append(*e.attempts, args)
	if attempt == 1 {
		return errors.New("transient failure")
	}
	return nil
}

// Inline retries must reset cached evaluated command arguments so per-attempt
// paths created inside StepExecutor (such as DAGU_OUTPUT_FILE or a shared
// WEBHOOK_PAYLOAD_FILE copy) are re-resolved for the new attempt instead of
// reusing paths deleted after the failed first attempt.
func TestInlineRetryResetsEvaluatedAttemptPaths(t *testing.T) {
	t.Parallel()

	var attempts [][]string
	execType := "test-retry-webhook-args"
	runtimeexec.RegisterExecutor(execType, func(_ context.Context, step ir.Step) (runtimeexec.Executor, error) {
		return &retryArgsCaptureExecutor{step: step, attempts: &attempts}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(execType) })

	const workerPayload = "/tmp/dagu-webhook-retry/payload"
	step := ir.Step{
		Name: "webhook-consumer",
		Commands: []ir.CommandEntry{{
			Command:     "cat",
			Args:        []string{"${WEBHOOK_PAYLOAD_FILE}", "${DAGU_OUTPUT_FILE}"},
			CmdWithArgs: "cat ${WEBHOOK_PAYLOAD_FILE} ${DAGU_OUTPUT_FILE}",
		}},
		ExecutorConfig: ir.ExecutorConfig{Type: execType},
		RetryPolicy: ir.RetryPolicy{
			Limit:    1,
			Interval: 1,
		},
	}
	dag := &ir.DAG{Name: "retry-webhook-arg", Steps: []ir.Step{step}}
	logDir := t.TempDir()
	r := New(&Config{LogDir: logDir})
	plan, err := NewPlan(step)
	require.NoError(t, err)

	ctx := NewContext(context.Background(), dag, "run-retry", logDir+"/run.log",
		WithEnvVars(webhookPayloadFileEnv+"="+workerPayload),
		WithWebhookPayloadFile(workerPayload),
	)

	require.NoError(t, r.Run(ctx, plan, nil))
	require.Len(t, attempts, 2)
	require.Len(t, attempts[0], 2)
	require.Len(t, attempts[1], 2)
	assert.Equal(t, workerPayload, attempts[0][0])
	assert.Equal(t, workerPayload, attempts[1][0])
	assert.NotEmpty(t, attempts[0][1])
	assert.NotEmpty(t, attempts[1][1])
	assert.NotEqual(t, attempts[0][1], attempts[1][1], "retry must re-evaluate command arguments against the new attempt's paths")
}
