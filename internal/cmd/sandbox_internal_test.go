// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/runtime/untrusted"
)

// A sandbox diagnostic whose check passed without trying the switch, because
// another Dagu process held the restricted user, reports no success: it says
// so and fails. A complete pass reports the range it can use.
func TestPrintUserSandboxCheck(t *testing.T) {
	t.Parallel()

	ids, err := config.SandboxConfig{UID: 4000000001}.LocalRange()
	require.NoError(t, err)

	var out strings.Builder
	err = printUserSandboxCheck(&out, untrusted.SandboxResult{Range: ids, Incomplete: true}, nil)
	require.ErrorIs(t, err, errSandboxIncomplete)
	assert.Equal(t, "Sandbox: user, check incomplete for the restricted user IDs 4000000001-4000000001 (sandbox.uid 4000000001) ("+
		errSandboxIncomplete.Error()+")\n", out.String())

	out.Reset()
	require.NoError(t, printUserSandboxCheck(&out, untrusted.SandboxResult{Range: ids}, nil))
	assert.Equal(t, "Sandbox: user, can use the restricted user IDs 4000000001-4000000001 (sandbox.uid 4000000001)\n", out.String())
}
