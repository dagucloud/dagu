// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connect

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient/mcpprobe"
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

// staticUncheckedReason is the status reason of a static mcp connection
// from the write of its values to the end of their probe.
const staticUncheckedReason = "the server has not been probed with this credential yet"

// ErrStaticChanged reports a Test of a static mcp connection whose
// credential changed during the test, whose result then counts for
// nothing.
var ErrStaticChanged = errors.New("the credential changed while the server was tested; test again")

// errStaticSuperseded and errStaticRejected stop a probe whose
// credential a rotation replaced, or a concurrent probe saw rejected.
var (
	errStaticSuperseded = errors.New("the probed credential is no longer stored")
	errStaticRejected   = errors.New("the probed credential was rejected")
)

// staticState is the part of a static connection's token state that a
// credential write replaces.
type staticState struct {
	Credential   *connection.StaticCredential
	Status       connection.TokenStatus
	StatusReason string
}

// staticWrite is what a change of UpdateStatic wrote.
type staticWrite struct {
	updated, previous *connection.Connection
	// written is set when the change wrote credential, as generation.
	written    bool
	credential connection.StaticCredential
	generation int64
}

// UpdateStatic applies u to conn, a static mcp connection, and returns the
// record as stored after the change and the record it replaced. Under the
// connection's lock, the values and the resource are written together,
// encrypted in the token state, by one compare-and-swap that increases
// the generation and leaves the status pending. That write is the commit:
// the record then takes the resource's origin, and when that write fails
// the credential it followed is put back. A record that a stopped process
// left behind its credential is repaired by the next change, even one
// that changes nothing else.
//
// After a credential write, and after the lock is released, the server is
// probed with what the write stored, and the status set from the result
// (Spec 095 Connection Status), unless a later change replaced the
// credential first. A status that cannot be written fails the call, which
// then still returns the records of the committed change.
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
	write, err := e.writeStatic(ctx, conn, u)
	if err != nil {
		return nil, nil, err
	}
	if write.written {
		_, err := e.probeStatic(ctx, write.updated, write.credential, write.generation)
		// Another write decides the status of a credential it replaced or
		// rejected.
		if err != nil && !errors.Is(err, errStaticSuperseded) && !errors.Is(err, errStaticRejected) {
			// The credential is committed, so the records are returned too.
			return write.updated, write.previous, fmt.Errorf("connection %q: %w", conn.Name, err)
		}
	}
	return write.updated, write.previous, nil
}

// writeStatic writes the credential that u makes of conn's stored one and
// the record that follows it, under the connection's lock. The credential
// is not written when u leaves it as stored. A write that moves the status
// to pending is recorded once the record follows, still under the lock.
func (e *Engine) writeStatic(ctx context.Context, conn *connection.Connection, u StaticUpdate) (staticWrite, error) {
	lock, err := e.lock(ctx, conn.Key())
	if err != nil {
		return staticWrite{}, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	defer lock.Unlock()
	// Once the credential is written, the record follows it even when the
	// caller goes away.
	ctx = context.WithoutCancel(ctx)

	var replaced staticState
	var cred connection.StaticCredential
	stored, err := e.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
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
		// Until the new values connect, the rejection they follow stands.
		next.ReplacesRejected = next.ReplacesRejected || st.Status == connection.TokenStatusNeedsReconnect
		cred = next
		st.StaticCredential = &next
		st.Generation++
		st.Status, st.StatusReason = connection.TokenStatusPending, staticUncheckedReason
		return nil
	})
	var write staticWrite
	if err == nil {
		write = staticWrite{written: true, credential: cred, generation: stored.Generation}
	}
	if errors.Is(err, errUnchanged) {
		err = nil
	}
	if err != nil {
		return staticWrite{}, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	write.updated, write.previous, err = e.writeStaticRecord(ctx, conn, lock, connection.ResourceOrigin(cred.Resource))
	if err != nil {
		if write.written {
			err = errors.Join(err, e.restoreStatic(ctx, conn, lock, replaced))
		}
		return staticWrite{}, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	if write.written && replaced.Status != connection.TokenStatusPending {
		e.recordStatus(ctx, broker.StatusChange{
			Connection: conn.Key(), ConnectionID: conn.ID,
			ConnectionFrom: replaced.Status, ConnectionTo: connection.TokenStatusPending, Reason: staticUncheckedReason,
		})
	}
	return write, nil
}

// recordStatus passes change to the status recorder, if any. Callers hold
// the connection's lock, so changes are recorded in the order written.
func (e *Engine) recordStatus(ctx context.Context, change broker.StatusChange) {
	if e.onStatusChange != nil {
		e.onStatusChange(context.WithoutCancel(ctx), change)
	}
}

// RemoveIncompleteStatic deletes conn, a static mcp connection whose
// create failed before its credential was stored, under the lock that
// Remove takes, and only while it still holds no credential, so a
// concurrent change that stored one keeps it. It reports whether it
// deleted.
func (e *Engine) RemoveIncompleteStatic(ctx context.Context, conn *connection.Connection) (bool, error) {
	lock, err := e.lock(ctx, conn.Key())
	if err != nil {
		return false, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	defer lock.Unlock()
	ctx = context.WithoutCancel(ctx)
	st, err := e.store.TokenState(ctx, conn)
	if err != nil {
		return false, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	current, err := e.store.Get(ctx, conn.Key())
	if errors.Is(err, connection.ErrNotFound) || (err == nil && current.ID != conn.ID) || st.StaticCredential != nil {
		return false, nil
	}
	if err == nil {
		err = lock.Held()
	}
	if err == nil {
		err = e.store.Delete(ctx, conn.Key())
	}
	if err != nil {
		return false, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	return true, nil
}

// testStatic probes the server of conn, a static mcp connection, with
// the stored credential, and sets the status from the result. A
// connection whose credential was rejected sends nothing: only a rotation
// clears that status.
func (e *Engine) testStatic(ctx context.Context, conn *connection.Connection) ([]connection.Probe, error) {
	st, err := e.store.TokenState(ctx, conn)
	switch {
	case err != nil:
		return nil, fmt.Errorf("connection %q: %w", conn.Name, err)
	case st.StaticCredential == nil:
		return nil, fmt.Errorf("%w: connection %q holds no credential; remove it and add it again", ErrUnsupported, conn.Name)
	case st.Status == connection.TokenStatusNeedsReconnect:
		return nil, errStaticRotate(conn)
	}
	result, err := e.probeStatic(ctx, conn, *st.StaticCredential, st.Generation)
	switch {
	case errors.Is(err, errStaticRejected):
		return nil, errStaticRotate(conn)
	case errors.Is(err, errStaticSuperseded):
		return nil, fmt.Errorf("connection %q: %w", conn.Name, ErrStaticChanged)
	case err != nil:
		return nil, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	return []connection.Probe{{Error: result.Reason()}}, nil
}

func errStaticRotate(conn *connection.Connection) error {
	return fmt.Errorf("connection %q: %w: the server rejected the stored credential; rotate the credentials", conn.Name, broker.ErrReconnectRequired)
}

// probeStatic probes conn's server with cred, the credential of
// generation, and sets the status from the result. No lock is held over
// the network. Before each request the probe stops, with
// errStaticSuperseded or errStaticRejected, once generation is replaced
// or rejected; a request already under way may still carry cred, but
// only to the URL stored with it. The result is written only while
// generation is still stored, and fails with errStaticSuperseded
// otherwise.
func (e *Engine) probeStatic(ctx context.Context, conn *connection.Connection, cred connection.StaticCredential, generation int64) (mcpprobe.Result, error) {
	// The result counts even when the caller goes away; the probe has its
	// own deadline.
	ctx = context.WithoutCancel(ctx)
	current := func(ctx context.Context) error {
		st, err := e.store.TokenState(ctx, conn)
		switch {
		case err != nil:
			return fmt.Errorf("read the credential: %w", err)
		case st.Generation != generation:
			return errStaticSuperseded
		case st.Status == connection.TokenStatusNeedsReconnect:
			return errStaticRejected
		}
		return nil
	}
	result, err := e.staticProbe.Probe(ctx, cred, current)
	if err != nil {
		return result, err
	}
	return result, e.writeStaticStatus(ctx, conn, generation, result)
}

// writeStaticStatus sets the status that result gives conn while
// generation is stored, and records the change. It holds the
// connection's lock from the write to the record, so changes are recorded
// in the order they were written. A connect of a credential that follows
// a rejection is marked Restored, which reports the connection connected
// again; a first connect is audited only.
func (e *Engine) writeStaticStatus(ctx context.Context, conn *connection.Connection, generation int64, result mcpprobe.Result) error {
	lock, err := e.lock(ctx, conn.Key())
	if err != nil {
		return fmt.Errorf("write the status: %w", err)
	}
	defer lock.Unlock()
	wctx, cancel := writeContext(ctx)
	defer cancel()
	var change *broker.StatusChange
	_, err = e.store.UpdateTokenState(wctx, conn, func(st *connection.TokenState) error {
		change = nil
		if err := lock.Held(); err != nil {
			return err
		}
		if st.Generation != generation {
			return errStaticSuperseded
		}
		status, reason := nextStaticStatus(st.Status, st.StatusReason, result)
		if status == st.Status && reason == st.StatusReason {
			return errUnchanged
		}
		if status != st.Status {
			change = &broker.StatusChange{
				Connection: conn.Key(), ConnectionID: conn.ID,
				ConnectionFrom: st.Status, ConnectionTo: status, Reason: reason,
				CredentialRejected: status == connection.TokenStatusNeedsReconnect,
			}
			if cred := st.StaticCredential; status == connection.TokenStatusConnected && cred != nil && cred.ReplacesRejected {
				change.Restored = true
				connected := *cred
				connected.ReplacesRejected = false
				st.StaticCredential = &connected
			}
		}
		st.Status, st.StatusReason = status, reason
		return nil
	})
	switch {
	case errors.Is(err, errUnchanged):
		return nil
	case errors.Is(err, errStaticSuperseded):
		return err
	case err != nil:
		return fmt.Errorf("write the status: %w", err)
	}
	if change != nil {
		e.recordStatus(ctx, *change)
	}
	return nil
}

// nextStaticStatus returns the status and reason that result gives a
// static connection of status (Spec 095 Connection Status). A listing
// connects it. A 401 makes a connected one needs_reconnect. Another
// failure leaves a connected one as it is and gives a pending one its
// reason. Only a rotation, which sets pending, clears needs_reconnect.
func nextStaticStatus(status connection.TokenStatus, reason string, result mcpprobe.Result) (connection.TokenStatus, string) {
	switch {
	case status == connection.TokenStatusNeedsReconnect:
		return status, reason
	case result.Outcome == mcpprobe.OK:
		return connection.TokenStatusConnected, ""
	case status == connection.TokenStatusConnected && result.Outcome == mcpprobe.Rejected:
		return connection.TokenStatusNeedsReconnect, result.Reason()
	case status == connection.TokenStatusConnected:
		return status, reason
	}
	return connection.TokenStatusPending, result.Reason()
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
