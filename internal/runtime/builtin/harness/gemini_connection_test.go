// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gemini has no effort flag, so an attempt of gemini on a model connection
// gets its effort only as the thinking level of its settings (Spec 093
// "Adapters").
func TestGeminiConnectionEffort(t *testing.T) {
	t.Parallel()
	run, err := setUpCLI(t, "gemini", map[string]any{"provider": "gemini", "connection": "anthropic-main", "effort": "high"}, nil)
	require.NoError(t, err)
	env, done := run.start(t, run.ctx)

	assert.Equal(t, "-p\nReview.\n--model\nclaude-sonnet-4-6\n--skip-trust\n", run.file(t, "args"))
	content, err := os.ReadFile(filepath.Join(env["GEMINI_CLI_HOME"], ".gemini", "settings.json")) //nolint:gosec // the test's own folder
	require.NoError(t, err)
	assert.Contains(t, string(content), `"thinkingLevel":"HIGH"`)
	run.exit(t, "0")
	require.NoError(t, <-done)
}
