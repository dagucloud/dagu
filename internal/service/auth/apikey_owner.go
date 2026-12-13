// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"context"
	"errors"
	"log/slog"

	"github.com/dagucloud/dagu/v2/internal/auth"
)

// applyEffectiveAccess sets the effective access of each user's key among
// keys whose owner exists and is enabled, reading each owner once. A key
// whose owner cannot be read gets none, as validation then refuses it; the
// read failures are logged once.
func (s *Service) applyEffectiveAccess(ctx context.Context, keys []*auth.APIKey) {
	if s.store == nil {
		return
	}
	owners := make(map[string]*auth.User)
	var unreadable []string
	var readErr error
	for _, key := range keys {
		normalized := auth.NormalizeAPIKeyMetadata(key)
		if normalized.AttributionClass != auth.APIKeyAttributionUserOwned || normalized.OwnerUserID == "" {
			continue
		}
		owner, read := owners[normalized.OwnerUserID]
		if !read {
			var err error
			owner, err = s.store.GetByID(ctx, normalized.OwnerUserID)
			if err != nil {
				owner = nil
				if !errors.Is(err, auth.ErrUserNotFound) {
					unreadable = append(unreadable, normalized.OwnerUserID)
					readErr = errors.Join(readErr, err)
				}
			}
			owners[normalized.OwnerUserID] = owner
		}
		if owner != nil && !owner.IsDisabled {
			setEffectiveAccess(key, owner)
		}
	}
	if len(unreadable) > 0 {
		slog.Error("failed to read the owners of API keys, whose keys get no effective access",
			"ownerIDs", unreadable, "error", readErr)
	}
}

// setEffectiveAccess sets the effective access of a user's key from its
// owner's current access.
func setEffectiveAccess(key *auth.APIKey, owner *auth.User) {
	access := auth.OwnerCappedAccess(key, owner)
	key.EffectiveAccess = &access
}
