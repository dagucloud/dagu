// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connect

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
)

// importHashDomain separates import hashes from other hashes of the same
// bytes.
const importHashDomain = "dagu-connection-import\x00"

// ErrTokenHeld reports an import of a refresh token that a connection on
// this server stores, or was imported from.
var ErrTokenHeld = errors.New("another connection holds this refresh token")

// ImportResult is an imported connection, with what the checks after
// consent found. It holds no secret.
type ImportResult struct {
	Connection *connection.Connection
	// Duplicates name the other connections of the workspace that hold
	// the same account through the same client.
	Duplicates []string
}

// Import creates conn, which is not stored yet, from refreshToken, an
// existing grant of conn's app, with no consent. It refuses a token that a
// connection on this server stores, or was imported from, with
// ErrTokenHeld. Otherwise it fetches a token with refreshToken once, reads
// the account and granted scopes from the answer, and runs the checks
// after consent. A provider that refuses the token, or a fetch that does
// not reach it, fails with ErrFetchFailed, and a check that fails with
// ErrConsentFailed; nothing is stored then. Only after that does create
// store conn and return the stored connection, and the tokens go live in one write that sets connected,
// generation 1, and the hash that keeps refreshToken held after the
// provider rotates it. A write that fails deletes the created connection
// without revoking the token, which its earlier holder may still use.
func (e *Engine) Import(
	ctx context.Context,
	conn *connection.Connection,
	refreshToken string,
	create func(context.Context) (*connection.Connection, error),
) (*ImportResult, error) {
	if conn.Grant != connection.GrantAuthorizationCode && conn.Grant != connection.GrantDeviceCode {
		return nil, fmt.Errorf("%w: an import for the %s grant", ErrUnsupported, conn.Grant)
	}
	if refreshToken == "" {
		return nil, fmt.Errorf("%w: the refresh token is empty", connection.ErrInvalid)
	}
	provider, app, err := e.client(ctx, conn)
	if err != nil {
		return nil, err
	}
	// Imports run one at a time in this process, so two imports of one
	// token cannot both pass the check before either is stored.
	e.imports.Lock()
	defer e.imports.Unlock()
	hash := importHash(refreshToken)
	if err := e.requireUnheld(ctx, hash); err != nil {
		return nil, err
	}

	// A provider that rotates the token spends it in this call, so the call
	// runs to its end even when the caller goes away.
	callCtx, cancel := e.callContext(context.WithoutCancel(ctx))
	defer cancel()
	secrets := []string{refreshToken, app.ClientSecret}
	token, err := broker.Refresh(callCtx, app, conn, refreshToken)
	fetchedAt := e.now()
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w: %s", conn.Name, ErrFetchFailed, truncate(redact(err.Error(), secrets...), maxReasonBytes))
	}
	tokens, checks, err := e.check(callCtx, provider, app, conn, token, conn.RequestedScopes(), fetchedAt, secrets)
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w: %s", conn.Name, ErrConsentFailed, truncate(err.Error(), maxReasonBytes))
	}

	writeCtx, cancelWrite := writeContext(ctx)
	defer cancelWrite()
	created, err := create(writeCtx)
	if err != nil {
		return nil, err
	}
	_, err = e.store.UpdateTokenState(writeCtx, created, func(st *connection.TokenState) error {
		st.Tokens = tokens.Tokens
		st.Generation++
		st.Status = connection.TokenStatusConnected
		st.StatusReason = ""
		st.RefreshedAt = fetchedAt
		st.ImportHash = hash
		return nil
	})
	if err != nil {
		if derr := e.store.Delete(writeCtx, created.Key()); derr != nil && !errors.Is(derr, connection.ErrNotFound) {
			logger.Warn(ctx, "Failed to delete a connection whose import failed",
				slog.String("workspace", created.Workspace), slog.String("connection", created.Name), tag.Error(derr))
		}
		return nil, fmt.Errorf("connection %q: save the imported token: %w", conn.Name, err)
	}
	return &ImportResult{Connection: created, Duplicates: checks.duplicates}, nil
}

// requireUnheld returns ErrTokenHeld when a connection on this server, in
// any workspace or for notifications, stores the refresh token whose
// import hash is hash, live or in a session, or was imported from it. A
// token state that cannot be decoded or decrypted holds no usable token
// and is skipped; any other failed read fails the check.
func (e *Engine) requireUnheld(ctx context.Context, hash string) error {
	conns, err := e.store.ListAll(ctx)
	if err != nil {
		return fmt.Errorf("check the refresh tokens of other connections: %w", err)
	}
	for _, conn := range conns {
		st, err := e.store.TokenState(ctx, conn)
		if errors.Is(err, connection.ErrCorrupt) {
			continue
		}
		if err != nil {
			return fmt.Errorf("check the refresh token of connection %q: %w", conn.Name, err)
		}
		// The holder may be in a workspace the caller cannot see, so the
		// error does not name it.
		if holds(st, hash) {
			return ErrTokenHeld
		}
	}
	return nil
}

// holds reports whether st stores, or was imported from, the refresh
// token whose import hash is hash. Hashes are compared in constant time.
func holds(st *connection.TokenState, hash string) bool {
	held := []string{st.ImportHash}
	if st.RefreshToken != "" {
		held = append(held, importHash(st.RefreshToken))
	}
	if st.Session != nil && st.Session.Tokens.RefreshToken != "" {
		held = append(held, importHash(st.Session.Tokens.RefreshToken))
	}
	for _, h := range held {
		if h != "" && subtle.ConstantTimeCompare([]byte(h), []byte(hash)) == 1 {
			return true
		}
	}
	return false
}

// importHash returns the hash of refreshToken that an imported connection
// records.
func importHash(refreshToken string) string {
	sum := sha256.Sum256([]byte(importHashDomain + refreshToken))
	return hex.EncodeToString(sum[:])
}
