// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A run's project store that cannot open still leaves the connection status
// changes, which are server-wide, recorded in the default project's store.
func TestRunEventServicesOpenApart(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{EventStore: config.EventStoreConfig{Enabled: true}}
	// A file where the project's event directory goes fails its store.
	blocked := filepath.Join(t.TempDir(), "events")
	require.NoError(t, os.WriteFile(blocked, nil, 0o600))

	events, connections := newRunEventServices(t.Context(), cfg, filepath.Join(blocked, "project"), t.TempDir())
	assert.Nil(t, events)
	assert.NotNil(t, connections)
}
