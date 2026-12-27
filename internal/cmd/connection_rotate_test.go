// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	api "github.com/dagucloud/dagu/v2/api/v1"
)

// rotate sends only the new key read from stdin, and prints the status
// and when the key was set, never the key.
func TestConnectionRotate(t *testing.T) {
	t.Parallel()
	const newKey = "sk-ant-rotated-key"
	rejected := testModelConnection()
	rejected.Status = api.ConnectionStatusNeedsReconnect
	rotated := testModelConnection()
	rotatedAt := testKeyUpdatedAt.Add(time.Hour)
	rotated.KeyUpdatedAt = &rotatedAt
	fake, client := newFakeConnectionAPI(t, map[string]any{
		"GET /connections/anthropic-main":   rejected,
		"PATCH /connections/anthropic-main": rotated,
	})
	c, out := testConnectionCLI(client, strings.NewReader(newKey+"\n"), nil)

	require.NoError(t, c.rotate(context.Background(), "anthropic-main", true), out.String())

	assert.Contains(t, fake.sent(), "PATCH /connections/anthropic-main?namespace=ops&project=ops")
	var body map[string]any
	fake.body(t, "PATCH /connections/anthropic-main", &body)
	assert.Equal(t, map[string]any{"key": newKey}, body)
	printed := out.String()
	assert.Contains(t, printed, "Replaced the key of connection anthropic-main.\n")
	assert.Regexp(t, `Status:\s+connected\n`, printed)
	assert.Regexp(t, `Key:\s+set at `+regexp.QuoteMeta(formatConnectionTime(&rotatedAt))+`\n`, printed)
	assert.NotContains(t, printed, newKey)
}

// rotate refuses a connection that takes no key before it reads one, and
// reconnect on a model connection names rotate. A key read fails the
// test.
func TestConnectionRotateRefusals(t *testing.T) {
	t.Parallel()
	local := testModelConnection()
	local.Grant = api.ConnectionGrantNone
	tests := []struct {
		name    string
		conn    api.Connection
		run     func(*connectionCLI) error
		wantErr string
	}{
		{
			name:    "Google",
			conn:    testConnection(api.ConnectionStatusConnected, "ops@example.com"),
			run:     func(c *connectionCLI) error { return c.rotate(context.Background(), "work", true) },
			wantErr: "connection work is a google connection, which holds no API key; sign its account in again with 'dagu connection reconnect work --namespace ops'",
		},
		{
			name:    "NoKey",
			conn:    local,
			run:     func(c *connectionCLI) error { return c.rotate(context.Background(), "anthropic-main", true) },
			wantErr: "connection anthropic-main holds no key, for a local model",
		},
		{
			name:    "Reconnect",
			conn:    testModelConnection(),
			run:     func(c *connectionCLI) error { return c.reconnect(context.Background(), "anthropic-main", true) },
			wantErr: "replace its key with 'dagu connection rotate anthropic-main --namespace ops'",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake, client := newFakeConnectionAPI(t, map[string]any{"GET /connections/" + tt.conn.Name: tt.conn})
			c, _ := testConnectionCLI(client, strings.NewReader(testModelKey+"\n"), nil)
			c.term.readSecret = func(context.Context) (string, error) {
				t.Error("read a key for a connection that takes none")
				return "", errors.New("unexpected read")
			}

			require.ErrorContains(t, tt.run(c), tt.wantErr)
			assert.Equal(t, []string{"GET /connections/" + tt.conn.Name + "?namespace=ops&project=ops"}, fake.sent())
		})
	}
}
