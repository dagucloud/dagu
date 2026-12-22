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
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/pagination"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// dagNotFoundError says that a DAG argument finds no file. withHint adds what
// the argument may mean, which lists the DAGs, so only an error that ends the
// command has a hint.
type dagNotFoundError struct {
	// arg is the argument when the loader looks it up in the DAGs directory,
	// and "" for the path of a file elsewhere, which gets no hint.
	arg string
	msg string
	// definedIn is the file of the DAG that dagu ls lists under the name that
	// arg gives, or "" when there is none. Only withHint sets it.
	definedIn string
}

func (e *dagNotFoundError) Error() string { return e.msg }

// dagNotFound returns a dagNotFoundError when the file that the loader reads
// for arg, a DAG name or the path of a DAG file, does not exist, and nil
// otherwise.
func (c *Context) dagNotFound(arg string) *dagNotFoundError {
	dagsDir := c.namespaceDAGsDir()
	path, err := spec.ResolveDAGFile(arg, dagsDir)
	switch {
	case err != nil || fileutil.FileExists(path):
		return nil
	case filepath.IsAbs(arg) || strings.HasPrefix(arg, "~"):
		return &dagNotFoundError{msg: fmt.Sprintf("workflow file %s does not exist", path)}
	case arg != dagNameOf(arg):
		return &dagNotFoundError{arg: arg, msg: fmt.Sprintf("workflow file %s exists neither in the current directory nor in %s", arg, dagsDir)}
	default:
		return &dagNotFoundError{arg: arg, msg: fmt.Sprintf("no workflow named %s exists in %s", arg, dagsDir)}
	}
}

// dagNameOf returns the DAG name that arg, a name or a relative path, looks
// up in the DAGs directory.
func dagNameOf(arg string) string {
	return fileutil.TrimYAMLFileExtension(filepath.ToSlash(filepath.Clean(arg)))
}

// withHint returns missing with the DAG that its argument may mean and the
// command that lists the DAGs. It lists the DAGs of the addressed namespace.
func (c *Context) withHint(missing *dagNotFoundError) *dagNotFoundError {
	if missing.arg == "" {
		return missing
	}
	dagsDir, name := c.namespaceDAGsDir(), dagNameOf(missing.arg)
	// The file of each DAG by the names it goes by. The name of a file wins
	// over the same name given in another file.
	files := map[string]string{}
	for _, item := range c.listedDAGs() {
		if item.Name == name || item.ID == name {
			return &dagNotFoundError{
				msg: fmt.Sprintf("workflow %s is defined in %s; use %q for this command",
					name, item.Location, dagArgument(dagsDir, item.Location)),
				definedIn: item.Location,
			}
		}
		if _, taken := files[item.Name]; !taken {
			files[item.Name] = item.Location
		}
		files[fileutil.TrimYAMLFileExtension(pathInDAGsDir(dagsDir, item.Location))] = item.Location
	}

	msg := missing.msg + "."
	if near := stringutil.Closest(name, slices.Collect(maps.Keys(files))); near != "" {
		argument, defines := dagArgument(dagsDir, files[near]), ""
		if fileutil.TrimYAMLFileExtension(argument) != near {
			defines = ", which defines " + near
		}
		msg += fmt.Sprintf(" Did you mean %q%s?", argument, defines)
	}
	ls := "dagu ls"
	if c.Config.NamespacesEnabled && !strings.EqualFold(c.namespace.Name, namespace.DefaultName) {
		ls += " --" + namespaceFlag.name + " " + c.namespace.Name
	}
	// Without an argument, the result gets no second hint.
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

// pathInDAGsDir returns the path of the DAG file at location in dagsDir, with /
// as the separator, or location when the file lies elsewhere.
func pathInDAGsDir(dagsDir, location string) string {
	rel, err := filepath.Rel(dagsDir, location)
	if err != nil || !filepath.IsLocal(rel) {
		return location
	}
	return filepath.ToSlash(rel)
}

// dagArgument returns the shortest argument that the loader resolves to the
// DAG file at location.
func dagArgument(dagsDir, location string) string {
	// Only the extension .yaml can be left out.
	short := strings.TrimSuffix(pathInDAGsDir(dagsDir, location), ".yaml")
	// Something of that name in the current directory comes first.
	if path, err := spec.ResolveDAGFile(short, dagsDir); err != nil || path != location {
		return filepath.ToSlash(location)
	}
	return short
}

// noLatestRunError returns why the DAG that arg names has no latest run under
// name: it does not exist, its runs have another name, or it has not run.
func (c *Context) noLatestRunError(arg, name string) error {
	opts := []spec.LoadOption{spec.OnlyMetadata(), spec.WithoutEval(), spec.SkipSchemaValidation()}
	dag, err := c.loadDAGArg(arg, opts...)
	if missing, ok := errors.AsType[*dagNotFoundError](err); ok {
		hinted := c.withHint(missing)
		if hinted.definedIn == "" {
			return hinted
		}
		dag, err = c.loadDAGArg(hinted.definedIn, opts...)
	}
	if err != nil {
		return fmt.Errorf("failed to load DAG from %s: %w", arg, err)
	}
	if dag.Name != name {
		return fmt.Errorf("the workflow in %s is named %s; use %q for this command", dag.Location, dag.Name, dag.Name)
	}
	// latest_status_today hides the runs of earlier days.
	_, err = c.Persistence.DAGRunRepository.LatestAttempt(c, name, persis.DAGRunLatestAttemptOptions{AllHistory: true})
	switch {
	case err == nil:
		return fmt.Errorf("workflow %s has not run today", name)
	case errors.Is(err, dagrun.ErrDAGRunIDNotFound), errors.Is(err, dagrun.ErrNoStatusData):
		return fmt.Errorf("workflow %s has not run yet", name)
	default:
		return fmt.Errorf("failed to find the latest run of workflow %s: %w", name, err)
	}
}
