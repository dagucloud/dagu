// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mail

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/mailer"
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

// connectionContext runs a DAG whose account support@example.com signs in
// through the connection of source.
func connectionContext(source *fakeSource) context.Context {
	return runtime.NewContext(context.Background(), &ir.DAG{
		MailAccounts: ir.MailAccounts{"support@example.com": {
			Provider:   ir.MailProviderIMAP,
			IMAP:       &ir.MailServer{Host: "imap.example.com", Port: "993", Security: ir.MailSecurityTLS},
			SMTP:       &ir.MailServer{Host: "smtp.example.com", Port: "465", Security: ir.MailSecurityTLS},
			Username:   "support@example.com",
			Connection: "work",
		}},
	}, "", "", runtime.WithConnections(source))
}

// A sign-in whose token the server rejects reports that token once and
// signs in again with the token the source returns; a second rejection, or
// any other failure, is the step's error, which shows no token even when
// the server echoes it.
func TestConnectionSignIn(t *testing.T) {
	t.Parallel()
	errDown := errors.New("connection refused")
	tests := []struct {
		name        string
		failures    map[string]error
		wantTokens  []string
		wantReports []string
		wantErr     error
	}{
		{name: "Accepted", wantTokens: []string{"at-1"}},
		{
			name:        "Refreshed",
			failures:    map[string]error{"at-1": mailer.ErrTokenRejected},
			wantTokens:  []string{"at-1", "at-2"},
			wantReports: []string{"at-1"},
		},
		{
			name:        "RejectedAgain",
			failures:    map[string]error{"at-1": mailer.ErrTokenRejected, "at-2": mailer.ErrTokenRejected},
			wantTokens:  []string{"at-1", "at-2"},
			wantReports: []string{"at-1"},
			wantErr:     mailer.ErrTokenRejected,
		},
		{name: "OtherFailure", failures: map[string]error{"at-1": errDown}, wantTokens: []string{"at-1"}, wantErr: errDown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			source := &fakeSource{conn: &connection.Connection{Name: "work", Provider: connection.ProviderOAuth2}}
			ctx := connectionContext(source)
			auth, err := newConnectionToken(ctx, "work")
			require.NoError(t, err)
			var masked []string
			auth.setMask(func(values ...string) { masked = append(masked, values...) })

			var sent []string
			err = auth.do(ctx, func() error {
				token, err := auth.token(ctx)
				require.NoError(t, err)
				sent = append(sent, token.AccessToken)
				if failure := tt.failures[token.AccessToken]; failure != nil {
					return fmt.Errorf("authentication failed for %s: %w", token.AccessToken, failure)
				}
				return nil
			})
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				assert.Equal(t, "authentication failed for ***: "+tt.wantErr.Error(), err.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.wantTokens, sent)
			assert.Equal(t, tt.wantReports, source.reports())
			assert.Equal(t, tt.wantTokens, masked)
		})
	}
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
	assert.Empty(t, source.reports())
}

// A step on an account names its connection, so the run records it and
// masks the token from the step's start. A mailbox known only at run time
// names none.
func TestStepConnection(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{MailAccounts: ir.MailAccounts{
		"support@example.com": {Connection: "work"},
		"billing@example.com": {Password: "p"},
	}}
	assert.Equal(t, "work", stepConnection(dag, sendStep(map[string]any{"mailbox": "Support@Example.com"})))
	assert.Empty(t, stepConnection(dag, sendStep(map[string]any{"mailbox": "billing@example.com"})))
	assert.Empty(t, stepConnection(dag, sendStep(map[string]any{"mailbox": "${MAILBOX}"})))
	assert.Empty(t, stepConnection(dag, sendStep(map[string]any{"to": "team@example.com"})))
}
