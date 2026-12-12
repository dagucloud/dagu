// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"context"
	"errors"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/auth"
)

// applyEffectiveAccess sets the effective access of each user's key among
// keys whose owner exists and is enabled, reading each owner once.
func (s *Service) applyEffectiveAccess(ctx context.Context, keys []*auth.APIKey) error {
	if s.store == nil {
		return nil
	}
	owners := make(map[string]*auth.User)
	for _, key := range keys {
		normalized := auth.NormalizeAPIKeyMetadata(key)
		if normalized.AttributionClass != auth.APIKeyAttributionUserOwned || normalized.OwnerUserID == "" {
			continue
		}
		owner, read := owners[normalized.OwnerUserID]
		if !read {
			var err error
			owner, err = s.store.GetByID(ctx, normalized.OwnerUserID)
			if err != nil && !errors.Is(err, auth.ErrUserNotFound) {
				return fmt.Errorf("read the owner of API key %s: %w", key.Name, err)
			}
			owners[normalized.OwnerUserID] = owner
		}
		if owner != nil && !owner.IsDisabled {
			setEffectiveAccess(key, owner)
		}
	}
	return nil
}

// setEffectiveAccess sets the effective access of a user's key from its
// owner's current access.
func setEffectiveAccess(key *auth.APIKey, owner *auth.User) {
	access := auth.OwnerCappedAccess(key, owner)
	key.EffectiveAccess = &access
}
