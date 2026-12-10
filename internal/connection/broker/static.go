// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package broker

import (
	"context"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

// StaticCredential returns the stored values of conn, a static mcp
// connection, with the resource saved with them. Like ModelKey, it is not
// part of Source, so no step and no worker reaches it.
//
// It hands out the values only while conn is connected: it fails with
// ErrReconnectRequired while conn is pending or needs a reconnect, and
// fails for a status it does not know, for a missing credential, and for
// a resource whose origin is not the record's. Any other connection fails.
func (b *Broker) StaticCredential(ctx context.Context, conn *connection.Connection) (connection.StaticCredential, error) {
	if conn == nil {
		return connection.StaticCredential{}, connection.ErrNotFound
	}
	if conn.Grant != connection.GrantStatic {
		return connection.StaticCredential{}, fmt.Errorf("connection %q is not a static mcp connection", conn.Name)
	}
	state, err := b.store.TokenState(ctx, conn)
	if err != nil {
		return connection.StaticCredential{}, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	switch state.Status {
	case connection.TokenStatusConnected:
	case connection.TokenStatusPending:
		return connection.StaticCredential{}, reconnectRequired(conn, "the connection was never connected")
	case connection.TokenStatusNeedsReconnect:
		return connection.StaticCredential{}, needsReconnect(conn, state.StatusReason)
	default:
		return connection.StaticCredential{}, fmt.Errorf("connection %q: unknown status %q", conn.Name, state.Status)
	}
	cred := state.StaticCredential
	switch {
	case cred == nil:
		return connection.StaticCredential{}, fmt.Errorf("connection %q has no stored credential", conn.Name)
	case cred.Origin() != conn.Resource:
		// A credential that a change wrote before its record fails until
		// the record follows.
		return connection.StaticCredential{}, fmt.Errorf("connection %q: the stored credential is for another host than %s", conn.Name, conn.Resource)
	}
	return *cred, nil
}
