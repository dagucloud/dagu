// Copyright The Dagu Authors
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
	// ModelsURL replaces the stored models URL of a custom connection when
	// it is not nil. An empty URL removes it.
	ModelsURL *connection.CustomModelsURL
}

// ModelChange is what UpdateModel did.
type ModelChange struct {
	// Updated is the record as stored after the change, and Previous the
	// record it replaced, both read under the connection's lock.
	Updated, Previous *connection.Connection
	// Written reports whether the change wrote a new credential.
	Written bool
	// ModelsURLChanged reports whether the credential write changed the
	// models URL, even within its origin.
	ModelsURLChanged bool
}

// UpdateModel applies u to conn, a model connection, under the
// connection's lock, and returns what it did. The key, base URLs, auth
// forms, and models URL are written together, encrypted in the token
// state, by one compare-and-swap that increases the generation; a change
// that leaves them as stored writes no credential and keeps the
// generation. The record then takes the endpoints' origins and auth forms,
// the models URL's origin and protocol, and the allowed models. A new key,
// and every credential write of a none connection, sets connected. When the
// record write fails, the credential and status it replaced are put back.
//
// It fails with connection.ErrInvalid, writing nothing, when the record
// would be invalid, when a none connection is given a key, when an api_key
// connection would hold none, or when u adds or changes a base URL or the
// models URL of a connection that holds a key without the key given again,
// so no one sends a stored key to a URL of their choosing. A connection on a
// shared key takes only allowed models, since the rest is the key's. Other
// providers fail with ErrUnsupported.
func (e *Engine) UpdateModel(ctx context.Context, conn *connection.Connection, u ModelUpdate) (ModelChange, error) {
	if !conn.Provider.HoldsModelKey() {
		return ModelChange{}, fmt.Errorf("%w: provider %q holds no model key", ErrUnsupported, conn.Provider)
	}
	if conn.App != "" && (u.Key != "" || u.Endpoints != nil || u.ModelsURL != nil) {
		return ModelChange{}, fmt.Errorf("%w: a connection on a shared key takes its key, protocols, and models URL from the key, which an admin changes", connection.ErrInvalid)
	}
	if u.Key != "" {
		if conn.Grant == connection.GrantNone {
			return ModelChange{}, fmt.Errorf("%w: a connection of the %s grant holds no key", connection.ErrInvalid, connection.GrantNone)
		}
		if err := connection.ValidateKey(u.Key); err != nil {
			return ModelChange{}, err
		}
	}
	// The record is checked before the credential is written, so a change
	// that the record refuses changes neither.
	next := *conn
	applyModelUpdate(&next, u)
	if err := next.Validate(); err != nil {
		return ModelChange{}, err
	}
	lock, err := e.lock(ctx, conn.Key())
	if err != nil {
		return ModelChange{}, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	defer lock.Unlock()
	// Once the credential is written, the record follows it even when the
	// caller goes away.
	ctx = context.WithoutCancel(ctx)

	replaced, written, err := e.writeCredential(ctx, conn, lock, u)
	if err != nil {
		return ModelChange{}, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	updated, previous, err := e.writeModelRecord(ctx, conn, lock, u)
	if err != nil {
		if written {
			err = errors.Join(err, e.restoreCredential(ctx, conn, lock, replaced))
		}
		return ModelChange{}, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	if written && (u.Key != "" || conn.Grant == connection.GrantNone) {
		e.reportConnected(ctx, updated, replaced.Status)
	}
	var before connection.CustomModelsURL
	if replaced.Credential != nil {
		before = replaced.Credential.ModelsURL
	}
	modelsURLChanged := written && u.ModelsURL != nil && before.URL != u.ModelsURL.URL
	return ModelChange{Updated: updated, Previous: previous, Written: written, ModelsURLChanged: modelsURLChanged}, nil
}

// modelState is the part of a model connection's token state that a
// credential write replaces.
type modelState struct {
	Credential   *connection.ModelCredential
	Status       connection.TokenStatus
	StatusReason string
}

// writeCredential writes the credential that u makes of conn's stored one,
// and returns what it replaced. written is false when u leaves the key,
// the base URLs, the auth forms, and the models URL as stored.
func (e *Engine) writeCredential(ctx context.Context, conn *connection.Connection, lock connection.Lock, u ModelUpdate) (replaced modelState, written bool, err error) {
	if u.Key == "" && u.Endpoints == nil && u.ModelsURL == nil {
		return modelState{}, false, nil
	}
	_, err = e.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		if err := lock.Held(); err != nil {
			return err
		}
		cred, err := nextCredential(conn.Grant, st.ModelCredential, u, e.now())
		if err != nil {
			return err
		}
		if u.Key == "" && st.ModelCredential != nil && maps.Equal(st.ModelCredential.Endpoints, cred.Endpoints) &&
			st.ModelCredential.ModelsURL == cred.ModelsURL {
			return errUnchanged
		}
		replaced = modelState{Credential: st.ModelCredential, Status: st.Status, StatusReason: st.StatusReason}
		st.ModelCredential = cred
		st.Generation++
		if u.Key != "" || conn.Grant == connection.GrantNone {
			st.Status = connection.TokenStatusConnected
			st.StatusReason = ""
		}
		return nil
	})
	if errors.Is(err, errUnchanged) {
		return modelState{}, false, nil
	}
	return replaced, err == nil, err
}

// writeModelRecord applies u to conn's record and returns the record as
// stored and the one it replaced. A record that u leaves as it is is not
// written.
func (e *Engine) writeModelRecord(ctx context.Context, conn *connection.Connection, lock connection.Lock, u ModelUpdate) (updated, previous *connection.Connection, err error) {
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
		applyModelUpdate(c, u)
		if before.Model != nil && maps.Equal(before.Model.Protocols, c.Model.Protocols) && slices.Equal(before.Model.AllowedModels, c.Model.AllowedModels) &&
			sameCustomModels(before.Model.CustomModels, c.Model.CustomModels) {
			unchanged = &before
			return errUnchanged
		}
		return nil
	})
	if errors.Is(err, errUnchanged) {
		return unchanged, previous, nil
	}
	return updated, previous, err
}

// restoreCredential puts back what a credential write replaced, after the
// record write that follows it failed, so the record and the credential
// stay in step. The generation increases again, so a rejection of the
// credential that was briefly stored does not match.
func (e *Engine) restoreCredential(ctx context.Context, conn *connection.Connection, lock connection.Lock, replaced modelState) error {
	_, err := e.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		if err := lock.Held(); err != nil {
			return err
		}
		st.ModelCredential = replaced.Credential
		st.Status, st.StatusReason = replaced.Status, replaced.StatusReason
		st.Generation++
		return nil
	})
	if err != nil {
		return fmt.Errorf("restore the credential: %w", err)
	}
	return nil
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
	if u.ModelsURL != nil {
		model.CustomModels = u.ModelsURL.Shown()
	}
	c.Model = &model
}

// sameCustomModels reports whether a and b show the same models URL, or
// both none.
func sameCustomModels(a, b *connection.CustomModels) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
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
	if u.ModelsURL != nil {
		if u.Key == "" && next.Key != "" && u.ModelsURL.URL != "" && u.ModelsURL.URL != next.ModelsURL.URL {
			return nil, fmt.Errorf("%w: a new or changed models URL needs the key again in the same request", connection.ErrInvalid)
		}
		next.ModelsURL = connection.CustomModelsURL{}
		if u.ModelsURL.URL != "" {
			next.ModelsURL = *u.ModelsURL
		}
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

// SharedKeyChange is what UpdateSharedKey did.
type SharedKeyChange struct {
	// Updated is the shared key as stored after the change, and Previous
	// the one it replaced.
	Updated, Previous *connection.App
	// Written reports whether the change wrote a new credential.
	Written bool
	// ModelsURLChanged reports whether the change wrote a new models URL,
	// even within its origin.
	ModelsURLChanged bool
}

// UpdateSharedKey renames the shared key with id when name is not empty,
// and applies u to it, as UpdateModel does to a connection with its own key,
// in one write. Every connection on the key sends a new key from its next
// request, and a new key returns the key from invalid to ok. It fails with
// connection.ErrInvalid when u sets allowed models, which each connection
// on the key sets for itself, and with connection.ErrAppNotFound, or
// ErrUnsupported for an app that is no shared key.
func (e *Engine) UpdateSharedKey(ctx context.Context, id, name string, u ModelUpdate) (SharedKeyChange, error) {
	if u.AllowedModels != nil {
		return SharedKeyChange{}, fmt.Errorf("%w: a shared key has no allowed models; each of its connections sets its own", connection.ErrInvalid)
	}
	if u.Key != "" {
		if err := connection.ValidateKey(u.Key); err != nil {
			return SharedKeyChange{}, err
		}
	}
	var change SharedKeyChange
	updated, err := e.store.UpdateApp(ctx, id, func(app *connection.App) error {
		if !app.Provider.HoldsModelKey() || app.Model == nil {
			return fmt.Errorf("%w: app %q is not a shared key", ErrUnsupported, app.Name)
		}
		previous := *app
		change = SharedKeyChange{Previous: &previous}
		if name != "" {
			app.Name = name
		}
		if u.Key == "" && u.Endpoints == nil && u.ModelsURL == nil {
			return nil
		}
		cred, err := nextCredential(connection.GrantAPIKey, app.ModelCredential, u, e.now())
		if err != nil {
			return err
		}
		var before connection.ModelCredential
		if app.ModelCredential != nil {
			before = *app.ModelCredential
		}
		change.Written = u.Key != "" || !maps.Equal(before.Endpoints, cred.Endpoints) || before.ModelsURL != cred.ModelsURL
		change.ModelsURLChanged = before.ModelsURL.URL != cred.ModelsURL.URL
		app.ModelCredential = cred
		model := *app.Model
		model.Protocols = connection.ModelProtocols(cred.Endpoints)
		model.CustomModels = cred.ModelsURL.Shown()
		app.Model = &model
		return nil
	})
	if err != nil {
		return SharedKeyChange{}, err
	}
	change.Updated = updated
	return change, nil
}

// ConnectSharedKey sets conn, a new connection on a shared key, connected.
// It holds no key of its own: the key's status stands for its own.
func (e *Engine) ConnectSharedKey(ctx context.Context, conn *connection.Connection) error {
	if !conn.Provider.HoldsModelKey() || conn.App == "" {
		return fmt.Errorf("%w: connection %q is not on a shared key", ErrUnsupported, conn.Name)
	}
	_, err := e.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status, st.StatusReason = connection.TokenStatusConnected, ""
		st.Generation++
		return nil
	})
	return err
}
