// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package broker

import (
	"context"
	"errors"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

// staticRejectedReason is the status reason of a static mcp connection
// whose server answered 401 to its values, as the connect engine's probe
// writes it.
const staticRejectedReason = "the server rejected the credential (401)"

// staticUnreadableReason is the fixed reason of a static mcp connection
// whose credential is missing or cannot be read, which the API shows as
// broken.
const staticUnreadableReason = "the stored credential cannot be read; remove the connection and add it again"

// ErrStaticReplaced reports a rejection of a static credential that a
// rotation, or a replacement of the connection, has replaced since.
var ErrStaticReplaced = errors.New("the rejected credential is no longer stored")

// StaticKey is what the requests of a static mcp connection carry.
type StaticKey struct {
	// Credential holds the values and the full resource saved with them.
	Credential connection.StaticCredential
	// Generation names the stored credential, for StaticRejected.
	Generation int64
}

// StaticCredential returns the stored credential of conn, a static mcp
// connection, with its generation. Like ModelKey, it is not part of
// Source, so no step and no worker reaches it.
//
// It hands out the credential only while conn is connected: it fails with
// ErrReconnectRequired while conn is pending or needs a reconnect, or its
// credential is missing or cannot be read, and fails for a status it does
// not know. Any other connection fails.
func (b *Broker) StaticCredential(ctx context.Context, conn *connection.Connection) (StaticKey, error) {
	if err := staticConnection(conn); err != nil {
		return StaticKey{}, err
	}
	state, err := b.store.TokenState(ctx, conn)
	if errors.Is(err, connection.ErrCorrupt) {
		return StaticKey{}, reconnectRequired(conn, staticUnreadableReason)
	}
	if err != nil {
		return StaticKey{}, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	switch state.Status {
	case connection.TokenStatusConnected:
	case connection.TokenStatusPending:
		return StaticKey{}, reconnectRequired(conn, "the connection was never connected")
	case connection.TokenStatusNeedsReconnect:
		return StaticKey{}, needsReconnect(conn, state.StatusReason)
	default:
		return StaticKey{}, fmt.Errorf("connection %q: unknown status %q", conn.Name, state.Status)
	}
	if state.StaticCredential == nil {
		return StaticKey{}, reconnectRequired(conn, staticUnreadableReason)
	}
	return StaticKey{Credential: *state.StaticCredential, Generation: state.Generation}, nil
}

// StaticRejected reports that the server of conn, a static mcp connection,
// answered 401 to the credential that StaticCredential returned with
// generation. It makes a connected conn needs_reconnect, once, and only
// while generation is still stored: a rejection from before a rotation
// changes nothing and fails with ErrStaticReplaced (Spec 095 Connection
// Status). It writes and reports the
// change under the connection's lock, which the connect engine's status
// writes take too, so changes are reported in the order written. Like
// StaticCredential, it is not part of Source.
func (b *Broker) StaticRejected(ctx context.Context, conn *connection.Connection, generation int64) error {
	if err := staticConnection(conn); err != nil {
		return err
	}
	lock, err := b.lock(ctx, conn.Key())
	if err != nil {
		return fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	defer lock.Unlock()
	ctx = context.WithoutCancel(ctx)
	var from connection.TokenStatus
	_, err = b.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		if err := lock.Held(); err != nil {
			return err
		}
		if st.Generation != generation {
			return errStaleKey
		}
		// A pending credential waits for its probe, and a rejected one
		// stays rejected.
		if st.Status != connection.TokenStatusConnected {
			return errNoChange
		}
		from = st.Status
		st.Status = connection.TokenStatusNeedsReconnect
		st.StatusReason = staticRejectedReason
		return nil
	})
	switch {
	case errors.Is(err, errStaleKey), errors.Is(err, connection.ErrNotFound):
		return fmt.Errorf("connection %q: %w", conn.Name, ErrStaticReplaced)
	case errors.Is(err, errNoChange):
		return nil
	case err != nil:
		return fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	if b.onStatusChange != nil {
		change := newStatusChange(conn, staticRejectedReason)
		change.ConnectionFrom, change.ConnectionTo = from, connection.TokenStatusNeedsReconnect
		change.CredentialRejected = true
		b.onStatusChange(ctx, *change)
	}
	return nil
}

// lock takes the lock of key, waiting while another holder has it.
func (b *Broker) lock(ctx context.Context, key connection.Key) (connection.Lock, error) {
	for {
		lock, err := b.locks.TryLock(context.WithoutCancel(ctx), key)
		if !errors.Is(err, connection.ErrLocked) {
			return lock, err
		}
		if err := b.locks.WaitUnlocked(ctx, key); err != nil {
			return nil, err
		}
	}
}

// staticConnection reports why conn is not a static mcp connection.
func staticConnection(conn *connection.Connection) error {
	switch {
	case conn == nil:
		return connection.ErrNotFound
	case conn.Grant != connection.GrantStatic:
		return fmt.Errorf("connection %q is not a static mcp connection", conn.Name)
	}
	return nil
}
