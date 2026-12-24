// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	runtimeexec "github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/runstate"
	"github.com/dagucloud/dagu/v2/internal/runtime/workspacebundle"
	"github.com/stretchr/testify/require"
)

// A step may leave anything at the path of a declared file. The file replaces
// it, and nothing is written through a link that leads out of the directory.
func TestOverlayWorkspace(t *testing.T) {
	t.Parallel()

	write := func(path, content string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	source, dir, outside := t.TempDir(), filepath.Join(t.TempDir(), "work"), t.TempDir()
	declared := []string{"was-dir", "was-file/x", "was-linked-dir/x", "was-linked-file", "same/x"}
	for _, name := range declared {
		write(filepath.Join(source, name), "new")
	}
	write(filepath.Join(dir, "was-dir", "x"), "old")
	write(filepath.Join(dir, "was-file"), "old")
	write(filepath.Join(dir, "same", "x"), "old")
	write(filepath.Join(dir, "same", "kept"), "kept")
	write(filepath.Join(outside, "x"), "outside")
	for _, link := range [][2]string{{outside, "was-linked-dir"}, {filepath.Join(outside, "x"), "was-linked-file"}} {
		if err := os.Symlink(link[0], filepath.Join(dir, link[1])); err != nil {
			t.Skipf("no symbolic links here: %v", err)
		}
	}

	descriptor, archive, err := workspacebundle.PackDirectory(source, workspacebundle.PackOptions{
		DAGPath: "dag.yaml", DAGData: []byte("steps: []"), Includes: declared,
	})
	require.NoError(t, err)
	require.NoError(t, overlayWorkspace(&runtimeexec.WorkspaceSeed{Descriptor: *descriptor, Archive: archive}, dir))

	for path, want := range map[string]string{
		filepath.Join(dir, "was-dir"): "new", filepath.Join(dir, "was-file", "x"): "new",
		filepath.Join(dir, "was-linked-dir", "x"): "new", filepath.Join(dir, "was-linked-file"): "new",
		filepath.Join(dir, "same", "x"): "new", filepath.Join(dir, "same", "kept"): "kept",
		filepath.Join(outside, "x"): "outside",
	} {
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, want, string(got), path)
	}
	left, err := os.ReadDir(filepath.Dir(dir))
	require.NoError(t, err)
	require.Len(t, left, 1, "the temporary copy stays")
}

type workDirAttempt struct {
	runstate.Attempt
	dir string
}

func (a workDirAttempt) MaterializeWorkDir(context.Context) (string, error) { return a.dir, nil }

// A run that waited in a temporary directory, such as an inline child of an
// earlier version, has no files in its own directory. It gets the declared
// ones when it goes on there.
func TestResumeInEmptyWorkDir(t *testing.T) {
	t.Parallel()

	source, dir := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(source, "input.txt"), []byte("input"), 0o600))
	descriptor, archive, err := workspacebundle.PackDirectory(source, workspacebundle.PackOptions{
		DAGPath: "dag.yaml", DAGData: []byte("steps: []"), Includes: []string{"input.txt"},
	})
	require.NoError(t, err)
	a := &Agent{
		dag:           &ir.DAG{},
		workspaceSeed: &runtimeexec.WorkspaceSeed{Descriptor: *descriptor, Archive: archive},
		retryTarget:   &ir.DAGRunStatus{Status: ir.Queued, Resume: true},
	}

	_, err = a.prepareWorkDir(t.Context(), workDirAttempt{dir: dir})
	require.NoError(t, err)
	got, err := os.ReadFile(filepath.Join(dir, "input.txt"))
	require.NoError(t, err)
	require.Equal(t, "input", string(got))
}
