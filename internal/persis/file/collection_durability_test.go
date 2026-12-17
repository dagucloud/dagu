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

func TestCollectionWriteFileSyncsCreatedParentDirs(t *testing.T) {
	baseDir := t.TempDir()
	col := NewCollection(baseDir)

	var synced []string
	fileutil.OnSyncDirForTest(t, func(path string) error {
		synced = append(synced, filepath.Clean(path))
		return nil
	})

	rec := &persis.Record{
		ID:   "queue/my-queue/item-1",
		Data: []byte(`{"id":"item-1"}`),
	}
	require.NoError(t, col.Put(context.Background(), rec))

	leafDir := filepath.Join(baseDir, "queue", "my-queue")
	queueDir := filepath.Join(baseDir, "queue")
	require.Contains(t, synced, leafDir, "WriteFileAtomicChecked must sync leaf directory")
	require.Contains(t, synced, queueDir, "writeFile must sync newly created queue directory")
	require.Contains(t, synced, baseDir, "writeFile must sync base directory when queue dir is created")
}
