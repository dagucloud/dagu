// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/spf13/cobra"
)

func Config() *cobra.Command {
	return NewCommand(
		&cobra.Command{
			Use:   "config",
			Short: "Display the resolved configuration paths",
			Long: `Show all resolved file system paths used by Dagu.

This is useful for debugging workflows, inspecting stored data,
or verifying which directories Dagu is using in the current environment.

With --values, print each setting instead, with the source that supplied it:
default, file, or env:<NAME>. Values are shown as read from the file, the
environment or the defaults, before Dagu's own resolution, so a setting Dagu
fills in later can show as empty. A setting given by a deprecated key, such
as dags for paths.dags_dir, shows that key's value and source. auth.mode
shows the mode Dagu runs in, and an unset peer.insecure shows the value
Dagu runs with. Secret values are masked. Use --format json for a list a
script can read.

Example:
  dagu config
  dagu config --dagu-home /custom/path
  dagu config --values
  dagu config --values --format json
`,
		}, []commandLineFlag{configValuesFlag, configFormatFlag}, runConfig,
	)
}

var (
	configValuesFlag = commandLineFlag{
		name:   "values",
		usage:  "Print each setting with its value and source",
		isBool: true,
	}

	configFormatFlag = commandLineFlag{
		name:         "format",
		shorthand:    "f",
		defaultValue: "table",
		usage:        "Output format for --values: table or json (default: table)",
	}
)

func runConfig(ctx *Context, _ []string) error {
	values, err := ctx.Command.Flags().GetBool("values")
	if err != nil {
		return fmt.Errorf("failed to get values flag: %w", err)
	}
	format, err := ctx.StringParam("format")
	if err != nil {
		return fmt.Errorf("failed to get format: %w", err)
	}
	if !values {
		if ctx.Command.Flags().Changed("format") {
			return fmt.Errorf("--format requires --values")
		}
		return renderConfigPaths(ctx)
	}
	switch format {
	case "table", "json":
	default:
		return fmt.Errorf("invalid format '%s'. Valid formats: table, json", format)
	}

	settings := ctx.configLoader.Settings(ctx.Config)

	out := ctx.Command.OutOrStdout()
	if format == "json" {
		return renderSettingsJSON(out, settings)
	}
	return renderSettingsTable(out, settings)
}

// renderConfigPaths prints the server's paths and those of the project the
// command addresses.
func renderConfigPaths(ctx *Context) error {
	cfg := ctx.Config
	paths := cfg.Paths
	addressed, err := addressedProject(ctx, ctx.Command, cfg, file.NewServerStores(cfg).DAGOwners())
	if err != nil {
		return err
	}
	state, err := cfg.ProjectPaths(addressed.Name)
	if err != nil {
		return err
	}
	baseConfig, err := cfg.ProjectBaseConfig(addressed.Name)
	if err != nil {
		return err
	}
	wikiDir := paths.WikiDir
	if !strings.EqualFold(addressed.Name, project.DefaultName) {
		if wikiDir, _, err = file.ProjectWikiDir(cfg, addressed); err != nil {
			return err
		}
	}

	w := tabwriter.NewWriter(ctx.Command.OutOrStdout(), 0, 0, 3, ' ', 0)

	rows := []struct {
		label string
		value string
	}{
		{"Config file", paths.ConfigFileUsed},
		{"Project", addressed.Name},
		{"Base config", baseConfig},
		{"DAGs directory", state.DAGsDir},
		{"Projects directory", paths.ProjectsDir},
		{"Library", paths.AltDAGsDir},
		{"Wiki directory", wikiDir},
		{"DAG runs", state.DAGRunsDir},
		{"DAG-run work directory", state.DAGRunWorkDir},
		{"Data directory", paths.DataDir},
		{"Tools directory", paths.ToolsDir},
		{"Log directory", state.LogDir},
		{"Admin logs", paths.AdminLogsDir},
		{"Suspend flags", state.SuspendFlagsDir},
		{"Queue", state.QueueDir},
		{"Processes", state.ProcDir},
		{"Service registry", paths.ServiceRegistryDir},
		{"Executable", paths.Executable},
	}

	for _, r := range rows {
		if r.value == "" {
			continue
		}
		if _, err := fmt.Fprintf(w, "%s:\t%s\n", r.label, r.value); err != nil {
			return err
		}
	}

	if err := w.Flush(); err != nil {
		return err
	}
	return printUntrusted(ctx)
}

func renderSettingsTable(out io.Writer, settings []config.Setting) error {
	w := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	if _, err := fmt.Fprintln(w, "KEY\tVALUE\tSOURCE"); err != nil {
		return err
	}
	for _, s := range settings {
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\n", s.Key, s.Value, s.Source); err != nil {
			return err
		}
	}
	return w.Flush()
}

func renderSettingsJSON(out io.Writer, settings []config.Setting) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(settings)
}
