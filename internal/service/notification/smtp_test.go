// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package notification

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/mailer"
	"github.com/dagucloud/dagu/v2/internal/connection"
	notificationmodel "github.com/dagucloud/dagu/v2/internal/notification"
)

// notificationSource hands out the notification connection, when set, and
// one token.
type notificationSource struct {
	conn *connection.Connection
}

func (s notificationSource) Connection(context.Context, string) (*connection.Connection, error) {
	if s.conn == nil {
		return nil, connection.ErrNotFound
	}
	return s.conn, nil
}

func (notificationSource) Token(context.Context, *connection.Connection, string, time.Duration) (string, time.Duration, error) {
	return "at-1", time.Hour, nil
}

func (notificationSource) Rejected(context.Context, *connection.Connection, string, string, time.Duration) (string, time.Duration, error) {
	return "at-2", time.Hour, nil
}

// SMTP settings that sign in through the notification connection send only
// when the connection exists and binds the SMTP host. Any other send never
// reaches the mailer.
func TestSendSMTPThroughConnection(t *testing.T) {
	t.Parallel()

	smtp := &notificationmodel.SMTPConfig{Host: "relay.example.com", Port: "587", Username: "ops@example.com", Connection: true}
	bound := &connection.Connection{Name: connection.NotificationName, Provider: connection.ProviderOAuth2, BoundHosts: []string{"relay.example.com"}}
	tests := []struct {
		name    string
		opts    []Option
		wantErr string
	}{
		{name: "Off", wantErr: `connection "notifications": connections are not enabled on this server`},
		{name: "Missing", opts: []Option{WithConnections(notificationSource{})}, wantErr: `connection "notifications": connection not found`},
		{
			name:    "Unbound",
			opts:    []Option{WithConnections(notificationSource{conn: &connection.Connection{Name: connection.NotificationName, Provider: connection.ProviderOAuth2, BoundHosts: []string{"smtp.example.com"}}})},
			wantErr: "SMTP server relay.example.com:587 is not one",
		},
		{name: "Bound", opts: []Option{WithConnections(notificationSource{conn: bound})}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sent := false
			err := New(nil, nil, tt.opts...).sendSMTP(context.Background(), smtp, func(*mailer.Client) error {
				sent = true
				return nil
			})
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				assert.False(t, sent)
				return
			}
			require.NoError(t, err)
			assert.True(t, sent)
		})
	}
}
