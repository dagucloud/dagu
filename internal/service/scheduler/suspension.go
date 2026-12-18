// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/schedulerstate"
)

func isSchedulerManagedTriggerType(triggerType ir.TriggerType) bool {
	switch triggerType {
	case ir.TriggerTypeScheduler, ir.TriggerTypeCatchUp, ir.TriggerTypeRetry, ir.TriggerTypeRestart:
		return true
	case ir.TriggerTypeUnknown, ir.TriggerTypeManual, ir.TriggerTypeWebhook, ir.TriggerTypeSubDAG, ir.TriggerTypeFile,
		ir.TriggerTypeBackfill, ir.TriggerTypeA2A:
		return false
	}
	return false
}

func suspendFlagName(status *ir.DAGRunStatus, dag *ir.DAG, definitionID string) string {
	if statusDefinitionID := status.DAGDefinitionID(); statusDefinitionID != "" {
		return statusDefinitionID
	}
	if definitionID != "" {
		return definitionID
	}
	if dag != nil {
		if name := dag.SuspendFlagName(); name != "" {
			return name
		}
	}
	if status != nil {
		return status.Name
	}
	return ""
}

// isSuspendedDAG reports whether the scheduler starts no run of dag, the
// DAG's current definition: it sets disabled: true, it is suspended, or the
// scheduler is paused.
func isSuspendedDAG(ctx context.Context, isSuspended IsSuspendedFunc, dag *ir.DAG, definitionID string) (bool, error) {
	if dag != nil && dag.Disabled {
		return true, nil
	}
	return isFlagSuspended(ctx, isSuspended, suspendFlagName(nil, dag, definitionID))
}

// isSuspendedRun reports whether the scheduler holds back a queued or retried
// run: its DAG is suspended or the scheduler is paused. Whether the DAG is
// disabled now is for an IsDisabledFunc to say, not the snapshot saved with
// the run.
func isSuspendedRun(ctx context.Context, isSuspended IsSuspendedFunc, status *ir.DAGRunStatus, snapshot *ir.DAG) (bool, error) {
	return isFlagSuspended(ctx, isSuspended, suspendFlagName(status, snapshot, ""))
}

func isFlagSuspended(ctx context.Context, isSuspended IsSuspendedFunc, name string) (bool, error) {
	if isSuspended == nil || name == "" {
		return false, nil
	}
	return isSuspended(ctx, name)
}

// IsDisabledFunc reports whether the DAG of a run sets disabled: true in its
// current definition, which the scheduler follows rather than the snapshot
// saved with the run. The snapshot decides once that definition is gone or
// cannot be read.
type IsDisabledFunc func(ctx context.Context, status *ir.DAGRunStatus, snapshot *ir.DAG) bool

// newDisabledChecker reads the current definition of a run's DAG from
// dagRepository, by the definition identity its suspend flag goes by.
func newDisabledChecker(dagRepository *persis.DAGRepository) IsDisabledFunc {
	return func(ctx context.Context, status *ir.DAGRunStatus, snapshot *ir.DAG) bool {
		if id := suspendFlagName(status, snapshot, ""); id != "" && dagRepository != nil {
			if current, err := dagRepository.GetMetadata(ctx, id); err == nil {
				return current.Disabled
			}
		}
		return snapshot != nil && snapshot.Disabled
	}
}

// newSuspensionChecker composes the cluster-wide scheduler pause with the
// per-DAG suspend flag. A pause reports every DAG as suspended, so every guard
// that already honors per-DAG suspension honors the pause without a separate
// code path.
//
// A wake hold is not such a pause: the scheduler placed it on itself to keep
// its own ticks back after the host woke (wake_hold.go), and no tick runs
// while it lasts, so the guards have nothing to suppress. Treating it as a
// pause would dequeue the runs already queued and discard catch-up state.
//
// Read failures propagate. Every caller treats an error as "do not dispatch",
// which is the safe direction for an operator-driven pause.
// IsPausedFunc reports whether an operator paused the scheduler.
type IsPausedFunc func(ctx context.Context) (bool, error)

// newPauseChecker reports an operator's pause, which a wake hold is not.
func newPauseChecker(pauseStore schedulerstate.PauseStore) IsPausedFunc {
	return func(ctx context.Context) (bool, error) {
		if pauseStore == nil {
			return false, nil
		}
		pause, err := pauseStore.Get(ctx)
		if err != nil {
			return false, err
		}
		return pause.Paused && !pause.WakeHold(), nil
	}
}

func newSuspensionChecker(pauseStore schedulerstate.PauseStore, isSuspended IsSuspendedFunc) IsSuspendedFunc {
	if pauseStore == nil {
		return isSuspended
	}
	return func(ctx context.Context, dagName string) (bool, error) {
		pause, err := pauseStore.Get(ctx)
		if err != nil {
			return false, err
		}
		if pause.Paused && !pause.WakeHold() {
			return true, nil
		}
		return isSuspended(ctx, dagName)
	}
}
