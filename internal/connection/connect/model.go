// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connect

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

// ModelUpdate is a change of a model connection. A zero field keeps what
// is stored.
type ModelUpdate struct {
	// Key replaces the stored key.
	Key string
	// Endpoints replace the stored base URLs and auth forms.
	Endpoints map[connection.Protocol]connection.ModelEndpoint
	// AllowedModels replaces the stored list when it is not nil.
	AllowedModels *[]string
}

// UpdateModel applies u to conn, a model connection, under the
// connection's lock, and returns the stored connection. The key, base
// URLs, and auth forms are written together, encrypted in the token
// state, by one compare-and-swap that increases the generation; the record
// then takes the endpoints' origins and auth forms and the allowed models.
// A new key, and every write of a none connection, sets connected.
//
// It fails with connection.ErrInvalid, writing nothing, when the record
// would be invalid, when a none connection is given a key, when an api_key
// connection would hold none, or when an endpoint adds or changes a base
// URL of a connection that holds a key without the key given again, so no
// one sends a stored key to a URL of their choosing. Other providers fail
// with ErrUnsupported.
func (e *Engine) UpdateModel(ctx context.Context, conn *connection.Connection, u ModelUpdate) (*connection.Connection, error) {
	if !conn.Provider.HoldsModelKey() {
		return nil, fmt.Errorf("%w: provider %q holds no model key", ErrUnsupported, conn.Provider)
	}
	if u.Key != "" {
		if conn.Grant == connection.GrantNone {
			return nil, fmt.Errorf("%w: a connection of the %s grant holds no key", connection.ErrInvalid, connection.GrantNone)
		}
		if err := connection.ValidateKey(u.Key); err != nil {
			return nil, err
		}
	}
	// The record is checked before the credential is written, so a change
	// that the record refuses changes neither.
	next := *conn
	applyModelUpdate(&next, u)
	if err := next.Validate(); err != nil {
		return nil, err
	}
	lock, err := e.lock(ctx, conn.Key())
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	defer lock.Unlock()
	// Once the credential is written, the record follows it even when the
	// caller goes away.
	ctx = context.WithoutCancel(ctx)

	var connected bool
	var from connection.TokenStatus
	if u.Key != "" || u.Endpoints != nil {
		_, err := e.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
			if err := lock.Held(); err != nil {
				return err
			}
			cred, err := nextCredential(conn.Grant, st.ModelCredential, u, e.now())
			if err != nil {
				return err
			}
			st.ModelCredential = cred
			st.Generation++
			from, connected = st.Status, u.Key != "" || conn.Grant == connection.GrantNone
			if connected {
				st.Status = connection.TokenStatusConnected
				st.StatusReason = ""
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("connection %q: %w", conn.Name, err)
		}
	}
	updated, err := e.store.Update(ctx, conn.Key(), func(c *connection.Connection) error {
		if c.ID != conn.ID {
			return connection.ErrNotFound
		}
		before := c.Model
		applyModelUpdate(c, u)
		if before != nil && maps.Equal(before.Protocols, c.Model.Protocols) && slices.Equal(before.AllowedModels, c.Model.AllowedModels) {
			return errUnchanged
		}
		return nil
	})
	if errors.Is(err, errUnchanged) {
		updated, err = conn, nil
	}
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	if connected {
		e.reportConnected(ctx, updated, from)
	}
	return updated, nil
}

// applyModelUpdate sets the fields of c's record that u changes, on a copy
// of its model settings.
func applyModelUpdate(c *connection.Connection, u ModelUpdate) {
	if c.Model == nil {
		return
	}
	model := *c.Model
	if u.Endpoints != nil {
		model.Protocols = connection.ModelProtocols(u.Endpoints)
	}
	if u.AllowedModels != nil {
		model.AllowedModels = *u.AllowedModels
	}
	c.Model = &model
}

// nextCredential returns the credential that u makes of stored, for a
// connection of grant.
func nextCredential(grant connection.Grant, stored *connection.ModelCredential, u ModelUpdate, now time.Time) (*connection.ModelCredential, error) {
	var next connection.ModelCredential
	if stored != nil {
		next = *stored
	}
	if u.Endpoints != nil {
		if u.Key == "" && next.Key != "" && addsBaseURL(next.Endpoints, u.Endpoints) {
			return nil, fmt.Errorf("%w: a new or changed base URL needs the key again in the same request", connection.ErrInvalid)
		}
		next.Endpoints = u.Endpoints
	}
	if u.Key != "" {
		next.Key, next.KeyUpdatedAt = u.Key, now
	}
	if grant == connection.GrantAPIKey && next.Key == "" {
		return nil, fmt.Errorf("%w: a connection of the %s grant needs a key", connection.ErrInvalid, connection.GrantAPIKey)
	}
	return &next, nil
}

// addsBaseURL reports whether next has a base URL that stored lacks.
func addsBaseURL(stored, next map[connection.Protocol]connection.ModelEndpoint) bool {
	for protocol, e := range next {
		if old, ok := stored[protocol]; !ok || old.BaseURL != e.BaseURL {
			return true
		}
	}
	return false
}
