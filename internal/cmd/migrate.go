// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bufio"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/migration"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/spf13/cobra"
)

// migrateCommandName names the command group. It stays hidden while
// namespaces are experimental.
const migrateCommandName = "migrate"

// previewWidth is the width the preview wraps its text at.
const previewWidth = 80

// Migrate returns the command group that previews the migration of a v2
// install to namespaces.
func Migrate() *cobra.Command {
	cmd := &cobra.Command{
		Use:          migrateCommandName,
		Short:        "Preview the migration of a v2 install to namespaces",
		Hidden:       true,
		Args:         cobra.ArbitraryArgs,
		SilenceUsage: true,
		RunE: func(c *cobra.Command, _ []string) error {
			if _, err := namespacesConfig(c); err != nil {
				return err
			}
			return c.Help()
		},
	}
	registerFlag(cmd, configFlag)
	registerFlag(cmd, daguHomeFlag)
	// As for dagu namespace, the help answers as for a command that does not
	// exist while namespaces are off.
	help := cmd.HelpFunc()
	cmd.SetHelpFunc(func(c *cobra.Command, args []string) {
		if cfg, _, err := loadCommandConfig(c, nil); err == nil && cfg.NamespacesEnabled {
			help(c, args)
			return
		}
		_ = unknownCommand(c, migrateCommandName)
		exitNamespaceHelp(1)
	})
	cmd.AddCommand(migrateWorkspacesCommand())
	return cmd
}

func migrateWorkspacesCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "workspaces",
		Short: "Show what the first start with namespaces on does to this install",
		Long: `Show what the first start with namespaces on does to this install: the namespace
each workspace becomes, the DAG files that run in place, the paths of state that
move, and each item that needs attention, with what to do about it.

It changes nothing on disk and takes no lock, so it can run while v2 still
serves the install, or against a copy of it. Once the install is migrated, it
shows the report that the migration recorded. It exits 0 when items need
attention, and non-zero only when it cannot read the install.`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE:         runMigrateWorkspaces,
	}
	registerFlag(cmd, configFlag)
	registerFlag(cmd, daguHomeFlag)
	return cmd
}

// namespacesConfig loads the configuration of cmd as every other command does,
// and refuses as for a command that does not exist while namespaces are off.
// It opens no store, so it creates nothing and refuses no overlap of paths,
// which the preview lists instead.
func namespacesConfig(cmd *cobra.Command) (*config.Config, error) {
	cfg, _, err := loadCommandConfig(cmd, nil)
	if err != nil {
		return nil, err
	}
	if !cfg.NamespacesEnabled {
		return nil, unknownCommand(cmd, migrateCommandName)
	}
	if err := requireLocalContext(cmd, cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// requireLocalContext refuses, as every other local command does, when cmd
// selects a context other than the local one by flag or as the current
// context. It reads the current context without opening the context store,
// which would create its directory and key.
func requireLocalContext(cmd *cobra.Command, cfg *config.Config) error {
	name, err := requestedCLIContextName(cmd)
	if err != nil {
		return err
	}
	if name == "" && cfg.Paths.ContextsDir != "" {
		store := &cliContextStore{baseDir: cfg.Paths.ContextsDir}
		if current, err := store.Current(cmd.Context()); err == nil {
			name = current
		}
	}
	if name != "" && name != localContextName {
		commandPath := strings.TrimSpace(strings.TrimPrefix(cmd.CommandPath(), cmd.Root().Name()))
		return fmt.Errorf("command %q only supports the local context", commandPath)
	}
	return nil
}

func runMigrateWorkspaces(cmd *cobra.Command, _ []string) error {
	cfg, err := namespacesConfig(cmd)
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	out := cmd.OutOrStdout()
	done, err := migration.New(cfg, nil, migration.Runs{}).Done()
	if err != nil {
		return err
	}
	if done {
		return writeMigrationDone(out, cfg)
	}
	_, live, err := previewRunStopper(cfg).running(ctx)
	if err != nil {
		return err
	}
	report, err := migration.Preview(ctx, cfg, runNames(live))
	if err != nil {
		return fmt.Errorf("preview the migration to namespaces: %w", err)
	}
	w := bufio.NewWriter(out)
	writeMigrationReport(w, cfg, report, false)
	return w.Flush()
}

// writeMigrationDone writes, for an install already migrated, the report
// that its migration recorded, or that it has none.
func writeMigrationDone(out io.Writer, cfg *config.Config) error {
	report, found, err := migration.ReadReport(cfg)
	if err != nil {
		return err
	}
	if !found {
		_, err := fmt.Fprintf(out, "The state in %s is already migrated to namespaces. The first start has nothing left to do.\n",
			cfg.Paths.DataDir)
		return err
	}
	w := bufio.NewWriter(out)
	writeMigrationReport(w, cfg, report, true)
	return w.Flush()
}

// previewRunStopper returns the run stopper whose listing of live runs the
// preview reads. Its store of the runs on workers reads through a bare
// collection, so its listing leaves a stale corrupt record in place, where
// the store would remove it.
func previewRunStopper(cfg *config.Config) *v2RunStopper {
	stopper := newV2RunStopper(cfg)
	col := file.NewBackend(cfg.Paths).Collection(persis.CollectionActiveDistributedRuns)
	stopper.remote = store.NewActiveDistributedRunStore(bareCollection{col})
	return stopper
}

// bareCollection offers only the methods of persis.Collection, and none of
// the extensions a file collection has, such as removing a corrupt record.
type bareCollection struct {
	persis.Collection
}

// writeMigrationReport writes report for an admin: what the first start
// does, or did once done, then each item that needs attention and what to
// do.
func writeMigrationReport(w io.Writer, cfg *config.Config, report *migration.Report, done bool) {
	moves := "State that moves into namespaces"
	if done {
		_, _ = fmt.Fprintf(w, "The state in %s is already migrated to namespaces. Report of the migration:\n",
			cfg.Paths.DataDir)
		moves = "State that moved into namespaces"
	} else {
		_, _ = fmt.Fprintln(w, "Preview of the migration to namespaces. Nothing was changed.")
	}

	_, _ = fmt.Fprintf(w, "\nNamespaces (%d)\n", len(report.Namespaces)+1)
	_, _ = fmt.Fprintf(w, "  default\n")
	writeWrapped(w, "    ", "the DAG files in "+cfg.Paths.DAGsDir+" that belong to no workspace")
	for _, p := range report.Namespaces {
		_, _ = fmt.Fprintf(w, "  %s\n", p.Name)
		writeWrapped(w, "    ", fmt.Sprintf("made from workspace %q, which stays its display name", p.DisplayName))
		files := fmt.Sprintf("%d DAG files run in place", len(p.Files))
		if len(p.Files) == 1 {
			files = "1 DAG file runs in place"
		}
		writeWrapped(w, "    ", files)
		base := "base config: none"
		if len(p.BaseConfig) > 0 {
			base = "base config: " + strings.Join(p.BaseConfig, ", then ")
		}
		if p.BaseConfigV2Order {
			base += " (v2's order)"
		}
		writeWrapped(w, "    ", base)
		if settings := ownSettings(p); settings != "" {
			writeWrapped(w, "    ", "from the workspace: "+settings)
		}
		apart := func(dir string) bool {
			return dir != "" && !strings.HasPrefix(dir, p.StateDir+string(filepath.Separator))
		}
		if apart(p.RunsDir) {
			writeWrapped(w, "    ", "state: "+p.StateDir)
			writeWrapped(w, "    ", "runs: "+p.RunsDir)
		} else {
			writeWrapped(w, "    ", "runs and state: "+p.StateDir)
		}
		for _, dir := range []struct{ label, path string }{
			{"logs", p.LogDir},
			{"artifacts", p.ArtifactDir},
			{"run working directories", p.RunWorkDir},
		} {
			if apart(dir.path) {
				writeWrapped(w, "    ", dir.label+": "+dir.path)
			}
		}
	}

	_, _ = fmt.Fprintf(w, "\n%s (%d)\n", moves, len(report.Moves))
	if len(report.Moves) == 0 {
		_, _ = fmt.Fprintln(w, "  none")
	}
	for _, mv := range report.Moves {
		_, _ = fmt.Fprintf(w, "  %s\n    -> %s\n", mv.From, mv.To)
		for _, path := range mv.Stays {
			_, _ = fmt.Fprintf(w, "    stays where it is: %s\n", path)
		}
		if mv.Note != "" {
			writeWrapped(w, "    ", mv.Note)
		}
	}

	if len(report.Attention) == 0 {
		_, _ = fmt.Fprintln(w, "\nNothing needs attention.")
		return
	}
	_, _ = fmt.Fprintf(w, "\nNeeds attention (%d)\n", len(report.Attention))
	for _, group := range report.Attention {
		_, _ = fmt.Fprintf(w, "\n  %s (%d)\n", group.Title, len(group.Items))
		for _, item := range group.Items {
			writeWrapped(w, "    ", item)
		}
		writeWrapped(w, "    ", "What to do: "+group.Action)
	}
}

// ownSettings describes the settings of p's workspace that move into p, as
// "2 secrets, 1 incident policy", or returns "" when none do.
func ownSettings(p migration.ReportNamespace) string {
	var parts []string
	for _, setting := range []struct {
		count     int
		one, many string
	}{
		{p.Secrets, "secret", "secrets"},
		{p.ProfileDefaults, "profile default", "profile defaults"},
		{p.NotificationRoutes, "notification route", "notification routes"},
		{p.IncidentPolicies, "incident policy", "incident policies"},
	} {
		if setting.count > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", setting.count, plural(setting.count, setting.one, setting.many)))
		}
	}
	return strings.Join(parts, ", ")
}

// writeWrapped writes text indented by indent, wrapped at previewWidth
// between words. A word longer than a line, as a long path, keeps a line of
// its own.
func writeWrapped(w io.Writer, indent, text string) {
	line, words := indent, 0
	for word := range strings.FieldsSeq(text) {
		if words > 0 && len(line)+1+len(word) > previewWidth {
			_, _ = fmt.Fprintln(w, line)
			line, words = indent+"  ", 0
		}
		if words > 0 {
			line += " "
		}
		line += word
		words++
	}
	_, _ = fmt.Fprintln(w, line)
}
