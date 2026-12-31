// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/connection/identity"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/agent"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/spf13/cobra"
)

var dryFlags = []commandLineFlag{paramsFlag, nameFlag, profileFlag, noReuseFlag, dryFormatFlag, scheduledAtFlag}

// Dry returns the cobra command for dry-run simulation.
func Dry() *cobra.Command {
	return NewCommand(
		&cobra.Command{
			Use:   "dry [flags] <DAG definition> [-- param1 param2 ...]",
			Short: "Simulate a DAG-run without executing actual commands",
			Long: `Perform a dry-run simulation of a DAG-run without executing any real actions.

This command simulates the DAG-run based on the provided DAG definition,
without producing any side effects or running actual commands.

Parameters after the "--" separator are passed as execution parameters (either positional or key=value pairs),
allowing you to test different parameter configurations.

--format json writes one JSON object to stdout, {"checks":[...]}, and omits the run summary. text, the default, keeps warnings on stderr and the summary on stdout. A check does not change the exit status.

--scheduled-at simulates the run of a schedule slot, including one that has not come yet, and prints the slot and the window it owns.

Example:
  dagu dry my_dag.yaml -- P1=foo P2=bar
  dagu dry --format json my_dag.yaml
  dagu dry --scheduled-at 2026-11-30 my_dag.yaml
`,
			Args: cobra.MinimumNArgs(1),
		}, dryFlags,
		runDry,
	)
}

// runDry executes a dry-run simulation of the specified DAG.
func runDry(ctx *Context, args []string) error {
	format, err := outputFormatParam(ctx)
	if err != nil {
		return err
	}

	dag, err := loadDAGForDryRun(ctx, args)
	if err != nil {
		return err
	}

	if err := dag.Validate(); err != nil {
		return fmt.Errorf("validation failed for %s: %w", args[0], err)
	}

	dagRunID, err := genRunID()
	if err != nil {
		return fmt.Errorf("failed to generate dag-run ID: %w", err)
	}

	logFile, err := ctx.OpenLogFile(dag, dagRunID)
	if err != nil {
		return fmt.Errorf("failed to initialize log file for dag-run %s: %w", dag.Name, err)
	}
	defer func() { _ = logFile.Close() }()

	ctx.LogToFile(logFile)

	dagRepository, err := ctx.dagRepository(dagRepositoryConfig{
		SearchPaths: dag.ChildDirs(),
	})
	if err != nil {
		return err
	}

	as := ctx.runtimeStores()
	profileName, err := runtimeProfileNameParam(ctx)
	if err != nil {
		return err
	}
	noReuse, err := ctx.Command.Flags().GetBool("no-reuse")
	if err != nil {
		return err
	}
	// A dry run starts nothing, so it may preview a slot that has not come.
	slot, err := runSlotParams(ctx, dag, profileName, true)
	if err != nil {
		return err
	}
	slot = withDefaultSlot(ctx, dag, profileName, slot)
	dates, err := slotDates(ctx, dag, profileName, slot)
	if err != nil {
		return err
	}

	recordings, err := ctx.recordingsDir(ctx.inLibrary())
	if err != nil {
		return err
	}
	namespaceData, err := ctx.namespaceDataDir()
	if err != nil {
		return err
	}
	ag := agent.New(
		dagRunID,
		dag,
		filepath.Dir(logFile.Name()),
		logFile.Name(),
		ctx.DAGRunMgr,
		dagRepository,
		agent.Options{
			Dry:                      true,
			RunStateStore:            persis.NewRunStateStore(ctx.Persistence.DAGRunRepository, nil),
			StateStore:               ctx.Persistence.StateStore,
			RecordingsDir:            recordings,
			NamespaceDataDir:         namespaceData,
			MaterializationStore:     as.MaterializationStore,
			NoReuse:                  noReuse,
			SecretStore:              as.SecretStore,
			SecretReferenceResolver:  as.SecretResolver,
			ConnectionChecker:        as.Connections,
			IdentitySource:           as.identitySource("local", identity.Run{DAG: dag, ID: dagRunID}),
			ProfileStore:             as.ProfileStore,
			ProfileResolver:          as.ProfileResolver,
			ProfileName:              profileName,
			ServiceRegistry:          ctx.Persistence.ServiceRegistry,
			SubWorkflowRunnerFactory: ctx.SubWorkflowRunnerFactory(as, "local"),
			RootDAGRun:               ir.NewDAGRunRef(dag.Name, dagRunID),
			PeerConfig:               ctx.Config.Core.Peer,
			DefaultExecMode:          ctx.Config.DefaultExecMode,
			ScheduleTime:             slot.scheduleTime,
			ScheduleWindow:           slot.window,
			Dates:                    dates,
			DefaultSlot:              slot.isDefault,
			DAGRunLogDir:             ctx.namespacePaths().LogDir,
			DAGRunArtifactDir:        ctx.namespacePaths().ArtifactDir,
		},
	)

	listenSignals(ctx, ag)

	if err := ag.Run(ctx); err != nil {
		return fmt.Errorf("failed to execute dag-run %s (dag-run ID: %s): %w", dag.Name, dagRunID, err)
	}

	if format == "json" {
		return writeDryRunJSON(ctx.Command.OutOrStdout(), ag.DryRunChecks())
	}

	if slot.scheduleTime != "" {
		writeDrySlot(ctx.Command.OutOrStdout(), slot, ctx.Config.Core.Location)
	}
	if len(dates) > 0 {
		writeDryDates(ctx.Command.OutOrStdout(), dates)
	}
	ag.PrintSummary(ctx)

	return nil
}

func outputFormatParam(ctx *Context) (string, error) {
	format, err := ctx.StringParam("format")
	if err != nil {
		return "", err
	}
	switch format {
	case "", "text":
		return "text", nil
	case "json":
		return "json", nil
	default:
		return "", fmt.Errorf("--format %q: use text or json", format)
	}
}

func writeDryRunJSON(out io.Writer, checks []runtime.DryRunCheck) error {
	if checks == nil {
		checks = []runtime.DryRunCheck{}
	}
	payload := struct {
		Checks []runtime.DryRunCheck `json:"checks"`
	}{Checks: checks}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(payload)
}

// writeDrySlot prints the slot a dry run simulates and the window it owns, in
// the zone of its schedule. A zone with no IANA name is the server zone.
func writeDrySlot(out io.Writer, slot runSlot, serverZone *time.Location) {
	at, err := stringutil.ParseTime(slot.scheduleTime)
	if err != nil {
		return
	}
	zone, err := time.LoadLocation(slot.window.Timezone)
	if err != nil {
		zone = serverZone
	}
	format := func(t time.Time) string {
		if t.IsZero() {
			return "none"
		}
		return t.In(zone).Format(time.RFC3339)
	}
	defaultNote := ""
	if slot.isDefault {
		defaultNote = ", the default slot"
	}
	_, _ = fmt.Fprintf(out, "Scheduled at: %s (%s%s)\n", format(at), slot.window.Timezone, defaultNote)
	_, _ = fmt.Fprintf(out, "Window:       %s to %s\n", format(slot.window.Start), format(at))
	_, _ = fmt.Fprintf(out, "Next fire:    %s\n", format(slot.window.Next))
}

// writeDryDates prints the dates a dry run resolved, one per line, a list
// as its values.
func writeDryDates(out io.Writer, dates []ir.DateValue) {
	_, _ = fmt.Fprintln(out, "Dates:")
	w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	for _, date := range dates {
		value := date.Value
		if date.List {
			value = "[" + strings.Join(date.Values, ", ") + "]"
		}
		_, _ = fmt.Fprintf(w, "  %s\t%s\n", date.Name, value)
	}
	_ = w.Flush()
}

// loadDAGForDryRun loads the DAG with parameters from flags or command-line arguments.
func loadDAGForDryRun(ctx *Context, args []string) (*ir.DAG, error) {
	var loadOpts []spec.LoadOption

	nameOverride, err := ctx.StringParam("name")
	if err != nil {
		return nil, fmt.Errorf("failed to get name override: %w", err)
	}
	if nameOverride != "" {
		loadOpts = append(loadOpts, spec.WithName(nameOverride))
	}

	if argsLenAtDash := ctx.Command.ArgsLenAtDash(); argsLenAtDash != -1 {
		loadOpts = append(loadOpts, spec.WithParams(args[argsLenAtDash:]))
	} else {
		params, err := ctx.StringParam("params")
		if err != nil {
			return nil, fmt.Errorf("failed to get parameters: %w", err)
		}
		loadOpts = append(loadOpts, spec.WithParams(stringutil.RemoveQuotes(params)))
	}

	dag, err := ctx.loadDAGArg(args[0], loadOpts...)
	if err != nil {
		return nil, fmt.Errorf("failed to load DAG from %s: %w", args[0], err)
	}

	return dag, nil
}
