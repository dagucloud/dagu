// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"context"
	"errors"
	"time"
)

// WatchStatus returns a Store that keeps its data in store and calls
// changed after each write through it that changes a connection's status,
// an app's status, or the reported expiry of a connection's refresh token,
// and after each removal of a
// connection, also one that fails after removing part of it. A write that
// changes neither, such as a token refresh, and a removal that finds no
// connection call nothing. changed runs on the writer's path, which may
// hold the connection's lock, so it must return promptly. Writes through
// another Store, such as another process's, are not seen.
func WatchStatus(store Store, changed func()) Store {
	return &statusWatch{Store: store, changed: changed}
}

// statusWatch is the Store that WatchStatus returns.
type statusWatch struct {
	Store
	changed func()
}

func (w *statusWatch) UpdateTokenState(ctx context.Context, conn *Connection, fn func(*TokenState) error) (*TokenState, error) {
	var status TokenStatus
	var expiry time.Time
	state, err := w.Store.UpdateTokenState(ctx, conn, func(st *TokenState) error {
		// fn may run more than once; the last run read the state it replaced.
		status, expiry = st.Status, st.RefreshTokenExpiresAt
		return fn(st)
	})
	if err == nil && (state.Status != status || !state.RefreshTokenExpiresAt.Equal(expiry)) {
		w.changed()
	}
	return state, err
}

// UpdateApp reports a change of an app's status, which a shared key's
// connections show as their own.
func (w *statusWatch) UpdateApp(ctx context.Context, id string, fn func(*App) error) (*App, error) {
	var status AppStatus
	app, err := w.Store.UpdateApp(ctx, id, func(a *App) error {
		status = a.Status
		return fn(a)
	})
	if err == nil && app.Status != status {
		w.changed()
	}
	return app, err
}

func (w *statusWatch) Delete(ctx context.Context, key Key) error {
	err := w.Store.Delete(ctx, key)
	if !errors.Is(err, ErrNotFound) {
		w.changed()
	}
	return err
}
