// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A file is the library's when the library is the innermost DAG root that
// holds it, so a namespace directory inside the library keeps its own files.
func TestInLibraryDirInnermostRoot(t *testing.T) {
	library := t.TempDir()
	namespaces := filepath.Join(library, "namespaces")
	write := func(path string) string {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte("steps: []\n"), 0o600))
		return path
	}
	a := &API{config: &config.Config{Paths: config.PathsConfig{
		AltDAGsDir:    library,
		NamespacesDir: namespaces,
		DAGsDir:       filepath.Join(t.TempDir(), "dags"),
	}}}

	assert.True(t, a.inLibraryDir(write(filepath.Join(library, "etl.yaml"))))
	assert.False(t, a.inLibraryDir(write(filepath.Join(namespaces, "infra", "etl.yaml"))))
	assert.False(t, a.inLibraryDir(write(filepath.Join(t.TempDir(), "elsewhere.yaml"))))
}
