// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"errors"
	"fmt"
	"strings"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/chatstep"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/spf13/cobra"
)

var holdFlags = []commandLineFlag{
	{
		name:      "run-id",
		shorthand: "r",
		usage:     "DAG-run ID containing the step",
		required:  true,
	},
	{
		name:     "step",
		usage:    "Name of the step",
		required: true,
	},
	{
		name:      "sub-run-id",
		shorthand: "s",
		usage:     "Sub DAG-run ID containing the step, under the DAG-run of --run-id",
	},
}

// Hold returns the command that puts a step on hold.
func Hold() *cobra.Command {
	return holdCommand(true, &cobra.Command{
		Use:   "hold [flags] <DAG name or file>",
		Short: "Keep a step of a DAG-run from starting",
		Long: `Put a step that has not started on hold, in a running or waiting DAG-run.
The step does not start until dagu release releases it, and the steps after it
wait. Other steps go on. When nothing else is left to do, the DAG-run waits
without a process.`,
	})
}

// Release returns the command that releases a step on hold.
func Release() *cobra.Command {
	return holdCommand(false, &cobra.Command{
		Use:   "release [flags] <DAG name or file>",
		Short: "Release a step on hold",
		Long: `Release a step that dagu hold put on hold. If the DAG-run has not reached the
step yet, it does not stop there. If the DAG-run waits only for the step, it
resumes in the foreground, or is left to the scheduler when its queue is
configured or it runs on a worker.`,
	})
}

func holdCommand(held bool, command *cobra.Command) *cobra.Command {
	command.Args = cobra.ExactArgs(1)
	return NewCommand(command, holdFlags, func(ctx *Context, args []string) error {
		return runSetHold(ctx, args[0], held, defaultChatDeps())
	})
}

func runSetHold(ctx *Context, dagArg string, held bool, deps chatDeps) error {
	runID, _ := ctx.StringParam("run-id")
	stepName, _ := ctx.StringParam("step")
	subRunID, _ := ctx.StringParam("sub-run-id")
	if strings.TrimSpace(stepName) == "" {
		return fmt.Errorf("--step must not be empty")
	}
	outcome := "Released step " + stepName
	if held {
		outcome = "Put step " + stepName + " on hold"
	}

	if ctx.IsRemote() {
		dag, err := remoteResolveDAG(ctx, dagArg)
		if err != nil {
			return err
		}
		body := api.SetStepHoldRequest{Hold: &held, SubDAGRunId: stringPtrOrNil(subRunID)}
		if err := ctx.Remote.setStepHold(ctx, dag.Dag.Name, runID, stepName, body); err != nil {
			return err
		}
		_, err = fmt.Fprintln(ctx.Command.OutOrStdout(), outcome+".")
		return err
	}

	name, err := extractDAGName(ctx, dagArg)
	if err != nil {
		return err
	}
	service, resumer := newLocalChatService(ctx, dagArg, deps)
	target := chatstep.Target{Root: ir.NewDAGRunRef(name, runID), SubDAGRunID: subRunID, Step: stepName}
	result, err := service.SetHold(ctx, target, held, chatSubject(deps))
	if err != nil {
		return err
	}
	out := ctx.Command.OutOrStdout()
	if resumer.pending == nil {
		if resumed := resumer.outcome(); resumed != "" {
			outcome += "; " + resumed
		} else if result.Resumed {
			outcome += "; the DAG-run resumes"
		}
		_, err = fmt.Fprintln(out, outcome+".")
		return err
	}
	// A resume that does not start undoes the release, so the release counts
	// only after it. The resume owns the DAG-run, so it runs even when the
	// output fails.
	_, startErr := fmt.Fprintln(out, "Releasing step "+stepName+"; the DAG-run resumes.")
	runErr, err := resumer.launch(ctx)
	if err != nil {
		return errors.Join(startErr, err)
	}
	_, endErr := fmt.Fprintln(out, outcome+".")
	return errors.Join(runErr, startErr, endErr)
}
