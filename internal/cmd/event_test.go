// Copyright The Dagu Authors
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

// A run's namespace store and the default namespace's store, which records the
// connection status changes, open apart: either failing leaves the other,
// and never sends its events there.
func TestRunEventServicesOpenApart(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{EventStore: config.EventStoreConfig{Enabled: true}}
	// A file where an event directory goes fails its store.
	blocked := filepath.Join(t.TempDir(), "events")
	require.NoError(t, os.WriteFile(blocked, nil, 0o600))
	failing := filepath.Join(blocked, "store")

	events, connections := newRunEventServices(t.Context(), cfg, failing, t.TempDir())
	assert.Nil(t, events)
	assert.NotNil(t, connections)

	events, connections = newRunEventServices(t.Context(), cfg, t.TempDir(), failing)
	assert.NotNil(t, events)
	assert.Nil(t, connections, "connection changes went to the namespace's store")

	dir := t.TempDir()
	events, connections = newRunEventServices(t.Context(), cfg, dir, dir)
	assert.NotNil(t, events)
	assert.Same(t, events, connections)
}
