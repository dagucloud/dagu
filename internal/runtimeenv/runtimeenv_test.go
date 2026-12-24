// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtimeenv_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/buildenv"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtimeenv"
	"github.com/stretchr/testify/require"
)

func TestResolveUsesCompletedRuntimeSnapshot(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	dotenvPath := filepath.Join(workDir, ".env")
	require.NoError(t, os.WriteFile(dotenvPath, []byte("VALUE=first\n"), 0o600))

	dag := &ir.DAG{
		WorkingDir: workDir,
		Dotenv:     []string{".env"},
		Env:        []string{"DECLARED=value"},
	}
	resolved, err := runtimeenv.Resolve(context.Background(), dag)
	require.NoError(t, err)
	require.Equal(t, "first", buildenv.ToMap(resolved.Env)["VALUE"])
	require.Equal(t, []string{"DECLARED=value"}, dag.Env)

	dag.Env = resolved.Env
	dag.RuntimeResolved = true
	require.NoError(t, os.WriteFile(dotenvPath, []byte("VALUE=second\n"), 0o600))

	reused, err := runtimeenv.Resolve(context.Background(), dag)
	require.NoError(t, err)
	require.Equal(t, "first", buildenv.ToMap(reused.Env)["VALUE"])
}

// The entries resolve one by one, so their order decides which references
// between dotenv values find a value.
func TestResolveDotenvOrder(t *testing.T) {
	t.Parallel()

	var want []string
	for name := 'a'; name <= 'z'; name++ {
		want = append(want, fmt.Sprintf("name_%c=first", name))
	}
	backwards := slices.Clone(want)
	slices.Reverse(backwards)
	// A later file wins, since its entries come last.
	want = append(want, "name_a=second", "name_b=second")

	workDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(workDir, ".env"), []byte(strings.Join(backwards, "\n")), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "later.env"), []byte("name_b=second\nname_a=second\n"), 0o600))

	resolved, err := runtimeenv.Resolve(t.Context(), &ir.DAG{WorkingDir: workDir, Dotenv: []string{"later.env"}})
	require.NoError(t, err)
	require.Equal(t, want, resolved.Env)
}
