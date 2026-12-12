// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/spf13/cobra"
)

func Stop() *cobra.Command {
	return NewCommand(
		&cobra.Command{
			Use:   "stop [flags] <DAG name>",
			Short: "Stop active or waiting DAG-runs, or cancel pending auto-retry by run ID",
			Long: `Gracefully terminate an active DAG-run instance.

This command sends termination signals to all running tasks of the specified DAG-run,
ensuring resources are properly released and cleanup handlers are executed. It waits
for tasks to complete their shutdown procedures before exiting.

When --run-id is provided, the command can also cancel a failed root DAG-run that is
still pending DAG-level auto-retry. In that case the latest failed attempt is marked
as aborted so the scheduler will not enqueue another retry.

When --run-id names a root DAG-run that is waiting for approval or a human task,
the run ends as aborted without running its remaining steps.

Flags:
  --run-id string   (optional) Unique identifier of the DAG-run to stop.
                                   If not provided, it will stop the currently running
                                   DAG-run(s) for the given DAG definition name.

Example:
  dagu stop --run-id=abc123 my_dag
`,
			Args: cobra.ExactArgs(1),
		}, stopFlags, runStop,
	)
}

var stopFlags = []commandLineFlag{
	dagRunIDFlagStop,
}

func runStop(ctx *Context, args []string) error {
	if ctx.IsRemote() {
		return remoteRunStop(ctx, args)
	}
	dagRunID, err := ctx.StringParam("run-id")
	if err != nil {
		return fmt.Errorf("failed to get dag-run ID: %w", err)
	}

	name, err := extractDAGName(ctx, args[0])
	if err != nil {
		return fmt.Errorf("failed to extract DAG name: %w", err)
	}

	var dag *ir.DAG
	if dagRunID != "" {
		// Retrieve the previous run's history record for the specified dag-run ID.
		ref := ir.NewDAGRunRef(name, dagRunID)
		rec, err := ctx.Persistence.DAGRunRepository.FindAttempt(ctx, ref)
		if err != nil {
			return fmt.Errorf("failed to find the record for dag-run ID %s: %w", dagRunID, err)
		}

		d, err := rec.ReadDAG(ctx)
		if err != nil {
			return fmt.Errorf("failed to read DAG from history record: %w", err)
		}
		dag = d
		if stopHeldRun(ctx, dag, rec, dagRunID) {
			return nil
		}
	} else {
		if err := ctx.refuseBlocked(args[0]); err != nil {
			return err
		}
		// The definition only names the DAG. A queue that reads values stays
		// as written, so the stop looks for the DAG's runs in every queue.
		d, err := ctx.loadDAGArg(args[0], spec.WithoutEval())
		if err != nil {
			return fmt.Errorf("failed to load DAG from %s: %w", args[0], err)
		}
		dag = d
	}

	logger.Info(ctx, "Dag-run stop/cancel requested", tag.DAG(dag.Name))

	if err := ctx.DAGRunMgr.Stop(ctx, dag, dagRunID); err != nil {
		return fmt.Errorf("failed to stop or cancel DAG: %w", err)
	}

	logger.Info(ctx, "Dag-run stop/cancel completed", tag.DAG(dag.Name))
	return nil
}

// stopHeldRun ends at the coordinator a queued run of a distributed DAG that
// no worker has taken, as one held for a worker, which also drops the hold.
// It reports false for any other run, and when the coordinator cannot be
// reached, so the stop records its request as for any run; the coordinator
// then ends the run when a worker claims it.
func stopHeldRun(ctx *Context, dag *ir.DAG, attempt dagrun.Attempt, dagRunID string) bool {
	if !dispatch.ShouldDispatchToCoordinator(dag, ctx.coordinatorEnabled(), ctx.Config.DefaultExecMode) {
		return false
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil || status.Status != ir.Queued || status.WorkerID != "" {
		return false
	}
	client, err := ctx.coordinatorClient()
	if err == nil {
		err = client.RequestCancel(ctx, dag.Name, dagRunID, nil)
		_ = client.Cleanup(ctx)
	}
	if err != nil {
		logger.Warn(ctx, "Failed to cancel the queued dag-run at the coordinator; recording the stop request",
			tag.DAG(dag.Name), tag.RunID(dagRunID), tag.Error(err))
		return false
	}
	logger.Info(ctx, "Cancelled the queued dag-run before a worker took it", tag.DAG(dag.Name), tag.RunID(dagRunID))
	return true
}
