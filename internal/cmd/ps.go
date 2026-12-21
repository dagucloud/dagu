// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/proc"
	"github.com/spf13/cobra"
)

// Ps creates and returns a cobra command for listing live DAG processes.
func Ps() *cobra.Command {
	return NewCommand(
		&cobra.Command{
			Use:   "ps [flags]",
			Short: "List running DAG processes",
			Long: `List currently alive DAG processes from the local process store.

Flags:
  -d, --dag string      Filter by DAG name
  -r, --run-id string   Filter by run ID (partial match supported)
  -f, --format string   Output format: table or json (default: table)

Columns: DAG, RUN_ID, ATTEMPT, STARTED, GROUP, FRESH

JSON output is a list, empty when nothing is running, so a script can read
the result without parsing the table.

Examples:
  dagu ps
  dagu ps -d my-workflow
  dagu ps -d my-workflow -r abc123
  dagu ps --format json
`,
			Args: cobra.NoArgs,
		},
		psFlags,
		runPs,
	)
}

var psFlags = []commandLineFlag{
	psDAGFlag,
	psRunIDFlag,
	psFormatFlag,
}

func runPs(ctx *Context, args []string) error {
	_ = args

	dagFilter, err := ctx.StringParam("dag")
	if err != nil {
		return fmt.Errorf("failed to get dag filter: %w", err)
	}
	runIDFilter, err := ctx.StringParam("run-id")
	if err != nil {
		return fmt.Errorf("failed to get run-id filter: %w", err)
	}
	format, err := ctx.StringParam("format")
	if err != nil {
		return fmt.Errorf("failed to get format: %w", err)
	}
	if err := validatePsFormat(format); err != nil {
		return err
	}

	sources, err := psSources(ctx)
	if err != nil {
		return err
	}

	var matched []psRow
	for _, source := range sources {
		if source.procs == nil {
			return fmt.Errorf("process persistence is not available")
		}
		entries, err := source.procs.ListAllEntries(ctx)
		if err != nil {
			return fmt.Errorf("failed to list processes: %w", err)
		}
		for _, entry := range entries {
			if !entry.Fresh {
				continue
			}
			if dagFilter != "" && entry.Meta.Name != dagFilter {
				continue
			}
			if runIDFilter != "" && !strings.Contains(entry.Meta.DAGRunID, runIDFilter) {
				continue
			}
			matched = append(matched, psRow{ProcEntry: entry, namespace: source.namespace, library: source.library})
		}
	}

	withNamespace := ctx.Config.NamespacesEnabled
	if format == "json" {
		return renderPsJSON(ctx.Command.OutOrStdout(), matched)
	}

	if len(matched) == 0 {
		if !ctx.Quiet {
			message := "No running processes"
			if withNamespace && namedNamespace(ctx.Command) != "" {
				message += " in namespace " + ctx.namespace.Name
			}
			if _, err := fmt.Fprintln(ctx.Command.OutOrStdout(), message); err != nil {
				return err
			}
		}
		return nil
	}

	return renderPsTable(ctx.Command.OutOrStdout(), matched, withNamespace)
}

// psSource is a process store that ps lists, and the namespace whose runs it
// holds. namespace is empty while namespaces are off.
type psSource struct {
	procs     *persis.ProcRepository
	namespace string
	// library reports that the store holds the runs of the library DAGs
	// that run in namespace.
	library bool
}

// psRow is a live process that ps lists, with the namespace of its run.
type psRow struct {
	proc.ProcEntry
	namespace string
	library   bool
}

// psSources returns the process stores that ps lists. While namespaces are
// on, ps covers the host: every namespace and the library DAGs that run in
// each, unless --namespace or DAGU_NAMESPACE names one namespace. The current
// directory does not narrow it. It opens only process stores, so listing
// runs creates no directory and reads no DAG file.
func psSources(ctx *Context) ([]psSource, error) {
	if !ctx.Config.NamespacesEnabled {
		return []psSource{{procs: ctx.Persistence.ProcRepository}}, nil
	}
	namespaces := []namespace.Namespace{ctx.namespace}
	if namedNamespace(ctx.Command) == "" {
		var err error
		if namespaces, err = namespaceregistry.New(ctx.Config.Paths.DataDir).List(ctx); err != nil {
			return nil, fmt.Errorf("failed to list namespaces: %w", err)
		}
		// The first server start registers the default namespace.
		if !slices.ContainsFunc(namespaces, func(p namespace.Namespace) bool { return p.Name == namespace.DefaultName }) {
			namespaces = append(namespaces, defaultNamespace())
		}
		slices.SortStableFunc(namespaces, func(a, b namespace.Namespace) int {
			return namespace.CompareNames(a.Name, b.Name)
		})
	}
	var sources []psSource
	for _, p := range namespaces {
		paths, err := ctx.Config.NamespacePaths(p.Name)
		if err != nil {
			return nil, err
		}
		library, err := ctx.Config.LibraryPaths(p.Name)
		if err != nil {
			return nil, err
		}
		sources = append(sources,
			psSource{procs: ctx.procRepositoryIn(paths.ProcDir), namespace: p.Name},
			psSource{procs: ctx.procRepositoryIn(library.ProcDir), namespace: p.Name, library: true})
	}
	return sources, nil
}

// procRepositoryIn returns the process store kept in dir, with the
// configured heartbeat settings.
func (c *Context) procRepositoryIn(dir string) *persis.ProcRepository {
	cfg := *c.Config
	cfg.Paths.ProcDir = dir
	return file.NewProcRepository(&cfg)
}

// validatePsFormat checks if the output format is valid.
func validatePsFormat(format string) error {
	switch format {
	case "", "table", "json":
		return nil
	default:
		return fmt.Errorf("invalid format '%s'. Valid formats: table, json", format)
	}
}

// renderPsJSON writes live DAG processes as a list, which stays empty rather
// than becoming a message when nothing is running. While namespaces are on,
// each item names the namespace of its run and marks a library DAG's run.
func renderPsJSON(out io.Writer, entries []psRow) error {
	type psEntry struct {
		Namespace string `json:"namespace,omitempty"`
		Library   bool   `json:"library,omitempty"`
		Name      string `json:"name"`
		DAGRunID  string `json:"dagRunId"`
		AttemptID string `json:"attemptId,omitempty"`
		StartedAt string `json:"startedAt,omitempty"`
		Group     string `json:"group"`
	}

	listed := make([]psEntry, 0, len(entries))
	for _, entry := range entries {
		item := psEntry{
			Namespace: entry.namespace,
			Library:   entry.library,
			Name:      entry.Meta.Name,
			DAGRunID:  entry.Meta.DAGRunID,
			AttemptID: entry.Meta.AttemptID,
			Group:     entry.GroupName,
		}
		if entry.Meta.StartedAt > 0 {
			item.StartedAt = time.Unix(entry.Meta.StartedAt, 0).UTC().Format(time.RFC3339)
		}
		listed = append(listed, item)
	}

	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(listed)
}

// renderPsTable writes live DAG processes as a table. withNamespace adds the
// NAMESPACE column and names a library DAG's run "<DAG> (library)".
func renderPsTable(out io.Writer, entries []psRow, withNamespace bool) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	header := "DAG\tRUN_ID\tATTEMPT\tSTARTED\tGROUP\tFRESH"
	if withNamespace {
		header = "NAMESPACE\t" + header
	}
	if _, err := fmt.Fprintln(w, header); err != nil {
		return err
	}

	for _, entry := range entries {
		started := "-"
		if entry.Meta.StartedAt > 0 {
			started = time.Unix(entry.Meta.StartedAt, 0).UTC().Format(time.RFC3339)
		}
		fresh := "yes"
		if !entry.Fresh {
			fresh = "no"
		}
		attempt := entry.Meta.AttemptID
		if attempt == "" {
			attempt = "-"
		}
		name := entry.Meta.Name
		if entry.library {
			name += " (library)"
		}
		line := fmt.Sprintf("%s\t%s\t%s\t%s\t%s\t%s", name, entry.Meta.DAGRunID, attempt, started, entry.GroupName, fresh)
		if withNamespace {
			line = entry.namespace + "\t" + line
		}
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
	}

	return w.Flush()
}
