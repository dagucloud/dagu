// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"path/filepath"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
)

// V2ConnectionStore opens the connections that v2 keeps in cfg's data
// directory for workspace, with their token state and tool catalogs, and
// the OAuth apps. workspace is a v2 workspace name, or
// secret.GlobalWorkspace for the connections of DAGs without a workspace
// label. The store names each connection's owner namespace.DefaultName. It
// serves the embedded engine, which keeps the v2 layout.
func V2ConnectionStore(cfg *config.Config, workspace string) (connection.Store, error) {
	enc, err := NewServerStores(cfg).Encryptor()
	if err != nil {
		return nil, err
	}
	dataDir := cfg.Paths.DataDir
	connsDir := filepath.Join(dataDir, connectionsDirName, workspace)
	conns := NewCollection(connsDir, WithIndentedJSON())
	tokens := NewCollection(filepath.Join(dataDir, connectionTokensDirName, workspace))
	catalogs := NewCollection(filepath.Join(dataDir, connectionCatalogsDirName, workspace))
	if err := restrictConnectionDirs(conns, tokens, catalogs); err != nil {
		return nil, err
	}
	apps := newServerBackend(cfg.Paths).Collection(persis.CollectionOAuthApps)
	lifecycle := dirLockOn{dir: connsDir, staleThreshold: lockStaleThreshold}
	return store.NewNamespaceConnectionStore(namespace.DefaultName, apps, conns, tokens, catalogs, lifecycle, enc)
}
