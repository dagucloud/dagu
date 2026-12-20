// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/dagucloud/dagu/v2/internal/backfill"
	"github.com/dagucloud/dagu/v2/internal/dagsettings"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/workspace"
	"github.com/spf13/cobra"
)

const (
	backfillTimeLayout = "2006-01-02 15:04"
	// backfillPlanEdgeRows is how many slots the text plan shows at each end.
	backfillPlanEdgeRows = 3
	backfillFormatText   = "text"
	backfillFormatJSON   = "json"
	// backfillWatchInterval is how often status --watch reads the backfill.
	backfillWatchInterval = 2 * time.Second
)

var (
	backfillFromFlag = commandLineFlag{
		name:  "from",
		usage: "First slot, inclusive: a date, a time (2006-01-02T15:04), or RFC 3339",
	}
	backfillToFlag = commandLineFlag{
		name:  "to",
		usage: "Last slot, inclusive (default: now)",
	}
	backfillByFlag = commandLineFlag{
		name:  "by",
		usage: "A dates entry; --from and --to then name its dates rather than fire times",
	}
	backfillSlotFlag = commandLineFlag{
		name:          "slot",
		usage:         "A slot to run; repeatable. Excludes --from, --to, and --rerun",
		isStringArray: true,
	}
	backfillRerunFlag = commandLineFlag{
		name:         "rerun",
		usage:        "Slots that already have a run to run again: none, failed, or all",
		defaultValue: string(backfill.RerunNone),
	}
	backfillMaxConcurrencyFlag = commandLineFlag{
		name:         "max-concurrency",
		usage:        "Runs of this backfill allowed at once",
		defaultValue: "1",
	}
	backfillOnFailureFlag = commandLineFlag{
		name:         "on-failure",
		usage:        "What to do after a slot fails: stop or continue",
		defaultValue: string(backfill.OnFailureStop),
	}
	backfillParamsFlag = commandLineFlag{
		name:  "params",
		usage: "Params for every run (default: the DAG's defaults)",
	}
	backfillDryRunFlag = commandLineFlag{
		name:   "dry-run",
		usage:  "Print the plan and start nothing",
		isBool: true,
	}
	backfillFormatFlag = commandLineFlag{
		name:         "format",
		usage:        "Plan output: text or json",
		defaultValue: backfillFormatText,
	}
	backfillWatchFlag = commandLineFlag{
		name:   "watch",
		usage:  "Follow the backfill until it ends; exit 0 only when it succeeds",
		isBool: true,
	}
	backfillYesFlag = commandLineFlag{
		name:      "yes",
		shorthand: "y",
		usage:     "Start without asking",
		isBool:    true,
	}
)

// Backfill creates the 'backfill' command group.
func Backfill() *cobra.Command {
	cmd := newCommandGroup(&cobra.Command{
		Use:   "backfill",
		Short: "Run a scheduled DAG for past schedule slots",
		Long: `A backfill runs a DAG once for each past slot of its schedule that needs
a run, oldest first. Each run gets its slot's scheduled time and window.
The scheduler starts the runs through the DAG's queue.`,
	})
	cmd.AddCommand(backfillStartCommand())
	cmd.AddCommand(backfillLsCommand())
	cmd.AddCommand(backfillStatusCommand())
	cmd.AddCommand(backfillCancelCommand())
	cmd.AddCommand(backfillResumeCommand())
	return cmd
}

var backfillStopRunningFlag = commandLineFlag{
	name:   "stop-running",
	usage:  "Also stop the backfill's runs that are running or waiting",
	isBool: true,
}

func backfillCancelCommand() *cobra.Command {
	return NewCommand(&cobra.Command{
		Use:   "cancel [flags] <backfill id>",
		Short: "Cancel a backfill",
		Long: `Cancel an open backfill. Its queued runs are withdrawn, so their slots
count as missing again, and the slots it has not reached are cancelled.
Runs already running finish, unless --stop-running stops them too.`,
		Args: cobra.ExactArgs(1),
	}, []commandLineFlag{backfillStopRunningFlag}, runBackfillCancel)
}

func runBackfillCancel(ctx *Context, args []string) error {
	stopRunning, err := ctx.Command.Flags().GetBool("stop-running")
	if err != nil {
		return err
	}
	service := &backfill.Service{Store: ctx.Persistence.BackfillStore, History: ctx.Persistence.DAGRunRepository}
	record, err := service.Cancel(ctx, args[0], backfillRunControl(ctx), stopRunning)
	switch {
	case errors.Is(err, backfill.ErrNotFound):
		return fmt.Errorf("backfill %q not found", args[0])
	case errors.Is(err, backfill.ErrEnded):
		return fmt.Errorf("backfill %s has already ended %s", record.ID, record.Status)
	case err != nil:
		return err
	}
	_, err = fmt.Fprintf(ctx.Command.OutOrStdout(), "Cancelled backfill %s.\n", record.ID)
	return err
}

func backfillResumeCommand() *cobra.Command {
	return NewCommand(&cobra.Command{
		Use:   "resume [flags] <backfill id>",
		Short: "Run the slots of a backfill that have not succeeded",
		Long: `Plan again the slots of a backfill that have not succeeded, with the DAG's
current definition, and run them in order with new runs. On an open
backfill, its queued runs are withdrawn first and its running runs finish.
--max-concurrency and --on-failure replace the backfill's.`,
		Args: cobra.ExactArgs(1),
	}, []commandLineFlag{
		{name: "max-concurrency", usage: "Runs of this backfill allowed at once (default: the backfill's)"},
		{name: "on-failure", usage: "What to do after a slot fails: stop or continue (default: the backfill's)"},
		backfillDryRunFlag, backfillFormatFlag, backfillYesFlag,
	}, runBackfillResume)
}

func runBackfillResume(ctx *Context, args []string) error {
	flags := ctx.Command.Flags()
	req := backfill.ResumeRequest{ID: args[0], MaxSlots: ctx.Config.Scheduler.BackfillMaxSlots}
	if value, _ := flags.GetString("max-concurrency"); value != "" {
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 {
			return fmt.Errorf("--max-concurrency must be a positive integer")
		}
		req.MaxConcurrency = n
	}
	if value, _ := flags.GetString("on-failure"); value != "" {
		onFailure, err := backfill.ParseOnFailure(value)
		if err != nil {
			return err
		}
		req.OnFailure = onFailure
	}
	dryRun, _ := flags.GetBool("dry-run")
	yes, _ := flags.GetBool("yes")
	format, _ := flags.GetString("format")
	if format != backfillFormatText && format != backfillFormatJSON {
		return fmt.Errorf("invalid --format %q: use text or json", format)
	}
	if !dryRun && !yes && (format == backfillFormatJSON || !isTerminal(os.Stdin)) {
		return errors.New("no terminal to confirm the resume on; pass --yes to resume")
	}

	record, err := ctx.Persistence.BackfillStore.Get(ctx, args[0])
	if errors.Is(err, backfill.ErrNotFound) {
		return fmt.Errorf("backfill %q not found", args[0])
	}
	if err != nil {
		return err
	}
	dag, err := loadBackfillDAG(ctx, record.DAGFile)
	if err != nil {
		return fmt.Errorf("load the DAG's current definition: %w", err)
	}
	req.DAG = dag
	req.Schedule = backfill.SlotSchedule{Schedules: dag.Schedule, Profile: record.Options.Profile, Location: ctx.Config.Core.Location}
	service := &backfill.Service{Store: ctx.Persistence.BackfillStore, History: ctx.Persistence.DAGRunRepository}
	control := backfillRunControl(ctx)

	req.DryRun = true
	shown, err := service.Resume(ctx, req, control)
	if err != nil {
		return err
	}
	out := ctx.Command.OutOrStdout()
	options := record.Options
	if req.MaxConcurrency > 0 {
		options.MaxConcurrency = req.MaxConcurrency
	}
	if req.OnFailure != "" {
		options.OnFailure = req.OnFailure
	}
	if format == backfillFormatJSON {
		if dryRun {
			return json.NewEncoder(out).Encode(shown.Plan)
		}
	} else if err := showBackfillPlan(ctx, out, dag, shown.Plan, options); err != nil {
		return err
	}
	runs := len(shown.Plan.Runs())
	if dryRun {
		return nil
	}
	if runs == 0 {
		_, err := fmt.Fprintln(out, "Nothing to run.")
		return err
	}
	if !yes && !confirmAction(fmt.Sprintf("Resume with %s?", countRuns(runs))) {
		_, err := fmt.Fprintln(out, "Cancelled.")
		return err
	}
	req.DryRun = false
	req.Revision = shown.Plan.Revision
	result, err := service.Resume(ctx, req, control)
	if errors.Is(err, backfill.ErrStalePlan) {
		return errors.New("the plan changed while it was shown; run the command again to see the new plan")
	}
	if err != nil {
		return err
	}
	if format == backfillFormatJSON {
		return json.NewEncoder(out).Encode(map[string]any{"id": result.Record.ID, "plan": result.Plan})
	}
	_, err = fmt.Fprintf(out, "Resumed backfill %s: %s.\n", result.Record.ID, countRuns(len(result.Record.Slots)))
	return err
}

// backfillRunControl reaches a backfill's runs: a queued run is withdrawn as
// dagu dequeue withdraws it, and an active one is stopped as dagu stop stops
// it.
func backfillRunControl(ctx *Context) backfill.RunControl {
	return backfill.RunControl{
		ReadRun: latestRunStatus(ctx.Persistence.DAGRunRepository),
		Withdraw: func(_ context.Context, ref ir.DAGRunRef) error {
			queueName, err := queueNameForDAGRun(ctx, ref)
			if err != nil {
				return err
			}
			return dequeueQueuedDAGRun(ctx, queueName, ref)
		},
		Stop: func(_ context.Context, ref ir.DAGRunRef) error {
			attempt, err := ctx.Persistence.DAGRunRepository.FindAttempt(ctx, ref)
			if err != nil {
				return err
			}
			dag, err := attempt.ReadDAG(ctx)
			if err != nil {
				return err
			}
			return ctx.DAGRunMgr.Stop(ctx, dag, ref.ID)
		},
	}
}

func backfillLsCommand() *cobra.Command {
	return NewCommand(&cobra.Command{
		Use:   "ls [DAG]",
		Short: "List backfills",
		Long:  `List the backfills of every DAG, or of one, oldest first.`,
		Args:  cobra.MaximumNArgs(1),
	}, nil, runBackfillLs)
}

func runBackfillLs(ctx *Context, args []string) error {
	dagName := ""
	if len(args) == 1 {
		dagName = args[0]
	}
	records, err := ctx.Persistence.BackfillStore.List(ctx, dagName)
	if err != nil {
		return err
	}
	out := ctx.Command.OutOrStdout()
	if len(records) == 0 {
		_, err := fmt.Fprintln(out, "No backfills.")
		return err
	}
	w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "ID\tDAG\tSTATUS\tSLOTS\tSUBMITTED")
	for _, record := range records {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\n", record.ID, record.DAGName, backfillStatusLabel(ctx, record),
			len(record.Slots), record.CreatedAt.In(ctx.Config.Core.Location).Format(backfillTimeLayout))
	}
	return w.Flush()
}

func backfillStatusCommand() *cobra.Command {
	return NewCommand(&cobra.Command{
		Use:   "status <backfill id>",
		Short: "Show where a backfill stands",
		Long: `Show a backfill's status and the state of each of its slots: pending,
queued, running, waiting, succeeded, failed, skipped, not run, or cancelled.

With --watch, follow the backfill, print a line each time its progress
changes, and print the status when it ends. The command then exits 0 only
when the backfill succeeded.`,
		Args: cobra.ExactArgs(1),
	}, []commandLineFlag{backfillFormatFlag, backfillWatchFlag}, runBackfillStatus)
}

func runBackfillStatus(ctx *Context, args []string) error {
	format, _ := ctx.Command.Flags().GetString("format")
	watch, _ := ctx.Command.Flags().GetBool("watch")
	out := ctx.Command.OutOrStdout()
	if !watch {
		status, err := readBackfillStatus(ctx, args[0])
		if err != nil {
			return err
		}
		return writeBackfillStatus(ctx, out, format, status)
	}

	// With JSON output, stdout carries only the final status.
	progress := out
	if format == backfillFormatJSON {
		progress = ctx.Command.ErrOrStderr()
	}
	ticker := time.NewTicker(backfillWatchInterval)
	defer ticker.Stop()
	last := ""
	for {
		status, err := readBackfillStatus(ctx, args[0])
		if err != nil {
			return err
		}
		if record := status.report.Record; !record.Open() {
			if err := writeBackfillStatus(ctx, out, format, status); err != nil {
				return err
			}
			if record.Status != backfill.StatusSucceeded {
				return fmt.Errorf("backfill %s ended %s", record.ID, record.Status)
			}
			return nil
		}
		line := status.label + ": " + backfillSlotCounts(status.report)
		if status.wait != "" {
			line += "; " + status.wait
		}
		if line != last {
			if _, err := fmt.Fprintf(progress, "%s %s\n", time.Now().In(ctx.Config.Core.Location).Format(time.TimeOnly), line); err != nil {
				return err
			}
			last = line
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// backfillStatus is where a backfill stands, as status prints it.
type backfillStatus struct {
	report backfill.Report
	label  string
	wait   string
}

func readBackfillStatus(ctx *Context, id string) (backfillStatus, error) {
	record, err := ctx.Persistence.BackfillStore.Get(ctx, id)
	if errors.Is(err, backfill.ErrNotFound) {
		return backfillStatus{}, fmt.Errorf("backfill %q not found", id)
	}
	if err != nil {
		return backfillStatus{}, err
	}
	report, err := backfill.Describe(ctx, ctx.Persistence.BackfillStore, latestRunStatus(ctx.Persistence.DAGRunRepository), record)
	if err != nil {
		return backfillStatus{}, err
	}
	wait, err := backfill.WaitReason(ctx, report, backfill.QueueView{
		Items: ctx.Persistence.QueueStore,
		Procs: ctx.Persistence.ProcRepository,
		Limit: ctx.Config.QueueLimit,
	}, ctx.Config.Core.Location)
	if err != nil {
		return backfillStatus{}, err
	}
	return backfillStatus{report: report, label: backfillStatusLabel(ctx, record), wait: wait.Reason}, nil
}

// backfillFailureLine tells a group of failed slots in one line, such as
// "2 slots at step load: connection refused (first 2025-10-02 02:00, run
// backfill-…)".
func backfillFailureLine(ctx *Context, failure backfill.Failure) string {
	var b strings.Builder
	if failure.Slots == 1 {
		b.WriteString("1 slot")
	} else {
		fmt.Fprintf(&b, "%d slots", failure.Slots)
	}
	if failure.Step != "" {
		fmt.Fprintf(&b, " at step %s", failure.Step)
	}
	if failure.Error != "" {
		fmt.Fprintf(&b, ": %s", failure.Error)
	}
	fmt.Fprintf(&b, " (first %s, run %s)", formatBackfillTime(failure.At.In(ctx.Config.Core.Location)), failure.RunID)
	return b.String()
}

func writeBackfillStatus(ctx *Context, out io.Writer, format string, status backfillStatus) error {
	record, report := status.report.Record, status.report
	if format == backfillFormatJSON {
		return json.NewEncoder(out).Encode(map[string]any{
			"id":          record.ID,
			"dag":         record.DAGName,
			"status":      status.label,
			"waiting":     status.wait,
			"counts":      report.Counts,
			"slots":       report.Slots,
			"secondsLeft": int(report.Estimate.Round(time.Second) / time.Second),
			"failures":    report.Failures,
		})
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Backfill %s of %s: %s\n", record.ID, record.DAGName, status.label)
	if status.wait != "" {
		fmt.Fprintln(&b, status.wait)
	}
	fmt.Fprintf(&b, "%d slots: %s\n", len(report.Slots), backfillSlotCounts(report))
	if report.Estimate > 0 {
		// The estimate is rough, so it is told to the minute, at least one.
		left := max(report.Estimate.Round(time.Minute), time.Minute)
		fmt.Fprintf(&b, "About %s left, at the pace of its runs so far\n", formatDurationHuman(left))
	}
	for _, failure := range report.Failures {
		fmt.Fprintf(&b, "Failed: %s\n", backfillFailureLine(ctx, failure))
	}
	b.WriteString("\n")
	if _, err := io.WriteString(out, b.String()); err != nil {
		return err
	}
	w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "SLOT\tSTATE\tRUN ID")
	for _, slot := range report.Slots {
		state := string(slot.State)
		if slot.OtherDefinition {
			state += " (older definition)"
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", formatBackfillTime(slot.At.In(ctx.Config.Core.Location)), state, slot.RunID)
	}
	return w.Flush()
}

func backfillSlotCounts(report backfill.Report) string {
	var parts []string
	for _, state := range backfill.SlotStateOrder {
		if n := report.Counts[state]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", state, n))
		}
	}
	return strings.Join(parts, ", ")
}

// latestRunStatus reads the latest status of a run.
func latestRunStatus(repository *persis.DAGRunRepository) func(context.Context, ir.DAGRunRef) (*ir.DAGRunStatus, error) {
	return func(ctx context.Context, ref ir.DAGRunRef) (*ir.DAGRunStatus, error) {
		attempt, err := repository.FindAttempt(ctx, ref)
		if err != nil {
			return nil, err
		}
		return attempt.ReadStatus(ctx)
	}
}

// backfillStatusLabel names how a backfill ended, or that it is open, and
// whether it waits for a scheduler.
func backfillStatusLabel(ctx *Context, record *backfill.Record) string {
	if !record.Open() {
		return string(record.Status)
	}
	if !schedulerRunning(ctx) {
		return "waiting for scheduler"
	}
	return "running"
}

func backfillStartCommand() *cobra.Command {
	return NewCommand(&cobra.Command{
		Use:   "start [flags] <DAG>",
		Short: "Plan and start a backfill",
		Long: `Plan a backfill over a range of slots, or the slots named with --slot,
show the plan, and start it once confirmed.

A date for --from means the start of that day, and for --to the end of it.
Dates and times without an offset are read in the schedule's time zone.
--to defaults to now, and a later --to is clamped to now.

With --by, --from and --to are dates of a dates entry: the backfill runs the
slots whose entry falls in the range, in the entry's zone, whatever its
format. For a list entry, any of its values.

Examples:
  dagu backfill start etl --from 2026-10-02 --to 2026-11-01
  dagu backfill start etl --by target_day --from 2026-10-01 --to 2026-10-31
  dagu backfill start etl --from 2026-10-02 --rerun failed --dry-run
  dagu backfill start etl --slot 2026-10-05T02:00 --slot 2026-10-09T02:00 --yes
`,
		Args: cobra.ExactArgs(1),
	}, []commandLineFlag{
		backfillFromFlag, backfillToFlag, backfillByFlag, backfillSlotFlag, backfillRerunFlag,
		backfillMaxConcurrencyFlag, backfillOnFailureFlag, backfillParamsFlag, profileFlag,
		backfillDryRunFlag, backfillFormatFlag, backfillYesFlag,
	}, runBackfillStart)
}

// backfillStartOptions are the parsed flags of 'backfill start'.
type backfillStartOptions struct {
	request backfill.Request
	dryRun  bool
	yes     bool
	format  string
}

func runBackfillStart(ctx *Context, args []string) error {
	if err := ctx.checkLibraryEnqueue(); err != nil {
		return err
	}
	opts, err := parseBackfillStartFlags(ctx)
	if err != nil {
		return err
	}
	if !opts.dryRun && !ctx.Config.Queues.Enabled {
		return errors.New("a backfill runs through the DAG's queue; set queues.enabled to true")
	}
	if !opts.dryRun && !opts.yes && (opts.format == backfillFormatJSON || !isTerminal(os.Stdin)) {
		return errors.New("no terminal to confirm the backfill on; pass --yes to start it")
	}

	dag, err := loadBackfillDAG(ctx, args[0])
	if err != nil {
		return err
	}
	// An omitted --profile is the DAG's default, the profile the scheduler
	// runs that schedule under. An explicit flag still overrides it. The
	// request records the resolved name so the dispatcher uses it.
	if strings.TrimSpace(opts.request.Profile) == "" {
		profileName, err := backfillDefaultProfile(ctx, dag)
		if err != nil {
			return err
		}
		opts.request.Profile = profileName
	}
	sched := backfill.SlotSchedule{Schedules: dag.Schedule, Profile: strings.TrimSpace(opts.request.Profile), Location: ctx.Config.Core.Location}
	planReq, options, err := opts.request.Resolve(dag, sched, ctx.Config.Scheduler.BackfillMaxSlots, time.Now())
	if err != nil {
		return err
	}
	service := &backfill.Service{Store: ctx.Persistence.BackfillStore, History: ctx.Persistence.DAGRunRepository}
	submit := backfill.SubmitRequest{Plan: planReq, Options: options, DAGFile: dag.Location, DryRun: true}

	// The plan is shown first and submitted with its revision, so the
	// backfill that starts is the one confirmed.
	shown, err := service.Submit(ctx, submit)
	if err != nil {
		return err
	}
	out := ctx.Command.OutOrStdout()
	if shown.Existing && !opts.dryRun {
		return reportBackfillSubmit(out, opts.format, shown)
	}
	if opts.format == backfillFormatJSON {
		if opts.dryRun {
			return json.NewEncoder(out).Encode(shown.Plan)
		}
	} else if err := showBackfillPlan(ctx, out, dag, shown.Plan, options); err != nil {
		return err
	}
	if opts.dryRun {
		return nil
	}
	runs := len(shown.Plan.Runs())
	if runs == 0 {
		_, err := fmt.Fprintln(out, "Nothing to run.")
		return err
	}
	if !opts.yes && !confirmAction(fmt.Sprintf("Start %s?", countRuns(runs))) {
		_, err := fmt.Fprintln(out, "Cancelled.")
		return err
	}

	submit.DryRun = false
	submit.Revision = shown.Plan.Revision
	result, err := service.Submit(ctx, submit)
	if errors.Is(err, backfill.ErrStalePlan) {
		return errors.New("the plan changed while it was shown; run the command again to see the new plan")
	}
	if err != nil {
		return err
	}
	return reportBackfillSubmit(out, opts.format, result)
}

func parseBackfillStartFlags(ctx *Context) (backfillStartOptions, error) {
	flags := ctx.Command.Flags()
	var opts backfillStartOptions
	var err error
	req := &opts.request
	if req.From, err = flags.GetString("from"); err != nil {
		return opts, err
	}
	if req.To, err = flags.GetString("to"); err != nil {
		return opts, err
	}
	if req.By, err = flags.GetString("by"); err != nil {
		return opts, err
	}
	if req.Slots, err = flags.GetStringArray("slot"); err != nil {
		return opts, err
	}
	if flags.Changed("rerun") {
		req.Rerun, _ = flags.GetString("rerun")
	}
	concurrency, _ := flags.GetString("max-concurrency")
	if req.MaxConcurrency, err = strconv.Atoi(concurrency); err != nil || req.MaxConcurrency < 1 {
		return opts, fmt.Errorf("--max-concurrency must be a positive integer")
	}
	req.OnFailure, _ = flags.GetString("on-failure")
	req.Params, _ = flags.GetString("params")
	if req.Profile, err = runtimeProfileNameParam(ctx); err != nil {
		return opts, err
	}
	if opts.dryRun, err = flags.GetBool("dry-run"); err != nil {
		return opts, err
	}
	if opts.yes, err = flags.GetBool("yes"); err != nil {
		return opts, err
	}
	opts.format, _ = flags.GetString("format")
	if opts.format != backfillFormatText && opts.format != backfillFormatJSON {
		return opts, fmt.Errorf("invalid --format %q: use text or json", opts.format)
	}
	return opts, nil
}

// backfillDefaultProfile resolves the profile a backfill uses when
// --profile is omitted, the same way the scheduler chooses a DAG's default.
func backfillDefaultProfile(ctx *Context, dag *ir.DAG) (string, error) {
	if ctx == nil || ctx.settings == nil || dag == nil {
		return "", nil
	}
	settings, err := ctx.settings.DAGSettingsStore()
	if err != nil {
		return "", fmt.Errorf("resolve the DAG's profile: %w", err)
	}
	workspaceName, err := backfillWorkspaceName(dag)
	if err != nil {
		return "", fmt.Errorf("resolve the DAG's profile: %w", err)
	}
	// While namespaces are on, a workspace chooses no DAG's default profile.
	if ctx.Config != nil && ctx.Config.NamespacesEnabled {
		workspaceName = ""
	}
	profileName, err := dagsettings.ResolveProfile(
		ctx, settings, ctx.settings.ProfileStore(ctx), backfillDefinitionID(dag), workspaceName,
	)
	if err != nil {
		return "", fmt.Errorf("resolve the DAG's profile: %w", err)
	}
	return profileName, nil
}

// backfillDefinitionID is the identity the scheduler stores a DAG's settings
// under: the file name without its extension.
func backfillDefinitionID(dag *ir.DAG) string {
	if dag == nil {
		return ""
	}
	if id := dag.FileName(); id != "" {
		return id
	}
	return dag.Name
}

func backfillWorkspaceName(dag *ir.DAG) (string, error) {
	if dag == nil {
		return "", nil
	}
	name, state := workspace.WorkspaceLabelFromLabels(dag.Labels)
	switch state {
	case workspace.WorkspaceLabelValid:
		return name, nil
	case workspace.WorkspaceLabelMissing:
		return "", nil
	case workspace.WorkspaceLabelInvalid:
		return "", errors.New("invalid workspace label")
	default:
		return "", nil
	}
}

func loadBackfillDAG(ctx *Context, name string) (*ir.DAG, error) {
	dag, err := ctx.loadDAGArg(name,
		spec.WithoutEval(),
		spec.WithCalendarsDir(ctx.Config.Paths.CalendarsDir),
	)
	if err != nil {
		return nil, err
	}
	if ctx.namespaceStores != nil {
		if err := ctx.namespaceStores.CheckStart(ctx, dag.Location); err != nil {
			return nil, err
		}
	}
	return dag, nil
}

// showBackfillPlan prints a plan with how it would run on the DAG's queue
// and what the operator should know before starting it.
func showBackfillPlan(ctx *Context, out io.Writer, dag *ir.DAG, plan backfill.Plan, options backfill.Options) error {
	outlook, err := backfill.LoadOutlook(ctx, ctx.Persistence.DAGRunRepository, dag, options.MaxConcurrency, ctx.Config.QueueLimit(dag.ProcGroup()))
	if err != nil {
		return err
	}
	suspended, err := ctx.Persistence.DAGRepository.IsSuspended(ctx, dag.SuspendFlagName())
	given, _ := spec.ParamNames(options.Params)
	warnings := plan.Warnings(backfill.WarningInput{
		SchedulerRunning: schedulerRunning(ctx),
		Suspended:        err == nil && suspended,
		DAG:              dag,
		Outlook:          outlook,
		GivenParams:      given,
	})
	return renderBackfillPlan(out, plan, options, outlook, warnings)
}

func schedulerRunning(ctx *Context) bool {
	if ctx.Persistence.ServiceRegistry == nil {
		return false
	}
	members, err := ctx.Persistence.ServiceRegistry.GetServiceMembers(ctx, serviceregistry.ServiceNameScheduler)
	if err != nil {
		return false
	}
	for _, member := range members {
		if member.Status == serviceregistry.ServiceStatusActive {
			return true
		}
	}
	return false
}

func renderBackfillPlan(out io.Writer, plan backfill.Plan, options backfill.Options, outlook backfill.Outlook, warnings []string) error {
	var b strings.Builder
	zone := ""
	if len(plan.Slots) > 0 {
		zone = ", " + plan.Slots[0].Window.Timezone
	}
	fmt.Fprintf(&b, "Backfill %s%s, --rerun %s\n\n", plan.DAGName, zone, plan.Rerun)
	if len(plan.Slots) == 0 {
		b.WriteString("No slots in the range.\n")
		_, err := io.WriteString(out, b.String())
		return err
	}
	first, last := plan.Slots[0], plan.Slots[len(plan.Slots)-1]
	fmt.Fprintf(&b, "Fires       %s to %s\n", formatBackfillTime(first.At), formatBackfillTime(last.At))
	if !first.Window.Start.IsZero() {
		fmt.Fprintf(&b, "Windows     %s to %s\n", formatBackfillTime(first.Window.Start.In(first.At.Location())), formatBackfillTime(last.At))
	}
	entry := plan.LoadsEntry()
	if from, to := loadsRange(plan, entry); from != "" {
		fmt.Fprintf(&b, "Loads       %s to %s (%s)\n", from, to, entry)
	}
	if plan.Clamped {
		fmt.Fprintf(&b, "--to clamped to now, %s\n", formatBackfillTime(plan.To.In(first.At.Location())))
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "%d slots: %s\n", len(plan.Slots), backfillActionCounts(plan))
	fmt.Fprintf(&b, "Concurrency %d (queue limit %d), on failure %s\n", outlook.Concurrency, outlook.QueueLimit, options.OnFailure)
	if estimate := outlook.Estimate(len(plan.Runs())); estimate > 0 {
		fmt.Fprintf(&b, "Estimate %s from recent runs\n", formatDurationHuman(estimate.Round(time.Minute)))
	}
	b.WriteString("\n")
	if _, err := io.WriteString(out, b.String()); err != nil {
		return err
	}

	w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	loadsHeader := ""
	if entry != "" {
		loadsHeader = strings.ToUpper(entry) + "\t"
	}
	_, _ = fmt.Fprintf(w, "SLOT\tWINDOW START\t%sACTION\n", loadsHeader)
	for i, slot := range plan.Slots {
		if len(plan.Slots) > 2*backfillPlanEdgeRows && i == backfillPlanEdgeRows {
			_, _ = fmt.Fprintln(w, "...\t\t")
		}
		if len(plan.Slots) > 2*backfillPlanEdgeRows && i >= backfillPlanEdgeRows && i < len(plan.Slots)-backfillPlanEdgeRows {
			continue
		}
		windowStart := ""
		if !slot.Window.Start.IsZero() {
			windowStart = formatBackfillTime(slot.Window.Start.In(slot.At.Location()))
		}
		action := string(slot.Action)
		if !slot.CoveredAt.IsZero() {
			action += fmt.Sprintf(" (run of %s)", formatBackfillTime(slot.CoveredAt.In(slot.At.Location())))
		}
		loads := ""
		if entry != "" {
			loads = slotLoads(slot, entry) + "\t"
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s%s\n", formatBackfillTime(slot.At), windowStart, loads, action)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	for _, warning := range warnings {
		if _, err := fmt.Fprintf(out, "\nWarning: %s", warning); err != nil {
			return err
		}
	}
	if len(warnings) > 0 {
		_, err := fmt.Fprintln(out)
		return err
	}
	return nil
}

// loadsRange returns the first and last value of entry over the slots the
// plan runs, or empty strings when they have none.
func loadsRange(plan backfill.Plan, entry string) (string, string) {
	var values []string
	for _, slot := range plan.Runs() {
		for _, date := range slot.Dates {
			if date.Name != entry {
				continue
			}
			if date.List {
				values = append(values, date.Values...)
			} else {
				values = append(values, date.Value)
			}
		}
	}
	if len(values) == 0 {
		return "", ""
	}
	return values[0], values[len(values)-1]
}

// slotLoads shows a slot's value of entry: the date, or a list's first and
// last value.
func slotLoads(slot backfill.PlanSlot, entry string) string {
	for _, date := range slot.Dates {
		if date.Name != entry {
			continue
		}
		switch {
		case !date.List:
			return date.Value
		case len(date.Values) == 0:
			return "-"
		case len(date.Values) == 1:
			return date.Values[0]
		default:
			return date.Values[0] + ".." + date.Values[len(date.Values)-1]
		}
	}
	return ""
}

func backfillActionCounts(plan backfill.Plan) string {
	counts := map[backfill.Action]int{}
	for _, slot := range plan.Slots {
		counts[slot.Action]++
	}
	var parts []string
	for _, action := range []backfill.Action{backfill.ActionRun, backfill.ActionSkipSucceeded, backfill.ActionSkipFailed, backfill.ActionSkipActive} {
		if counts[action] > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", strings.ReplaceAll(string(action), ":", ""), counts[action]))
		}
	}
	return strings.Join(parts, ", ")
}

func countRuns(n int) string {
	if n == 1 {
		return "1 run"
	}
	return fmt.Sprintf("%d runs", n)
}

func formatBackfillTime(t time.Time) string {
	return t.Format(backfillTimeLayout)
}

func reportBackfillSubmit(out io.Writer, format string, result backfill.SubmitResult) error {
	if format == backfillFormatJSON {
		payload := map[string]any{"plan": result.Plan}
		if result.Record != nil {
			payload["id"] = result.Record.ID
			payload["existing"] = result.Existing
		}
		return json.NewEncoder(out).Encode(payload)
	}
	switch {
	case result.Record == nil:
		_, err := fmt.Fprintln(out, "Nothing to run.")
		return err
	case result.Existing:
		_, err := fmt.Fprintf(out, "Backfill %s with the same options is already open.\n", result.Record.ID)
		return err
	default:
		_, err := fmt.Fprintf(out, "Started backfill %s: %s.\n", result.Record.ID, countRuns(len(result.Record.Slots)))
		return err
	}
}
