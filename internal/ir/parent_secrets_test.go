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

// A status locates each parent secret that its params or parallel item hold,
// a value inside a longer param included, and stores no copy of it. A value
// that the inputs do not hold is not recorded.
func TestStatusParentSecrets(t *testing.T) {
	t.Parallel()

	status := ir.DAGRunStatus{
		Params:       `URL="https://user:pa55@host"`,
		ParamsList:   []string{"URL=https://user:pa55@host"},
		ParallelItem: "item-t0k3n",
	}
	status.SetParentSecrets([]string{"pa55", "t0k3n", "absent"})

	data, err := json.Marshal(status)
	require.NoError(t, err)
	var stored ir.DAGRunStatus
	require.NoError(t, json.Unmarshal(data, &stored))
	assert.Equal(t, []string{"pa55", "t0k3n"}, stored.ParentSecrets())
	stored.ParamsList, stored.Params, stored.ParallelItem = nil, "", ""
	spans, err := json.Marshal(stored.ParentSecretSpans)
	require.NoError(t, err)
	assert.NotContains(t, string(spans), "pa55")
	assert.Empty(t, stored.ParentSecrets(), "a span outside its input gives no value")
}
