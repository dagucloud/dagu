// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"context"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/collections"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCollectOutputsUsesCanonicalStringOutputValue(t *testing.T) {
	t.Parallel()

	t.Run("PrefersOutputValue", func(t *testing.T) {
		t.Parallel()

		value := "canonical"
		vars := &collections.SyncMap{}
		vars.Store("RESULT", "RESULT=legacy")

		plan, err := runtime.NewPlanFromNodes(
			runtime.NodeWithData(runtime.NodeData{
				Step: ir.Step{Name: "publish", Output: "RESULT"},
				State: runtime.NodeState{
					OutputValue:     &value,
					OutputVariables: vars,
				},
			}),
		)
		require.NoError(t, err)

		a := &Agent{plan: plan, runner: runtime.New(&runtime.Config{})}
		assert.Equal(t, map[string]string{"result": "canonical"}, a.collectOutputs(context.Background(), &ir.DAGRunStatus{}))
	})

	t.Run("FallsBackToLegacyOutputVariables", func(t *testing.T) {
		t.Parallel()

		vars := &collections.SyncMap{}
		vars.Store("RESULT", "RESULT=legacy")

		plan, err := runtime.NewPlanFromNodes(
			runtime.NodeWithData(runtime.NodeData{
				Step: ir.Step{Name: "publish", Output: "RESULT"},
				State: runtime.NodeState{
					OutputVariables: vars,
				},
			}),
		)
		require.NoError(t, err)

		a := &Agent{plan: plan, runner: runtime.New(&runtime.Config{})}
		assert.Equal(t, map[string]string{"result": "legacy"}, a.collectOutputs(context.Background(), &ir.DAGRunStatus{}))
	})

	t.Run("IncludesPublishedOutputs", func(t *testing.T) {
		t.Parallel()

		outputsValue := `{"messageId":"msg-123","accepted":true}`
		plan, err := runtime.NewPlanFromNodes(
			runtime.NodeWithData(runtime.NodeData{
				Step: ir.Step{Name: "publish"},
				State: runtime.NodeState{
					OutputsValue: &outputsValue,
				},
			}),
		)
		require.NoError(t, err)

		a := &Agent{plan: plan, runner: runtime.New(&runtime.Config{})}
		assert.Equal(t, map[string]string{
			"messageId": "msg-123",
			"accepted":  "true",
		}, a.collectOutputs(context.Background(), &ir.DAGRunStatus{}))
	})
}
