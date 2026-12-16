// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package connect

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
)

// ErrFetchFailed reports a token fetch that the provider refused or that
// did not reach it. The error's text holds the provider's error, without
// secrets.
var ErrFetchFailed = errors.New("token fetch failed")

// Fetch obtains a token for conn, whose client_credentials grant signs in
// no user, without a session: at its create, and as its reconnect. It
// fetches under the connection's lock, for the scopes the connection holds
// once the lock is taken, so a broker refresh and another fetch wait their
// turn and never store a token of scopes that changed meanwhile. A fetch
// that succeeds makes the token live, sets connected, and increases the
// generation, in one write. A failed fetch changes no status, and a
// pending connection keeps the error as its reason. Any other grant fails
// with ErrUnsupported.
func (e *Engine) Fetch(ctx context.Context, conn *connection.Connection) error {
	if conn.Grant != connection.GrantClientCredentials {
		return fmt.Errorf("%w: a token fetch for the %s grant", ErrUnsupported, conn.Grant)
	}
	lock, err := e.lock(ctx, conn.Key())
	if err != nil {
		return fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	defer lock.Unlock()
	return e.fetchLocked(context.WithoutCancel(ctx), conn, lock)
}

// fetchLocked runs Fetch while lock is held. It reads conn again, so the
// scopes it fetches for are the stored ones.
func (e *Engine) fetchLocked(ctx context.Context, conn *connection.Connection, lock connection.Lock) error {
	current, err := e.store.Get(ctx, conn.Key())
	if err == nil && current.ID != conn.ID {
		err = connection.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	var token *oauth2.Token
	var fetchedAt time.Time
	_, app, err := e.client(ctx, current)
	refused := false
	if err == nil {
		token, fetchedAt, err = e.fetchToken(ctx, current, app)
		refused = err != nil
	}
	writeCtx, cancelWrite := writeContext(ctx)
	defer cancelWrite()
	if err != nil {
		// The provider's error can be as long as its response, and callers
		// show and record this one.
		cause := boundedError{text: truncate(err.Error(), maxReasonBytes), err: err}
		_, werr := e.store.UpdateTokenState(writeCtx, current, func(st *connection.TokenState) error {
			if st.Status != connection.TokenStatusPending {
				return errUnchanged
			}
			st.StatusReason = cause.text
			return nil
		})
		// Only the provider's refusal is ErrFetchFailed; a store error is not
		// the provider's.
		switch {
		case werr != nil && !errors.Is(werr, errUnchanged):
			return fmt.Errorf("connection %q: record the failed fetch (%v): %w", conn.Name, cause, werr)
		case !refused:
			return cause
		}
		return fmt.Errorf("connection %q: %w: %w", conn.Name, ErrFetchFailed, cause)
	}
	// The client acts as itself, so the token is for no account.
	tokens := tokensOf(token, Identity{}, current.RequestedScopes(), fetchedAt)
	_, err = e.store.UpdateTokenState(writeCtx, current, func(st *connection.TokenState) error {
		// A holder that lost the lock may race the next one's write.
		if err := lock.Held(); err != nil {
			return err
		}
		st.Tokens = tokens
		st.Generation++
		st.Status = connection.TokenStatusConnected
		st.StatusReason = ""
		st.RefreshedAt = fetchedAt
		return nil
	})
	if err != nil {
		return fmt.Errorf("connection %q: save the fetched token: %w", conn.Name, err)
	}
	return nil
}

// Rescope discards the stored access tokens and granted scopes of conn,
// whose scopes changed, since they were granted for the old ones. A
// client_credentials connection then fetches a token for the new scopes as
// Fetch does; a connection that Dagu Cloud holds gets one from it at its
// next token request. It holds the connection's lock throughout, so a
// fetch or refresh that read the old scopes ends before it, and it
// increases the generation as it discards, so a refresh that lost the lock
// drops its result. When the fetch fails, no token is left, and the next
// token request fetches again.
func (e *Engine) Rescope(ctx context.Context, conn *connection.Connection) error {
	cloudHeld := conn.Provider.CloudHeld()
	if conn.Grant != connection.GrantClientCredentials && !cloudHeld {
		return fmt.Errorf("%w: a token fetch for the %s grant", ErrUnsupported, conn.Grant)
	}
	lock, err := e.lock(ctx, conn.Key())
	if err != nil {
		return fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	defer lock.Unlock()
	ctx = context.WithoutCancel(ctx)
	_, err = e.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		if err := lock.Held(); err != nil {
			return err
		}
		st.AccessTokens = nil
		st.GrantedScopes = nil
		st.Generation++
		return nil
	})
	if err != nil {
		return fmt.Errorf("connection %q: discard the tokens of the old scopes: %w", conn.Name, err)
	}
	if cloudHeld {
		return nil
	}
	return e.fetchLocked(ctx, conn, lock)
}

// fetchToken asks app for a token of conn's scopes, and returns it with the
// time of the fetch. Its error holds no secret.
func (e *Engine) fetchToken(ctx context.Context, conn *connection.Connection, app *connection.App) (*oauth2.Token, time.Time, error) {
	callCtx, cancel := e.callContext(ctx)
	defer cancel()
	token, err := broker.ClientCredentials(callCtx, app, conn)
	if err == nil && strings.TrimSpace(token.AccessToken) == "" {
		err = errors.New("the token endpoint returned an empty access token")
	}
	return token, e.now(), err
}

// boundedError has the text of err cut to a bounded length, and unwraps to
// err.
type boundedError struct {
	text string
	err  error
}

func (e boundedError) Error() string { return e.text }
func (e boundedError) Unwrap() error { return e.err }
