// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

var (
	// dagDirPathReference matches ${context.paths.dag_dir}, which always holds
	// the value of Dagu.
	dagDirPathReference = regexp.MustCompile(`\bcontext\.paths\.dag_dir\b`)

	// dagDirReference also matches the variable in any shell or language, such
	// as $DAG_DIR, $env:DAG_DIR, %DAG_DIR%, and os.environ["DAG_DIR"], also in a
	// comment or in single quotes. DAG_DIRECTORY is another name.
	dagDirReference = regexp.MustCompile(dagDirPathReference.String() + `|\b` + runenv.EnvKeyDAGDir + `\b`)
)

// dagDirAdvice tells a DAG that names DAG_DIR how a run that cannot see the
// folder of the DAG still gets the files beside it.
const dagDirAdvice = "Name the files that the DAG needs, such as: dependencies: [scripts]"

// ErrDAGDirOnWorker is the error of a run on a worker in which a step reads
// the DAG_DIR of Dagu while the worker has no copies of the files.
var ErrDAGDirOnWorker = errors.New("the DAG uses DAG_DIR, but a worker does not have the folder of the DAG.\n" +
	dagDirAdvice)

// DAGDirSandboxError returns the error of a run in which step reads the
// DAG_DIR of Dagu in a sandbox that does not have the folder of the DAG.
func DAGDirSandboxError(step string) error {
	return fmt.Errorf("step %q uses DAG_DIR, but its sandbox does not have the folder of the DAG.\n%s",
		step, dagDirAdvice)
}

// ReferencesDAGDir reports whether the DAG file names the DAG_DIR of Dagu.
// It is false for $DAG_DIR when the DAG sets a variable with this name.
func ReferencesDAGDir(dag *ir.DAG) bool {
	return dag != nil && len(StepsReadingDAGDir(dag, setsDAGDir(dag))) > 0
}

// StepsReadingDAGDir returns the steps of the DAG, handlers and the steps of a
// foreach body included, that read the DAG_DIR of Dagu: each step whose own
// text names it, and every step when the root of the DAG names it. own reports
// whether the run holds a DAG_DIR of the user; then only
// ${context.paths.dag_dir} names the one of Dagu. The same holds for a step
// that sets DAG_DIR in env, and for the body of a foreach step that does. env
// of a container counts as env at the same place.
func StepsReadingDAGDir(dag *ir.DAG, own bool) []*ir.Step {
	// Most DAGs never name it, and need no parse.
	if dag == nil || !dagDirReference.Match(dag.YamlData) {
		return nil
	}
	// The data of a DAG with local DAGs holds their documents too, after its
	// own. Each of them is checked in its own run.
	docs, err := Documents(dag.YamlData)
	if err != nil || len(docs) == 0 {
		return nil
	}
	// The steps hold the defaults of the DAG themselves.
	root := maps.Clone(docs[0])
	delete(root, "steps")
	delete(root, "handler_on")
	delete(root, "defaults")
	own = own || containerSetsDAGDir(dag.Container)
	rootReads := namesDAGDirOfDagu(root, own)

	var steps []*ir.Step
	dag.WalkSteps(func(step *ir.Step, foreach []*ir.Step) {
		stepOwn := own || stepSetsDAGDir(step, foreach) || containerSetsDAGDir(step.Container)
		if rootReads || namesDAGDirOfDagu(ownText(*step), stepOwn) {
			steps = append(steps, step)
		}
	})
	return steps
}

// namesDAGDirOfDagu reports whether v names the DAG_DIR of Dagu, which is only
// ${context.paths.dag_dir} when own is true.
func namesDAGDirOfDagu(v any, own bool) bool {
	pattern := dagDirReference
	if own {
		pattern = dagDirPathReference
	}
	return specVisitor{matchString: pattern.MatchString}.visit(reflect.ValueOf(v))
}

// ownText returns step without what is not its own text: the name of its
// output, which reads nothing, and the steps of its foreach body, which are
// checked themselves.
func ownText(step ir.Step) ir.Step {
	step.Output = ""
	if step.Foreach != nil {
		foreach := *step.Foreach
		foreach.Steps = nil
		step.Foreach = &foreach
	}
	return step
}

// setsDAGDir reports whether the root of the DAG gives DAG_DIR a value of its
// own, in env, as a param, or as a secret.
func setsDAGDir(dag *ir.DAG) bool {
	if namesDAGDir(dag.Env) || namesDAGDir(dag.Params) {
		return true
	}
	if _, ok := dag.ParamDeclarations()[runenv.EnvKeyDAGDir]; ok {
		return true
	}
	for _, secret := range dag.Secrets {
		if secret.Name == runenv.EnvKeyDAGDir {
			return true
		}
	}
	return false
}

// stepSetsDAGDir reports whether env of step, or of one of the foreach steps
// whose body holds it, sets DAG_DIR.
func stepSetsDAGDir(step *ir.Step, foreach []*ir.Step) bool {
	return namesDAGDir(step.Env) || slices.ContainsFunc(foreach, func(s *ir.Step) bool { return namesDAGDir(s.Env) })
}

// containerSetsDAGDir reports whether env of container sets DAG_DIR.
func containerSetsDAGDir(container *ir.Container) bool {
	return container != nil && namesDAGDir(container.Env)
}

func namesDAGDir(entries []string) bool {
	for _, entry := range entries {
		if key, _, _ := strings.Cut(entry, "="); key == runenv.EnvKeyDAGDir {
			return true
		}
	}
	return false
}
