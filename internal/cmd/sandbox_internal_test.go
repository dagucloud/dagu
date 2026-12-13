// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/runtime/sandbox"
)

// A sandbox diagnostic whose check passed without trying the switch, because
// another Dagu process held the restricted user, reports no success: it says
// so and fails. A complete pass reports the range it can use.
func TestPrintUserSandboxCheck(t *testing.T) {
	t.Parallel()

	ids, err := config.SandboxConfig{UID: 4000000001, Size: 1}.Range()
	require.NoError(t, err)

	var out strings.Builder
	err = printUserSandboxCheck(&out, sandbox.SandboxResult{Range: ids, Incomplete: true}, nil)
	require.ErrorIs(t, err, errSandboxIncomplete)
	assert.Equal(t, "Sandbox: user, check incomplete for the restricted user IDs 4000000001-4000000001 (sandbox.uid 4000000001, sandbox.size 1) ("+
		errSandboxIncomplete.Error()+")\n", out.String())

	out.Reset()
	require.NoError(t, printUserSandboxCheck(&out, sandbox.SandboxResult{Range: ids}, nil))
	assert.Equal(t, "Sandbox: user, can use the restricted user IDs 4000000001-4000000001 (sandbox.uid 4000000001, sandbox.size 1)\n", out.String())
}
