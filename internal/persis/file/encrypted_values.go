// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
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
// namespace shares, the store of a registered namespace, whether or not namespaces
// are on, or a store where v2 keeps state. It creates nothing.
func HoldsEncryptedValues(ctx context.Context, cfg *config.Config) (bool, error) {
	backends := []*Backend{newServerBackend(cfg.Paths), NewNamespaceBackend(v2NamespacePaths(cfg.Paths))}
	namespaces, err := namespaceregistry.New(cfg.Paths.DataDir).List(ctx)
	if err != nil {
		return false, err
	}
	// A namespace keeps its records after namespaces are turned off.
	namespacesOn := *cfg
	namespacesOn.NamespacesEnabled = true
	names := []string{namespace.DefaultName}
	for _, p := range namespaces {
		if !slices.Contains(names, p.Name) {
			names = append(names, p.Name)
		}
	}
	for _, name := range names {
		paths, err := NamespaceStorePaths(&namespacesOn, name)
		if err != nil {
			return false, err
		}
		backends = append(backends, NewNamespaceBackend(paths))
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
