// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connection_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

// A write that changes a connection's status or refresh token expiry, and
// a removal, each report once, also a removal that failed after removing
// part of the connection. A write that changes neither, a failed write,
// and a removal that found nothing report nothing. A write whose update
// ran again on a newer state is judged against the state it replaced.
func TestWatchStatus(t *testing.T) {
	t.Parallel()
	expiry := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		stored  connection.TokenState
		stale   *connection.TokenState
		update  func(*connection.TokenState) error
		changed bool
	}{
		{
			name:    "Status",
			stored:  connection.TokenState{Status: connection.TokenStatusPending},
			update:  setStatus(connection.TokenStatusConnected),
			changed: true,
		},
		{
			name:   "Expiry",
			stored: connection.TokenState{Status: connection.TokenStatusConnected, Tokens: connection.Tokens{RefreshTokenExpiresAt: expiry}},
			update: func(st *connection.TokenState) error {
				st.RefreshTokenExpiresAt = expiry.Add(time.Hour)
				return nil
			},
			changed: true,
		},
		{
			name:   "Refresh",
			stored: connection.TokenState{Status: connection.TokenStatusConnected, Tokens: connection.Tokens{RefreshTokenExpiresAt: expiry}},
			update: func(st *connection.TokenState) error {
				st.RefreshToken = "rotated"
				st.Generation++
				return nil
			},
		},
		{
			name:   "Failed",
			stored: connection.TokenState{Status: connection.TokenStatusPending},
			update: func(*connection.TokenState) error { return errors.New("refused") },
		},
		{
			name:   "Retried",
			stored: connection.TokenState{Status: connection.TokenStatusConnected},
			stale:  &connection.TokenState{Status: connection.TokenStatusNeedsReconnect},
			update: setStatus(connection.TokenStatusConnected),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reports := 0
			store := connection.WatchStatus(&tokenStore{state: tc.stored, stale: tc.stale}, func() { reports++ })
			_, _ = store.UpdateTokenState(t.Context(), &connection.Connection{}, tc.update)
			assert.Equal(t, tc.changed, reports == 1, "reports: %d", reports)
		})
	}

	for _, tc := range []struct {
		name    string
		err     error
		changed bool
	}{
		{name: "Delete", changed: true},
		{name: "DeletePart", err: errors.New("delete catalog: disk full"), changed: true},
		{name: "DeleteMissing", err: connection.ErrNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reports := 0
			store := connection.WatchStatus(&tokenStore{deleteErr: tc.err}, func() { reports++ })
			err := store.Delete(t.Context(), connection.Key{Workspace: "ops", Name: "work"})
			require.ErrorIs(t, err, tc.err)
			assert.Equal(t, tc.changed, reports == 1, "reports: %d", reports)
		})
	}
}

func setStatus(status connection.TokenStatus) func(*connection.TokenState) error {
	return func(st *connection.TokenState) error {
		st.Status = status
		return nil
	}
}

// tokenStore holds the token state of one connection. When stale is set,
// the first update runs on it and loses its write, as one that raced
// another writer does. Delete returns deleteErr.
type tokenStore struct {
	connection.Store
	state     connection.TokenState
	stale     *connection.TokenState
	deleteErr error
}

func (s *tokenStore) UpdateTokenState(_ context.Context, _ *connection.Connection, fn func(*connection.TokenState) error) (*connection.TokenState, error) {
	if s.stale != nil {
		lost := *s.stale
		if err := fn(&lost); err != nil {
			return nil, err
		}
	}
	next := s.state
	if err := fn(&next); err != nil {
		return nil, err
	}
	s.state = next
	return &next, nil
}

func (s *tokenStore) Delete(context.Context, connection.Key) error {
	return s.deleteErr
}
