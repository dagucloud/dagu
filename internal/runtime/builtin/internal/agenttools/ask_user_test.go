// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// ask_user takes a slot of the catalog, so it counts against max_tools; a
// catalog of ask_user alone fits the least limit.
func TestAskUserMaxTools(t *testing.T) {
	t.Parallel()
	one := 1
	cfg := &ir.LLMConfig{MaxTools: &one}
	ctx := context.Background()

	registry, err := (*ToolRegistry)(nil).WithAskUser(ctx, cfg, &Questions{})
	require.NoError(t, err)
	require.Len(t, registry.ToLLMTools(), 1)

	_, err = NewRegistryOfNames(map[string]string{"lookup": "Look up."}).WithAskUser(ctx, cfg, &Questions{})
	require.ErrorContains(t, err, "the effective tool catalog has 2 tools, above max_tools 1")
}
