// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The ID of a child run is how a retry or an approval finds it again, also when
// another version of Dagu started it. Its hash input, spelled out here, must
// stay the same: the params with each value put in as it is.
func TestSubDAGRunIDInput(t *testing.T) {
	t.Parallel()

	const path = `C:\new\"x"\`
	envs := map[string]string{"V": path, "LIST": `[{"v":"a\"b"},{"v":"c\\d"}]`}
	template := func(value string) *ir.SubDAG {
		return &ir.SubDAG{Name: "child", Params: `A="<` + value + `>" B="say \"hi\""`}
	}
	input := func(value string) string {
		return "run-1:call:child\x00" + `A="<` + value + `>" B="say \"hi\""`
	}

	children := func(t *testing.T, step ir.Step) []string {
		t.Helper()
		ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "parent"}, "run-1", "test.log")
		env := runtime.NewEnv(ctx, step)
		env.Scope = env.Scope.WithEntries(envs, cmnvalue.EnvSourceStepEnv)
		ctx = runtime.WithEnv(ctx, env)
		runs, err := runtime.NewNode(step, runtime.NodeState{}).BuildSubDAGRuns(ctx, step.SubDAG)
		require.NoError(t, err)
		ids := make([]string, 0, len(runs))
		for _, run := range runs {
			ids = append(ids, run.DAGRunID)
		}
		return ids
	}

	t.Run("Single", func(t *testing.T) {
		t.Parallel()
		step := ir.Step{Name: "call", SubDAG: template("${V}")}
		assert.Equal(t, []string{stringutil.Base58EncodeSHA256(input(path))}, children(t, step))
	})

	t.Run("Parallel", func(t *testing.T) {
		t.Parallel()
		step := ir.Step{
			Name:     "call",
			SubDAG:   template("${ITEM.v}"),
			Parallel: &ir.ParallelConfig{Variable: "${LIST}"},
		}
		assert.Equal(t, []string{
			stringutil.Base58EncodeSHA256(input(`a"b`)),
			stringutil.Base58EncodeSHA256(input(`c\d`)),
		}, children(t, step))
	})

	// The params of both children are the same, so the second ID also derives
	// from the item.
	t.Run("ParallelSameParams", func(t *testing.T) {
		t.Parallel()
		step := ir.Step{
			Name:     "call",
			SubDAG:   template("${V}"),
			Parallel: &ir.ParallelConfig{Items: []ir.ParallelItem{{Value: "one"}, {Value: "two"}}},
		}
		assert.Equal(t, []string{
			stringutil.Base58EncodeSHA256(input(path)),
			stringutil.Base58EncodeSHA256(input(path) + "\x00two"),
		}, children(t, step))
	})

	t.Run("Nodes", func(t *testing.T) {
		t.Parallel()
		step := newStep("call", withExecutorType(ir.ExecutorTypeDAG), withNodes("web"))
		step.SubDAG = template("${V}")
		step.SubDAG.Name = "deploy-one"
		step.Env = []string{"V=" + path}
		started := &childRuns{}
		r := setupRunner(t)
		r.Context = executor.WithSubWorkflowRunner(r.Context, started)
		ph := r.newPlan(t, step)
		ph.steps = []ir.Step{step}
		ph.localDAGs = map[string]*ir.DAG{"deploy-one": deployOneDAG()}
		ph.contextOpts = []runtime.ContextOption{
			runtime.WithRootDAGRun(runtime.NewDAGRunRef("test_dag", r.cfg.DAGRunID)),
			runtime.WithNodeSelector(webNodes{}),
		}
		ph.assertRun(t, ir.Succeeded)

		want := strings.Replace(input(path), "run-1:call:child", r.cfg.DAGRunID+":call:deploy-one", 1)
		assert.ElementsMatch(t, []string{
			stringutil.Base58EncodeSHA256(want + "\x00node=web01"),
			stringutil.Base58EncodeSHA256(want + "\x00node=web02"),
		}, started.started())
	})
}

// The params resolve for the child and for its run ID. The log shows the params
// as the step has them, and a reference without a value is reported once.
func TestSubDAGParamsLog(t *testing.T) {
	t.Parallel()

	var log bytes.Buffer
	ctx := logger.WithLogger(context.Background(), logger.NewLogger(logger.WithQuiet(), logger.WithWriter(&log)))
	ctx = runtime.NewContext(ctx, &ir.DAG{Name: "parent"}, "run-1", "test.log")
	step := ir.Step{Name: "call", SubDAG: &ir.SubDAG{Name: "child", Params: `A="Build $OBJ.name:\nDone" B="${steps.none.outputs.v}"`}}
	env := runtime.NewEnv(ctx, step)
	env.Scope = env.Scope.WithEntry("OBJ", `{"name":"app"}`, cmnvalue.EnvSourceStepEnv)
	ctx = runtime.WithEnv(ctx, env)

	_, err := runtime.NewNode(step, runtime.NodeState{}).BuildSubDAGRuns(ctx, step.SubDAG)
	require.NoError(t, err)
	assert.Contains(t, log.String(), "Failed to parse path in data")
	assert.NotContains(t, log.String(), `\u0001`)
	assert.Equal(t, 1, strings.Count(log.String(), "was left unchanged"), log.String())
}
