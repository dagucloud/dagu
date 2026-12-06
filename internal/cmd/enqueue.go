// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"fmt"
	"log/slog"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/spf13/cobra"
)

// Enqueue returns the cobra command for queueing a DAG-run.
func Enqueue() *cobra.Command {
	return NewCommand(
		&cobra.Command{
			Use:   "enqueue [flags] <DAG definition> [-- param1 param2 ...]",
			Short: "Enqueue a DAG-run to the queue.",
			Long: `Enqueue a DAG-run to the queue.

With --params-stdin, parameters can be provided on piped or redirected stdin
(e.g. 'echo "P1=foo" | dagu enqueue --params-stdin my_dag'). Input is read until
EOF, up to 1 MiB. Arguments after "--" and --params take precedence.
Quote individual stdin values to preserve spaces; "" supplies an empty value.
Empty or whitespace-only stdin uses DAG defaults.
Without --params-stdin, stdin is left unread.

Examples:
	echo '"hello world"' | dagu enqueue --params-stdin my_dag
	dagu enqueue --run-id=run_id my_dag -- P1=foo P2=bar
	dagu enqueue --name my_custom_name my_dag.yaml -- P1=foo P2=bar
`,
			Args: cobra.MinimumNArgs(1),
		}, enqueueFlags, runEnqueue,
	)
}

var enqueueFlags = []commandLineFlag{paramsFlag, paramsStdinFlag, nameFlag, dagRunIDFlag, queueFlag, workerLabelFlag, nodeFlag, labelsFlag, tagsFlag, defaultWorkingDirFlag, profileFlag, triggerTypeFlag, triggerActorFlag, scheduleTimeFlag, scheduledAtFlag, noReuseFlag}

func runEnqueue(ctx *Context, args []string) error {
	if ctx.IsRemote() {
		return remoteRunEnqueue(ctx, args)
	}
	runID, err := ctx.StringParam("run-id")
	if err != nil {
		return fmt.Errorf("failed to get Run ID: %w", err)
	}

	if runID == "" {
		runID, err = genRunID()
		if err != nil {
			return fmt.Errorf("failed to generate Run ID: %w", err)
		}
	} else if err := validateRunID(runID); err != nil {
		return fmt.Errorf("invalid Run ID: %w", err)
	}

	queueOverride, err := ctx.StringParam("queue")
	if err != nil {
		return fmt.Errorf("failed to get queue override: %w", err)
	}
	queueOverride = strings.TrimSpace(queueOverride)
	var extraLoadOpts []spec.LoadOption
	if queueOverride != "" {
		if err := ir.ValidateQueueName(queueOverride); err != nil {
			return fmt.Errorf("invalid queue override: %w", err)
		}
		extraLoadOpts = append(extraLoadOpts, spec.WithQueue(queueOverride))
	}

	dag, _, err := loadDAGWithParams(ctx, args, false, extraLoadOpts...)
	if err != nil {
		return err
	}

	if queueOverride != "" {
		dag.Queue = queueOverride
	}
	if err := applyWorkerLabelsOverride(ctx, dag); err != nil {
		return err
	}

	if err := parseAndAppendLabels(ctx, dag); err != nil {
		return err
	}
	nodeNames, err := nodeFlagValues(ctx)
	if err != nil {
		return err
	}
	targetNodes, err := narrowRun(ctx, dag, nodeNames)
	if err != nil {
		return err
	}
	// The queued run keeps the worker node it is bound to, and needs no
	// coordinator until it leaves the queue.
	worker, err := readBoundWorker(ctx, dag, targetNodes, true, "")
	if err != nil {
		return err
	}

	triggerType, err := parseTriggerTypeParam(ctx)
	if err != nil {
		return err
	}
	triggerActor, err := ctx.StringParam("trigger-actor")
	if err != nil {
		return fmt.Errorf("failed to get trigger actor: %w", err)
	}

	profileName, err := runtimeProfileNameParam(ctx)
	if err != nil {
		return err
	}
	slot, err := runSlotParams(ctx, dag, profileName, false)
	if err != nil {
		return err
	}
	slot = withDefaultSlot(ctx, dag, profileName, slot)
	dates, err := slotDates(ctx, dag, profileName, slot)
	if err != nil {
		return err
	}
	reportRunDates(ctx, slot, dates)
	noReuse, err := ctx.Command.Flags().GetBool("no-reuse")
	if err != nil {
		return fmt.Errorf("failed to read no-reuse: %w", err)
	}

	return enqueueDAGRun(ctx, dag, runID, runOptions{
		triggerType:    triggerType,
		triggerActor:   triggerActor,
		scheduleTime:   slot.scheduleTime,
		scheduleWindow: slot.window,
		dates:          dates,
		defaultSlot:    slot.isDefault,
		profileName:    profileName,
		definitionID:   dagDefinitionIDFromEnv(),
		noReuse:        noReuse,
		targetNodes:    targetNodes,
		boundWorker:    worker,
	})
}

// enqueueDAGRun enqueues a dag-run to the queue.
// The DAG location is cleared to allow concurrent queued runs (location is used
// for unix pipe generation which would prevent parallel execution).
func enqueueDAGRun(ctx *Context, dag *ir.DAG, dagRunID string, opts runOptions) error {
	dag.Location = ""

	if err := ctx.checkLibraryEnqueue(); err != nil {
		return fmt.Errorf("%w; run it with dagu start instead", err)
	}
	if !ctx.Config.Queues.Enabled {
		return fmt.Errorf("queues are disabled in configuration")
	}

	dagRun := ir.NewDAGRunRef(dag.Name, dagRunID)

	if _, err := ctx.Persistence.DAGRunRepository.FindAttempt(ctx, dagRun); err == nil {
		return fmt.Errorf("DAG %q with ID %q already exists", dag.Name, dagRunID)
	}

	if err := ctx.DAGRunMgr.CheckServiceRun(ctx, dag, dagRunID); err != nil {
		return err
	}

	queued, err := intake.EnqueueRun(ctx.Context, intake.QueueRequest{
		DAGRunRepository:        ctx.Persistence.DAGRunRepository,
		QueueStore:              ctx.Persistence.QueueStore,
		DAG:                     dag,
		DAGRunID:                dagRunID,
		LogBaseDir:              ctx.projectPaths().LogDir,
		ArtifactBaseDir:         ctx.projectPaths().ArtifactDir,
		TriggerType:             opts.triggerType,
		TriggerActor:            opts.triggerActor,
		ScheduleTime:            opts.scheduleTime,
		ScheduleWindow:          opts.scheduleWindow,
		Dates:                   opts.dates,
		DefaultSlot:             opts.defaultSlot,
		ProfileName:             opts.profileName,
		DefinitionID:            opts.definitionID,
		NoReuse:                 opts.noReuse,
		TargetNodes:             opts.targetNodes,
		BoundWorker:             opts.boundWorker,
		ProceedOnStatusCloseErr: true,
	})
	if err != nil {
		return err
	}
	if queued.StatusCloseErr != nil {
		logger.Warn(ctx.Context, "Failed to close queued status before enqueue",
			tag.Error(queued.StatusCloseErr))
	}

	logger.Info(ctx.Context, "Enqueued dag-run",
		tag.DAG(dag.Name),
		tag.RunID(dagRunID),
		slog.Any("params", dag.Params),
	)

	return nil
}
