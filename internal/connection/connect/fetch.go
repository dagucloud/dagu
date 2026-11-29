// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connect

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
)

// ErrFetchFailed reports a token fetch that the provider refused or that
// did not reach it. The error's text holds the provider's error, without
// secrets.
var ErrFetchFailed = errors.New("token fetch failed")

// Fetch obtains a token for conn, whose client_credentials grant signs in
// no user, without a session: at its create, and as its reconnect. A fetch
// that succeeds makes the token live, sets connected, and increases the
// generation, in one write. A failed fetch changes no status, and a
// pending connection keeps the provider's error as its reason. Any other
// grant fails with ErrUnsupported.
func (e *Engine) Fetch(ctx context.Context, conn *connection.Connection) error {
	if conn.Grant != connection.GrantClientCredentials {
		return fmt.Errorf("%w: a token fetch for the %s grant", ErrUnsupported, conn.Grant)
	}
	_, app, err := e.client(ctx, conn)
	if err != nil {
		return err
	}
	callCtx, cancel := e.callContext(ctx)
	defer cancel()
	token, err := broker.ClientCredentials(callCtx, app, conn)
	if err == nil && strings.TrimSpace(token.AccessToken) == "" {
		err = errors.New("the token endpoint returned an empty access token")
	}
	fetchedAt := e.now()

	writeCtx, cancelWrite := writeContext(ctx)
	defer cancelWrite()
	if err != nil {
		reason := truncate(err.Error(), maxReasonBytes)
		_, werr := e.store.UpdateTokenState(writeCtx, conn, func(st *connection.TokenState) error {
			if st.Status != connection.TokenStatusPending {
				return errUnchanged
			}
			st.StatusReason = reason
			return nil
		})
		if werr != nil && !errors.Is(werr, errUnchanged) {
			return fmt.Errorf("connection %q: %w: %s; record it: %w", conn.Name, ErrFetchFailed, reason, werr)
		}
		return fmt.Errorf("connection %q: %w: %s", conn.Name, ErrFetchFailed, reason)
	}
	// The connection's subject is its account, empty for a client that acts
	// as itself.
	id := Identity{Account: conn.Subject, AccountID: conn.Subject}
	tokens := tokensOf(token, id, conn.RequestedScopes(), fetchedAt)
	_, err = e.store.UpdateTokenState(writeCtx, conn, func(st *connection.TokenState) error {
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
