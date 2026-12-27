// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type deniedStepSecrets struct{}

func (deniedStepSecrets) ResolveStepReference(context.Context, string, secretref.Ref) (string, error) {
	return "", errors.New("PermissionDenied")
}

// Spec 103, "Resolution": a failed fetch fails the step closed. The context
// that the step keeps holds no secret that the step does not get.
func TestStepSecretFetchFailsClosed(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{
		Name:            "fetch",
		SecretStepScope: true,
		Secrets:         []secretref.Ref{{Name: "REG", Ref: "prod/reg"}, {Name: "OTHER", Provider: "env", Key: "X"}},
		Steps:           []ir.Step{{Name: "push", Secrets: []string{"REG"}}},
	}
	runSecrets := runctx.NewRunSecrets([]secretref.Ref{dag.Secrets[0]}, deniedStepSecrets{}, nil)
	ctx := NewContext(context.Background(), dag, "run-1", "",
		WithSecrets([]string{"OTHER=other-value"}), WithRunSecrets(runSecrets))

	stepCtx, err := withStepSecretContext(ctx, dag.Steps[0])
	require.Error(t, err)
	assert.Contains(t, err.Error(), `step "push": secret "REG"`)
	_, held := GetDAGContext(stepCtx).EnvScope.Get("OTHER")
	assert.False(t, held, "the step does not list OTHER")
}

type fixedStepSecrets struct{ value string }

func (r fixedStepSecrets) ResolveStepReference(context.Context, string, secretref.Ref) (string, error) {
	return r.value, nil
}

// valuePrinter prints its value to the stdout of its step.
type valuePrinter struct {
	stdout io.Writer
	value  string
}

func (e *valuePrinter) SetStdout(out io.Writer) { e.stdout = out }
func (e *valuePrinter) SetStderr(io.Writer)     {}
func (e *valuePrinter) Kill(os.Signal) error    { return nil }
func (e *valuePrinter) Run(context.Context) error {
	_, err := fmt.Fprintln(e.stdout, e.value)
	return err
}

// Spec 103: Dagu masks every secret of the run in every log. A step that
// started before another step fetched a value masks it in its log too.
func TestStepSecretMaskedInEarlierStepLog(t *testing.T) {
	t.Parallel()
	const value = "fetched-value-xyz123"
	executorType := "test-value-printer-" + t.Name()
	executor.RegisterExecutor(executorType, func(context.Context, ir.Step) (executor.Executor, error) {
		return &valuePrinter{value: value}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() {
		executor.UnregisterExecutor(executorType)
		registry.UnregisterExecutorCapabilities(executorType)
	})
	dag := &ir.DAG{
		Name:            "fetch",
		SecretStepScope: true,
		Secrets:         []secretref.Ref{{Name: "REG", Ref: "prod/reg"}},
		Steps: []ir.Step{
			{Name: "early", ExecutorConfig: ir.ExecutorConfig{Type: executorType}},
			{Name: "push", Secrets: []string{"REG"}},
		},
	}
	runSecrets := runctx.NewRunSecrets(dag.Secrets, fixedStepSecrets{value: value}, nil)
	ctx := NewContext(context.Background(), dag, "run-1", "", WithRunSecrets(runSecrets))

	earlyCtx, err := withStepSecretContext(ctx, dag.Steps[0])
	require.NoError(t, err)
	early := NewNode(dag.Steps[0], NodeState{})
	require.NoError(t, early.Prepare(earlyCtx, t.TempDir(), "run-1"))
	_, err = withStepSecretContext(ctx, dag.Steps[1])
	require.NoError(t, err)
	require.NoError(t, NewStepExecutor().Execute(earlyCtx, early))
	require.NoError(t, early.Teardown())

	log, err := os.ReadFile(early.StdoutFile())
	require.NoError(t, err)
	assert.NotContains(t, string(log), value)
	assert.Contains(t, string(log), "*******")
}
