// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/project"
)

// encryptedCollections are the collections whose stores encrypt values
// with the store key.
var encryptedCollections = []string{
	persis.CollectionConnectionTokens,
	persis.CollectionGitSync,
	persis.CollectionIncidentProviders,
	persis.CollectionNotificationChannels,
	persis.CollectionNotifications,
	persis.CollectionOAuthApps,
	persis.CollectionRemoteNodes,
	persis.CollectionSecrets,
	persis.CollectionWebhooks,
}

// HoldsEncryptedValues reports whether a store of the data folder of cfg
// that encrypts values with the store key holds a record: a store every
// project shares, a project's store, or a store where v2 keeps state that a
// migration has yet to move. It creates nothing.
func HoldsEncryptedValues(ctx context.Context, cfg *config.Config) (bool, error) {
	backends := []*Backend{newServerBackend(cfg.Paths), newProjectBackend(v2ProjectPaths(cfg.Paths))}
	if cfg.ProjectsEnabled {
		projects, err := projectregistry.New(cfg.Paths.DataDir).List(ctx)
		if err != nil {
			return false, err
		}
		names := []string{project.DefaultName}
		for _, p := range projects {
			if !slices.Contains(names, p.Name) {
				names = append(names, p.Name)
			}
		}
		for _, name := range names {
			paths, err := ProjectStorePaths(cfg, name)
			if err != nil {
				return false, err
			}
			backends = append(backends, newProjectBackend(paths))
		}
	}
	for _, backend := range backends {
		for _, name := range encryptedCollections {
			if _, ok := backend.specs[name]; !ok {
				continue
			}
			ids, err := backend.Collection(name).(*Collection).RecordIDs(ctx, "")
			if err != nil {
				return false, fmt.Errorf("list the records of %s: %w", name, err)
			}
			if len(ids) > 0 {
				return true, nil
			}
		}
	}
	return false, nil
}
