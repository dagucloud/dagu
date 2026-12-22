// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/pagination"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// dagNotFoundError says that a DAG argument names no DAG file, and which one
// it may mean.
type dagNotFoundError struct {
	msg string
	// definedIn is the file of the DAG that dagu ls lists under the given
	// name, which finds no file, or "" when there is none.
	definedIn string
}

func (e *dagNotFoundError) Error() string { return e.msg }

// dagNotFound returns a dagNotFoundError when the file that the loader reads
// for arg, a DAG name or the path of a DAG file, does not exist, and nil
// otherwise. For a name it lists the DAGs of the addressed namespace, so it is
// only for a load that failed.
func (c *Context) dagNotFound(arg string) error {
	dagsDir := c.namespaceDAGsDir()
	path, err := spec.ResolveDAGFile(arg, dagsDir)
	if err != nil || fileutil.FileExists(path) {
		return nil
	}
	if filepath.IsAbs(arg) || strings.HasPrefix(arg, "~") {
		return &dagNotFoundError{msg: fmt.Sprintf("workflow file %s does not exist", path)}
	}

	name := fileutil.TrimYAMLFileExtension(filepath.ToSlash(filepath.Clean(arg)))
	arguments := map[string]string{}
	for _, item := range c.listedDAGs() {
		argument := dagArgument(dagsDir, item.Location)
		if item.Name == name || item.ID == name {
			return &dagNotFoundError{
				msg:       fmt.Sprintf("workflow %s is defined in %s; use %q for this command", name, item.Location, argument),
				definedIn: item.Location,
			}
		}
		arguments[fileutil.TrimYAMLFileExtension(argument)] = argument
	}

	msg := fmt.Sprintf("no workflow named %s exists in %s.", name, dagsDir)
	if arg != name {
		msg = fmt.Sprintf("workflow file %s exists neither in the current directory nor in %s.", arg, dagsDir)
	}
	if near := stringutil.Closest(name, slices.Collect(maps.Keys(arguments))); near != "" {
		msg += fmt.Sprintf(" Did you mean %q?", arguments[near])
	}
	ls := "dagu ls"
	if c.Config.NamespacesEnabled && !strings.EqualFold(c.namespace.Name, namespace.DefaultName) {
		ls += " --" + namespaceFlag.name + " " + c.namespace.Name
	}
	return &dagNotFoundError{msg: msg + fmt.Sprintf(" Run %q to list workflows", ls)}
}

// listedDAGs returns the DAGs that dagu ls lists in the addressed namespace, or
// nil when they cannot be read.
func (c *Context) listedDAGs() []persis.DAGListItem {
	if c.namespaceStores == nil {
		return nil
	}
	// The listing serves an error, so its progress is not worth a log line.
	ctx := logger.WithLogger(c, warningsOnly{logger.FromContext(c)})
	all := pagination.NewPaginator(1, math.MaxInt)
	list, _, err := c.namespaceStores.DAGRepository.List(ctx, persis.DAGListOptions{Paginator: &all})
	if err != nil {
		return nil
	}
	return list.Items
}

// dagArgument returns the shortest argument that finds the DAG file at
// location: its path in dagsDir, or its base name when it runs in place
// elsewhere. Only the extension .yaml can be left out.
func dagArgument(dagsDir, location string) string {
	rel, err := filepath.Rel(dagsDir, location)
	if err != nil || !filepath.IsLocal(rel) {
		rel = filepath.Base(location)
	}
	return strings.TrimSuffix(filepath.ToSlash(rel), ".yaml")
}

// noLatestRunError returns why the DAG that arg names has no latest run under
// name: it does not exist, its runs have another name, or it has not run.
func (c *Context) noLatestRunError(arg, name string) error {
	opts := []spec.LoadOption{spec.OnlyMetadata(), spec.WithoutEval(), spec.SkipSchemaValidation()}
	dag, err := c.loadDAGArg(arg, opts...)
	if missing, ok := errors.AsType[*dagNotFoundError](err); ok && missing.definedIn != "" {
		dag, err = c.loadDAGArg(missing.definedIn, opts...)
	}
	if err != nil {
		return fmt.Errorf("failed to load DAG from %s: %w", arg, err)
	}
	if dag.Name != name {
		return fmt.Errorf("the workflow in %s is named %s; use %q for this command", dag.Location, dag.Name, dag.Name)
	}
	// latest_status_today hides the runs of earlier days.
	if _, err := c.Persistence.DAGRunRepository.LatestAttempt(c, name, persis.DAGRunLatestAttemptOptions{AllHistory: true}); err == nil {
		return fmt.Errorf("workflow %s has not run today", name)
	}
	return fmt.Errorf("workflow %s has not run yet", name)
}
