// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"mvdan.cc/sh/v3/syntax"
)

// PathBesideDAG is a plain relative path in a command of a step that names a
// file or folder beside the DAG.
type PathBesideDAG struct {
	// Path is the word of the command that names the path, such as
	// ./scripts/load.sh.
	Path string
	// NeedsCopies reports that the step runs on a worker or in a sandbox,
	// where DAG_DIR holds the files only with dependencies.
	NeedsCopies bool
}

// Replacement returns the word that reads the path through DAG_DIR.
func (p PathBesideDAG) Replacement() string {
	return `"$` + runenv.EnvKeyDAGDir + "/" + strings.TrimPrefix(p.Path, "./") + `"`
}

// Hint says where the path is and what to write instead.
func (p PathBesideDAG) Hint() string {
	hint := fmt.Sprintf("%s is not in the folder of the run. It is beside the DAG.\nWrite %s",
		strings.TrimPrefix(p.Path, "./"), p.Replacement())
	if p.NeedsCopies {
		hint += "\n" + dagDirAdvice
	}
	return hint
}

// posixShells are the shells whose syntax the commands are read in.
var posixShells = []string{"sh", "bash", "zsh", "dash", "ksh", "ash", "mksh"}

// dirChangers are the commands after which a relative path no longer starts
// from the folder of the run.
var dirChangers = []string{"cd", "pushd", "popd"}

// writers are common commands that can write, move, or remove the files that
// they name.
var writers = []string{
	"cp", "mv", "rm", "rmdir", "mkdir", "touch", "tee", "ln", "install", "rsync", "chmod", "sed", "tar", "unzip",
	"curl", "wget", "find",
}

// wrappers are common commands that run the command in their arguments.
var wrappers = []string{"env", "command", "exec", "sudo", "nohup", "nice", "timeout", "xargs"}

// outputOption matches the options whose next argument names a file that the
// command writes, also with other short options before the "o", as in
// "sort -uo".
var outputOption = regexp.MustCompile(`^(-[A-Za-z]*o|--output)$`)

// PathsBesideDAG returns a function that gives, for a step of dag and the
// foreach steps whose body holds it, the plain relative paths that its
// commands read from the folder of the run, and that name a file or folder in
// dagDir. Before a run, runDir is "": a step starts in the folder of the run
// unless it or its DAG has a working_dir, and DAG_DIR is dagDir unless the
// DAG, the step, or such a foreach step sets its own. During a run, runDir is
// the folder of the run, a path that it has does not count, and the caller
// passes only a step that started there and whose DAG_DIR is dagDir. onWorker
// reports that the DAG runs on a worker.
//
// A step has none unless its commands run in a POSIX shell, on the host or in
// a sandbox, no step copies files with dependencies, and no #! line names an
// interpreter. A plain path is a relative word without quotes, references,
// globs, braces, a tilde, escapes, or "..". It is the program when it has a
// slash, or an argument or the file of an input redirect when it has a slash
// or an extension. No argument of one of writers counts, also when one of
// wrappers runs it, nor the argument after an outputOption, nor a path
// after a cd.
func PathsBesideDAG(dag *ir.DAG, dagDir, runDir string, onWorker bool) func(*ir.Step, []*ir.Step) []PathBesideDAG {
	planned := runDir == ""
	if dagDir == "" || dag.Container != nil || copiesFiles(dag) || planned && (dag.WorkingDirExplicit || setsDAGDir(dag)) {
		return func(*ir.Step, []*ir.Step) []PathBesideDAG { return nil }
	}
	return func(step *ir.Step, foreach []*ir.Step) []PathBesideDAG {
		if !runsInShell(step) || planned && (step.Dir != "" || stepSetsDAGDir(step, foreach)) {
			return nil
		}
		var found []PathBesideDAG
		seen := map[string]bool{}
		for _, script := range shellScripts(dag, step) {
			for _, p := range plainPaths(script) {
				if seen[p.Path] {
					continue
				}
				seen[p.Path] = true
				if stat(dagDir, p.Path) == nil && (planned || errors.Is(stat(runDir, p.Path), fs.ErrNotExist)) {
					p.NeedsCopies = onWorker || step.Sandboxed()
					found = append(found, p)
				}
			}
		}
		return found
	}
}

// DAGDirWarnings returns the warnings of dagu validate about the folder of
// dag: the path that a step reads in the folder of the run while it lies
// beside the DAG, and the warning of DAGDirAccessWarning.
func DAGDirWarnings(dag *ir.DAG, onWorker bool) []string {
	var warnings []string
	if dag.Location != "" {
		pathsOf := PathsBesideDAG(dag, filepath.Dir(dag.Location), "", onWorker)
		dag.WalkSteps(func(step *ir.Step, foreach []*ir.Step) {
			for _, p := range pathsOf(step, foreach) {
				warnings = append(warnings, fmt.Sprintf("step %q: %s", step.Name, p.Hint()))
			}
		})
	}
	if warning := DAGDirAccessWarning(dag, onWorker); warning != "" {
		warnings = append(warnings, warning)
	}
	return warnings
}

// DAGDirAccessWarning returns the text of the error that a run of dag fails
// with when a step reads DAG_DIR where the folder of the DAG is not: on a
// worker, which onWorker reports, or in a sandbox that starts in the folder of
// the run. It returns "" for any other DAG, and when a working_dir decides
// what the sandbox sees.
func DAGDirAccessWarning(dag *ir.DAG, onWorker bool) string {
	steps := StepsReadingDAGDir(dag, setsDAGDir(dag))
	if len(steps) == 0 || copiesFiles(dag) {
		return ""
	}
	if onWorker {
		return ErrDAGDirOnWorker.Error()
	}
	for _, step := range steps {
		if step.Sandboxed() && step.Dir == "" && !dag.WorkingDirExplicit {
			return DAGDirSandboxError(step.Name).Error()
		}
	}
	return ""
}

// runsInShell reports whether the commands of step run in a shell of the host
// or of a sandbox.
func runsInShell(step *ir.Step) bool {
	switch step.ExecutorConfig.Type {
	case "", "shell", "command":
		return step.Container == nil && step.SubDAG == nil && step.Nodes == nil
	}
	return false
}

// copiesFiles reports whether a step of dag, or of a DAG in its file, has
// dependencies, which make DAG_DIR the folder of the run.
func copiesFiles(dag *ir.DAG) bool {
	found := false
	dag.WalkSteps(func(step *ir.Step, _ []*ir.Step) {
		found = found || len(step.Dependencies) > 0
	})
	for _, local := range dag.LocalDAGs {
		found = found || copiesFiles(local)
	}
	return found
}

// shellScripts returns the texts of step that a POSIX shell runs: its
// commands, or its script without a #! line.
func shellScripts(dag *ir.DAG, step *ir.Step) []string {
	shell := step.Shell
	if shell == "" {
		shell = dag.Shell
		if step.Sandboxed() && dag.ShellDefaulted {
			shell = "sh"
		}
	}
	if !isPOSIXShell(shell) {
		return nil
	}
	if len(step.Commands) > 0 {
		// A script beside commands is the input of the first command.
		var texts []string
		for _, command := range step.Commands {
			texts = append(texts, command.CmdWithArgs)
		}
		return texts
	}
	if strings.HasPrefix(step.Script, "#!") {
		return nil
	}
	return []string{step.Script}
}

// isPOSIXShell reports whether a shell command line, such as "/bin/bash -e",
// starts one of posixShells.
func isPOSIXShell(shell string) bool {
	fields := strings.Fields(shell)
	return len(fields) > 0 && slices.Contains(posixShells, path.Base(fields[0]))
}

// plainPaths returns the plain relative paths that script reads, in order. A
// script that does not parse has none.
func plainPaths(script string) []PathBesideDAG {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(script), "")
	if err != nil {
		return nil
	}
	var paths []PathBesideDAG
	add := func(word *syntax.Word, program bool) {
		value := word.Lit()
		// The program needs a slash. An argument needs a slash or an
		// extension, which .env and data. do not have.
		ext := path.Ext(value)
		named := strings.Contains(value, "/") || !program && len(ext) > 1 && ext != value
		if named && plainRelative(value) {
			paths = append(paths, PathBesideDAG{Path: value})
		}
	}
	movedAway := false
	syntax.Walk(file, func(node syntax.Node) bool {
		if movedAway {
			return false
		}
		switch n := node.(type) {
		case *syntax.CallExpr:
			if len(n.Args) == 0 {
				break
			}
			name := n.Args[0].Lit()
			if slices.Contains(dirChangers, name) {
				movedAway = true
				return false
			}
			if writes(n.Args) {
				break
			}
			for i, arg := range n.Args {
				if i > 0 && outputOption.MatchString(n.Args[i-1].Lit()) {
					continue
				}
				add(arg, i == 0)
			}
		case *syntax.Redirect:
			if n.Op == syntax.RdrIn {
				add(n.Word, false)
			}
		}
		return true
	})
	return paths
}

// writes reports whether the call of args runs one of writers, by itself or
// through one of wrappers.
func writes(args []*syntax.Word) bool {
	isWriter := func(word *syntax.Word) bool { return slices.Contains(writers, path.Base(word.Lit())) }
	if isWriter(args[0]) {
		return true
	}
	return slices.Contains(wrappers, path.Base(args[0].Lit())) && slices.ContainsFunc(args[1:], isWriter)
}

// plainRelative reports whether value is a relative path below the folder
// that it starts from, other than that folder, with no character that the
// shell or a double-quoted word reads in another way.
func plainRelative(value string) bool {
	return !strings.HasPrefix(value, "-") && !path.IsAbs(value) && path.Clean(value) != "." &&
		!strings.ContainsAny(value, "*?[]{}~$\\") && !slices.Contains(strings.Split(value, "/"), "..")
}

// stat returns the error of os.Stat for rel in dir.
func stat(dir, rel string) error {
	_, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
	return err
}
