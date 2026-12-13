// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/user"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	fileaudit "github.com/dagucloud/dagu/v2/internal/persis/file/audit"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/project"
	frontendfile "github.com/dagucloud/dagu/v2/internal/service/frontend/file"
	"github.com/spf13/cobra"
)

// projectCommandName names the command group. It stays hidden while
// projects are experimental.
const projectCommandName = "project"

// Project returns the command group that creates, lists, and deletes
// projects.
func Project() *cobra.Command {
	cmd := newProjectCommand(&cobra.Command{
		Use:    projectCommandName,
		Short:  "Create, list, and delete projects",
		Hidden: true,
	}, cobra.NoArgs, func(ctx *Context, _ []string) error {
		return ctx.Command.Help()
	})
	// Cobra shows the help of a hidden command too, so the help of the group
	// and its subcommands answers as an unknown command while projects are
	// off.
	help := cmd.HelpFunc()
	cmd.SetHelpFunc(func(c *cobra.Command, args []string) {
		if cfg, _, err := loadCommandConfig(c, nil); err == nil && cfg.ProjectsEnabled {
			help(c, args)
			return
		}
		_ = unknownProjectCommand(c)
		exitProjectHelp(1)
	})
	cmd.AddCommand(projectCreateCommand(), projectListCommand(), projectDeleteCommand())
	return cmd
}

// exitProjectHelp ends the process after the help of a project command
// refuses, which Cobra would end with status 0.
var exitProjectHelp = os.Exit

// unknownProjectCommand prints and returns the error of a command that does
// not exist.
func unknownProjectCommand(cmd *cobra.Command) error {
	return unknownCommand(cmd, projectCommandName)
}

// unknownCommand prints and returns the error of the command group name,
// which does not exist while projects are off.
func unknownCommand(cmd *cobra.Command, name string) error {
	root := cmd.Root()
	err := fmt.Errorf("unknown command %q for %q", name, root.Name())
	cmd.SilenceErrors = true
	cmd.PrintErrln(cmd.ErrPrefix(), err.Error())
	cmd.PrintErrf("Run '%v --help' for usage.\n", root.CommandPath())
	return err
}

// newProjectCommand returns a command that, while projects are off, answers
// as for a command that does not exist, whatever its arguments.
func newProjectCommand(cmd *cobra.Command, args cobra.PositionalArgs, run func(*Context, []string) error) *cobra.Command {
	cmd.Args = cobra.ArbitraryArgs
	return NewCommand(cmd, nil, func(ctx *Context, values []string) error {
		if !ctx.Config.ProjectsEnabled {
			return unknownProjectCommand(ctx.Command)
		}
		if err := args(ctx.Command, values); err != nil {
			return err
		}
		return run(ctx, values)
	})
}

func projectCreateCommand() *cobra.Command {
	return newProjectCommand(&cobra.Command{
		Use:   "create <name>",
		Short: "Create a project",
		Long: `Create a project. Its DAG directory is <projects_dir>/<name>, which is created
when it does not exist. Every server, scheduler, and coordinator starts using
the project without a restart.`,
	}, cobra.ExactArgs(1), func(ctx *Context, args []string) error {
		registry := projectregistry.New(ctx.Config.Paths.DataDir)
		created, err := file.CreateProject(ctx, ctx.Config, registry, project.CreateInput{Name: args[0]})
		if err != nil {
			return fmt.Errorf("create project %s: %w", args[0], err)
		}
		paths, err := ctx.Config.ProjectPaths(created.Name)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(ctx.Command.OutOrStdout(), "Created project %s. Its DAG directory is %s.\n", created.Name, paths.DAGsDir)
		return err
	})
}

// projectDeleteYesFlag skips the question that dagu project delete asks
// before it removes anything.
var projectDeleteYesFlag = commandLineFlag{
	name:      "yes",
	shorthand: "y",
	usage:     "Delete without asking",
	isBool:    true,
}

func projectDeleteCommand() *cobra.Command {
	cmd := newProjectCommand(&cobra.Command{
		Use:   "delete <name>",
		Short: "Delete a project",
		Long: `Delete a project once every server, scheduler, and coordinator has released
it. Its DAG directory, state directories, grants, and each API key left with
no role are removed. The delete is refused, and changes nothing, while the
project has a run that is queued, running, or waiting, while a git
checkout tracks files in its DAG directory, while a file runs in place as the
project's, while its in-place wiki folder holds pages, and for the default
project.

It asks before it removes anything. --yes deletes without asking, and is
needed without a terminal.`,
	}, cobra.ExactArgs(1), func(ctx *Context, args []string) error {
		if confirmed, err := confirmProjectDelete(ctx, args[0]); err != nil || !confirmed {
			return err
		}
		lifecycle, err := frontendfile.NewProjectLifecycle(ctx.Config, ctx.serverStores)
		if err != nil {
			return err
		}
		deleted, accounts, err := lifecycle.Delete(ctx, args[0], nil)
		// An account stays deleted when a later step of the delete fails.
		auditErr := auditServiceAccountDeletes(ctx, accounts)
		if auditErr != nil {
			auditErr = fmt.Errorf("record the deleted service accounts in the audit log: %w", auditErr)
		}
		if err != nil {
			return errors.Join(fmt.Errorf("delete project %s: %w", args[0], err), auditErr)
		}
		if auditErr != nil {
			return fmt.Errorf("deleted project %s, but %w", deleted.Name, auditErr)
		}
		_, err = fmt.Fprintf(ctx.Command.OutOrStdout(), "Deleted project %s.\n", deleted.Name)
		return err
	})
	registerFlag(cmd, projectDeleteYesFlag)
	return cmd
}

// serviceAccountDeleteAuditAction is the audit action for an account that a
// project delete deletes, as the API records it.
const serviceAccountDeleteAuditAction = "service_account_delete"

// auditServiceAccountDeletes records the deletion of each of accounts as by
// the OS user running the command. It records nothing when audit logging is
// disabled.
func auditServiceAccountDeletes(ctx *Context, accounts []auth.ServiceAccount) error {
	if len(accounts) == 0 || !ctx.Config.Server.Audit.Enabled {
		return nil
	}
	auditStore, err := ctx.serverStores.AuditStore(0, fileaudit.WithMasker(audit.NewMasker(ctx.settings.SecretStore(ctx))))
	if err != nil {
		return err
	}
	username, userID := localOSSubject(user.Current)
	var errs []error
	for _, account := range accounts {
		details, err := json.Marshal(map[string]string{
			"service_account_id":   account.ID,
			"service_account_name": account.Name,
		})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		entry := audit.NewEntry(audit.CategoryAPIKey, serviceAccountDeleteAuditAction, userID, username).
			WithDetails(string(details))
		entry.Source = "cli"
		errs = append(errs, auditStore.Append(ctx, entry))
	}
	return errors.Join(errs...)
}

// confirmProjectDelete asks whether to delete the project called name, and
// names what the delete removes. It asks nothing, and confirms, with --yes
// or for the default project, so the delete's own error answers. It fails
// for a project that does not exist, and without a terminal and --yes.
func confirmProjectDelete(ctx *Context, name string) (bool, error) {
	yes, err := ctx.Command.Flags().GetBool(projectDeleteYesFlag.name)
	if err != nil {
		return false, err
	}
	if yes || strings.EqualFold(name, project.DefaultName) {
		return true, nil
	}
	target, err := projectregistry.New(ctx.Config.Paths.DataDir).Get(ctx, name)
	if err != nil {
		return false, fmt.Errorf("delete project %s: %w", name, err)
	}
	if !isTerminal(os.Stdin) {
		return false, fmt.Errorf("no terminal to confirm the delete of project %s on; pass --yes to delete it", target.Name)
	}
	paths, err := ctx.Config.ProjectPaths(target.Name)
	if err != nil {
		return false, err
	}
	if _, err := fmt.Fprintf(ctx.Command.OutOrStdout(),
		"This will delete project %s: its DAG directory %s with every file in it, its runs, logs, and artifacts, its secrets, profiles, and other settings, its role grants, and each API key and service account left with no role.\n",
		target.Name, paths.DAGsDir); err != nil {
		return false, err
	}
	if !confirmAction("Continue?") {
		_, err := fmt.Fprintln(ctx.Command.OutOrStdout(), "Cancelled.")
		return false, err
	}
	return true, nil
}

func projectListCommand() *cobra.Command {
	return newProjectCommand(&cobra.Command{
		Use:   "list",
		Short: "List the registered projects",
	}, cobra.NoArgs, func(ctx *Context, _ []string) error {
		projects, err := projectregistry.New(ctx.Config.Paths.DataDir).List(ctx)
		if err != nil {
			return err
		}
		// The first server start registers the default project.
		if !slices.ContainsFunc(projects, func(p project.Project) bool { return p.Name == project.DefaultName }) {
			projects = append(projects, project.Project{Name: project.DefaultName, DisplayName: project.DefaultName})
		}
		slices.SortStableFunc(projects, func(a, b project.Project) int {
			return project.CompareNames(a.Name, b.Name)
		})

		w := tabwriter.NewWriter(ctx.Command.OutOrStdout(), 0, 2, 2, ' ', 0)
		if _, err := fmt.Fprintln(w, "NAME\tDISPLAY NAME\tSTATE\tDAG DIRECTORY"); err != nil {
			return err
		}
		for _, p := range projects {
			paths, err := ctx.Config.ProjectPaths(p.Name)
			if err != nil {
				return err
			}
			state, err := ctx.serverStores.ProjectState(ctx, p)
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", p.Name, p.DisplayName, state, paths.DAGsDir); err != nil {
				return err
			}
		}
		return w.Flush()
	})
}
