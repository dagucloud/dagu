// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// foundFile is a file that a command argument selects.
type foundFile struct {
	// path names the file as the argument, or the walk of a directory
	// argument, gives it.
	path string
	// abs is path made absolute.
	abs string
	// resolved is abs with symbolic links resolved, which identifies the
	// file across arguments.
	resolved string
}

// fileAt returns the file that the argument path names. A path that does
// not resolve, such as a DAG name, is its own identity.
func fileAt(path string) (foundFile, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return foundFile{}, err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		resolved = abs
	}
	return foundFile{path: path, abs: abs, resolved: resolved}, nil
}

// selectedFiles records files by their resolved paths, so that a file is
// recorded once, whether a symbolic link or a case-only alias names it.
type selectedFiles map[string][]string

// add records the file at resolved, a resolved path, and reports whether
// it was not recorded before.
func (s selectedFiles) add(resolved string) bool {
	if s.has(resolved) {
		return false
	}
	// A case-only alias of a recorded file shares its lower case form.
	key := strings.ToLower(resolved)
	s[key] = append(s[key], resolved)
	return true
}

// has reports whether the file at resolved, a resolved path, is recorded.
func (s selectedFiles) has(resolved string) bool {
	return slices.ContainsFunc(s[strings.ToLower(resolved)], func(f string) bool {
		return sameFilePath(f, resolved)
	})
}

// sameFilePath handles case-only aliases while keeping distinct files on
// case-sensitive filesystems separate.
func sameFilePath(a, b string) bool {
	if a == b {
		return true
	}
	if !strings.EqualFold(a, b) {
		return false
	}
	first, err := os.Lstat(a)
	if err != nil {
		return false
	}
	second, err := os.Lstat(b)
	return err == nil && os.SameFile(first, second)
}

// walkFiles calls add, in lexical order, for each regular file below dir
// whose slash path relative to dir selects accepts. dir may be a symbolic
// link to a directory. Below dir, directories whose names start with . and
// the reserved directories directly under dir are skipped, and symbolic
// links are not followed, so each file's resolved path is its path below
// the resolved dir.
func walkFiles(dir string, selects func(name string) bool, add func(foundFile) error) error {
	root, err := fileAt(dir)
	if err != nil {
		return err
	}
	return fs.WalkDir(os.DirFS(dir), ".", func(name string, entry fs.DirEntry, err error) error {
		rel := filepath.FromSlash(name)
		path := filepath.Join(dir, rel)
		switch {
		case err != nil:
			// The error names the path under dir, not the name below it.
			if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
				return &fs.PathError{Op: pathErr.Op, Path: path, Err: pathErr.Err}
			}
			return err
		case entry.IsDir() && name != "." && (strings.HasPrefix(entry.Name(), ".") || slices.Contains(reservedDirs, name)):
			return fs.SkipDir
		case entry.Type().IsRegular() && selects(name):
			return add(foundFile{path: path, abs: filepath.Join(root.abs, rel), resolved: filepath.Join(root.resolved, rel)})
		default:
			return nil
		}
	})
}

// ownerProbeFile is the name of a file that a directory would hold, whose
// owner is asked for to find the project of the directory, since ownership
// is of files.
const ownerProbeFile = ".dagu-owner-probe.yaml"

// reservedDirs are the directories at the top of a DAGs directory that
// hold files other than DAGs, which DAG discovery skips: the skills
// directory (Spec 096) and the workspace base configs. A directory argument
// is read as a DAGs directory, so walkFiles skips them under it.
var reservedDirs = []string{spec.SkillsDirName, workspace.BaseConfigDirName}

// dagFilesIn returns the DAG files that DAG discovery finds in dir, read as
// a DAG directory, with the options the server discovers with, in lexical
// order of their paths. The base config of the project that holds a file,
// and a file symbolic link that the symlink settings leave out, are left
// out. A directory or file that discovery cannot read is an error, so the
// DAGs in it are not left unchecked.
func (c *Context) dagFilesIn(dir string) ([]foundFile, error) {
	opts := dagDiscoveryOptions(c.Config)
	// Ownership is of files, so ask about a file the directory would hold.
	owner, err := c.inProjectOf(filepath.Join(dir, ownerProbeFile))
	if err != nil {
		return nil, err
	}
	// A project's Git sync writes publishing files to <dir>/a2a.
	if owner.projectStores != nil && !strings.EqualFold(owner.project.Name, project.DefaultName) {
		opts.SkipRoots = c.Config.DiscoverySkipRootsFor(owner.projectStores.Paths.DAGsDir)
	}
	scan, err := filedag.Discover(dir, opts)
	if err != nil {
		return nil, err
	}
	failures := slices.DeleteFunc(scan.Errors, func(err error) bool {
		return errors.Is(err, filedag.ErrExternalSymlinkDisabled)
	})
	if len(failures) > 0 {
		return nil, fmt.Errorf("%s: %w", dir, errors.Join(failures...))
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	files := make([]foundFile, 0, len(scan.Files))
	for _, discovered := range scan.Files {
		rel := filepath.FromSlash(discovered.RelPath)
		file := foundFile{path: filepath.Join(dir, rel), abs: filepath.Join(root, rel), resolved: discovered.ResolvedPath}
		baseConfig, err := c.isBaseConfig(file.abs)
		if err != nil {
			return nil, err
		}
		if !baseConfig {
			files = append(files, file)
		}
	}
	return files, nil
}

// calledDAGFiles returns the files of the child DAGs that dag, loaded from
// the DAG file parent, calls by a name known before the run, found as its
// run finds them. A file below parent's directory is named below it as
// parent is named. A child that no file holds is left to the run. A child
// whose file does not load at all is an error, since the run that calls it
// fails.
func (c *Context) calledDAGFiles(parent foundFile, dag *ir.DAG) ([]foundFile, []error) {
	calls := childDAGCalls(dag)
	if len(calls) == 0 {
		return nil, nil
	}
	repository, err := c.dagRepository(dagRepositoryConfig{SearchPaths: []string{filepath.Dir(dag.Location)}})
	if err != nil {
		return nil, []error{err}
	}
	var (
		files []foundFile
		errs  []error
	)
	for _, call := range calls {
		// A child with build errors still names its file, which its own
		// check then reports.
		child, err := repository.GetDetails(c, call.dag, persis.DAGLoadOptions{AllowBuildErrors: true})
		switch {
		case errors.Is(err, persis.ErrDAGNotFound):
			if elsewhere := c.childElsewhere(call, filepath.Dir(dag.Location), err); elsewhere != nil {
				errs = append(errs, elsewhere)
			}
		case err != nil:
			errs = append(errs, fmt.Errorf("step %s: child DAG %s: %w", call.step, call.dag, err))
		case child.Location != "":
			files = append(files, childFile(parent, child.Location))
		}
	}
	return files, errs
}

// childrenElsewhere returns the error of each child DAG that dag calls by
// the path of another project's file, as childElsewhere does. It returns
// nil while projects are off.
func (c *Context) childrenElsewhere(dag *ir.DAG) []error {
	calls := slices.DeleteFunc(childDAGCalls(dag), func(call childDAGCall) bool {
		return !strings.ContainsAny(call.dag, `/\`)
	})
	if !c.Config.ProjectsEnabled || len(calls) == 0 {
		return nil
	}
	dir := filepath.Dir(dag.Location)
	repository, err := c.dagRepository(dagRepositoryConfig{SearchPaths: []string{dir}})
	if err != nil {
		return []error{err}
	}
	var errs []error
	for _, call := range calls {
		_, err := repository.GetDetails(c, call.dag, persis.DAGLoadOptions{AllowBuildErrors: true})
		if elsewhere := c.childElsewhere(call, dir, err); elsewhere != nil {
			errs = append(errs, elsewhere)
		}
	}
	return errs
}

// childElsewhere returns the error a run fails with when its step calls,
// from the caller's directory callerDir, a child DAG by the path of
// another project's file, which the project's lookup refused with
// lookupErr. It returns nil for any other child, as a name, which the
// project may yet have, or a file that exists nowhere yet.
func (c *Context) childElsewhere(call childDAGCall, callerDir string, lookupErr error) error {
	if !c.Config.ProjectsEnabled || !errors.Is(lookupErr, persis.ErrDAGNotFound) ||
		!strings.ContainsAny(call.dag, `/\`) {
		return nil
	}
	// A relative path is looked up from the caller's directory, then from
	// its project's DAG directory, as the run looks it up.
	file := dagFileIn(call.dag, callerDir)
	if file == "" {
		file = dagFileIn(call.dag, c.projectPaths().DAGsDir)
	}
	if file == "" {
		return nil
	}
	owner, err := c.projectOf(file)
	if err != nil || owner == "" || strings.EqualFold(owner, c.project.Name) {
		return nil
	}
	return fmt.Errorf("step %s: child DAG %s: %w", call.step, call.dag, lookupErr)
}

// dagFileIn returns the existing DAG file that the path target names
// relative to dir: target when it ends in .yaml or .yml, else target with
// .yaml, then with .yml, as the lookup of a dag.run target tries them. A
// test file is no DAG. It returns "" when none exists.
func dagFileIn(target, dir string) string {
	file := target
	if !filepath.IsAbs(file) {
		file = filepath.Join(dir, file)
	}
	candidates := []string{file + ".yaml", file + ".yml"}
	if fileutil.IsYAMLFile(file) {
		candidates = []string{file}
	}
	for _, candidate := range candidates {
		if fileutil.IsFile(candidate) && !spec.IsTestFile(candidate) {
			return candidate
		}
	}
	return ""
}

// childDAGCall is a child DAG that a step starts or enqueues.
type childDAGCall struct {
	// step names the step or lifecycle handler.
	step string
	// dag names the child DAG.
	dag string
}

// childDAGCalls returns the child DAGs, each once, that the steps and
// lifecycle handlers of dag start or enqueue by a name known before the run,
// and those that the documents of dag's own file which they call start or
// enqueue. A document of dag's own file is not one of them.
func childDAGCalls(dag *ir.DAG) []childDAGCall {
	var calls []childDAGCall
	seen := map[string]bool{}
	var walk func(*ir.DAG)
	walk = func(caller *ir.DAG) {
		for _, step := range stepsAndHandlers(caller) {
			if step == nil || step.SubDAG == nil {
				continue
			}
			name := step.SubDAG.Name
			// A name with a value reference is known only during the run.
			if name == "" || strings.Contains(name, "$") || seen[name] {
				continue
			}
			seen[name] = true
			if local := dag.LocalDAGs[name]; local != nil {
				walk(local)
				continue
			}
			calls = append(calls, childDAGCall{step: step.Name, dag: name})
		}
	}
	walk(dag)
	return calls
}

// stepsAndHandlers returns the steps of dag, then its lifecycle handlers.
func stepsAndHandlers(dag *ir.DAG) []*ir.Step {
	steps := make([]*ir.Step, 0, len(dag.Steps)+6)
	for i := range dag.Steps {
		steps = append(steps, &dag.Steps[i])
	}
	on := dag.HandlerOn
	return append(steps, on.Init, on.Failure, on.Success, on.Abort, on.Exit, on.Wait)
}

// childFile returns the file at location that a child DAG of parent
// resolves to, named below parent's directory as parent is named when it
// lies there.
func childFile(parent foundFile, location string) foundFile {
	resolved, err := filepath.EvalSymlinks(location)
	if err != nil {
		resolved = location
	}
	if rel, err := filepath.Rel(filepath.Dir(parent.resolved), resolved); err == nil && filepath.IsLocal(rel) {
		return foundFile{path: filepath.Join(filepath.Dir(parent.path), rel), abs: filepath.Join(filepath.Dir(parent.abs), rel), resolved: resolved}
	}
	return foundFile{path: location, abs: location, resolved: resolved}
}
