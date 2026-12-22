// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/logpath"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dagrun/execution"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/transform"
	"github.com/google/uuid"
)

func clearConflict() error {
	return &Error{HTTPStatus: http.StatusConflict, Code: api.ErrorCodeConflict, Message: "This attempt is unavailable for Clear. Refresh the run and preview again."}
}

func clearLifecycle(dag *ir.DAG) []string {
	checks := []string{}
	if len(dag.Preconditions) > 0 {
		checks = append(checks, "preconditions")
	}
	h := dag.HandlerOn
	for _, hook := range []struct {
		name string
		step *ir.Step
	}{{"onInit", h.Init}, {"onSuccess", h.Success}, {"onFailure", h.Failure}, {"onAbort", h.Abort}, {"onWait", h.Wait}, {"onExit", h.Exit}} {
		if hook.step != nil {
			checks = append(checks, hook.name)
		}
	}
	return checks
}

func clearSourceEligible(st *ir.DAGRunStatus, in runtime.ClearInput) bool {
	return (st.Status == ir.Succeeded || st.Status == ir.PartiallySucceeded || st.Status == ir.Failed) &&
		st.Status == in.SourceStatus && st.AttemptID == in.AttemptID && st.DAGRun() == in.Run && st.BackfillID == "" &&
		st.Parent.Zero() && (st.Root.Zero() || st.Root == in.Run) && !st.Ephemeral && !st.RetryDisabled &&
		!st.AwaitsAutoRetry() && !st.HasUnsettledFailure() && len(st.PendingStepRetries) == 0 &&
		!dispatch.IsRemoteWorkerID(st.WorkerID) && st.BoundWorker == "" && st.BoundNode == "" &&
		len(st.TargetNodes) == 0 && !st.Resume && !st.SkipHandlers && len(st.ReusedInputs) == 0
}

func (a *API) clearCompleted(ctx context.Context, dag *ir.DAG, attempt dagrun.Attempt, st *ir.DAGRunStatus, in runtime.ClearInput) (runtime.ClearResult, error) {
	var result runtime.ClearResult
	if a.procRepository == nil || !clearSourceEligible(st, in) {
		return result, clearConflict()
	}
	worker, err := a.boundWorker(ctx, dag, st.TargetNodes, st.BoundWorker, false)
	if err != nil {
		return result, err
	}
	if worker != "" || dispatch.ShouldDispatchToCoordinator(dag, a.coordinatorCli != nil, a.defaultExecMode) {
		return result, clearConflict()
	}
	attempts, err := a.dagRunRepository.ListAttempts(ctx, in.Run)
	if err != nil {
		return result, err
	}
	if len(attempts) == 0 || attempts[0].ID() != in.AttemptID {
		return result, clearConflict()
	}
	dirs := make(map[string]string, len(attempts))
	for _, att := range attempts {
		if provider, ok := att.(attemptDirProvider); ok {
			dirs[att.ID()] = provider.Dir()
		}
	}
	released := func() error {
		alive, err := a.procRepository.IsAttemptAlive(ctx, dag.ProcGroup(), in.Run, in.AttemptID)
		if err != nil {
			return err
		}
		if alive {
			return clearConflict()
		}
		return nil
	}
	prepare := func(source dagrun.Attempt, fresh *ir.DAGRunStatus) (*runtime.Plan, error) {
		abort, err := source.IsAborting(ctx)
		if err != nil {
			return nil, err
		}
		if abort || !clearSourceEligible(fresh, in) || fresh.ProfileName != st.ProfileName || statusWorkspaceName(fresh) != statusWorkspaceName(st) {
			return nil, clearConflict()
		}
		plan, err := transform.RestoreClearPlan(dag, fresh)
		if err != nil {
			return nil, clearConflict()
		}
		result = plan.PrepareClear(in, dirs, execution.For(source))
		return plan, nil
	}
	if err := released(); err != nil {
		return result, err
	}
	fresh, err := attempt.ReadStatusUncached(ctx)
	if err != nil {
		return result, err
	}
	// Do not resolve the subprocess environment for a stale confirmation.
	if _, err = prepare(attempt, fresh); err != nil || result.Error != "" || in.Confirmation == "" {
		return result, err
	}
	id := uuid.NewString()
	prepared, err := a.prepareRetryDAGForSubprocess(ctx, dag, st)
	if err != nil {
		return result, err
	}
	actor := triggerActorFromContext(ctx)
	spec := a.subCmdBuilder.Retry(prepared, launcher.RetryOptions{DAGRunID: in.Run.ID, TriggerActor: actor})
	if err := a.libraryRetryTarget(ctx, &spec, prepared); err != nil {
		return result, err
	}
	spec.Env = append(spec.Env, runenv.EnvKeyClearAttempt+"="+id)
	spec.Env = append(spec.Env, a.managedOpenCodeEnv(ctx, prepared)...)
	base, _ := a.runDirs()
	path, err := logpath.Path(ctx, base, dag.LogDir, dag.Name, in.Run.ID)
	if err != nil {
		return result, err
	}
	source := &persis.AttemptSource{ID: in.AttemptID, Status: in.SourceStatus, Prepare: func(previous dagrun.Attempt, fresh *ir.DAGRunStatus) (*ir.DAGRunStatus, error) {
		plan, err := prepare(previous, fresh)
		if err != nil {
			return nil, err
		}
		if result.Error != "" {
			return nil, clearConflict()
		}
		transform.WithNodes(plan.NodeData())(fresh)
		initial := ir.InitialStatus(dag)
		fresh.OnInit, fresh.OnExit, fresh.OnSuccess, fresh.OnFailure, fresh.OnAbort, fresh.OnWait = initial.OnInit, initial.OnExit, initial.OnSuccess, initial.OnFailure, initial.OnAbort, initial.OnWait
		fresh.ClearSource, fresh.AttemptID = in.AttemptID, id
		fresh.ProcGroup = dag.ProcGroup()
		fresh.AttemptKey = ir.GenerateAttemptKey(in.Run.Name, in.Run.ID, in.Run.Name, in.Run.ID, id)
		fresh.Status, fresh.PID, fresh.PIDStartedAt = ir.NotStarted, 0, 0
		fresh.TriggerActor = actor
		fresh.Preconditions, fresh.Conditions = nil, nil
		fresh.StartedAt = stringutil.FormatTime(time.Now())
		fresh.FinishedAt, fresh.Error, fresh.ClaimKey, fresh.QueuedAt = "", "", "", ""
		fresh.Log = filepath.Join(filepath.Dir(path), "clear-"+id, "run.log")
		return fresh, nil
	}}
	// The group lock serializes owner acquisition. The store checks the source
	// again and publishes the initial snapshot under the run root lock.
	err = a.procRepository.WithLock(ctx, dag.ProcGroup(), func() error {
		if err := released(); err != nil {
			return err
		}
		_, err := a.dagRunRepository.CreateAttempt(ctx, dag, time.Now(), in.Run.ID, persis.DAGRunCreateAttemptOptions{Retry: true, AttemptID: id, UniqueAttemptID: true, Source: source})
		return err
	})
	if errors.Is(err, dagrun.ErrDAGRunActive) {
		return result, clearConflict()
	}
	detached := context.WithoutCancel(ctx)
	if err != nil {
		// A close error can follow a durable write. Resolve by exact identity,
		// never by retrying the creation or modifying the source.
		latest, lookupErr := a.dagRunRepository.FindAttempt(detached, in.Run)
		if lookupErr != nil || latest.ID() != id {
			return result, err
		}
		published, readErr := latest.ReadStatusUncached(detached)
		if readErr != nil || published.AttemptID != id || published.ClearSource != in.AttemptID || published.Status != ir.NotStarted {
			return result, err
		}
	}
	spec.OnExit = func(_ error) { a.settleClearStartup(detached, in.Run, id, dag.ProcGroup()) }
	if _, err = launcher.StartProcess(detached, spec); err != nil {
		a.settleClearStartup(detached, in.Run, id, dag.ProcGroup())
		return result, err
	}
	result.AttemptID = id
	return result, nil
}

func (a *API) settleClearStartup(ctx context.Context, ref ir.DAGRunRef, id, group string) {
	err := a.procRepository.WithLock(ctx, group, func() error {
		alive, err := a.procRepository.IsAttemptAlive(ctx, group, ref, id)
		if err != nil || alive {
			return err
		}
		_, err = a.dagRunRepository.FailClearStartup(ctx, ref, id, "Clear process exited before completing the attempt")
		return err
	})
	if err != nil {
		logger.Error(ctx, "Failed to settle Clear attempt", tag.RunID(ref.ID), tag.Error(err))
	}
}
