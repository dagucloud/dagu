// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/persis"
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
	assertSameFile(t, found, files[0].Path)
}

// With etl.YAML and etl.YML side by side, reports list the file a lookup of
// etl finds, or none where the file system tells case apart and the lookup
// finds neither, never two entries for etl.
func TestCloudReportDAGsListUppercaseExtensions(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t)
	dir := helper.Config.Paths.DAGsDir
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "etl.YAML"), []byte("steps:\n  - run: echo yaml\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "etl.YML"), []byte("steps:\n  - run: echo yml\n"), 0o600))

	files, err := cloudReportDAGs{dags: helper.DAGRepository}.DAGFiles(t.Context())
	require.NoError(t, err)

	found, err := helper.DAGRepository.Locate(t.Context(), "etl")
	if errors.Is(err, persis.ErrDAGNotFound) {
		assert.Empty(t, files)
		return
	}
	require.NoError(t, err)
	require.Len(t, files, 1)
	assertSameFile(t, found, files[0].Path)
}

// assertSameFile asserts that both paths name one file. Where the file system
// ignores case, a lookup names the file as it was asked for, so the files are
// compared, not their names.
func assertSameFile(t *testing.T, want, got string) {
	t.Helper()
	wantInfo, err := os.Stat(want)
	require.NoError(t, err)
	gotInfo, err := os.Stat(got)
	require.NoError(t, err)
	assert.True(t, os.SameFile(wantInfo, gotInfo), "listed %s, lookup found %s", got, want)
}
