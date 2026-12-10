// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package notification

import (
	"context"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/cmn/mailer"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/mailauth"
	notificationmodel "github.com/dagucloud/dagu/v2/internal/notification"
)

// WithConnections sets where the service gets the notification connection
// and its tokens, for SMTP settings that sign in through it.
func WithConnections(conns broker.Connections) Option {
	return func(s *Service) {
		s.connections = conns
	}
}

// sendSMTP calls send with a mailer for smtp. When smtp signs in through
// the notification connection, the mailer carries its token, and send runs
// once more after the server rejects a token that is still the stored one.
func (s *Service) sendSMTP(ctx context.Context, smtp *notificationmodel.SMTPConfig, send func(*mailer.Client) error) error {
	cfg, err := mailer.BuildConfig(smtp.Host, smtp.Port, smtp.Username, smtp.Password, smtp.OAuth)
	if err != nil {
		return fmt.Errorf("invalid SMTP configuration: %w", err)
	}
	if !smtp.Connection {
		return send(mailer.New(cfg))
	}
	if s.connections == nil {
		return fmt.Errorf("connection %q: connections are not enabled on this server", connection.NotificationName)
	}
	auth, err := mailauth.Resolve(ctx, s.connections, connection.NotificationName)
	if err != nil {
		return err
	}
	if cfg, err = auth.SignSMTP(cfg); err != nil {
		return err
	}
	client := mailer.New(cfg)
	return auth.Do(ctx, func() error { return send(client) })
}
