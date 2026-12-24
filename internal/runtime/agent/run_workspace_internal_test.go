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
	declared := []string{"was-dir", "was-file/x", "was-linked-dir/x", "was-linked-file", "was-read-only", "same/x"}
	for _, name := range declared {
		write(filepath.Join(source, name), "new")
	}
	write(filepath.Join(dir, "was-dir", "x"), "old")
	write(filepath.Join(dir, "was-file"), "old")
	write(filepath.Join(dir, "was-read-only"), "old")
	require.NoError(t, os.Chmod(filepath.Join(dir, "was-read-only"), 0o400))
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
		filepath.Join(dir, "was-read-only"): "new",
		filepath.Join(dir, "same", "x"):     "new", filepath.Join(dir, "same", "kept"): "kept",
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

// A run that waited on a worker has older files in its own directory, which
// are not those that a person reviewed.
func TestResumeAfterWaitElsewhere(t *testing.T) {
	t.Parallel()

	own, waited := t.TempDir(), t.TempDir()
	for _, dir := range []string{own, waited} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "input.txt"), nil, 0o600))
	}
	for _, target := range []ir.DAGRunStatus{
		{Status: ir.Queued, Resume: true},
		// The start of the resume failed, so no step waits any more.
		{Status: ir.Waiting},
		{Status: ir.Queued, Nodes: []*ir.Node{{Status: ir.NodeWaiting}}},
	} {
		target.WorkingDir = waited
		a := &Agent{
			dag:         &ir.DAG{Steps: []ir.Step{{Dependencies: []string{"input.txt"}}}},
			retryTarget: &target,
		}
		_, err := a.prepareWorkDir(t.Context(), workDirAttempt{dir: own})
		require.ErrorContains(t, err, "the files that the run waited with in "+waited+" are gone")
	}
}

// A DAG that declares no file goes on in any directory. Only a temporary one
// that is gone had files of the parent of a child that waited there.
func TestResumeWithoutDeclaration(t *testing.T) {
	t.Parallel()

	waited := filepath.Join(t.TempDir(), "dagu-workspace-1", "workspace")
	resume := func(waited string) error {
		a := &Agent{
			dag:         &ir.DAG{},
			retryTarget: &ir.DAGRunStatus{Status: ir.Queued, Resume: true, WorkingDir: waited},
		}
		_, err := a.prepareWorkDir(t.Context(), workDirAttempt{dir: t.TempDir()})
		return err
	}

	require.ErrorContains(t, resume(waited), "the files that the run waited with in "+waited+" are gone")
	require.NoError(t, resume(filepath.Join(t.TempDir(), "gone")))
	// The working_dir of a DAG can have such a name.
	require.NoError(t, os.MkdirAll(waited, 0o750))
	require.NoError(t, resume(waited))
}
