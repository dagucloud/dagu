// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// claudeWatch returns the Watch of claude, whose stream these tests write.
func claudeWatch(t *testing.T) func(line []byte) (map[string]bool, bool) {
	t.Helper()
	cli, ok := agentcli.Lookup("claude")
	require.True(t, ok)
	return cli.Agent.Watch
}

// serversUnreached needs each server that it watches to be connected in the
// first report of the MCP servers of the CLI, and a later report changes
// nothing.
func TestServersUnreached(t *testing.T) {
	t.Parallel()
	text := `{"type":"system","subtype":"init","mcp_servers":[{"name":"dagu","status":"connected"},{"name":"dagu_gateway","status":"failed"}]}` + "\n" +
		`{"type":"system","subtype":"init","mcp_servers":[{"name":"dagu","status":"failed"},{"name":"dagu_gateway","status":"connected"}]}` + "\n"
	spool := filepath.Join(t.TempDir(), "stdout")
	require.NoError(t, os.WriteFile(spool, []byte(text), 0o600))
	assert.False(t, serversUnreached(spool, nil, []string{"dagu"}, claudeWatch(t)))
	assert.True(t, serversUnreached(spool, nil, []string{"dagu", "dagu_gateway"}, claudeWatch(t)))
}

// serversUnreached gives no verdict for a CLI that exits before it reports
// its MCP servers, or whose stream has no such report in its first
// maxInitWatchBytes.
func TestBridgeUnreachedNoInit(t *testing.T) {
	t.Parallel()
	exited := make(chan struct{})
	close(exited)
	for name, text := range map[string]string{
		"exited":     `{"type":"result","subtype":"success","is_error":false}` + "\n",
		"over limit": strings.Repeat("x", maxInitWatchBytes) + "\n" + `{"type":"system","subtype":"init","mcp_servers":[]}` + "\n",
	} {
		spool := filepath.Join(t.TempDir(), "stdout")
		require.NoError(t, os.WriteFile(spool, []byte(text), 0o600))
		assert.False(t, serversUnreached(spool, exited, []string{"dagu"}, claudeWatch(t)), name)
	}
}
