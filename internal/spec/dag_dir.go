// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"reflect"
	"regexp"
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

// ReferencesDAGDir reports whether the DAG file names the DAG_DIR of Dagu.
// It is false for $DAG_DIR when the DAG sets a variable with this name.
func ReferencesDAGDir(dag *ir.DAG) bool {
	// Most DAGs never name it, and need no parse.
	if dag == nil || !dagDirReference.Match(dag.YamlData) {
		return false
	}
	// The data of a DAG with local DAGs holds their documents too, after its
	// own. Each of them is checked in its own run.
	docs, err := Documents(dag.YamlData)
	if err != nil || len(docs) == 0 {
		return false
	}
	pattern := dagDirReference
	if setsDAGDir(dag) {
		pattern = dagDirPathReference
	}
	return specVisitor{matchString: pattern.MatchString}.visit(reflect.ValueOf(docs[0]))
}

// setsDAGDir reports whether the DAG gives DAG_DIR a value of its own, in env,
// as a param or a secret, or as the output of a step.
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
	found := false
	dag.WalkSteps(func(step *ir.Step, _ []*ir.Step) {
		found = found || step.Output == runenv.EnvKeyDAGDir || namesDAGDir(step.Env)
	})
	return found
}

func namesDAGDir(entries []string) bool {
	for _, entry := range entries {
		if key, _, _ := strings.Cut(entry, "="); key == runenv.EnvKeyDAGDir {
			return true
		}
	}
	return false
}
