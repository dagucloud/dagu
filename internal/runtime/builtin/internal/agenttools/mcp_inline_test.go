// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

// A CLI step fails at start when an inline entry takes a value from any
// secret of the step, one the DAG does not declare included, or from a
// variable set to a secret, before a server is dialed. A variable that is
// no secret, and a secret on a step without a CLI, are accepted.
func TestInlineCLISecret(t *testing.T) {
	t.Parallel()
	ctx := runctx.NewContext(context.Background(), &ir.DAG{Name: "review"}, "run-1", "/tmp/log",
		runctx.WithSecrets([]string{"PROFILE_KEY=k1"}), runctx.WithEnvVars("REGION=eu", "TOKEN=k1"))
	ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, ir.Step{Name: "ask"}))
	// TOKEN holds the secret's value, as a variable set to ${PROFILE_KEY} does.
	entry := func(header string) ir.MCPServer {
		return ir.MCPServer{Name: "docs", URL: "http://127.0.0.1:1/mcp", Headers: map[string]string{"authorization": header}}
	}

	_, err := newInlineAttempt(nil, true).open(ctx, entry("Bearer ${PROFILE_KEY}"))
	require.ErrorContains(t, err, `inline entry "docs": an inline entry of mcp_servers on a CLI step cannot use a secret`)
	_, err = newInlineAttempt(nil, true).open(ctx, entry("Bearer ${TOKEN}"))
	require.ErrorContains(t, err, "cannot use a secret")
	_, err = newInlineAttempt(nil, true).open(ctx, entry("Region ${REGION}"))
	require.NoError(t, err)
	_, err = newInlineAttempt(nil, false).open(ctx, entry("Bearer ${PROFILE_KEY}"))
	require.NoError(t, err)
}
