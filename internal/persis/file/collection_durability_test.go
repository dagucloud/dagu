// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/stretchr/testify/require"
)

// The first write to a collection creates its directory, and any missing
// parents, while taking the record's lock, then the record's own directory.
// Each new entry must reach stable storage with the record.
func TestCollectionPutDurable(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "server", "queues")
	col := NewCollection(root)
	var synced []string
	fileutil.OnSyncDirForTest(t, func(path string) error {
		synced = append(synced, path)
		return nil
	})

	require.NoError(t, col.Put(context.Background(), &persis.Record{
		ID: "default/item-1", Data: []byte(`{"id":"item-1"}`),
	}))

	for _, dir := range []string{parent, filepath.Dir(root), root, filepath.Join(root, "default")} {
		require.Contains(t, synced, dir)
	}
}
