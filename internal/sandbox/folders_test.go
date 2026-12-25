// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox_test

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

func TestOpenRegularFile(t *testing.T) {
	t.Parallel()

	folders := sandbox.NewFolders(t.TempDir())
	dir := t.TempDir()
	path := filepath.Join(dir, "output")
	require.NoError(t, os.WriteFile(path, []byte("ok"), 0o600))

	file, err := folders.OpenRegularFile(path)
	require.NoError(t, err)
	data, err := io.ReadAll(file)
	require.NoError(t, err)
	require.NoError(t, file.Close())
	assert.Equal(t, "ok", string(data))

	_, err = folders.OpenRegularFile(dir)
	require.EqualError(t, err, dir+" is not a regular file")
}
