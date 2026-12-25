// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd_test

import (
	"os"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The status leaves out the credentials that the repository URL carries, as
// its output may end up in a shared log.
//
//nolint:paralleltest // Captures the process-wide stdout.
func TestSyncStatusHidesRepositoryCredentials(t *testing.T) {
	th := test.SetupCommand(t)
	configFile, err := os.OpenFile(th.Config.Paths.ConfigFileUsed, os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = configFile.WriteString(`
git_sync:
  enabled: true
  repository: https://user:url-secret@example.com/acme/dags.git
  branch: main
  auth:
    token: unused
`)
	require.NoError(t, err)
	require.NoError(t, configFile.Close())

	out := captureStdout(t, func() {
		require.NoError(t, th.ExecuteCommand(cmd.Sync(), test.CmdTest{Args: []string{"sync", "status"}}))
	})

	assert.Contains(t, out, "https://example.com/acme/dags.git")
	assert.NotContains(t, out, "url-secret")
}
