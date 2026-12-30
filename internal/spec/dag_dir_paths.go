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
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"mvdan.cc/sh/v3/syntax"
)

// PathBesideDAG is a plain relative path in a command of a step that names a
// file or folder beside the DAG.
type PathBesideDAG struct {
	// Path is the path that the shell reads, such as scripts/load.sh.
	Path string
	// Word is the word of the command that holds the path, as written, such
	// as ./scripts/load.sh or "./scripts/load.sh".
	Word string
}

// Replacement returns the word that reads the path through DAG_DIR.
func (p PathBesideDAG) Replacement() string {
	return `"$` + runenv.EnvKeyDAGDir + "/" + p.Path + `"`
}

// Hint says where the path is and what to write instead.
func (p PathBesideDAG) Hint() string {
	return fmt.Sprintf("%s is not in the folder of the run. It is beside the DAG.\nWrite %s", p.Path, p.Replacement())
}

// posixShells are the shells whose syntax the commands are read in.
var posixShells = []string{"sh", "bash", "zsh", "dash", "ksh", "ash", "mksh"}

// dirChangers are the commands after which a relative path no longer starts
// from the folder of the run.
var dirChangers = []string{"cd", "pushd", "popd"}

// PathsBesideDAG returns the plain relative paths that the commands of step
// read, and that name a file or folder in dagDir but nothing in runDir. Before
// a run, runDir is "" and only dagDir is read.
//
// A step has none unless its commands run in a POSIX shell, on the host or in
// a sandbox, from the folder of the run: neither the step nor its DAG has a
// working_dir, no step copies files with dependencies, and the DAG sets no
// DAG_DIR of its own. A plain path holds no reference, glob, tilde, escape, or
// "..", and is not the target of an output redirect. A path after a cd is
// left out.
func PathsBesideDAG(dag *ir.DAG, step *ir.Step, dagDir, runDir string) []PathBesideDAG {
	if dagDir == "" || dag == nil || step == nil || !readsFromRunFolder(dag, step) {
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
			if exists(dagDir, p.Path) && (runDir == "" || missing(runDir, p.Path)) {
				found = append(found, p)
			}
		}
	}
	return found
}

// DAGDirWarnings returns the warnings of dagu validate about the folder of
// dag: the path that a step reads in the folder of the run while it lies
// beside the DAG, and the warning of DAGDirAccessWarning.
func DAGDirWarnings(dag *ir.DAG, onWorker bool) []string {
	var warnings []string
	if dag.Location != "" {
		dagDir := filepath.Dir(dag.Location)
		dag.WalkSteps(func(step *ir.Step, _ []*ir.Step) {
			for _, p := range PathsBesideDAG(dag, step, dagDir, "") {
				warnings = append(warnings, fmt.Sprintf("step %q: %s", step.Name, p.Hint()))
			}
		})
	}
	if warning := DAGDirAccessWarning(dag, onWorker); warning != "" {
		warnings = append(warnings, warning)
	}
	return warnings
}

// DAGDirAccessWarning returns the warning for a DAG that names DAG_DIR and
// copies no files with dependencies, while it runs on a worker, which
// onWorker reports, or has a sandboxed step that starts in the folder of the
// run. Neither sees the folder of the DAG. It returns "" for any other DAG.
func DAGDirAccessWarning(dag *ir.DAG, onWorker bool) string {
	if !ReferencesDAGDir(dag) || copiesFiles(dag) {
		return ""
	}
	// The same advice as the error of the run.
	const advice = "Name the files that the DAG needs, such as: dependencies: [scripts]"
	if onWorker {
		return "the DAG uses DAG_DIR, but a worker does not have the folder of the DAG.\n" + advice
	}
	var sandboxed string
	dag.WalkSteps(func(step *ir.Step, _ []*ir.Step) {
		if sandboxed == "" && step.Sandboxed() && step.Dir == "" && !dag.WorkingDirExplicit {
			sandboxed = step.Name
		}
	})
	if sandboxed == "" {
		return ""
	}
	return fmt.Sprintf("the DAG uses DAG_DIR, but the sandbox of step %q does not have the folder of the DAG.\n%s", sandboxed, advice)
}

// readsFromRunFolder reports whether the commands of step run in a shell of
// the host or of a sandbox, and start from the folder of the run, where
// DAG_DIR is another folder.
func readsFromRunFolder(dag *ir.DAG, step *ir.Step) bool {
	switch step.ExecutorConfig.Type {
	case "", "shell", "command":
	default:
		return false
	}
	return step.Container == nil && dag.Container == nil && step.SubDAG == nil && step.Nodes == nil &&
		step.Dir == "" && !dag.WorkingDirExplicit && !copiesFiles(dag) && !setsDAGDir(dag)
}

// copiesFiles reports whether a step of dag has dependencies, which make
// DAG_DIR the folder of the run.
func copiesFiles(dag *ir.DAG) bool {
	found := false
	dag.WalkSteps(func(step *ir.Step, _ []*ir.Step) {
		found = found || len(step.Dependencies) > 0
	})
	return found
}

// shellScripts returns the texts of step that a POSIX shell runs: its
// commands, or its script unless the first line names another interpreter.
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
	if interpreter, ok := shebang(step.Script); ok && step.Shell == "" && !isPOSIXShell(interpreter) {
		return nil
	}
	return []string{step.Script}
}

// shebang returns the interpreter that the first line of script names.
func shebang(script string) (string, bool) {
	line, _, _ := strings.Cut(script, "\n")
	fields := strings.Fields(strings.TrimPrefix(line, "#!"))
	if !strings.HasPrefix(line, "#!") || len(fields) == 0 {
		return "", false
	}
	if path.Base(fields[0]) == "env" {
		// env -S and the like leave the interpreter unknown.
		if len(fields) < 2 || strings.HasPrefix(fields[1], "-") {
			return "", true
		}
		return fields[1], true
	}
	return fields[0], true
}

// isPOSIXShell reports whether a shell command line, such as "/bin/bash -e",
// starts one of posixShells.
func isPOSIXShell(shell string) bool {
	fields := strings.Fields(shell)
	return len(fields) > 0 && slices.Contains(posixShells, path.Base(fields[0]))
}

// plainPaths returns the plain relative paths that script reads, in order:
// the arguments of its commands, a program with a slash in its name, and the
// file of an input redirect. A script that does not parse has none.
func plainPaths(script string) []PathBesideDAG {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(script), "")
	if err != nil {
		return nil
	}
	var paths []PathBesideDAG
	add := func(word *syntax.Word, program bool) {
		value, ok := literal(word)
		if !ok || program && !strings.Contains(value, "/") {
			return
		}
		if p, ok := plainRelative(value); ok {
			paths = append(paths, PathBesideDAG{Path: p, Word: script[word.Pos().Offset():word.End().Offset()]})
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
			if name, ok := literal(n.Args[0]); ok && slices.Contains(dirChangers, name) {
				movedAway = true
				return false
			}
			for i, arg := range n.Args {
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

// literal returns the text of word when the shell reads it as written: plain
// text and quotes, without a reference, a substitution, or an escape.
func literal(word *syntax.Word) (string, bool) {
	var b strings.Builder
	for _, part := range word.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			// A glob, a brace, a tilde, or an escape changes the text.
			if strings.ContainsAny(p.Value, `*?[]{}~\`) {
				return "", false
			}
			b.WriteString(p.Value)
		case *syntax.SglQuoted:
			if p.Dollar {
				return "", false
			}
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			if p.Dollar {
				return "", false
			}
			for _, inner := range p.Parts {
				lit, ok := inner.(*syntax.Lit)
				if !ok || strings.Contains(lit.Value, `\`) {
					return "", false
				}
				b.WriteString(lit.Value)
			}
		default:
			return "", false
		}
	}
	return b.String(), true
}

// plainRelative returns the clean form of value when it is a relative path
// that stays below the folder it starts from, and that a double-quoted word
// holds as it is.
func plainRelative(value string) (string, bool) {
	if value == "" || strings.HasPrefix(value, "-") || path.IsAbs(value) ||
		strings.ContainsAny(value, "*?[\"$`\\\r\n") || slices.Contains(strings.Split(value, "/"), "..") {
		return "", false
	}
	clean := path.Clean(value)
	return clean, clean != "."
}

// exists reports whether rel names a file or folder in dir.
func exists(dir, rel string) bool {
	_, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
	return err == nil
}

// missing reports whether rel names nothing in dir.
func missing(dir, rel string) bool {
	_, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
	return errors.Is(err, fs.ErrNotExist)
}
