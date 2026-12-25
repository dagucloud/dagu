// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// stepItems are the report's items that the steps of the DAG files of a
// plan give.
type stepItems struct {
	// skills are the skills that a DAG of a migrated namespace names and its
	// namespace lacks.
	skills []string
	// crossNamespace are the calls whose target lands in another namespace.
	crossNamespace []string
	// variable are the calls whose target contains a variable.
	variable []string
	// library are the library DAGs that a DAG of another namespace than the
	// one whose base config they read on v2 calls, with those callers.
	library []string
}

// readSteps loads each DAG file of plan that loads, once, and returns the
// items its steps give. A call is a step that runs another DAG, such as
// dag.run; v2 found its target by file name in paths.dags_dir, then in
// paths.alt_dags_dir.
func readSteps(ctx context.Context, cfg *config.Config, plan workspacePlan) stepItems {
	r := stepReader{
		cfg:     cfg,
		plan:    plan,
		library: cfg.Paths.AltDAGsDir,
		byStem:  make(map[string]scannedDAG),
		byPath:  make(map[string]scannedDAG),
		callers: make(map[string][]string),
	}
	if real, err := filepath.EvalSymlinks(r.library); err == nil {
		r.library = real
	}
	for _, dag := range plan.dags {
		if _, ok := r.byStem[dag.fileName]; !ok {
			r.byStem[dag.fileName] = dag
		}
		r.byPath[dag.path] = dag
	}
	for _, dag := range plan.dags {
		if dag.unsure() {
			continue
		}
		// Each DAG loads with the base config v2 gave it, whose handlers it
		// also runs.
		loaded, err := spec.Load(ctx, dag.path,
			spec.SkipSkillRead(), spec.WithoutEval(), spec.SkipSchemaValidation(),
			v2BaseConfig(cfg, dag.workspace))
		if err != nil {
			continue
		}
		r.readSkills(dag, loaded)
		r.readCalls(dag, loaded)
	}
	for _, path := range slices.Sorted(maps.Keys(r.callers)) {
		r.items.library = append(r.items.library,
			fmt.Sprintf("%s (called by %s)", path, strings.Join(r.callers[path], ", ")))
	}
	return r.items
}

// v2BaseConfig returns the option that loads a DAG of v2 workspace ws with
// the base config files v2 applied to it: paths.base_config, then the
// workspace's own.
func v2BaseConfig(cfg *config.Config, ws string) spec.LoadOption {
	var files []string
	for _, file := range []string{cfg.Paths.BaseConfig, workspace.BaseConfigPath(cfg.Paths.DAGsDir, ws)} {
		if file != "" {
			files = append(files, file)
		}
	}
	return spec.WithBaseConfigFallback(files...)
}

// stepReader collects the items of readSteps.
type stepReader struct {
	cfg  *config.Config
	plan workspacePlan
	// library is paths.alt_dags_dir with its symbolic links resolved.
	library string
	// byStem and byPath find the DAGs of the plan by file name without its
	// extension and by path.
	byStem, byPath map[string]scannedDAG
	// callers holds, by library file, each caller whose namespace's base
	// config the library DAG now reads in place of the one it read on v2.
	callers map[string][]string
	items   stepItems
}

// namespaceOf returns the namespace of the DAGs of v2 workspace ws, "" for the
// default namespace's.
func (r *stepReader) namespaceOf(ws string) string {
	if ws == "" {
		return namespace.DefaultName
	}
	return r.plan.names[ws]
}

// readSkills lists each skill of paths.dags_dir that a workspace DAG names
// and that its namespace's skills directory lacks. The skills of
// paths.dags_dir stay the default namespace's.
func (r *stepReader) readSkills(dag scannedDAG, loaded *ir.DAG) {
	if dag.workspace == "" {
		return
	}
	name := r.plan.names[dag.workspace]
	v2Skills := filepath.Join(r.cfg.Paths.DAGsDir, spec.SkillsDirName)
	skills := filepath.Join(r.cfg.Paths.NamespacesDir, name, spec.SkillsDirName)
	for _, entry := range ir.SkillEntries(loaded) {
		if had, err := exists(filepath.Join(v2Skills, entry.Name)); err != nil || !had {
			continue
		}
		if found, err := exists(filepath.Join(skills, entry.Name)); err == nil && !found {
			r.items.skills = append(r.items.skills, fmt.Sprintf("%s (namespace %s) names skill %s", dag.path, name, entry.Name))
		}
	}
}

// readCalls lists the calls of the DAGs of caller's file, in steps, their
// foreach bodies, and handlers, whose target contains a variable or lands
// in another namespace,
// and records each library DAG it calls from another namespace than the
// library DAG's own.
func (r *stepReader) readCalls(caller scannedDAG, loaded *ir.DAG) {
	from := r.namespaceOf(caller.workspace)
	dags := []*ir.DAG{loaded}
	for _, name := range slices.Sorted(maps.Keys(loaded.LocalDAGs)) {
		dags = append(dags, loaded.LocalDAGs[name])
	}
	for _, dag := range dags {
		steps := appendWithBodies(nil, dag.Steps)
		for _, handler := range []*ir.Step{
			dag.HandlerOn.Init, dag.HandlerOn.Failure, dag.HandlerOn.Success,
			dag.HandlerOn.Abort, dag.HandlerOn.Exit, dag.HandlerOn.Wait,
		} {
			if handler != nil {
				steps = appendWithBodies(steps, []ir.Step{*handler})
			}
		}
		for _, step := range steps {
			if step.SubDAG == nil || step.SubDAG.Name == "" {
				continue
			}
			target := step.SubDAG.Name
			// A DAG of the same file runs in the caller's namespace.
			if _, local := loaded.LocalDAGs[target]; local {
				continue
			}
			if strings.Contains(target, "$") {
				r.items.variable = append(r.items.variable,
					fmt.Sprintf("%s: step %s calls %s", caller.path, step.Name, target))
				continue
			}
			callee, library, found := r.v2Callee(target)
			switch {
			case !found:
			case library != "":
				r.recordLibraryCaller(library, from, caller.name)
			case callee.unsure():
			default:
				if to := r.namespaceOf(callee.workspace); to != from {
					r.items.crossNamespace = append(r.items.crossNamespace, fmt.Sprintf("%s (namespace %s) calls %s (namespace %s)",
						caller.path, from, callee.path, to))
				}
			}
		}
	}
}

// appendWithBodies appends steps to out, each followed by the steps of its
// foreach body, which can call DAGs too.
func appendWithBodies(out, steps []ir.Step) []ir.Step {
	for _, step := range steps {
		out = append(out, step)
		if step.Foreach != nil {
			out = appendWithBodies(out, step.Foreach.Steps)
		}
	}
	return out
}

// recordLibraryCaller records the DAG named name of namespace from as a
// caller of the library file at path when the library DAG read another
// namespace's base config on v2: that of its workspace label, or the default
// namespace's without one.
func (r *stepReader) recordLibraryCaller(path, from, name string) {
	owner := namespace.DefaultName
	if ws := strings.TrimPrefix(readRawDAG(path).label, workspaceLabel+"="); slices.Contains(r.plan.workspaces, ws) {
		owner = r.plan.names[ws]
	}
	caller := from + "/" + name
	if from != owner && !slices.Contains(r.callers[path], caller) {
		r.callers[path] = append(r.callers[path], caller)
	}
}

// v2Callee returns the DAG file that v2 ran for a call of target: a DAG of
// the plan, or the path of a library file.
func (r *stepReader) v2Callee(target string) (dag scannedDAG, library string, found bool) {
	dirs := []string{r.cfg.Paths.DAGsDir, r.cfg.Paths.AltDAGsDir}
	explicit := filepath.IsAbs(filepath.FromSlash(target)) || strings.ContainsAny(target, `/\`)
	if !explicit {
		stem := fileutil.TrimYAMLFileExtension(filepath.Base(target))
		if dag, ok := r.byStem[stem]; ok {
			return dag, "", true
		}
		dirs = dirs[1:]
	}
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		rel := filepath.FromSlash(target)
		if filepath.IsAbs(rel) {
			var err error
			if rel, err = filepath.Rel(dir, rel); err != nil {
				continue
			}
		}
		for _, candidate := range dagFileCandidates(rel) {
			path, err := filepath.EvalSymlinks(filepath.Join(dir, candidate))
			if err != nil {
				continue
			}
			if info, err := os.Stat(path); err != nil || info.IsDir() {
				continue
			}
			if dag, ok := r.byPath[path]; ok {
				return dag, "", true
			}
			if r.library != "" && inside(path, r.library) {
				return scannedDAG{}, path, true
			}
		}
	}
	return scannedDAG{}, "", false
}

// dagFileCandidates returns the file names that a lookup of name tries,
// as v2 did.
func dagFileCandidates(name string) []string {
	if fileutil.IsYAMLFile(name) {
		return []string{name}
	}
	return []string{name + ".yaml", name + ".yml"}
}
