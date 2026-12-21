// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/stretchr/testify/require"
)

func TestNewDependenciesRequiresDAGSettingsStorage(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{}
	server := persisfile.NewServerStores(cfg)
	settings, err := persisfile.NewNamespaceSettings(cfg, server, namespace.DefaultName)
	require.NoError(t, err)
	_, err = NewDependencies(t.Context(), cfg, server, settings, 0)

	require.ErrorContains(t, err, "failed to initialize DAG settings store")
}
