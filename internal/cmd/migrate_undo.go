// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/persis/file/migration"
	"github.com/spf13/cobra"
)

// migrateUndoDryRunFlag shows what goes back to v2, and changes nothing.
var migrateUndoDryRunFlag = commandLineFlag{
	name:   "dry-run",
	usage:  "Show what goes back to Dagu v2, and change nothing",
	isBool: true,
}

// undoLabelWidth aligns the values of the list of what goes back.
const undoLabelWidth = 14

func migrateUndoCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "undo",
		Short: "Give the data back to Dagu v2",
		Long: `Give the data that the update to v3 changed back to Dagu v2, with the runs,
logs, and state that v3 made since. Secrets, profiles, notification routes,
incident policies, and views come back as they were before the update. What
v2 has no place for, such as a namespace created since, goes to a folder in
<paths.data_dir>/migration/. DAG files are not touched.

It shows what goes back, then asks. It refuses while a server, scheduler,
coordinator, or run on this computer uses the data.`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE:         runMigrateUndo,
	}
	registerFlag(cmd, configFlag)
	registerFlag(cmd, daguHomeFlag)
	registerFlag(cmd, migrateUndoDryRunFlag)
	registerFlag(cmd, yesFlag)
	return cmd
}

func migrateRedoCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "redo",
		Short: "Let the next start update the data to v3 again",
		Long: `Let the next start of Dagu v3 update the data that dagu migrate undo gave
back to Dagu v2, as the first update did. That start saves a new copy of the v2
settings, from which dagu migrate undo can give the data back again.`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := namespacesConfig(cmd)
			if err != nil {
				return err
			}
			undo := migration.NewUndo(cfg, nil)
			err = runUntilSignal(cmd.Context(), func(ctx context.Context) error {
				_, err := runShowingProgress(cmd.ErrOrStderr(), "Letting v3 update the data again", undo.Progress, func() (struct{}, error) {
					return struct{}{}, undo.Redo(ctx)
				})
				return err
			})
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "The next start of Dagu v3 updates the data in %s again.\n", cfg.Paths.DataDir)
			return err
		},
	}
	registerFlag(cmd, configFlag)
	registerFlag(cmd, daguHomeFlag)
	return cmd
}

func runMigrateUndo(cmd *cobra.Command, _ []string) error {
	cfg, err := namespacesConfig(cmd)
	if err != nil {
		return err
	}
	dryRun, err := cmd.Flags().GetBool(migrateUndoDryRunFlag.name)
	if err != nil {
		return err
	}
	yes, err := cmd.Flags().GetBool(yesFlag.name)
	if err != nil {
		return err
	}
	if !dryRun && !yes && !isTerminal(os.Stdin) {
		return fmt.Errorf("no terminal to confirm on; pass --yes to give the data back to Dagu v2, or --dry-run to see what goes back")
	}
	ctx := cmd.Context()
	out := cmd.OutOrStdout()
	undo := migration.NewUndo(cfg, file.NewServiceRegistry(cfg))
	plan, err := undo.Plan(ctx)
	if err != nil {
		return err
	}
	if !plan.Done {
		writeUndoPlan(out, cfg.Paths.DataDir, plan)
		switch {
		case dryRun:
			_, err := fmt.Fprintln(out, "\nNothing was changed.")
			return err
		case !yes:
			_, _ = fmt.Fprintln(out, "\nStop Dagu on every other computer that uses this data first.")
			if !confirmAction("Go back to v2?") {
				_, err := fmt.Fprintln(out, "Cancelled.")
				return err
			}
		}
	} else if dryRun {
		_, err := fmt.Fprintf(out, "The data in %s went back to Dagu v2 already.\n", cfg.Paths.DataDir)
		return err
	}

	var aside string
	err = runUntilSignal(ctx, func(ctx context.Context) error {
		var runErr error
		aside, runErr = runShowingProgress(cmd.ErrOrStderr(), "Going back to v2", undo.Progress, func() (string, error) {
			return undo.Run(ctx)
		})
		return runErr
	})
	if err != nil {
		return err
	}
	w := &strings.Builder{}
	if !plan.Done {
		w.WriteString("\n")
	}
	fmt.Fprintf(w, "The data in %s went back to Dagu v2.\n", cfg.Paths.DataDir)
	if aside != "" {
		fmt.Fprintf(w, "What has no place in v2 is in %s.\n", aside)
	}
	w.WriteString("Install the latest v2 release to use it; releases before v2.28.0 do not find the logs of runs that v3 made.\n" +
		"To update it to v3 again, run: dagu migrate redo\n")
	_, err = io.WriteString(out, w.String())
	return err
}

// runShowingProgress runs run. Once it has run for migrationWaitDelay, it
// shows on out, after label, what progress returns.
func runShowingProgress[T any](out io.Writer, label string, progress func() migration.Progress, run func() (T, error)) (T, error) {
	wait := newMigrationWait(out)
	wait.label = label
	wait.waiting(true)
	defer wait.waiting(false)
	type result struct {
		value T
		err   error
	}
	done := make(chan result, 1)
	go func() {
		value, err := run()
		done <- result{value, err}
	}()
	frames := time.NewTicker(migrationWaitFrame)
	defer frames.Stop()
	for {
		select {
		case r := <-done:
			return r.value, r.err
		case <-frames.C:
			wait.show(progress())
		}
	}
}

// writeUndoPlan writes what goes back to v2 from dataDir, and what does not.
func writeUndoPlan(out io.Writer, dataDir string, plan *migration.UndoPlan) {
	w := &strings.Builder{}
	line := func(label, text string) {
		fmt.Fprintf(w, "  %-*s%s\n", undoLabelWidth, label, text)
	}
	fmt.Fprintf(w, "This gives the data in %s back to Dagu v2.\n\n", dataDir)
	runs := countRuns(plan.Runs)
	if plan.RunsSince > 0 {
		runs += fmt.Sprintf(", %d of them made since the update", plan.RunsSince)
	}
	line("Goes back:", runs)
	line("As before the update of "+plan.UpdatedAt.Local().Format("2006-01-02 15:04")+":", "")
	line("", "secrets, profiles, notification routes, incident policies, views")
	switch len(plan.Secrets) {
	case 0:
	case 1:
		line("", fmt.Sprintf("The secret %s changed since then and gets its old value back.", plan.Secrets[0]))
	default:
		line("", fmt.Sprintf("The secrets %s changed since then and get their old values back.", namedList(plan.Secrets)))
	}
	label := "Set aside:"
	for _, ns := range plan.Namespaces {
		text := fmt.Sprintf("namespace %q, created since the update", ns.Name)
		if ns.Runs > 0 {
			text += ", with " + countRuns(ns.Runs)
		}
		line(label, text)
		label = ""
	}
	if len(plan.Disabled) > 0 {
		line("Disabled:", namedList(plan.Disabled)+", with no role in the default namespace, whose DAGs v2 shows every account")
	}
	line("Not touched:", "DAG files")
	if len(plan.DAGDirs) > 0 {
		line("", "v2 does not load those in "+namedList(plan.DAGDirs))
	}
	_, _ = io.WriteString(out, w.String())
}

// namedList joins names, counting those past the third.
func namedList(names []string) string {
	const named = 3
	if len(names) <= named {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s, and %d more", strings.Join(names[:named], ", "), len(names)-named)
}
