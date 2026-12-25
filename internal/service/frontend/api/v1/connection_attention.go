// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	secretpkg "github.com/dagucloud/dagu/v2/internal/secret"
)

// connectionAttentionMaxAge bounds how long one read of the connections
// serves callers, for a status change that no wake reported. A refresh of
// the attention topic may use a read up to this old, so such a change
// shows within the topic's maximum interval plus this age.
const connectionAttentionMaxAge = 5 * time.Minute

// refreshTokenExpiryWarning is how long before a refresh token's reported
// expiry its connection counts for the badge (Spec 107, User Interface).
// An expiry exactly this far ahead counts. The UI's SIGN_IN_WARNING_MS in
// ui/src/pages/connections/shared.tsx marks the same span on the page.
const refreshTokenExpiryWarning = 48 * time.Hour

// GetConnectionAttention counts the connections that need reconnecting,
// those whose refresh token expires soon, and those whose account signed
// in, in the workspaces the caller can see.
func (a *API) GetConnectionAttention(ctx context.Context, _ api.GetConnectionAttentionRequestObject) (api.GetConnectionAttentionResponseObject, error) {
	attention, err := a.connectionAttention(ctx)
	if err != nil {
		return nil, err
	}
	return api.GetConnectionAttention200JSONResponse(attention), nil
}

// GetConnectionAttentionData returns the body of GetConnectionAttention for
// the connectionattention SSE topic, which takes no identifier.
func (a *API) GetConnectionAttentionData(ctx context.Context, _ string) (any, error) {
	return a.connectionAttention(ctx)
}

// ConnectionsChanged tells the API that a connection's status may have
// changed, so the next count reads the connections again.
func (a *API) ConnectionsChanged() {
	a.attention.invalidate()
}

// connectionAttention sums, over the workspaces the caller can see, what
// one shared read of the connections found. An expiry counts by the time of
// this call, so it crosses the two-day mark without another read.
func (a *API) connectionAttention(ctx context.Context) (api.ConnectionAttention, error) {
	signedIn := []api.ConnectionWorkspaceCount{}
	attention := api.ConnectionAttention{Workspaces: []string{}, SignedIn: &signedIn}
	if a.connectionStore == nil {
		return attention, nil
	}
	// The read serves other callers too, so one caller's cancel must not
	// end it.
	readCtx := context.WithoutCancel(ctx)
	counts, err := a.attention.get(func() (map[string]workspaceAttention, error) { return a.readAttention(readCtx) })
	if err != nil {
		return attention, err
	}
	warnAt := a.attention.clock().Add(refreshTokenExpiryWarning)
	// The link of the badge opens the first workspace, so those with a
	// connection to reconnect come first.
	var broken, expiringOnly []string
	for ws, found := range counts {
		if ws == "" {
			continue
		}
		expiring := 0
		for _, expiry := range found.refreshTokenExpiries {
			if !expiry.After(warnAt) {
				expiring++
			}
		}
		role, ok, err := a.effectiveRoleForWorkspace(ctx, ws)
		if err != nil {
			return attention, err
		}
		if !ok || !role.IsSet() {
			continue
		}
		attention.NeedsReconnect += found.needsReconnect
		attention.RefreshTokenExpiring += expiring
		switch {
		case found.needsReconnect > 0:
			broken = append(broken, connectionWorkspaceToAPI(ws))
		case expiring > 0:
			expiringOnly = append(expiringOnly, connectionWorkspaceToAPI(ws))
		}
		signedIn = append(signedIn, api.ConnectionWorkspaceCount{Workspace: connectionWorkspaceToAPI(ws), Count: found.signedIn})
	}
	slices.Sort(broken)
	slices.Sort(expiringOnly)
	attention.Workspaces = append(append(attention.Workspaces, broken...), expiringOnly...)
	slices.SortFunc(signedIn, func(x, y api.ConnectionWorkspaceCount) int { return strings.Compare(x.Workspace, y.Workspace) })
	attention.NotificationConnection = a.notificationAttention(ctx, counts[""], warnAt)
	return attention, nil
}

// notificationAttention returns what the notification connection needs,
// from what one read found of it, for a caller who may manage it, or nil.
func (a *API) notificationAttention(ctx context.Context, found workspaceAttention, warnAt time.Time) *api.ConnectionAttentionNotificationConnection {
	var need api.ConnectionAttentionNotificationConnection
	switch {
	case found.needsReconnect > 0:
		need = api.ConnectionAttentionNotificationConnectionNeedsReconnect
	case slices.ContainsFunc(found.refreshTokenExpiries, func(expiry time.Time) bool { return !expiry.After(warnAt) }):
		need = api.ConnectionAttentionNotificationConnectionRefreshTokenExpiring
	default:
		return nil
	}
	if a.requireChannelManagement(ctx) != nil {
		return nil
	}
	return &need
}

// workspaceAttention is what one read found in a workspace.
type workspaceAttention struct {
	// needsReconnect counts the connections in needs_reconnect.
	needsReconnect int
	// refreshTokenExpiries holds the reported refresh token expiry of each
	// connected connection that has one.
	refreshTokenExpiries []time.Time
	// signedIn counts the connections whose account signed in: every
	// status but pending.
	signedIn int
}

// readAttention reads, per workspace that has a connection whose account
// signed in, those connections, the ones in needs_reconnect, and the
// refresh token expiries of the connected ones. It lists each
// workspace with the store's tolerant List, so an unreadable record hides
// only itself, and reads each status with the plain token state read: a
// missing or undecodable state is not one that needs reconnecting. The
// notification connection, which belongs to no workspace, is under the
// empty workspace. While namespaces are on, the connections of the API's
// namespace are under secretpkg.GlobalWorkspace, and no other workspace has
// any.
func (a *API) readAttention(ctx context.Context) (map[string]workspaceAttention, error) {
	workspaces := []string{secretpkg.GlobalWorkspace, ""}
	if a.workspaceStore != nil && a.connectionNamespace() == "" {
		list, err := a.workspaceStore.List(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to list workspaces: %w", err)
		}
		for _, ws := range list {
			workspaces = append(workspaces, ws.Name)
		}
	}
	counts := make(map[string]workspaceAttention)
	for _, ws := range workspaces {
		owner := ws
		if namespace := a.connectionNamespace(); namespace != "" && ws == secretpkg.GlobalWorkspace {
			owner = namespace
		}
		conns, err := a.connectionStore.List(ctx, owner)
		if err != nil {
			return nil, fmt.Errorf("failed to list connections: %w", err)
		}
		for _, conn := range conns {
			// An identity connection signs in no account.
			if conn.Provider.WorkloadIdentity() {
				continue
			}
			state, err := a.connectionStore.TokenState(ctx, conn)
			if errors.Is(err, connection.ErrCorrupt) {
				logger.Warn(ctx, "Skipped an unreadable connection status",
					slog.String("connection", connectionLabel(conn)), tag.Error(err))
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("failed to read connection status: %w", err)
			}
			if state.Status == connection.TokenStatusPending {
				continue
			}
			found := counts[ws]
			found.signedIn++
			switch {
			case state.Status == connection.TokenStatusNeedsReconnect, sharedKeyRejected(conn):
				found.needsReconnect++
			case state.Status == connection.TokenStatusConnected && !state.RefreshTokenExpiresAt.IsZero():
				found.refreshTokenExpiries = append(found.refreshTokenExpiries, state.RefreshTokenExpiresAt)
			}
			counts[ws] = found
		}
	}
	return counts, nil
}

// attentionCounts shares one read of the connections' statuses among the
// callers that ask for it until a change invalidates the read or it grows
// older than connectionAttentionMaxAge. A wake of the attention topic then
// costs one read, however many tabs subscribe.
type attentionCounts struct {
	// generation increases on each invalidation, without waiting for a
	// read in progress.
	generation atomic.Uint64
	// readMu lets one read run at a time; callers that wait reuse it.
	readMu sync.Mutex

	// now is the clock that expiries are counted against, or nil for the
	// system clock.
	now func() time.Time

	mu      sync.Mutex
	counts  map[string]workspaceAttention
	readGen uint64
	readAt  time.Time
}

func (c *attentionCounts) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *attentionCounts) invalidate() {
	c.generation.Add(1)
}

func (c *attentionCounts) get(read func() (map[string]workspaceAttention, error)) (map[string]workspaceAttention, error) {
	if counts, ok := c.current(); ok {
		return counts, nil
	}
	c.readMu.Lock()
	defer c.readMu.Unlock()
	if counts, ok := c.current(); ok {
		return counts, nil
	}
	// A change during the read invalidates it, as it may have missed it.
	gen := c.generation.Load()
	counts, err := read()
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.counts, c.readGen, c.readAt = counts, gen, time.Now()
	c.mu.Unlock()
	return counts, nil
}

func (c *attentionCounts) current() (map[string]workspaceAttention, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.readAt.IsZero() || c.readGen != c.generation.Load() || time.Since(c.readAt) >= connectionAttentionMaxAge {
		return nil, false
	}
	return c.counts, true
}
