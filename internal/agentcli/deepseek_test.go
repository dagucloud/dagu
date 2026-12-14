// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// harness.run passes the prompt after "--", so dsh takes a prompt that
// starts with "-" as the prompt, not as an option.
func TestDeepseekHarnessPrompt(t *testing.T) {
	t.Parallel()
	cli, ok := Lookup("deepseek")
	require.True(t, ok)
	args, stdin, err := cli.Harness.Args(Attempt{Options: map[string]any{"json": true}}, "-fix the build", "")
	require.NoError(t, err)
	assert.Nil(t, stdin)
	assert.Equal(t, []string{"--profile", "headless", "--json", "--", "-fix the build"}, args)
}
