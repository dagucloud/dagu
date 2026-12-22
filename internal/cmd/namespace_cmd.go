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
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	fileaudit "github.com/dagucloud/dagu/v2/internal/persis/file/audit"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	frontendfile "github.com/dagucloud/dagu/v2/internal/service/frontend/file"
	"github.com/spf13/cobra"
)

// namespaceCommandName names the command group. It stays hidden while
// namespaces are experimental.
const namespaceCommandName = "namespace"

// legacyNamespaceCommandName is the old name of the command group, read in
// its place until v3.1. It stays hidden.
const legacyNamespaceCommandName = "project"

// Namespace returns the command group that creates, lists, and deletes
// namespaces.
func Namespace() *cobra.Command {
	return namespaceGroup(namespaceCommandName, "Create, list, and delete namespaces", "ns")
}

// LegacyNamespace returns the command group of Namespace under its old name,
// project, which warns while namespaces are on.
func LegacyNamespace() *cobra.Command {
	return namespaceGroup(legacyNamespaceCommandName, `Deprecated: use "dagu namespace"`)
}

func namespaceGroup(name, short string, aliases ...string) *cobra.Command {
	cmd := newNamespaceCommand(&cobra.Command{
		Use:     name,
		Aliases: aliases,
		Short:   short,
		Hidden:  true,
	}, cobra.NoArgs, func(ctx *Context, _ []string) error {
		return ctx.Command.Help()
	})
	hideHelp(cmd, namespacesOn, unknownNamespaceCommand)
	cmd.AddCommand(namespaceCreateCommand(), namespaceListCommand(), namespaceDeleteCommand())
	return cmd
}

func namespacesOn(cfg *config.Config) bool { return cfg.NamespacesEnabled }

// hideHelp makes the help of group and its subcommands answer with refuse, as
// for a command that does not exist, while on reports that the configuration
// leaves their feature off. Cobra shows the help of a hidden command too.
func hideHelp(group *cobra.Command, on func(*config.Config) bool, refuse func(*cobra.Command) error) {
	help := group.HelpFunc()
	group.SetHelpFunc(func(c *cobra.Command, args []string) {
		if cfg, _, err := loadCommandConfig(c, nil); err == nil && on(cfg) {
			help(c, args)
			return
		}
		_ = refuse(c)
		exitHiddenHelp(1)
	})
}

// exitHiddenHelp ends the process after the help of a hidden command refuses,
// which Cobra would end with status 0.
var exitHiddenHelp = os.Exit

// unknownNamespaceCommand prints and returns the error of a command that does
// not exist.
func unknownNamespaceCommand(cmd *cobra.Command) error {
	group := namespaceGroupOf(cmd)
	name := group.CalledAs()
	if name == "" {
		name = group.Name()
	}
	return unknownCommand(cmd, name)
}

// namespaceGroupOf returns the command group that cmd belongs to.
func namespaceGroupOf(cmd *cobra.Command) *cobra.Command {
	for cmd.HasParent() && cmd.Parent().HasParent() {
		cmd = cmd.Parent()
	}
	return cmd
}

// unknownCommand prints and returns the error of the command group name,
// which does not exist while its feature is off.
func unknownCommand(cmd *cobra.Command, name string) error {
	root := cmd.Root()
	err := fmt.Errorf("unknown command %q for %q", name, root.Name())
	cmd.SilenceErrors = true
	cmd.PrintErrln(cmd.ErrPrefix(), err.Error())
	cmd.PrintErrf("Run '%v --help' for usage.\n", root.CommandPath())
	return err
}

// newNamespaceCommand returns a command that, while namespaces are off, answers
// as for a command that does not exist, whatever its arguments.
func newNamespaceCommand(cmd *cobra.Command, args cobra.PositionalArgs, run func(*Context, []string) error) *cobra.Command {
	cmd.Args = cobra.ArbitraryArgs
	return NewCommand(cmd, nil, func(ctx *Context, values []string) error {
		if !ctx.Config.NamespacesEnabled {
			return unknownNamespaceCommand(ctx.Command)
		}
		if namespaceGroupOf(ctx.Command).Name() == legacyNamespaceCommandName {
			logger.Warn(ctx, fmt.Sprintf("dagu %s is read as dagu %s until v3.1; rename it",
				legacyNamespaceCommandName, namespaceCommandName))
		}
		if err := withUsageLine(ctx.Command, args(ctx.Command, values)); err != nil {
			return err
		}
		return run(ctx, values)
	})
}

func namespaceCreateCommand() *cobra.Command {
	return newNamespaceCommand(&cobra.Command{
		Use:   "create <name>",
		Short: "Create a namespace",
		Long: `Create a namespace. Its DAG directory is <namespaces_dir>/<name>, which is created
when it does not exist. Every server, scheduler, and coordinator starts using
the namespace without a restart.`,
	}, cobra.ExactArgs(1), func(ctx *Context, args []string) error {
		registry := namespaceregistry.New(ctx.Config.Paths.DataDir)
		created, err := file.CreateNamespace(ctx, ctx.Config, registry, namespace.CreateInput{Name: args[0]})
		if err != nil {
			return fmt.Errorf("create namespace %s: %w", args[0], err)
		}
		paths, err := ctx.Config.NamespacePaths(created.Name)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(ctx.Command.OutOrStdout(), "Created namespace %s. Its DAG directory is %s.\n", created.Name, paths.DAGsDir)
		return err
	})
}

// namespaceDeleteYesFlag skips the question that dagu namespace delete asks
// before it removes anything.
var namespaceDeleteYesFlag = commandLineFlag{
	name:      "yes",
	shorthand: "y",
	usage:     "Delete without asking",
	isBool:    true,
}

func namespaceDeleteCommand() *cobra.Command {
	cmd := newNamespaceCommand(&cobra.Command{
		Use:   "delete <name>",
		Short: "Delete a namespace",
		Long: `Delete a namespace once every server, scheduler, and coordinator has released
it. Its DAG directory, state directories, grants, and each API key left with
no role are removed. The delete is refused, and changes nothing, while the
namespace has a run that is queued, running, or waiting, while a git
checkout tracks files in its DAG directory, while a file runs in place as the
namespace's, while its in-place wiki folder holds pages, and for the default
namespace.

It asks before it removes anything. --yes deletes without asking, and is
needed without a terminal.`,
	}, cobra.ExactArgs(1), func(ctx *Context, args []string) error {
		if confirmed, err := confirmNamespaceDelete(ctx, args[0]); err != nil || !confirmed {
			return err
		}
		lifecycle, err := frontendfile.NewNamespaceLifecycle(ctx.Config, ctx.serverStores)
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
			return errors.Join(fmt.Errorf("delete namespace %s: %w", args[0], err), auditErr)
		}
		if auditErr != nil {
			return fmt.Errorf("deleted namespace %s, but %w", deleted.Name, auditErr)
		}
		_, err = fmt.Fprintf(ctx.Command.OutOrStdout(), "Deleted namespace %s.\n", deleted.Name)
		return err
	})
	registerFlag(cmd, namespaceDeleteYesFlag)
	return cmd
}

// serviceAccountDeleteAuditAction is the audit action for an account that a
// namespace delete deletes, as the API records it.
const serviceAccountDeleteAuditAction = "service_account_delete"

// auditServiceAccountDeletes records each account deletion under the OS
// user who ran the command. It records nothing when audit logging is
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

// confirmNamespaceDelete asks whether to delete the namespace called name, and
// names what the delete removes. It asks nothing, and confirms, with --yes
// or for the default namespace, so the delete's own error answers. It fails
// for a namespace that does not exist, and without a terminal and --yes.
func confirmNamespaceDelete(ctx *Context, name string) (bool, error) {
	yes, err := ctx.Command.Flags().GetBool(namespaceDeleteYesFlag.name)
	if err != nil {
		return false, err
	}
	if yes || strings.EqualFold(name, namespace.DefaultName) {
		return true, nil
	}
	target, err := namespaceregistry.New(ctx.Config.Paths.DataDir).Get(ctx, name)
	if err != nil {
		return false, fmt.Errorf("delete namespace %s: %w", name, err)
	}
	if !isTerminal(os.Stdin) {
		return false, fmt.Errorf("no terminal to confirm the delete of namespace %s on; pass --yes to delete it", target.Name)
	}
	paths, err := ctx.Config.NamespacePaths(target.Name)
	if err != nil {
		return false, err
	}
	if _, err := fmt.Fprintf(ctx.Command.OutOrStdout(),
		"This will delete namespace %s: its DAG directory %s with every file in it, its runs, logs, and artifacts, its secrets, profiles, and other settings, its role grants, and each API key and service account left with no role.\n",
		target.Name, paths.DAGsDir); err != nil {
		return false, err
	}
	if !confirmAction("Continue?") {
		_, err := fmt.Fprintln(ctx.Command.OutOrStdout(), "Cancelled.")
		return false, err
	}
	return true, nil
}

func namespaceListCommand() *cobra.Command {
	return newNamespaceCommand(&cobra.Command{
		Use:   "list",
		Short: "List the registered namespaces",
	}, cobra.NoArgs, func(ctx *Context, _ []string) error {
		namespaces, err := namespaceregistry.New(ctx.Config.Paths.DataDir).List(ctx)
		if err != nil {
			return err
		}
		// The first server start registers the default namespace.
		if !slices.ContainsFunc(namespaces, func(p namespace.Namespace) bool { return p.Name == namespace.DefaultName }) {
			namespaces = append(namespaces, namespace.Namespace{Name: namespace.DefaultName, DisplayName: namespace.DefaultName})
		}
		slices.SortStableFunc(namespaces, func(a, b namespace.Namespace) int {
			return namespace.CompareNames(a.Name, b.Name)
		})

		w := tabwriter.NewWriter(ctx.Command.OutOrStdout(), 0, 2, 2, ' ', 0)
		if _, err := fmt.Fprintln(w, "NAME\tDISPLAY NAME\tSTATE\tDAG DIRECTORY"); err != nil {
			return err
		}
		for _, p := range namespaces {
			paths, err := ctx.Config.NamespacePaths(p.Name)
			if err != nil {
				return err
			}
			state, err := ctx.serverStores.NamespaceState(ctx, p)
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
