// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package a2apub_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/a2apub"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
	_ "github.com/dagucloud/dagu/v2/internal/runtime/builtin"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidatingResolver(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ok.yaml"), []byte("steps:\n  - run: echo ok\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "nosteps.yaml"), []byte("steps: []\n"), 0o600))
	repo := testutil.NewFileDAGRepository(dir, filedag.WithSkipExamples(true))
	resolve := a2apub.ValidatingResolver(func(ctx context.Context, name string) (*ir.DAG, error) {
		return repo.GetDetails(ctx, name, persis.DAGLoadOptions{})
	})

	dag, err := resolve(t.Context(), "ok")
	require.NoError(t, err)
	assert.Len(t, dag.Steps, 1)

	_, err = resolve(t.Context(), "nosteps")
	require.Error(t, err)
	_, err = resolve(t.Context(), "missing")
	require.Error(t, err)
}
