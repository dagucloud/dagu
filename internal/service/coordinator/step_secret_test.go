// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	secretpkg "github.com/dagucloud/dagu/v2/internal/secret"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	runtestutil "github.com/dagucloud/dagu/v2/internal/testutil"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const stepSecretValue = "step-secret-value"

type stepSecretFixture struct {
	handler    *coordinator.Handler
	attempt    dagrun.Attempt
	attemptKey string
	status     ir.DAGRunStatus
}

// newStepSecretFixture makes a running attempt of a DAG with step scope. The
// step push lists the secret and runs, the step other has no list, the step
// verify is an agent.run step, the step done lists the secret and succeeded,
// and the step review lists the secret and waits for an approval.
// runStartSecrets names the secrets that a DAG-level field reads.
func newStepSecretFixture(t *testing.T, runStartSecrets ...string) *stepSecretFixture {
	t.Helper()
	return newStepSecretFixtureOf(t, func(dag *ir.DAG) { dag.RunStartSecrets = runStartSecrets })
}

// newStepSecretFixtureOf makes the attempt of newStepSecretFixture with the DAG
// that edit changes.
func newStepSecretFixtureOf(t *testing.T, edit func(*ir.DAG)) *stepSecretFixture {
	t.Helper()
	ctx := context.Background()
	enc, err := crypto.NewEncryptor("test-key-for-step-secrets")
	require.NoError(t, err)
	secretStore, err := store.NewSecretStore(testutil.NewMemoryBackend().Collection("secrets"), enc)
	require.NoError(t, err)
	now := time.Now().UTC()
	sec, err := secretpkg.New(secretpkg.CreateInput{
		Workspace:    "payments",
		Ref:          "prod/git-token",
		ProviderType: secretpkg.ProviderDaguManaged,
		CreatedBy:    "test",
	}, now)
	require.NoError(t, err)
	require.NoError(t, secretStore.Create(ctx, sec, &secretpkg.WriteValueInput{
		Value: stepSecretValue, CreatedBy: "test", CreatedAt: now,
	}))

	dagRunRepository := runtestutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	leaseStore := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection("leases"))
	dag := &ir.DAG{
		Name:            "step-scope-dag",
		Labels:          ir.NewLabels([]string{"workspace=payments"}),
		Secrets:         []secretref.Ref{{Name: "GIT_TOKEN", Ref: "prod/git-token"}},
		SecretStepScope: true,
		Steps: []ir.Step{
			{Name: "push", Secrets: []string{"GIT_TOKEN"}},
			{Name: "other"},
			{Name: "verify", AgentRun: &ir.AgentRun{Provider: "claude"}},
			{Name: "done", Secrets: []string{"GIT_TOKEN"}},
			{Name: "review", Secrets: []string{"GIT_TOKEN"}},
		},
		HandlerOn: ir.HandlerOn{Exit: &ir.Step{Name: "on_exit", Secrets: []string{"GIT_TOKEN"}}},
	}
	edit(dag)
	attempt, err := dagRunRepository.CreateAttempt(ctx, dag, now, "run-1", persis.DAGRunCreateAttemptOptions{AttemptID: "attempt-1"})
	require.NoError(t, err)
	attemptKey := ir.GenerateAttemptKey(dag.Name, "run-1", dag.Name, "run-1", attempt.ID())
	require.NoError(t, attempt.Open(ctx))
	t.Cleanup(func() { require.NoError(t, attempt.Close(context.Background())) })
	runStatus := ir.DAGRunStatus{
		Name:       dag.Name,
		DAGRunID:   "run-1",
		AttemptID:  attempt.ID(),
		AttemptKey: attemptKey,
		Status:     ir.Running,
		Labels:     dag.Labels.Strings(),
		Nodes: []*ir.Node{
			{Step: dag.Steps[0], Status: ir.NodeRunning},
			{Step: dag.Steps[1], Status: ir.NodeNotStarted},
			{Step: dag.Steps[2], Status: ir.NodeNotStarted},
			{Step: dag.Steps[3], Status: ir.NodeSucceeded},
			{Step: dag.Steps[4], Status: ir.NodeWaiting},
		},
	}
	require.NoError(t, attempt.Write(ctx, runStatus))
	require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey:      attemptKey,
		DAGRun:          ir.DAGRunRef{Name: dag.Name, ID: "run-1"},
		Root:            ir.DAGRunRef{Name: dag.Name, ID: "run-1"},
		AttemptID:       attempt.ID(),
		WorkerID:        "worker-1",
		ClaimedAt:       now.UnixMilli(),
		LastHeartbeatAt: now.UnixMilli(),
	}))
	handler := coordinator.NewHandler(coordinator.HandlerConfig{
		SecretStore:         secretStore,
		DAGRunRepository:    dagRunRepository,
		DAGRunLeaseStore:    leaseStore,
		StaleLeaseThreshold: time.Minute,
	})
	return &stepSecretFixture{handler: handler, attempt: attempt, attemptKey: attemptKey, status: runStatus}
}

func (f *stepSecretFixture) request(step string, checkOnly bool) *coordinatorv1.ResolveSecretReferenceRequest {
	return &coordinatorv1.ResolveSecretReferenceRequest{
		Name:       "GIT_TOKEN",
		Ref:        "prod/git-token",
		Workspace:  "payments",
		CheckOnly:  checkOnly,
		WorkerId:   "worker-1",
		AttemptKey: f.attemptKey,
		AttemptId:  f.attempt.ID(),
		StepName:   step,
	}
}

// Spec 103, "Resolution": the coordinator gives the value of a registry secret
// only to a step of the DAG that lists it, while neither the attempt nor the
// step has a final status. Each refusal is PermissionDenied, names the step and
// the secret, and has no value.
func TestStepSecretAuthorization(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newStepSecretFixture(t)

	resp, err := f.handler.ResolveSecretReference(ctx, f.request("push", false))
	require.NoError(t, err)
	assert.Equal(t, stepSecretValue, resp.GetValue())

	resp, err = f.handler.ResolveSecretReference(ctx, f.request("on_exit", false))
	require.NoError(t, err, "a handler that lists the secret gets it")
	assert.Equal(t, stepSecretValue, resp.GetValue())

	resp, err = f.handler.ResolveSecretReference(ctx, f.request("review", false))
	require.NoError(t, err, "a waiting step can start again after a push back")
	assert.Equal(t, stepSecretValue, resp.GetValue())

	check, err := f.handler.ResolveSecretReference(ctx, f.request("", true))
	require.NoError(t, err, "the check at the start of the run names no step")
	assert.Empty(t, check.GetValue())

	for _, tc := range []struct {
		name string
		step string
		want []string
	}{
		{"no step", "", []string{`secret "GIT_TOKEN"`, "only to a step that lists it"}},
		{"step without the list", "other", []string{`step "other"`, `secret "GIT_TOKEN"`, "does not list"}},
		{"agent.run step", "verify", []string{`step "verify"`, "does not list"}},
		{"step of no DAG", "missing", []string{`step "missing"`, "has no such step"}},
		{"finished step", "done", []string{`step "done"`, "final status succeeded"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := f.handler.ResolveSecretReference(ctx, f.request(tc.step, false))
			require.Error(t, err)
			assert.Equal(t, codes.PermissionDenied, status.Code(err))
			for _, want := range tc.want {
				assert.Contains(t, err.Error(), want)
			}
			assert.NotContains(t, err.Error(), stepSecretValue)
		})
	}
}

// A request after the final status of the attempt fails.
func TestStepSecretAfterTheAttempt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newStepSecretFixture(t)

	finished := f.status
	finished.Status = ir.Succeeded
	require.NoError(t, f.attempt.Write(ctx, finished))

	_, err := f.handler.ResolveSecretReference(ctx, f.request("push", false))
	require.Error(t, err)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.Contains(t, err.Error(), "the attempt has the final status succeeded")
	assert.NotContains(t, err.Error(), stepSecretValue)
}

// The steps in the status of a retry that no worker reported yet are those of
// the retried run, so the final status of one ends no access.
func TestStepSecretOfUnreportedRetry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newStepSecretFixture(t)

	dispatched := f.status
	dispatched.Status = ir.NotStarted
	require.NoError(t, f.attempt.Write(ctx, dispatched))

	resp, err := f.handler.ResolveSecretReference(ctx, f.request("done", false))
	require.NoError(t, err)
	assert.Equal(t, stepSecretValue, resp.GetValue())
}

// A step that ended and runs again while the run runs asks for its secret before
// the worker reports its start.
func TestStepSecretOfQueuedRetry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newStepSecretFixture(t)

	queued := f.status
	queued.Nodes = slices.Clone(f.status.Nodes)
	i := slices.IndexFunc(queued.Nodes, func(node *ir.Node) bool { return node.Step.Name == "done" })
	require.GreaterOrEqual(t, i, 0)
	done := *queued.Nodes[i]
	done.RetryQueued = true
	queued.Nodes[i] = &done
	require.NoError(t, f.attempt.Write(ctx, queued))

	resp, err := f.handler.ResolveSecretReference(ctx, f.request("done", false))
	require.NoError(t, err)
	assert.Equal(t, stepSecretValue, resp.GetValue())
}

// A registry secret that a DAG-level field that only Dagu reads refers to, such
// as the SMTP login, resolves when the run starts, with no step.
func TestStepSecretRunStart(t *testing.T) {
	t.Parallel()
	f := newStepSecretFixture(t, "GIT_TOKEN")

	resp, err := f.handler.ResolveSecretReference(context.Background(), f.request("", false))
	require.NoError(t, err)
	assert.Equal(t, stepSecretValue, resp.GetValue())
}

// Spec 103, "Resolution": the agent of an agent DAG can run an action again
// while the attempt runs, so an action that finished before still gets the
// secret of its list. The list and the attempt are still checked, and a
// handler, which runs once, keeps the check of its status.
func TestStepSecretAgentAction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newStepSecretFixtureOf(t, func(dag *ir.DAG) { dag.Type = ir.TypeAgent })
	withHandler := f.status
	withHandler.OnExit = &ir.Node{Step: ir.Step{Name: "on_exit"}, Status: ir.NodeSucceeded}
	require.NoError(t, f.attempt.Write(ctx, withHandler))

	resp, err := f.handler.ResolveSecretReference(ctx, f.request("done", false))
	require.NoError(t, err)
	assert.Equal(t, stepSecretValue, resp.GetValue())

	for _, tc := range []struct {
		name     string
		step     string
		finished bool
		want     string
	}{
		{"action without the list", "other", false, "does not list"},
		{"finished handler", "on_exit", false, "the step has the final status succeeded"},
		// Last: it writes the final status of the attempt.
		{"finished attempt", "done", true, "the attempt has the final status succeeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.finished {
				finished := withHandler
				finished.Status = ir.Succeeded
				require.NoError(t, f.attempt.Write(ctx, finished))
			}
			_, err := f.handler.ResolveSecretReference(ctx, f.request(tc.step, false))
			require.Error(t, err)
			assert.Equal(t, codes.PermissionDenied, status.Code(err))
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}
