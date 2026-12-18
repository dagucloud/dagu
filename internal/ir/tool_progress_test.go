// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir_test

import (
	"encoding/json"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNodeToolProgressRoundTripAndOmission(t *testing.T) {
	node := ir.Node{ToolProgress: []ir.ToolProgress{{ID: "tool-1", Kind: "read", Status: "in_progress"}}}

	data, err := json.Marshal(node)
	require.NoError(t, err)
	var decoded ir.Node
	require.NoError(t, json.Unmarshal(data, &decoded))
	empty, err := json.Marshal(ir.Node{})
	require.NoError(t, err)

	assert.Equal(t, node.ToolProgress, decoded.ToolProgress)
	assert.NotContains(t, string(empty), "toolProgress")
	assert.Equal(t, "other", ir.NormalizeToolKind("bogus"))
	assert.Equal(t, "fetch", ir.NormalizeToolKind("fetch"))
	assert.False(t, ir.IsToolStatus("exotic"))
}
