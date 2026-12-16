// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDefinePanicsOnDuplicate(t *testing.T) {
	require.PanicsWithValue(t, `agentcli: duplicate CLI "claude"`, func() {
		define(CLI{Name: "claude", Harness: Invocation{Binary: "claude"}})
	})
}
