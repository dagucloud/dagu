// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// With etl.yaml and etl.yml side by side, a lookup of etl finds etl.yaml, so
// reports list that file alone as etl.
func TestCloudReportDAGsListWhatALookupFinds(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t)
	dir := helper.Config.Paths.DAGsDir
	helper.CreateDAGFile(t, dir, "etl", []byte("steps:\n  - run: echo yaml\n"))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "etl.yml"), []byte("steps:\n  - run: echo yml\n"), 0o600))
	found, err := helper.DAGRepository.Locate(t.Context(), "etl")
	require.NoError(t, err)

	files, err := cloudReportDAGs{dags: helper.DAGRepository}.DAGFiles(t.Context())

	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.Equal(t, "etl", files[0].FileName)
	want, err := filepath.EvalSymlinks(found)
	require.NoError(t, err)
	got, err := filepath.EvalSymlinks(files[0].Path)
	require.NoError(t, err)
	assert.Equal(t, want, got)
}
