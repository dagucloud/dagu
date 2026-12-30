// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"fmt"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/spf13/cobra"
)

// Rm creates and returns a cobra command for removing DAG history and/or definitions.
func Rm() *cobra.Command {
	return NewCommand(
		&cobra.Command{
			Use:   "rm [flags] <DAG>",
			Short: "Remove DAG run history and/or DAG definition",
			Long: `Remove DAG run history and/or the DAG YAML definition.

At least one of --history (-H) or --definition (-d) is required.

Flags:
  -H, --history       Delete run history for the DAG
  -d, --definition    Delete the DAG YAML definition
  -t, --older-than    With --history: delete runs older than a duration
                      (e.g. 10d, 24h, 1w). Omitted = delete all history
  -f, --force         Skip confirmation prompt
      --dry-run       Preview what would be deleted without deleting

Active runs are never deleted from history. Deleting all history also clears
the replay caches of the DAG's browser and computer steps on this host.
Definition deletion is refused while the DAG has alive processes.

With --definition, identify the DAG by filename, stem, or configured path.

Examples:
  dagu rm -H my-workflow                 # Delete all history (with confirmation)
  dagu rm -H -t 10d my-workflow          # Delete history older than 10 days
  dagu rm -H -t 24h -f my-workflow       # Delete history older than 24h, no prompt
  dagu rm -H --dry-run my-workflow       # Preview history removals without deleting
  dagu rm -d my-workflow                 # Delete DAG YAML definition
  dagu rm -H -d my-workflow              # Delete history and definition
`,
			Args: cobra.ExactArgs(1),
		},
		rmFlags,
		runRm,
	)
}

var rmFlags = []commandLineFlag{
	rmHistoryFlag,
	rmDefinitionFlag,
	rmOlderThanFlag,
	rmForceFlag,
	dryRunFlag,
}

type rmOptions struct {
	dagName       string
	definitionID  string
	deleteHist    bool
	deleteDef     bool
	olderThan     string
	dryRun        bool
	skipConfirm   bool
	retentionDays *int // when set (cleanup alias), use day-based retention instead of olderThan
	// libraryDef marks a definition in the shared library, which every
	// namespace runs.
	libraryDef bool
}

func runRm(ctx *Context, args []string) error {
	deleteHist, _ := ctx.Command.Flags().GetBool("history")
	deleteDef, _ := ctx.Command.Flags().GetBool("definition")
	force, _ := ctx.Command.Flags().GetBool("force")
	dryRun, _ := ctx.Command.Flags().GetBool("dry-run")
	olderThan, err := ctx.StringParam("older-than")
	if err != nil {
		return fmt.Errorf("failed to get older-than: %w", err)
	}

	if !deleteHist && !deleteDef {
		return fmt.Errorf("at least one of --history (-H) or --definition (-d) is required")
	}
	if olderThan != "" && !deleteHist {
		return fmt.Errorf("--older-than (-t) requires --history (-H)")
	}

	var dagName string
	definitionID := ""
	libraryDef := false
	if deleteDef {
		dag, err := ctx.Persistence.DAGRepository.GetMetadata(ctx, args[0])
		if err != nil {
			return fmt.Errorf("failed to resolve DAG definition %q: %w", args[0], err)
		}
		dagName = dag.Name
		definitionID = args[0]
		// A bare name can resolve to a library file, so the file decides,
		// also whose runs and recordings go with it.
		if libraryDef, err = ctx.libraryDAGFile(dag.Location); err != nil {
			return fmt.Errorf("failed to resolve DAG definition %q: %w", args[0], err)
		}
		if libraryDef {
			if ctx, err = ctx.inLibraryOf([]string{dag.Location}); err != nil {
				return err
			}
		}
	} else {
		dagName, err = extractDAGName(ctx, args[0])
		if err != nil {
			return fmt.Errorf("failed to extract DAG name: %w", err)
		}
	}

	return executeRm(ctx, rmOptions{
		dagName:      dagName,
		definitionID: definitionID,
		libraryDef:   libraryDef,
		deleteHist:   deleteHist,
		deleteDef:    deleteDef,
		olderThan:    olderThan,
		dryRun:       dryRun,
		skipConfirm:  force,
	})
}

func executeRm(ctx *Context, opts rmOptions) error {
	if opts.deleteDef {
		if err := ensureNoActiveRuns(ctx, opts.dagName, opts.libraryDef); err != nil {
			return err
		}
	}

	if opts.dryRun {
		return previewRm(ctx, opts)
	}

	actionDesc := buildRmActionDesc(opts)

	if !opts.skipConfirm {
		fmt.Printf("This will delete %s.\n", actionDesc)
		if opts.deleteHist {
			fmt.Println("Active runs will be preserved.")
		}
		if !confirmAction("Continue?") {
			fmt.Println("Cancelled.")
			return nil
		}
	}

	if opts.deleteHist {
		runIDs, err := removeHistory(ctx, opts)
		if err != nil {
			return err
		}
		if !ctx.Quiet {
			if len(runIDs) == 0 {
				fmt.Printf("No runs to delete for DAG %q\n", opts.dagName)
			} else {
				fmt.Printf("Successfully removed %d run(s) for DAG %q\n", len(runIDs), opts.dagName)
			}
		}
		if removesReplayCaches(opts) {
			for _, cache := range replayCaches {
				store, err := cache.open(ctx)
				if err != nil {
					return err
				}
				steps, err := store.Clear(opts.dagName, "")
				if err != nil {
					return fmt.Errorf("failed to clear %s replay cache for %q: %w", cache.kind, opts.dagName, err)
				}
				if !ctx.Quiet && len(steps) > 0 {
					fmt.Printf("Removed %s replay cache for %d step(s) of DAG %q\n", cache.kind, len(steps), opts.dagName)
				}
			}
		}
	}

	if opts.deleteDef {
		if err := ensureNoActiveRuns(ctx, opts.dagName, opts.libraryDef); err != nil {
			return err
		}
		if err := ctx.Persistence.DAGRepository.Delete(ctx, opts.definitionID); err != nil {
			return fmt.Errorf("failed to delete DAG definition %q: %w", opts.dagName, err)
		}
		if !ctx.Quiet {
			fmt.Printf("Successfully deleted DAG definition %q\n", opts.dagName)
		}
	}

	return nil
}

func buildRmActionDesc(opts rmOptions) string {
	var parts []string
	if opts.deleteHist {
		switch {
		case opts.retentionDays != nil && *opts.retentionDays > 0:
			parts = append(parts, fmt.Sprintf("history older than %d days for DAG %q", *opts.retentionDays, opts.dagName))
		case opts.olderThan != "":
			parts = append(parts, fmt.Sprintf("history older than %s for DAG %q", opts.olderThan, opts.dagName))
		case removesReplayCaches(opts):
			parts = append(parts, fmt.Sprintf("all history and replay caches for DAG %q", opts.dagName))
		default:
			parts = append(parts, fmt.Sprintf("all history for DAG %q", opts.dagName))
		}
	}
	if opts.deleteDef {
		parts = append(parts, fmt.Sprintf("DAG definition %q", opts.dagName))
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return parts[0] + " and " + parts[1]
}

func previewRm(ctx *Context, opts rmOptions) error {
	if !opts.deleteHist {
		if !ctx.Quiet {
			fmt.Printf("Dry run: would delete DAG definition %q\n", opts.dagName)
		}
		return nil
	}

	runIDs, err := removeHistory(ctx, opts)
	if err != nil {
		return fmt.Errorf("failed to check history for %q: %w", opts.dagName, err)
	}

	if len(runIDs) == 0 {
		fmt.Printf("Dry run: No runs to delete for DAG %q\n", opts.dagName)
	} else {
		fmt.Printf("Dry run: Would delete %d run(s) for DAG %q:\n", len(runIDs), opts.dagName)
		for _, runID := range runIDs {
			fmt.Printf("  - %s\n", runID)
		}
	}

	if removesReplayCaches(opts) {
		for _, cache := range replayCaches {
			store, err := cache.open(ctx)
			if err != nil {
				return err
			}
			steps, err := store.Steps(opts.dagName)
			if err != nil {
				return fmt.Errorf("failed to check %s replay cache for %q: %w", cache.kind, opts.dagName, err)
			}
			if len(steps) > 0 {
				fmt.Printf("Dry run: Would also delete %s replay cache for %d step(s) of DAG %q\n", cache.kind, len(steps), opts.dagName)
			}
		}
	}

	if opts.deleteDef && !ctx.Quiet {
		fmt.Printf("Dry run: Would also delete DAG definition %q\n", opts.dagName)
	}
	return nil
}

// removesReplayCaches reports whether the command deletes all of the DAG's
// history, which also clears the replay caches of its browser and computer
// steps. A nil retention (rm) and a retention of zero days (cleanup's
// default) both mean all history. A positive retention or an older-than
// filter keeps the caches.
func removesReplayCaches(opts rmOptions) bool {
	allHistory := opts.retentionDays == nil || *opts.retentionDays == 0
	return opts.deleteHist && opts.olderThan == "" && allHistory
}

func removeHistory(ctx *Context, opts rmOptions) ([]string, error) {
	retentionDays := 0
	// An operator's removal, unlike automatic retention, makes the removed
	// runs stop counting for their schedule slots.
	removeOptions := persis.DAGRunRetentionOptions{DropSlots: true}
	if opts.dryRun {
		removeOptions.DryRun = true
	}

	switch {
	case opts.retentionDays != nil:
		retentionDays = *opts.retentionDays
	case opts.olderThan != "":
		dur, err := parseRelativeDuration(opts.olderThan)
		if err != nil {
			return nil, fmt.Errorf("invalid --older-than value %q: %w. Valid formats: 7d, 24h, 1w", opts.olderThan, err)
		}
		cutoff := time.Now().UTC().Add(-dur)
		removeOptions.OlderThan = &cutoff
	}

	runIDs, err := ctx.Persistence.DAGRunRepository.RemoveOldDAGRuns(ctx, opts.dagName, retentionDays, removeOptions)
	if err != nil {
		return nil, fmt.Errorf("failed to remove history for %q: %w", opts.dagName, err)
	}
	return runIDs, nil
}

// ensureNoActiveRuns refuses to delete the definition of dagName while a run
// of it is active. library marks a definition in the shared library.
func ensureNoActiveRuns(ctx *Context, dagName string, library bool) error {
	procs := []*persis.ProcRepository{ctx.Persistence.ProcRepository}
	if library {
		namespaces, err := namespaceregistry.New(ctx.Config.Paths.DataDir).List(ctx)
		if err != nil {
			return fmt.Errorf("failed to list namespaces: %w", err)
		}
		// The default namespace can run DAGs before it is registered.
		if !slices.ContainsFunc(namespaces, func(p namespace.Namespace) bool { return p.Name == namespace.DefaultName }) {
			namespaces = append(namespaces, defaultNamespace())
		}
		procs = make([]*persis.ProcRepository, 0, len(namespaces))
		for _, p := range namespaces {
			paths, err := ctx.Config.LibraryPaths(p.Name)
			if err != nil {
				return err
			}
			procs = append(procs, ctx.procRepositoryIn(paths.ProcDir))
		}
	}
	for _, repo := range procs {
		if repo == nil {
			continue
		}
		entries, err := repo.ListAllEntries(ctx)
		if err != nil {
			return fmt.Errorf("failed to check alive processes for %q: %w", dagName, err)
		}

		for _, entry := range entries {
			if entry.Fresh && entry.Meta.Name == dagName {
				return fmt.Errorf("cannot delete definition for %q: DAG has alive process (run-id=%s)", dagName, entry.Meta.DAGRunID)
			}
		}
	}

	if ctx.Persistence.ActiveDistributedRunStore == nil {
		return nil
	}

	runs, err := ctx.Persistence.ActiveDistributedRunStore.ListAll(ctx)
	if err != nil {
		return fmt.Errorf("failed to check active distributed runs for %q: %w", dagName, err)
	}
	// A namespace's own DAG runs in its namespace, also as a child that its
	// library runs record, and another namespace's DAG of the same name does
	// not block it. Every namespace runs the shared library files.
	namespaceID := ctx.dispatchNamespace().ID
	for _, run := range runs {
		if run.Status.IsActive() && (library || run.Namespace.ID == namespaceID) && (run.DAGRun.Name == dagName || run.Root.Name == dagName) {
			return fmt.Errorf("cannot delete definition for %q: DAG has active distributed run (run-id=%s)", dagName, run.DAGRun.ID)
		}
	}
	return nil
}
