// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connect

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

// StaticUpdate is a change of a static mcp connection. A zero field keeps
// what is stored.
type StaticUpdate struct {
	// Resource replaces the URL of the MCP server, in the canonical form
	// of connection.CanonicalStaticResource.
	Resource string
	// Values replace the stored token and headers as a whole.
	Values *connection.StaticValues
}

// StaticPendingReason is the status reason of every static mcp
// connection: this version stores its credential and never contacts its
// server, so it stays pending.
const StaticPendingReason = "this version stores the credential and does not contact the server yet"

// staticState is the part of a static connection's token state that a
// credential write replaces.
type staticState struct {
	Credential   *connection.StaticCredential
	Status       connection.TokenStatus
	StatusReason string
}

// UpdateStatic applies u to conn, a static mcp connection, and returns the
// record as stored after the change and the record it replaced. It sends
// nothing to the server. Under the connection's lock, the values and the
// resource are written together, encrypted in the token state, by one
// compare-and-swap that increases the generation and leaves the status
// pending with StaticPendingReason. That write is the commit: the record
// then takes the resource's origin, and when that write fails the
// credential it followed is put back. A record that a stopped process left
// behind its credential is repaired by the next change, even one that
// changes nothing else.
//
// It fails with connection.ErrInvalid, writing nothing, when the values or
// the record would be invalid, or when u changes the resource of a
// connection that holds values without giving the values again, so no one
// can point stored values at a URL of their choosing. Other connections
// fail with ErrUnsupported.
func (e *Engine) UpdateStatic(ctx context.Context, conn *connection.Connection, u StaticUpdate) (updated, previous *connection.Connection, err error) {
	if conn.Grant != connection.GrantStatic {
		return nil, nil, fmt.Errorf("%w: connection %q holds no static credential", ErrUnsupported, conn.Name)
	}
	next := *conn
	if u.Resource != "" {
		canonical, err := connection.CanonicalStaticResource(u.Resource)
		if err != nil {
			return nil, nil, err
		}
		u.Resource = canonical
		next.Resource = connection.ResourceOrigin(canonical)
	}
	if u.Values != nil {
		headers, err := connection.ValidateStaticValues(*u.Values)
		if err != nil {
			return nil, nil, err
		}
		u.Values = &connection.StaticValues{Token: u.Values.Token, Headers: headers}
	}
	// The record is checked before the credential is written, so a change
	// that the record refuses changes neither.
	if err := next.Validate(); err != nil {
		return nil, nil, err
	}
	lock, err := e.lock(ctx, conn.Key())
	if err != nil {
		return nil, nil, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	defer lock.Unlock()
	// Once the credential is written, the record follows it even when the
	// caller goes away.
	ctx = context.WithoutCancel(ctx)

	var replaced staticState
	var cred connection.StaticCredential
	_, err = e.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		if err := lock.Held(); err != nil {
			return err
		}
		next, err := nextStaticCredential(st.StaticCredential, u, e.now())
		if err != nil {
			return err
		}
		// The record follows the credential that this write leaves stored,
		// not the caller's copy, which a concurrent change may have moved.
		cred = next
		if u.Values == nil && st.StaticCredential != nil && next.Resource == st.StaticCredential.Resource {
			return errUnchanged
		}
		replaced = staticState{Credential: st.StaticCredential, Status: st.Status, StatusReason: st.StatusReason}
		st.StaticCredential = &next
		st.Generation++
		st.Status, st.StatusReason = connection.TokenStatusPending, StaticPendingReason
		return nil
	})
	written := err == nil
	if errors.Is(err, errUnchanged) {
		err = nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	updated, previous, err = e.writeStaticRecord(ctx, conn, lock, connection.ResourceOrigin(cred.Resource))
	if err != nil {
		if written {
			err = errors.Join(err, e.restoreStatic(ctx, conn, lock, replaced))
		}
		return nil, nil, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	return updated, previous, nil
}

// nextStaticCredential returns the credential that u makes of stored.
func nextStaticCredential(stored *connection.StaticCredential, u StaticUpdate, now time.Time) (connection.StaticCredential, error) {
	var next connection.StaticCredential
	if stored != nil {
		next = *stored
	}
	if u.Resource != "" && u.Resource != next.Resource {
		if u.Values == nil && stored.HasValues() {
			return next, fmt.Errorf("%w: a new resource needs the credential again in the same request", connection.ErrInvalid)
		}
		next.Resource = u.Resource
	}
	if u.Values != nil {
		next.Token, next.Headers, next.UpdatedAt = u.Values.Token, u.Values.Headers, now
	}
	if next.Resource == "" {
		return next, fmt.Errorf("%w: a static mcp connection needs resource", connection.ErrInvalid)
	}
	return next, nil
}

// writeStaticRecord sets conn's record's resource to origin and returns
// the record as stored and the one it replaced. A record that already has
// origin is not written.
func (e *Engine) writeStaticRecord(ctx context.Context, conn *connection.Connection, lock connection.Lock, origin string) (updated, previous *connection.Connection, err error) {
	var unchanged *connection.Connection
	updated, err = e.store.Update(ctx, conn.Key(), func(c *connection.Connection) error {
		// A holder that lost the lock may race the next one's write.
		if err := lock.Held(); err != nil {
			return err
		}
		if c.ID != conn.ID {
			return connection.ErrNotFound
		}
		before := *c
		previous = &before
		if c.Resource == origin {
			unchanged = &before
			return errUnchanged
		}
		c.Resource = origin
		return nil
	})
	if errors.Is(err, errUnchanged) {
		return unchanged, previous, nil
	}
	return updated, previous, err
}

// restoreStatic puts back what a credential write replaced, after the
// record write that follows it failed, with a new generation.
func (e *Engine) restoreStatic(ctx context.Context, conn *connection.Connection, lock connection.Lock, replaced staticState) error {
	_, err := e.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		if err := lock.Held(); err != nil {
			return err
		}
		st.StaticCredential = replaced.Credential
		st.Status, st.StatusReason = replaced.Status, replaced.StatusReason
		st.Generation++
		return nil
	})
	if err != nil {
		return fmt.Errorf("restore the credential: %w", err)
	}
	return nil
}
