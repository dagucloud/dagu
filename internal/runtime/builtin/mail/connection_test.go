// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mail

import (
	"context"
	"io"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

// fakeSource hands out at-1 until a token is reported, and at-2 after,
// recording each report.
type fakeSource struct {
	conn *connection.Connection

	mu       sync.Mutex
	rejected []string
}

func (s *fakeSource) Connection(context.Context, string) (*connection.Connection, error) {
	return s.conn, nil
}

func (s *fakeSource) Account(context.Context, *connection.Connection) (string, error) {
	return "", nil
}

func (s *fakeSource) Token(context.Context, *connection.Connection, string, time.Duration) (string, time.Duration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.rejected) > 0 {
		return "at-2", time.Hour, nil
	}
	return "at-1", time.Hour, nil
}

func (s *fakeSource) Rejected(_ context.Context, _ *connection.Connection, _, token string, _ time.Duration) (string, time.Duration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rejected = append(s.rejected, token)
	return "at-2", time.Hour, nil
}

func (s *fakeSource) reports() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.rejected)
}

// connectionContext runs a DAG whose account support@example.com and smtp
// sign in through the connection of source.
func connectionContext(source *fakeSource) context.Context {
	return runtime.NewContext(context.Background(), &ir.DAG{
		MailAccounts: ir.MailAccounts{"support@example.com": {
			Provider:   ir.MailProviderIMAP,
			IMAP:       &ir.MailServer{Host: "imap.example.com", Port: "993", Security: ir.MailSecurityTLS},
			SMTP:       &ir.MailServer{Host: "smtp.example.com", Port: "465", Security: ir.MailSecurityTLS},
			Username:   "support@example.com",
			Connection: "work",
		}},
		SMTP: &ir.SMTPConfig{Host: "relay.example.com", Port: "587", Username: "ops@example.com", Connection: "work"},
	}, "", "", runtime.WithConnections(source))
}

// The token is sent only to a server on the connection's bound hosts, so a
// step against any other server fails before it connects.
func TestConnectionUnboundServer(t *testing.T) {
	t.Parallel()
	source := &fakeSource{conn: &connection.Connection{
		Name: "work", Provider: connection.ProviderOAuth2, BoundHosts: []string{"smtp.example.com"},
	}}
	ctx := connectionContext(source)

	exec, err := newMail(ctx, operationStep(opSearch, map[string]any{"mailbox": "support@example.com"}))
	require.NoError(t, err)
	exec.SetStdout(io.Discard)
	err = exec.Run(ctx)
	require.ErrorContains(t, err, `mail account "support@example.com": connection "work": the token is sent only to the connection's bound hosts, and IMAP server imap.example.com:993 is not one`)

	_, err = newMail(ctx, sendStep(map[string]any{"mailbox": "support@example.com", "to": "team@example.com"}))
	require.NoError(t, err, "smtp.example.com is bound")

	// Without a mailbox, mail.send uses the DAG's smtp.
	_, err = newMail(ctx, sendStep(map[string]any{"to": "team@example.com"}))
	require.ErrorContains(t, err, `smtp: connection "work": the token is sent only to the connection's bound hosts, and SMTP server relay.example.com:587 is not one`)
	assert.Empty(t, source.reports())
}

// An mcp connection's token is for its MCP server, so a mail account or
// smtp that names one fails, naming the field and the consumer that takes
// it.
func TestConnectionMCP(t *testing.T) {
	t.Parallel()
	source := &fakeSource{conn: &connection.Connection{
		Name: "work", Provider: connection.ProviderMCP, BoundHosts: []string{"imap.example.com", "smtp.example.com", "relay.example.com"},
	}}
	ctx := connectionContext(source)
	tests := []struct {
		name    string
		step    ir.Step
		wantErr string
	}{
		{
			name:    "MailAccount",
			step:    operationStep(opSearch, map[string]any{"mailbox": "support@example.com"}),
			wantErr: `mail account "support@example.com": connection "work": mail cannot use an mcp connection; its token is only for its MCP server, which mcp.call calls`,
		},
		{
			name:    "SMTP",
			step:    sendStep(map[string]any{"to": "team@example.com"}),
			wantErr: `smtp: connection "work": mail cannot use an mcp connection; its token is only for its MCP server, which mcp.call calls`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			exec, err := newMail(ctx, tt.step)
			if err == nil {
				exec.SetStdout(io.Discard)
				err = exec.Run(ctx)
			}
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// A step on an account, or a send through the DAG's smtp, names its
// connection, so the run records it and masks the token from the step's
// start. A mailbox known only at run time names none.
func TestStepConnection(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{
		MailAccounts: ir.MailAccounts{
			"support@example.com": {Connection: "work"},
			"billing@example.com": {Password: "p"},
		},
		SMTP: &ir.SMTPConfig{Host: "relay.example.com", Connection: "relay"},
	}
	assert.Equal(t, "work", stepConnection(dag, sendStep(map[string]any{"mailbox": "Support@Example.com"})))
	assert.Empty(t, stepConnection(dag, sendStep(map[string]any{"mailbox": "billing@example.com"})))
	assert.Empty(t, stepConnection(dag, sendStep(map[string]any{"mailbox": "${MAILBOX}"})))
	assert.Equal(t, "relay", stepConnection(dag, sendStep(map[string]any{"to": "team@example.com"})))
	assert.Empty(t, stepConnection(&ir.DAG{}, sendStep(map[string]any{"to": "team@example.com"})))
}
