// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/buildenv"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/connection/identity"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/intake"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/output"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/queue"
	"github.com/dagucloud/dagu/v3/internal/runtime/agent"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/dagucloud/dagu/v3/internal/service/coordinator"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/spf13/cobra"
)

// Errors for start command
var (
	// ErrDAGRunIDRequired is returned when a sub dag-run is attempted without providing a dag-run ID
	ErrDAGRunIDRequired = errors.New("dag-run ID must be provided for sub dag-runs")
)

// Start creates and returns a cobra command for starting a dag-run
func Start() *cobra.Command {
	return NewCommand(
		&cobra.Command{
			Use:   "start [flags] <DAG definition> [-- param1 param2 ...]",
			Short: "Execute a DAG from a DAG definition",
			Long: `Begin execution of a DAG-run based on the specified DAG definition.

A DAG definition is a blueprint that defines the DAG structure. This command creates a new DAG-run
instance with a unique DAG-run ID.

Parameters after the "--" separator are passed as execution parameters (either positional or key=value pairs).
With --params-stdin, piped or redirected stdin supplies the parameters
(e.g. 'echo "P1=foo P2=bar" | dagu start --params-stdin my_dag'). Input is read
until EOF, up to 1 MiB. Arguments after "--" and --params take precedence.
Quote individual stdin values to preserve spaces; "" supplies an empty value.
Empty or whitespace-only stdin uses DAG defaults.
Without --params-stdin, stdin is left unread.
--params-stdin cannot be combined with --from-run-id.
Flags can override default settings such as DAG-run ID, DAG name, or suppress output.

Use --only to run just the named steps (by name or ID) in a new DAG-run of the
current definition; every other step is recorded as skipped. Add --outputs-from
to carry the work directory of ONE finished run, and the outputs of the skipped
steps that the selected steps depend on, so the selected steps can reference
them. Add --output-from
<step>=<run-id> to take the outputs of ONE skipped step from a finished run;
it takes precedence over --outputs-from for that step. The run must be a run of
the same DAG, and the step must have succeeded in it. A step selected by --only
cannot be named in --output-from. The run records the source run of each reused
output. The deprecated --output <step>.<name>=<value> still sets an output of a
skipped step directly and takes precedence over both; use --output-from.

A skipped step that changed since the run it carries outputs from (the step, a
step it depends on, the parameters, the runtime profile, the base config, or the
top-level settings) is refused, and the error says what changed. Add
--allow-changed to reuse its outputs anyway; the run records what changed.

Examples:
  echo '"hello world"' | dagu start --params-stdin my_dag
  dagu start my_dag -- P1=foo P2=bar
  dagu start --name my_custom_name my_dag.yaml -- P1=foo P2=bar
  dagu start --only build my_dag
  dagu start --only test --only lint --outputs-from 20260101_120000 my_dag -- ENV=dev
  dagu start --only use --output-from slow=20260101_120000 --output-from middle=20260102_090000 my_dag
  dagu start --only report --outputs-from 20260101_120000 --allow-changed my_dag

This command parses the DAG definition, resolves parameters, and initiates the DAG-run execution.
`,
			Args:       cobra.MinimumNArgs(1),
			SuggestFor: []string{"run"},
		}, startFlags, runStart,
	)
}

// Command line flags for the start command
var startFlags = []commandLineFlag{paramsFlag, paramsStdinFlag, nameFlag, dagRunIDFlag, fromRunIDFlag, parentDAGRunFlag, rootDAGRunFlag, workerLabelFlag, nodeFlag, labelsFlag, tagsFlag, defaultWorkingDirFlag, profileFlag, startWorkerIDFlag, attemptIDFlag, triggerTypeFlag, triggerActorFlag, scheduleTimeFlag, scheduledAtFlag, sourceFileFlag, entryFileFlag, noReuseFlag, onlyFlag, outputsFromFlag, outputFromFlag, outputFlag, allowChangedFlag, reuseFromFlag, recursiveOutputFlag}

var fromRunIDFlag = commandLineFlag{
	name:  "from-run-id",
	usage: "Historic dag-run ID to use as the template for a new run",
}

var onlyFlag = commandLineFlag{
	name:          "only",
	usage:         "Run only this step (name or ID) and record every other step as skipped; repeatable",
	isStringArray: true,
}

var outputsFromFlag = commandLineFlag{
	name:  "outputs-from",
	usage: "Finished dag-run ID whose work directory, and the outputs of the skipped steps that --only steps depend on, feed the run",
}

var outputFromFlag = commandLineFlag{
	name:          "output-from",
	usage:         "Take the outputs of ONE skipped step from a finished dag-run, as <step>=<run-id>; repeatable; wins over --outputs-from for that step",
	isStringArray: true,
}

var allowChangedFlag = commandLineFlag{
	name:   "allow-changed",
	usage:  "Reuse the outputs of skipped steps that changed since the run they come from (with --outputs-from or --output-from)",
	isBool: true,
}

var reuseFromFlag = commandLineFlag{
	name:  "reuse-from",
	usage: "Finished dag-run ID of this DAG whose unchanged steps the run reuses instead of running; the changed steps, the steps after them, and the steps sharing a browser with them run",
}

var outputFlag = commandLineFlag{
	name:          "output",
	usage:         "Deprecated: use --output-from <step>=<run-id>. Output of a step skipped by --only, as <step>.<name>=<value>; repeatable",
	isStringArray: true,
}

// startWorkerIDFlag identifies which worker executes this DAG run (for distributed execution tracking)
var startWorkerIDFlag = commandLineFlag{
	name:  "worker-id",
	usage: "Worker ID executing this DAG run (auto-set in distributed mode, defaults to 'local')",
}

// triggerTypeFlag identifies how this DAG run was initiated
var triggerTypeFlag = commandLineFlag{
	name:         "trigger-type",
	usage:        "How this DAG run was initiated (scheduler, manual, webhook, subdag, retry, catchup, restart)",
	defaultValue: "manual",
}

var triggerActorFlag = commandLineFlag{
	name:   "trigger-actor",
	usage:  "Attributable actor that initiated this DAG run",
	hidden: true,
}

// scheduleTimeFlag records the cron fire time for scheduler-triggered runs
var scheduleTimeFlag = commandLineFlag{
	name:   "schedule-time",
	usage:  "RFC 3339 timestamp of when this run was scheduled (set by scheduler, not for manual use)",
	hidden: true,
}

// scheduledAtFlag names the schedule slot a manual run is started for.
var scheduledAtFlag = commandLineFlag{
	name: "scheduled-at",
	usage: "Schedule slot to run for: latest, a date (2006-01-02), a time in the schedule's zone " +
		"(2006-01-02T15:04), or RFC 3339 with an offset",
}

var sourceFileFlag = commandLineFlag{
	name:   "source-file",
	usage:  "Original DAG source file path for provenance-aware worker execution",
	hidden: true,
}

// entryFileFlag names the path in the DAG directory of a file that the server
// gives by where its symbolic links lead.
var entryFileFlag = commandLineFlag{
	name:   "entry-file",
	usage:  "Path of the DAG file in its DAG directory",
	hidden: true,
}

func runStart(ctx *Context, args []string) error {
	if ctx.IsRemote() {
		return remoteRunStart(ctx, args)
	}
	selection, err := selectedStepsParams(ctx)
	if err != nil {
		return err
	}
	fromRunID, err := ctx.StringParam("from-run-id")
	if err != nil {
		return fmt.Errorf("failed to get from-run-id: %w", err)
	}

	workerID := getWorkerID(ctx)
	attemptID, err := requireWorkerAttemptID(ctx, workerID)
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

	dagRunID, rootRef, parentRef, isSubDAGRun, err := getDAGRunInfo(ctx)
	if err != nil {
		return err
	}

	if fromRunID != "" && isSubDAGRun {
		return fmt.Errorf("--from-run-id cannot be combined with --parent or --root")
	}
	if len(selection.steps) > 0 && (isSubDAGRun || rootRef != "" || workerID != "local") {
		return fmt.Errorf("--only cannot be combined with --parent, --root, or --worker-id")
	}
	if selection.reuseFrom != "" && (isSubDAGRun || rootRef != "" || workerID != "local") {
		return fmt.Errorf("--reuse-from cannot be combined with --parent, --root, or --worker-id")
	}

	var (
		dag             *ir.DAG
		params          string
		historicNoReuse bool
		historicSlot    runSlot
		historicDAG     *ir.DAG
		nodeNames       []string
	)

	if fromRunID != "" {
		if len(args) == 0 {
			return fmt.Errorf("DAG name or file must be provided when using --from-run-id")
		}
		if len(args) > 1 || ctx.Command.Flags().Changed("params") || ctx.Command.ArgsLenAtDash() != -1 || stdinParamsRequested(ctx) {
			return fmt.Errorf("parameters cannot be provided when using --from-run-id")
		}
		if ctx.Command.Flags().Changed(flagNode) {
			return errNodeWithFromRunID
		}

		dagName, err := extractDAGName(ctx, args[0])
		if err != nil {
			return fmt.Errorf("failed to resolve DAG name: %w", err)
		}

		attempt, err := ctx.Persistence.DAGRunRepository.FindAttempt(ctx, ir.NewDAGRunRef(dagName, fromRunID))
		if err != nil {
			return fmt.Errorf("failed to find historic dag-run %s for DAG %s: %w", fromRunID, dagName, err)
		}

		status, err := attempt.ReadStatus(ctx)
		if err != nil {
			return fmt.Errorf("failed to read status for dag-run %s: %w", fromRunID, err)
		}
		if profileName == "" {
			profileName = status.ProfileName
		}
		historicNoReuse = status.NoReuse
		historicSlot = runSlot{scheduleTime: status.ScheduleTime, window: status.ScheduleWindow()}
		nodeNames = status.TargetNodes

		snapshot, err := attempt.ReadDAG(ctx)
		if err != nil {
			return fmt.Errorf("failed to read DAG snapshot for dag-run %s: %w", fromRunID, err)
		}

		historicDAG = snapshot
		params = status.Params
		dag, err = ctx.restoreRunDAG(snapshot, status)
		if err != nil {
			return fmt.Errorf("failed to restore DAG from status: %w", err)
		}

		nameOverride, err := ctx.StringParam("name")
		if err != nil {
			return fmt.Errorf("failed to read name override: %w", err)
		}
		if nameOverride != "" {
			if err := ir.ValidateDAGName(nameOverride); err != nil {
				return fmt.Errorf("invalid DAG name override: %w", err)
			}
			dag.Name = nameOverride
		}
	} else {
		if err := validateStartArgumentSeparator(ctx, args); err != nil {
			return err
		}

		// Load parameters and DAG
		var loadOpts []spec.LoadOption
		if len(selection.steps) > 0 || selection.reuseFrom != "" {
			loadOpts = append(loadOpts, spec.DeferAllParamEvals())
		}
		dag, params, err = loadDAGWithParams(ctx, args, isSubDAGRun, loadOpts...)
		if err != nil {
			return err
		}

		if err := validateStartPositionalParamCount(ctx, args, dag, params); err != nil {
			return err
		}
		if nodeNames, err = nodeFlagValues(ctx); err != nil {
			return err
		}
	}

	if ctx.Command.Flags().Changed(flagWorkerLabel) {
		// A worker re-invoking start must not re-route the run it was given.
		if workerID != "local" {
			return fmt.Errorf("--%s cannot be combined with --worker-id", flagWorkerLabel)
		}
		if err := applyWorkerLabelsOverride(ctx, dag); err != nil {
			return err
		}
	}

	if err := parseAndAppendLabels(ctx, dag); err != nil {
		return err
	}
	targetNodes, err := narrowRun(ctx, dag, nodeNames)
	if err != nil {
		return err
	}
	if len(targetNodes) > 0 && (len(selection.steps) > 0 || selection.reuseFrom != "") {
		return fmt.Errorf("--%s cannot be combined with a selected-steps run", flagNode)
	}

	root, err := determineRootDAGRun(isSubDAGRun, rootRef, dag, dagRunID)
	if err != nil {
		return err
	}
	noReuse, err := ctx.Command.Flags().GetBool("no-reuse")
	if err != nil {
		return fmt.Errorf("failed to read no-reuse: %w", err)
	}
	if fromRunID != "" && !ctx.Command.Flags().Changed("no-reuse") {
		noReuse = historicNoReuse
	}

	slot, err := runSlotParams(ctx, dag, profileName, false)
	if err != nil {
		return err
	}
	// A rerun of a historic run is for the same slot unless the flags name
	// another.
	if slot.scheduleTime == "" {
		slot = historicSlot
	}
	// A sub-DAG run may continue a run that recorded its slot and dates, so
	// the run settles its own when it starts.
	var dates []ir.DateValue
	if !isSubDAGRun {
		slot = withDefaultSlot(ctx, dag, profileName, slot)
		if dates, err = slotDates(ctx, dag, profileName, slot); err != nil {
			return err
		}
		reportRunDates(ctx, slot, dates)
	}

	recursiveOutput, err := ctx.Command.Flags().GetBool("recursive-output")
	if err != nil {
		return fmt.Errorf("failed to read recursive-output: %w", err)
	}

	opts := runOptions{
		root:            root,
		workerID:        workerID,
		attemptID:       attemptID,
		triggerType:     triggerType,
		triggerActor:    triggerActor,
		parallelItem:    parallelItemFromEnv(dag.Env),
		scheduleTime:    slot.scheduleTime,
		scheduleWindow:  slot.window,
		dates:           dates,
		defaultSlot:     slot.isDefault,
		profileName:     profileName,
		definitionID:    ctx.launch.definitionID,
		noReuse:         noReuse,
		recursiveOutput: recursiveOutput,
		targetNodes:     targetNodes,
	}

	ctx.Context = logger.WithValues(ctx.Context, tag.DAG(dag.Name), tag.RunID(dagRunID))

	if isSubDAGRun {
		parent, err := ir.ParseDAGRunRef(parentRef)
		if err != nil {
			return fmt.Errorf("failed to parse parent dag-run reference: %w", err)
		}
		opts.parent = parent
		return handleSubDAGRun(ctx, dag, dagRunID, params, opts)
	}

	if workerID == "local" {
		definition := dag
		if fromRunID != "" {
			definition = runDefinition(ctx, historicDAG)
		}
		if err := ctx.DAGRunMgr.CheckNewRun(ctx, definition, dagRunID); err != nil {
			return err
		}
	}

	if len(selection.steps) > 0 || selection.reuseFrom != "" {
		logger.Info(ctx, "Executing selected steps",
			slog.Any("steps", selection.steps),
			slog.String("reuse-from", selection.reuseFrom),
			slog.String("params", params),
		)
		return runSelectedSteps(ctx, dag, dagRunID, params, opts, selection)
	}

	if fromRunID != "" {
		logger.Info(ctx, "Rescheduling dag-run",
			slog.String("from-dag-run-id", fromRunID),
			slog.String("params", params),
		)
	} else {
		logger.Info(ctx, "Executing root dag-run", slog.String("params", params))
	}

	return tryExecuteDAG(ctx, dag, dagRunID, opts)
}

// tryExecuteDAG acquires a process handle and executes the DAG.
func tryExecuteDAG(ctx *Context, dag *ir.DAG, dagRunID string, opts runOptions) error {
	if dag.Type == ir.TypeBuild && opts.workerID != "local" {
		return dispatch.ErrBuildRequiresLocal
	}
	// A run on a worker (workerID != "local") is already placed.
	if opts.workerID == "local" {
		placement, err := placeRun(ctx, dag, opts.targetNodes, "")
		if err != nil {
			return err
		}
		if placement.dispatched() {
			opts.boundWorker = placement.worker
			return dispatchToCoordinatorAndWait(ctx, dag, dagRunID, opts, placement.client)
		}
	}

	if opts.workerID != "local" && ctx.Persistence.DAGRunRepository == nil {
		return executeDAGRun(ctx, dag, dagRunID, opts)
	}

	return withPreparedLocalExecution(
		ctx,
		dag,
		dagRunID,
		opts,
		func(execCtx context.Context) (dagrun.Attempt, error) {
			if opts.workerID != "local" {
				attempt, _, err := resolveWorkerPreparedAttempt(execCtx, ctx.Persistence.DAGRunRepository, dag.Name, dagRunID, opts.root, opts.attemptID)
				if err != nil {
					return nil, err
				}
				return attempt, nil
			}
			return ctx.Persistence.DAGRunRepository.CreateAttempt(execCtx, dag, time.Now(), dagRunID, persis.DAGRunCreateAttemptOptions{})
		},
		func(preparedAttempt dagrun.Attempt) error {
			run := opts
			run.preparedAttempt = preparedAttempt
			return executeDAGRun(ctx, dag, dagRunID, run)
		},
	)
}

// getDAGRunInfo extracts and validates dag-run ID and references from command flags.
// nolint:revive
func getDAGRunInfo(ctx *Context) (dagRunID, rootDAGRun, parentDAGRun string, isSubDAGRun bool, err error) {
	dagRunID, err = ctx.StringParam("run-id")
	if err != nil {
		return "", "", "", false, fmt.Errorf("failed to get dag-run ID: %w", err)
	}

	rootDAGRun, _ = ctx.Command.Flags().GetString("root")
	parentDAGRun, _ = ctx.Command.Flags().GetString("parent")
	isSubDAGRun = parentDAGRun != ""

	if isSubDAGRun && dagRunID == "" {
		return "", "", "", false, ErrDAGRunIDRequired
	}

	if dagRunID != "" {
		if err := validateRunID(dagRunID); err != nil {
			return "", "", "", false, err
		}
	} else {
		dagRunID, err = genRunID()
		if err != nil {
			return "", "", "", false, fmt.Errorf("failed to generate dag-run ID: %w", err)
		}
	}

	return dagRunID, rootDAGRun, parentDAGRun, isSubDAGRun, nil
}

// loadDAGWithParams loads the DAG and its parameters from command arguments.
// Parameters come from args after "--", else the --params flag, else stdin
// when --params-stdin is enabled. extraOpts join the load's options.
func loadDAGWithParams(ctx *Context, args []string, isSubDAGRun bool, extraOpts ...spec.LoadOption) (*ir.DAG, string, error) {
	loadOpts := append([]spec.LoadOption(nil), extraOpts...)
	if definitionID := ctx.launch.definitionID; definitionID != "" {
		loadOpts = append(loadOpts, spec.WithDefaultName(
			fileutil.TrimYAMLFileExtension(filepath.Base(definitionID)),
		))
	}

	if isSubDAGRun {
		loadOpts = append(loadOpts, spec.WithSkipBaseHandlers())
	}

	nameOverride, err := ctx.StringParam("name")
	if err != nil {
		return nil, "", fmt.Errorf("failed to get name override: %w", err)
	}
	if nameOverride != "" {
		loadOpts = append(loadOpts, spec.WithName(nameOverride))
	}

	defaultWorkingDir, err := ctx.StringParam("default-working-dir")
	if err != nil {
		return nil, "", fmt.Errorf("failed to get default-working-dir: %w", err)
	}
	if defaultWorkingDir != "" {
		loadOpts = append(loadOpts, spec.WithDefaultWorkingDir(defaultWorkingDir))
	}
	entryFile, err := ctx.StringParam(entryFileFlag.name)
	if err != nil {
		return nil, "", fmt.Errorf("failed to get entry-file: %w", err)
	}
	loadOpts = append(loadOpts, spec.WithEntryFile(entryFile))
	presolvedBuildEnv, err := buildenv.Load()
	if err != nil {
		return nil, "", fmt.Errorf("failed to load presolved build env: %w", err)
	}
	if len(presolvedBuildEnv.Env) > 0 || presolvedBuildEnv.RuntimeResolved {
		loadOpts = append(loadOpts, spec.WithBuildEnvSnapshot(presolvedBuildEnv))
	}

	var params string

	if ctx.Command.ArgsLenAtDash() != -1 && len(args) > 0 {
		if stdinParamsRequested(ctx) {
			logger.Warn(ctx, "Ignoring --params-stdin: params were provided after '--'")
		}
		dashArgs := args[ctx.Command.ArgsLenAtDash():]
		loadOpts = append(loadOpts, spec.WithParams(quoteStartDashArgs(dashArgs)))
		params = strings.Join(dashArgs, " ")
	} else {
		params, err = ctx.Command.Flags().GetString("params")
		if err != nil {
			return nil, "", fmt.Errorf("failed to get parameters: %w", err)
		}
		switch {
		case ctx.Command.Flags().Changed("params"):
			if stdinParamsRequested(ctx) {
				logger.Warn(ctx, "Ignoring --params-stdin: params were provided via --params")
			}
		default:
			hasInput, err := stdinHasParamsInput(ctx)
			if err != nil {
				return nil, "", err
			}
			if hasInput {
				params, err = readStdinParams()
				if err != nil {
					return nil, "", err
				}
			}
		}
		loadParams := params
		if ctx.Command.Flags().Changed("params") {
			loadParams = stringutil.RemoveQuotes(loadParams)
		}
		loadOpts = append(loadOpts, spec.WithParams(loadParams))
	}

	// The file is checked before a full load, which may evaluate its
	// parameters.
	checked := false
	if !isSubDAGRun {
		meta, err := ctx.loadDAGArg(args[0], spec.OnlyMetadata(), spec.WithoutEval(), spec.SkipSchemaValidation())
		if err == nil {
			if err := ctx.namespaceStores.CheckStart(ctx, meta.Location); err != nil {
				return nil, "", err
			}
			checked = true
		}
	}
	dag, err := ctx.loadDAGArg(args[0], loadOpts...)
	if err != nil {
		return nil, "", fmt.Errorf("failed to load DAG from %s: %w", args[0], err)
	}
	// A child that dag.run started was resolved by its caller.
	if !isSubDAGRun && !checked {
		if err := ctx.namespaceStores.CheckStart(ctx, dag.Location); err != nil {
			return nil, "", err
		}
	}
	if ctx.Command.Flags().Changed(sourceFileFlag.name) {
		sourceFile, err := ctx.StringParam(sourceFileFlag.name)
		if err != nil {
			return nil, "", fmt.Errorf("failed to get source file override: %w", err)
		}
		dag.SourceFile = sourceFile
		// The loaded file is a copy of a text of the source file, which had
		// the entry when it was read.
		if dag.Location != sourceFile {
			dag.IdentityFile = entryFile
		}
	}

	return dag, params, nil
}

// parseAndAppendLabels parses the --labels flag and appends validated labels to the DAG.
func parseAndAppendLabels(ctx *Context, dag *ir.DAG) error {
	labelsStr, err := labelsParam(ctx)
	if err != nil {
		return err
	}
	if labelsStr != "" {
		extraLabels := ir.NewLabels(strings.Split(labelsStr, ","))
		if err := ir.ValidateLabels(extraLabels); err != nil {
			return fmt.Errorf("invalid labels: %w", err)
		}
		dag.Labels = append(dag.Labels, extraLabels...)
	}
	return nil
}

// determineRootDAGRun creates or parses the root execution reference.
func determineRootDAGRun(isSubDAGRun bool, rootDAGRun string, dag *ir.DAG, dagRunID string) (ir.DAGRunRef, error) {
	if isSubDAGRun {
		ref, err := ir.ParseDAGRunRef(rootDAGRun)
		if err != nil {
			return ir.DAGRunRef{}, fmt.Errorf("failed to parse root exec ref: %w", err)
		}
		return ref, nil
	}
	return ir.NewDAGRunRef(dag.Name, dagRunID), nil
}

// handleSubDAGRun processes a sub dag-run, checking for previous runs.
func handleSubDAGRun(ctx *Context, dag *ir.DAG, dagRunID string, params string, opts runOptions) error {
	logger.Info(ctx, "Executing sub dag-run",
		slog.String("params", params),
		slog.Any("root", opts.root),
		slog.Any("parent", opts.parent),
		slog.String("workerID", opts.workerID),
	)

	if dagRunID == "" {
		return fmt.Errorf("dag-run ID must be provided for sub DAGrun")
	}

	// For distributed execution, the coordinator already created the sub-attempt record.
	if opts.workerID != "local" {
		if ctx.Persistence.DAGRunRepository == nil {
			return executeDAGRun(ctx, dag, dagRunID, opts)
		}
		return withPreparedLocalExecution(
			ctx,
			dag,
			dagRunID,
			opts,
			func(execCtx context.Context) (dagrun.Attempt, error) {
				attempt, _, err := resolveWorkerPreparedAttempt(execCtx, ctx.Persistence.DAGRunRepository, dag.Name, dagRunID, opts.root, opts.attemptID)
				if err != nil {
					return nil, err
				}
				return attempt, nil
			},
			func(preparedAttempt dagrun.Attempt) error {
				run := opts
				run.preparedAttempt = preparedAttempt
				return executeDAGRun(ctx, dag, dagRunID, run)
			},
		)
	}

	logger.Debug(ctx, "Checking for previous sub dag-run with the dag-run ID")

	subAttempt, err := ctx.Persistence.DAGRunRepository.FindSubAttempt(ctx, opts.root, dagRunID)
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
		return withPreparedLocalExecution(
			ctx,
			dag,
			dagRunID,
			opts,
			func(execCtx context.Context) (dagrun.Attempt, error) {
				return ctx.Persistence.DAGRunRepository.CreateAttempt(execCtx, dag, time.Now(), dagRunID, persis.DAGRunCreateAttemptOptions{
					RootDAGRun: opts.root,
				})
			},
			func(preparedAttempt dagrun.Attempt) error {
				run := opts
				run.preparedAttempt = preparedAttempt
				return executeDAGRun(ctx, dag, dagRunID, run)
			},
		)
	}
	if err != nil {
		return fmt.Errorf("failed to find the record for dag-run ID %s: %w", dagRunID, err)
	}

	status, err := subAttempt.ReadStatus(ctx)
	if err != nil {
		return fmt.Errorf("failed to read previous run status for dag-run ID %s: %w", dagRunID, err)
	}

	retry := opts
	retry.parent = status.Parent
	retry.triggerType = queue.PreservedQueueTriggerType(status)
	retry.triggerActor = status.TriggerActor
	retry.parallelItem = status.ParallelItem
	retry.scheduleTime = status.ScheduleTime

	return withPreparedLocalExecution(
		ctx,
		dag,
		dagRunID,
		retry,
		func(execCtx context.Context) (dagrun.Attempt, error) {
			if status.Status == ir.Queued {
				subAttempt.SetDAG(dag)
				return subAttempt, nil
			}
			return ctx.Persistence.DAGRunRepository.CreateAttempt(execCtx, dag, time.Now(), dagRunID, persis.DAGRunCreateAttemptOptions{
				Retry:      true,
				RootDAGRun: opts.root,
			})
		},
		func(preparedAttempt dagrun.Attempt) error {
			prepared := retry
			prepared.preparedAttempt = preparedAttempt
			return executeRetry(ctx, dag, status, prepared)
		},
	)
}

// executeDAGRun initializes execution state for a DAG run and invokes the shared agent executor.
func executeDAGRun(ctx *Context, d *ir.DAG, dagRunID string, opts runOptions) error {
	return withDAGRunAgent(ctx, d, dagRunID, opts, func(agentInstance *agent.Agent, logFile *os.File) error {
		return ExecuteAgent(ctx, agentInstance, d, dagRunID, logFile)
	})
}

// withDAGRunAgent opens the log file of a DAG run, builds the agent that runs
// it, and calls run with both.
func withDAGRunAgent(ctx *Context, d *ir.DAG, dagRunID string, opts runOptions, run func(*agent.Agent, *os.File) error) (err error) {
	logFile, err := ctx.OpenLogFile(d, dagRunID)
	if err != nil {
		return fmt.Errorf("failed to initialize log file for DAG %s: %w", d.Name, err)
	}
	defer func() {
		ctx.runFailed(err, logFile)
		_ = logFile.Close()
	}()

	logger.Debug(ctx, "Dag-run initiated", tag.File(logFile.Name()))

	artifactDir, err := ctx.GenArtifactDir(d, dagRunID)
	if err != nil {
		return fmt.Errorf("failed to initialize artifact directory for DAG %s: %w", d.Name, err)
	}

	dr, err := ctx.dagRepository(dagRepositoryConfig{
		SearchPaths:           d.ChildDirs(),
		SkipDirectoryCreation: opts.workerID != "local",
	})
	if err != nil {
		return fmt.Errorf("failed to initialize DAG store: %w", err)
	}

	// When running on a worker, the dag-run was already created by the coordinator.
	queuedRun := opts.workerID != "local"

	as := ctx.runtimeStores()
	toolEnvs, err := opts.prepareTools(ctx, d)
	if err != nil {
		return err
	}
	runState := persis.NewRunStateStore(ctx.Persistence.DAGRunRepository, opts.preparedAttempt)
	if opts.testSideEffects == nil {
		runState = withJobReports(ctx, runState, jobRun{
			parent: opts.parent, workerID: opts.workerID, keepTrigger: triggerPassed(ctx),
		})
	}
	scope, err := ctx.runScope(d, !opts.parent.Zero())
	if err != nil {
		return err
	}
	namespaceData, err := ctx.namespaceDataDir()
	if err != nil {
		return err
	}

	agentInstance := agent.New(
		dagRunID,
		d,
		filepath.Dir(logFile.Name()),
		logFile.Name(),
		ctx.DAGRunMgr,
		dr,
		opts.withTestOptions(agent.Options{
			ParentDAGRun:             opts.parent,
			ProgressDisplay:          shouldEnableProgress(ctx),
			ToolEnvs:                 toolEnvs,
			WorkerID:                 opts.workerID,
			AttemptID:                agentAttemptID(opts.attemptID, opts.preparedAttempt),
			QueuedRun:                queuedRun,
			RunStateStore:            runState,
			StateStore:               scope.StateStore,
			RecordingsDir:            scope.RecordingsDir,
			NamespaceDataDir:         namespaceData,
			Conversations:            ctx.Persistence.DAGRunRepository.Conversations(),
			MaterializationStore:     as.MaterializationStore,
			NoReuse:                  opts.noReuse,
			SecretStore:              as.SecretStore,
			SecretReferenceResolver:  as.SecretResolver,
			ConnectionChecker:        as.connectionsFor(opts.workerID),
			IdentitySource:           as.identitySource(opts.workerID, identity.Run{DAG: d, ID: dagRunID, Root: opts.root}),
			ProfileStore:             as.ProfileStore,
			ProfileResolver:          as.ProfileResolver,
			NodeSelector:             as.Nodes,
			HostKeys:                 as.HostKeys,
			TargetNodes:              opts.targetNodes,
			ProfileName:              opts.profileName,
			DAGDefinitionID:          opts.definitionID,
			ServiceRegistry:          ctx.Persistence.ServiceRegistry,
			SubWorkflowRunnerFactory: ctx.SubWorkflowRunnerFactory(as, opts.workerID),
			RootDAGRun:               opts.root,
			PeerConfig:               ctx.Config.Core.Peer,
			TriggerType:              opts.triggerType,
			TriggerActor:             opts.triggerActor,
			ParallelItem:             opts.parallelItem,
			DefaultExecMode:          ctx.Config.DefaultExecMode,
			ScheduleTime:             opts.scheduleTime,
			ScheduleWindow:           opts.scheduleWindow,
			Dates:                    opts.dates,
			DefaultSlot:              opts.defaultSlot,
			ArtifactDir:              artifactDir,
			SkillsDir:                ctx.namespaceSkillsDir(),
			DAGRunLogDir:             ctx.namespacePaths().LogDir,
			DAGRunArtifactDir:        ctx.namespacePaths().ArtifactDir,
			ExpandSubRuns:            opts.recursiveOutput,
		}),
	)

	return run(agentInstance, logFile)
}

// subRunStatusLookupTimeout bounds one recursive sub-run status lookup so an
// unreachable coordinator cannot stall the deferred summary render.
const subRunStatusLookupTimeout = 5 * time.Second

// subRunStatusLookupBudget bounds the time one summary spends on sub-run
// status lookups that go over the network.
const subRunStatusLookupBudget = 30 * time.Second

var errSubRunLookupBudgetSpent = errors.New("sub-run status lookup budget spent")

// withSubRunLookupBudget returns a resolver that stops calling resolve once
// budget has passed since its first lookup, so a slow or unreachable server
// delays a summary by a bounded time however many sub-runs it has. The
// returned resolver is not safe for concurrent use.
func withSubRunLookupBudget(budget time.Duration, resolve output.SubRunResolver) output.SubRunResolver {
	var deadline time.Time
	return func(sub ir.SubDAGRun) (*ir.DAGRunStatus, error) {
		now := time.Now()
		if deadline.IsZero() {
			deadline = now.Add(budget)
		}
		if now.After(deadline) {
			return nil, errSubRunLookupBudgetSpent
		}
		return resolve(sub)
	}
}

// remoteSubRunResolver resolves sub-run status through the coordinator so the
// final summary can render child step trees inline.
func remoteSubRunResolver(ctx *Context, cli coordinator.Client, dagName, dagRunID string) output.SubRunResolver {
	root := ir.NewDAGRunRef(dagName, dagRunID)
	return withSubRunLookupBudget(subRunStatusLookupBudget, func(sub ir.SubDAGRun) (*ir.DAGRunStatus, error) {
		if sub.DAGName == "" {
			return nil, nil
		}
		lookupCtx, cancel := context.WithTimeout(ctx, subRunStatusLookupTimeout)
		defer cancel()
		res, err := cli.GetDAGRunStatus(lookupCtx, sub.DAGName, sub.DAGRunID, &root)
		if err != nil {
			return nil, err
		}
		if res == nil || !res.Found {
			return nil, nil
		}
		return res.Status, nil
	})
}

// dispatchToCoordinatorAndWait dispatches a DAG to coordinator and waits for completion.
func dispatchToCoordinatorAndWait(ctx *Context, d *ir.DAG, dagRunID string, opts runOptions, coordinatorCli coordinator.Client) error {
	signalCtx, stop := signal.NotifyContext(ctx.Context, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// The first interrupt releases the handler, so a second one exits at once
	// for the rest of the command.
	context.AfterFunc(signalCtx, stop)
	signalAwareCtx := ctx.WithContext(signalCtx)

	showProgress := shouldEnableProgress(ctx)
	var progress *RemoteProgressDisplay
	if showProgress {
		progress = NewRemoteProgressDisplay(d, dagRunID)
		if opts.recursiveOutput {
			progress.SetSubRunResolver(remoteSubRunResolver(ctx, coordinatorCli, d.Name, dagRunID))
		}
		progress.Start()
	}

	defer func() {
		if progress != nil {
			progress.Stop()
			if !ctx.Quiet {
				progress.PrintSummary()
			}
		}
	}()

	logger.Info(ctx, "Dispatching DAG for distributed execution",
		slog.Any("worker-selector", d.WorkerSelector),
	)

	taskOpts := []executor.TaskOption{
		executor.WithBaseConfig(executor.ResolveBaseConfig(d.BaseConfigData, ctx.namespaceBaseConfigFile())),
	}
	if len(d.WorkerSelector) > 0 {
		taskOpts = append(taskOpts, executor.WithWorkerSelector(d.WorkerSelector))
	}
	if len(d.Labels) > 0 {
		taskOpts = append(taskOpts, executor.WithLabels(strings.Join(d.Labels.Strings(), ",")))
	}
	if d.SourceFile != "" {
		taskOpts = append(taskOpts, executor.WithSourceFile(d.SourceFile, d.IdentityFile))
	}
	if opts.scheduleTime != "" {
		taskOpts = append(taskOpts,
			executor.WithScheduleTime(opts.scheduleTime),
			executor.WithScheduleWindow(opts.scheduleWindow),
		)
	}
	if opts.dates != nil {
		taskOpts = append(taskOpts, executor.WithDates(opts.dates))
	}
	if opts.profileName != "" {
		taskOpts = append(taskOpts, executor.WithProfileName(opts.profileName))
	}
	if opts.triggerActor != "" {
		taskOpts = append(taskOpts, executor.WithTriggerActor(opts.triggerActor))
	}
	if len(opts.targetNodes) > 0 {
		taskOpts = append(taskOpts, executor.WithTargetNodes(opts.targetNodes))
	}
	if opts.boundWorker != "" {
		taskOpts = append(taskOpts,
			executor.WithTargetWorkerID(opts.boundWorker),
			executor.WithBoundNode(opts.boundWorker, ""),
		)
	}
	taskOpts = append(taskOpts, executor.WithTriggerType(opts.triggerType), executor.WithSkills(ir.SkillEntries(d)))

	operation := dispatch.DispatchOperationStart
	switch {
	case opts.seed != nil:
		operation = dispatch.DispatchOperationRetry
		taskOpts = append(taskOpts, executor.WithPreviousStatus(opts.seed))
	case opts.retried != nil:
		operation = dispatch.DispatchOperationRetry
		taskOpts = append(taskOpts, retryTaskOptions(opts)...)
	default:
		// The worker loads the definition again, so a new run carries the
		// params it was started with.
		taskOpts = append(taskOpts, executor.WithTaskParams(spec.StartParams(d)))
	}

	task := executor.CreateTask(
		d.Name,
		string(d.YamlData),
		operation,
		dagRunID,
		taskOpts...,
	)

	err := dispatchThroughInterrupt(signalCtx, coordinatorCli, dispatch.DispatchRequest{Task: task},
		coordinator.DefaultConfig().RequestTimeout, func() { noticeInterrupted(ctx, progress) })
	if err != nil {
		if opts.seed != nil {
			intake.MarkSeedFailed(ctx, ctx.Persistence.DAGRunRepository, opts.seed, err)
		}
		return fmt.Errorf("failed to dispatch task: %w", err)
	}

	logger.Info(ctx, "DAG dispatched to coordinator; awaiting completion")
	err = waitForDAGCompletionWithProgress(signalAwareCtx, d, dagRunID, coordinatorCli, progress, time.After)

	// If context was cancelled (e.g., Ctrl+C), request cancellation on coordinator
	if signalCtx.Err() != nil {
		return handleDistributedCancellation(ctx, d, dagRunID, coordinatorCli, progress, err)
	}

	return err
}

// dispatchThroughInterrupt sends req to the coordinator. The coordinator can
// take a task after its caller gives up on the call, so an interrupt
// (signalCtx done) does not cut the call short: it stops further retries and
// fallbacks, gives the attempt in flight timeout to end, and calls notice. The
// call returns only after notice does. Once the call returns, a run the
// coordinator took exists there, so a cancellation reaches it. An interrupt
// before the call sends nothing.
func dispatchThroughInterrupt(
	signalCtx context.Context,
	cli coordinator.Client,
	req dispatch.DispatchRequest,
	timeout time.Duration,
	notice func(),
) error {
	if err := signalCtx.Err(); err != nil {
		return fmt.Errorf("interrupted before the task was sent: %w", err)
	}
	attemptsStop := make(chan struct{})
	callCtx, cancelCall := context.WithCancel(coordinator.WithAttemptStop(context.WithoutCancel(signalCtx), attemptsStop))
	defer cancelCall()
	returned := make(chan struct{})
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		select {
		case <-returned:
			return
		case <-signalCtx.Done():
		}
		// The cutoff comes first, since the notice writes to the terminal and
		// can block.
		close(attemptsStop)
		deadline := time.AfterFunc(timeout, cancelCall)
		defer deadline.Stop()
		notice()
		<-returned
	}()
	err := cli.Dispatch(callCtx, req)
	close(returned)
	// The notice comes before the caller reports how the call ended.
	<-watched
	return err
}

// interruptedNotice tells the user what an interrupted dispatch waits for.
const interruptedNotice = "Interrupted: waiting for the coordinator to admit the run so it can be cancelled (Ctrl+C again to exit now)"

// noticeInterrupted shows interruptedNotice. On a terminal the progress
// display owns stderr and the logger is quiet, so the notice goes through the
// display there.
func noticeInterrupted(ctx context.Context, progress *RemoteProgressDisplay) {
	if progress != nil {
		progress.notice(interruptedNotice)
		return
	}
	logger.Info(ctx, interruptedNotice)
}

// handleDistributedCancellation handles the cancellation of a distributed DAG run when a signal is received.
// It requests cancellation from the coordinator and polls for status updates until the DAG is no longer active.
func handleDistributedCancellation(ctx context.Context, dag *ir.DAG, dagRunID string, coordinatorCli coordinator.Client, progress *RemoteProgressDisplay, originalErr error) error {
	logger.Info(ctx, "Requesting cancellation of distributed DAG run", tag.RunID(dagRunID))
	cancelCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if cancelErr := coordinatorCli.RequestCancel(cancelCtx, dag.Name, dagRunID, nil); cancelErr != nil {
		logger.Warn(ctx, "Failed to request cancellation", tag.Error(cancelErr))
	}

	if progress == nil {
		return originalErr
	}

	// Poll for up to 5 seconds until status reflects cancellation
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-cancelCtx.Done():
			progress.SetCancelled()
			return originalErr
		case <-ticker.C:
			resp, fetchErr := coordinatorCli.GetDAGRunStatus(cancelCtx, dag.Name, dagRunID, nil)
			if fetchErr != nil || resp == nil || resp.Status == nil {
				continue
			}
			progress.Update(resp.Status)
			if !resp.Status.Status.IsActive() {
				return originalErr
			}
		}
	}
}

// Status polls of a dispatched run start at statusPollMinInterval and slow
// down to statusPollMaxInterval while the run shows no change.
const (
	statusPollMinInterval = time.Second
	statusPollMaxInterval = 5 * time.Second
)

// statusPollBackoff spaces status polls. The interval doubles after each
// poll that shows no change, up to statusPollMaxInterval, and returns to
// statusPollMinInterval after a change.
type statusPollBackoff struct {
	interval time.Duration
}

func (b *statusPollBackoff) next(changed bool) time.Duration {
	if changed || b.interval == 0 {
		b.interval = statusPollMinInterval
	} else {
		b.interval = min(2*b.interval, statusPollMaxInterval)
	}
	return b.interval
}

// sameRunProgress reports whether two polled statuses show the same run
// status, worker, and step states, which is all the progress display shows.
func sameRunProgress(a, b *ir.DAGRunStatus) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Status != b.Status || a.WorkerID != b.WorkerID || len(a.Nodes) != len(b.Nodes) {
		return false
	}
	for i := range a.Nodes {
		if a.Nodes[i].Status != b.Nodes[i].Status {
			return false
		}
	}
	return true
}

// waitForDAGCompletionWithProgress polls the coordinator until the DAG run completes.
// Progress display is managed by the caller. after paces the polls.
func waitForDAGCompletionWithProgress(ctx *Context, d *ir.DAG, dagRunID string, coordinatorCli coordinator.Client, progress *RemoteProgressDisplay, after func(time.Duration) <-chan time.Time) error {
	var backoff statusPollBackoff
	var last *ir.DAGRunStatus
	wait := after(backoff.next(true))

	logTicker := time.NewTicker(15 * time.Second)
	defer logTicker.Stop()

	var consecutiveErrors int
	const maxConsecutiveErrors = 10 // Fail after 10 consecutive errors (10 seconds)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()

		case <-logTicker.C:
			if progress == nil {
				// Only log if not showing progress (progress display shows its own updates)
				logger.Info(ctx, "Waiting for DAG completion...", tag.RunID(dagRunID))
			}

		case <-wait:
			resp, err := coordinatorCli.GetDAGRunStatus(ctx, d.Name, dagRunID, nil)
			if err != nil {
				consecutiveErrors++
				logger.Debug(ctx, "Failed to get status from coordinator",
					tag.Error(err), slog.Int("consecutive_errors", consecutiveErrors))

				if consecutiveErrors >= maxConsecutiveErrors {
					return fmt.Errorf("lost connection to coordinator after %d attempts: %w", consecutiveErrors, err)
				}
				// Errors keep the minimum interval so the limit above still
				// spans about ten seconds.
				wait = after(backoff.next(true))
				continue
			}
			consecutiveErrors = 0 // Reset on success

			var current *ir.DAGRunStatus
			if resp != nil {
				current = resp.Status
			}
			changed := !sameRunProgress(last, current)
			last = current
			if current == nil {
				wait = after(backoff.next(changed))
				continue
			}

			// Update progress display with current status
			if progress != nil {
				progress.Update(resp.Status)
			}

			dagStatus := resp.Status
			if dagStatus.Status.IsTerminal() {
				if dagStatus.Status.IsSuccess() {
					logger.Info(ctx, "DAG completed successfully", tag.RunID(dagRunID))
					return nil
				}
				if runError := dagStatus.ErrorText(); runError != "" {
					return fmt.Errorf("DAG run failed with status %s: %s", dagStatus.Status, runError)
				}
				return fmt.Errorf("DAG run failed with status: %s", dagStatus.Status)
			}
			wait = after(backoff.next(changed))
		}
	}
}
