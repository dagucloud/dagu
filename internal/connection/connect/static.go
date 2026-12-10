// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connect

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient"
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

// ErrStatusNotSaved reports that a static connection's credential was
// saved, but the status that its probe earned was not. The stored status
// is then pending, with unprobedReason, or the probe's failure.
var ErrStatusNotSaved = errors.New("the credential was saved, but its status was not")

// unprobedReason is the status reason of a static connection whose stored
// credential no probe has tried yet.
const unprobedReason = "the server was not probed with this credential yet"

// staticState is the part of a static connection's token state that a
// credential write replaces.
type staticState struct {
	Credential   *connection.StaticCredential
	Status       connection.TokenStatus
	StatusReason string
}

// UpdateStatic applies u to conn, a static mcp connection, and returns the
// record as stored after the change and the record it replaced. It holds
// the connection's lock throughout, so no probe sends a value that the
// change replaces. The values and the resource are written together,
// encrypted in the token state, by one compare-and-swap that increases the
// generation and sets pending. That write is the commit: the record then
// takes the resource's origin, and when that write fails the credential
// and status it replaced are put back. A record that a stopped process
// left behind its credential is repaired by the next change, even one
// that changes nothing else, and by a Test.
//
// After a write, it probes the server with the credential it wrote, as
// Spec 095 "Connection Status" states: a probe that lists the tools sets
// connected, and a failed one leaves pending with the failure in Dagu's
// words. Nothing the server returns is kept. A failed status write leaves
// pending with unprobedReason and returns the record with an error that
// wraps ErrStatusNotSaved: the credential is saved.
//
// It fails with connection.ErrInvalid, writing nothing, when the values or
// the record would be invalid, or when u changes the resource of a
// connection that holds values without giving the values again, so no one
// sends stored values to a URL of their choosing. Other connections fail
// with ErrUnsupported.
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
	// Once the credential is written, the record and the status follow it
	// even when the caller goes away.
	ctx = context.WithoutCancel(ctx)
	w, err := e.writeStatic(ctx, conn, lock, u)
	if err != nil {
		return nil, nil, err
	}
	if w.written {
		if _, statusErr := e.probeStatic(ctx, w.updated, lock, w.cred, w.generation, w.replaced); statusErr != nil {
			return w.updated, w.previous, statusErr
		}
	}
	return w.updated, w.previous, nil
}

// staticWrite is the outcome of writeStatic.
type staticWrite struct {
	// cred is the credential that the write left stored, and generation
	// its generation when written is set.
	cred       connection.StaticCredential
	generation int64
	written    bool
	// replaced is the status that the write replaced.
	replaced connection.TokenStatus
	// updated and previous are the record as stored after the write and
	// the record it replaced.
	updated, previous *connection.Connection
}

// writeStatic writes the credential that u makes of conn's stored one,
// with the status pending, then sets the record's resource to that
// credential's origin, while lock is held. Its written is false when u
// leaves the credential as stored.
func (e *Engine) writeStatic(ctx context.Context, conn *connection.Connection, lock connection.Lock, u StaticUpdate) (staticWrite, error) {
	var w staticWrite
	var replaced staticState
	_, err := e.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		if err := lock.Held(); err != nil {
			return err
		}
		next, err := nextStaticCredential(st.StaticCredential, u, e.now())
		if err != nil {
			return err
		}
		// The record follows the credential that this write leaves stored,
		// not the caller's copy, which a concurrent change may have moved.
		w.cred = next
		if u.Values == nil && st.StaticCredential != nil && next.Resource == st.StaticCredential.Resource {
			return errUnchanged
		}
		replaced = staticState{Credential: st.StaticCredential, Status: st.Status, StatusReason: st.StatusReason}
		st.StaticCredential = &next
		st.Generation++
		// Until its probe succeeds, no stored status vouches for the new
		// credential, also when a later status write fails.
		st.Status, st.StatusReason = connection.TokenStatusPending, unprobedReason
		w.generation, w.replaced = st.Generation, replaced.Status
		return nil
	})
	w.written = err == nil
	if errors.Is(err, errUnchanged) {
		err = nil
	}
	if err != nil {
		return staticWrite{}, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	w.updated, w.previous, err = e.writeStaticRecord(ctx, conn, lock, connection.ResourceOrigin(w.cred.Resource))
	if err != nil {
		if w.written {
			err = errors.Join(err, e.restoreStatic(ctx, conn, lock, replaced))
		}
		return staticWrite{}, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	return w, nil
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
// record write that follows it failed. The generation increases again, so
// a rejection of the credential that was briefly stored does not match.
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

// testStatic probes the MCP server of conn, a static mcp connection, with
// its stored values, holding the connection's lock so that no change replaces
// them meanwhile, and settles its status as a Test does: a probe sets a
// pending connection connected. It first repairs a record that a stopped
// change left behind its credential. A connection in needs_reconnect
// sends nothing, since only a rotation clears that status, and one whose
// create stopped before its credential was written has nothing to send.
func (e *Engine) testStatic(ctx context.Context, conn *connection.Connection) ([]connection.Probe, error) {
	lock, err := e.lock(ctx, conn.Key())
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	defer lock.Unlock()
	state, err := e.store.TokenState(ctx, conn)
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	switch state.Status {
	case connection.TokenStatusPending, connection.TokenStatusConnected:
	case connection.TokenStatusNeedsReconnect:
		return nil, fmt.Errorf("%w: connection %q: %s; rotate its credentials", broker.ErrReconnectRequired, conn.Name, state.StatusReason)
	default:
		return nil, fmt.Errorf("connection %q: unknown status %q", conn.Name, state.Status)
	}
	cred := state.StaticCredential
	if cred == nil {
		return nil, fmt.Errorf("connection %q has no stored credential: its create did not finish; remove it and add it again", conn.Name)
	}
	// The caller's copy of the record may predate changes that ran before
	// the lock was taken, so the record is read, and repaired when a
	// stopped change left it behind the credential, under the lock.
	current, _, err := e.writeStaticRecord(ctx, conn, lock, cred.Origin())
	if err != nil {
		return nil, fmt.Errorf("connection %q: read the record: %w", conn.Name, err)
	}
	conn = current
	probe := connection.Probe{}
	if err := errors.Join(e.probeStatic(ctx, conn, lock, *cred, state.Generation, state.Status)); err != nil {
		probe.Error = err.Error()
	}
	return []connection.Probe{probe}, nil
}

// probeStatic probes conn's MCP server with cred, the credential of
// generation, and settles conn's status, while lock is held. from is the
// status before the change or Test that probes. It returns the probe's
// failure, in Dagu's words alone, and apart the error of a status write
// that failed, which wraps ErrStatusNotSaved.
func (e *Engine) probeStatic(ctx context.Context, conn *connection.Connection, lock connection.Lock, cred connection.StaticCredential, generation int64, from connection.TokenStatus) (probeErr, statusErr error) {
	callCtx, cancel := e.callContext(ctx)
	probeErr = probeFailure(mcpclient.ProbeStatic(callCtx, cred, e.transport, lock.Held))
	cancel()
	if err := e.settleStatic(ctx, conn, lock, generation, probeErr, from); err != nil {
		statusErr = fmt.Errorf("connection %q: %w: %w", conn.Name, ErrStatusNotSaved, err)
	}
	return probeErr, statusErr
}

// probeFailure returns err when it is a probe's failure, whose text holds
// only Dagu's words, and a fixed failure for any other error, so that no
// text from the server or the transport is stored or shown.
func probeFailure(err error) error {
	var probe *mcpclient.ProbeError
	if err == nil || errors.As(err, &probe) {
		return err
	}
	return errStaticProbe
}

// errStaticProbe is a probe that failed before it reached the server.
var errStaticProbe = errors.New("the server could not be probed")

// settleStatic sets conn's status after a probe with the credential of
// generation, while lock is held: connected after a probe that listed the
// tools, reporting a change from needs_reconnect, the status from held
// before; and the probe's failure as the reason of a pending connection. A Test that fails
// on a connected connection leaves its status. It returns the error of a
// status write that failed.
func (e *Engine) settleStatic(ctx context.Context, conn *connection.Connection, lock connection.Lock, generation int64, probeErr error, from connection.TokenStatus) error {
	ctx, cancel := writeContext(ctx)
	defer cancel()
	_, err := e.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		if err := lock.Held(); err != nil {
			return err
		}
		if st.Generation != generation {
			return errUnchanged
		}
		switch {
		case probeErr == nil:
			if st.Status == connection.TokenStatusConnected && st.StatusReason == "" {
				return errUnchanged
			}
			st.Status, st.StatusReason = connection.TokenStatusConnected, ""
		case st.Status == connection.TokenStatusPending:
			st.StatusReason = truncate(probeErr.Error(), maxReasonBytes)
		default:
			return errUnchanged
		}
		return nil
	})
	switch {
	case errors.Is(err, errUnchanged):
	case err != nil:
		logger.Warn(ctx, "Failed to record the status of a static mcp connection", tag.Name(conn.Name), tag.Error(err))
		return err
	case probeErr == nil:
		e.reportConnected(ctx, conn, from)
	}
	return nil
}
