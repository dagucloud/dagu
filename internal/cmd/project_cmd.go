// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/spf13/cobra"
)

// projectCommandName names the command group. It stays hidden while
// projects are experimental.
const projectCommandName = "project"

// Project states that dagu project list shows.
const (
	projectStateActive   = "active"
	projectStateMissing  = "missing"
	projectStateDeleting = "deleting"
)

// Project returns the command group that creates and lists projects.
func Project() *cobra.Command {
	cmd := newProjectCommand(&cobra.Command{
		Use:    projectCommandName,
		Short:  "Create and list projects",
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
	cmd.AddCommand(projectCreateCommand(), projectListCommand())
	return cmd
}

// exitProjectHelp ends the process after the help of a project command
// refuses, which Cobra would end with status 0.
var exitProjectHelp = os.Exit

// unknownProjectCommand prints and returns the error of a command that does
// not exist.
func unknownProjectCommand(cmd *cobra.Command) error {
	root := cmd.Root()
	err := fmt.Errorf("unknown command %q for %q", projectCommandName, root.Name())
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

func projectListCommand() *cobra.Command {
	return newProjectCommand(&cobra.Command{
		Use:   "list",
		Short: "List the registered projects",
	}, cobra.NoArgs, func(ctx *Context, _ []string) error {
		registry := projectregistry.New(ctx.Config.Paths.DataDir)
		projects, err := registry.List(ctx)
		if err != nil {
			return err
		}
		// The first server start registers the default project.
		if !slices.ContainsFunc(projects, func(p project.Project) bool { return p.Name == project.DefaultName }) {
			projects = append(projects, project.Project{Name: project.DefaultName, DisplayName: project.DefaultName})
		}
		slices.SortStableFunc(projects, func(a, b project.Project) int {
			return compareProjects(a.Name, b.Name)
		})

		dagsDirs, hasDir := make([]string, len(projects)), make([]bool, len(projects))
		var noDir []string
		for i, p := range projects {
			paths, err := ctx.Config.ProjectPaths(p.Name)
			if err != nil {
				return err
			}
			dagsDirs[i], hasDir[i] = paths.DAGsDir, fileutil.FileExists(paths.DAGsDir)
			if !hasDir[i] {
				noDir = append(noDir, p.Name)
			}
		}
		inPlace, err := registry.InPlace(ctx.Config.Paths.ProjectsDir).InPlaceFilesOf(ctx, noDir)
		if err != nil {
			return fmt.Errorf("read the files that run in place: %w", err)
		}

		w := tabwriter.NewWriter(ctx.Command.OutOrStdout(), 0, 2, 2, ' ', 0)
		if _, err := fmt.Fprintln(w, "NAME\tDISPLAY NAME\tSTATE\tDAG DIRECTORY"); err != nil {
			return err
		}
		for i, p := range projects {
			state := projectState(p, hasDir[i], inPlace[p.Name])
			if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", p.Name, p.DisplayName, state, dagsDirs[i]); err != nil {
				return err
			}
		}
		return w.Flush()
	})
}

// compareProjects orders the default project first, then by name.
func compareProjects(a, b string) int {
	switch {
	case a == b:
		return 0
	case a == project.DefaultName:
		return -1
	case b == project.DefaultName:
		return 1
	}
	return strings.Compare(a, b)
}

// projectState tells whether p is being deleted, or is missing: it has no
// DAG directory, as hasDir says, and none of inPlace, the files that run in
// place as its, exists.
func projectState(p project.Project, hasDir bool, inPlace []string) string {
	switch {
	case p.Deleting:
		return projectStateDeleting
	case hasDir, slices.ContainsFunc(inPlace, fileutil.IsFile):
		return projectStateActive
	}
	return projectStateMissing
}
