// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/require"
)

func TestBaseConfigLoadError(t *testing.T) {
	t.Parallel()
	good := []byte("steps: [{run: echo ok}]\n")
	path := filepath.Join(t.TempDir(), "dag.yaml")

	for _, base := range []string{
		"steps: [\n",
		"name: [1]\n",
		"steps: 123\n",
		"defaults: 123\n",
		"actions: {example: {}}\n",
	} {
		_, err := spec.LoadYAML(t.Context(), good, spec.WithName("example"), spec.WithBaseConfigContent([]byte(base)))
		require.ErrorIs(t, err, spec.ErrBaseConfig, "%q", base)
		_, err = spec.LoadYAMLAt(t.Context(), good, path, spec.WithBaseConfig(createTempYAMLFile(t, base)))
		require.ErrorIs(t, err, spec.ErrBaseConfig, "%q", base)
	}

	// A directory cannot be read as a file.
	_, err := spec.LoadYAMLAt(t.Context(), good, path, spec.WithBaseConfig(t.TempDir()))
	require.ErrorIs(t, err, spec.ErrBaseConfig)

	// A workspace base config is a base config too.
	workspaces := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(workspaces, "ops"), 0o750))
	inOps := append([]byte("labels: [workspace=ops]\n"), good...)
	for _, base := range []string{"steps: [\n", "name: [1]\n", "steps: 123\n"} {
		require.NoError(t, os.WriteFile(filepath.Join(workspaces, "ops", "base.yaml"), []byte(base), 0o600))
		_, err = spec.LoadYAMLAt(t.Context(), inOps, path, spec.WithWorkspaceBaseConfigDir(workspaces))
		require.ErrorIs(t, err, spec.ErrBaseConfig, "%q", base)
	}

	_, err = spec.LoadYAMLAt(t.Context(), []byte("name: [1]\n"), path, spec.WithBaseConfig(createTempYAMLFile(t, "env: {A: b}\n")))
	require.Error(t, err)
	require.NotErrorIs(t, err, spec.ErrBaseConfig)
}
