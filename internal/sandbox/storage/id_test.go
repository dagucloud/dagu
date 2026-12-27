// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package storage_test

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

// The processes that share a folder of sandboxes get one ID for it, also
// when they ask at once, and keep it; another folder has another ID.
func TestHostID(t *testing.T) {
	t.Parallel()
	shared := storage.Host{Dir: t.TempDir()}
	ids := make([]string, 8)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			id, err := shared.ID()
			assert.NoError(t, err)
			ids[i] = id
		})
	}
	wg.Wait()
	for _, id := range ids {
		assert.Equal(t, ids[0], id)
	}
	again, err := storage.Host{Dir: shared.Dir, Namespaces: true}.ID()
	require.NoError(t, err)
	assert.Equal(t, ids[0], again)

	other, err := storage.Host{Dir: t.TempDir()}.ID()
	require.NoError(t, err)
	assert.NotEqual(t, ids[0], other)
}
