// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package broker

import (
	"context"
	"errors"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

// WithStaticCredential runs fn with the stored values of conn, a static mcp
// connection, and the resource saved with them, while it holds conn's
// lock. Every credential write holds that lock too, so fn sends no value
// that a write replaces meanwhile; held fails once the lock may have
// passed to another holder. Like ModelKey, it is not part of Source, so no
// step and no worker reaches it.
//
// It does not wait for the lock: while a write or a listing of the
// connect engine holds it, it fails at once, so a caller that holds a
// catalog lock never waits on a holder that waits for that catalog lock.
// It lends the values only while conn is connected: it fails with
// ErrReconnectRequired while conn is pending or needs a reconnect, and
// fails for a status it does not know, for a missing credential, and for
// a resource whose origin is not the record's.
func (b *Broker) WithStaticCredential(ctx context.Context, conn *connection.Connection, fn func(cred connection.StaticCredential, held func() error) error) error {
	if conn == nil {
		return connection.ErrNotFound
	}
	if conn.Grant != connection.GrantStatic {
		return fmt.Errorf("connection %q is not a static mcp connection", conn.Name)
	}
	lock, err := b.locks.TryLock(context.WithoutCancel(ctx), conn.Key())
	if errors.Is(err, connection.ErrLocked) {
		return fmt.Errorf("connection %q is being changed or tested; read its tools again shortly", conn.Name)
	}
	if err != nil {
		return fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	defer lock.Unlock()
	cred, err := b.storedStatic(ctx, conn)
	if err != nil {
		return err
	}
	return fn(cred, lock.Held)
}

// storedStatic returns conn's stored credential while conn is connected.
func (b *Broker) storedStatic(ctx context.Context, conn *connection.Connection) (connection.StaticCredential, error) {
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
		// A move that stopped before its record followed fails until the
		// connect engine repairs the record, as a Test does.
		return connection.StaticCredential{}, fmt.Errorf("connection %q: the stored credential is for another host than %s; test the connection to repair it", conn.Name, conn.Resource)
	}
	return *cred, nil
}
