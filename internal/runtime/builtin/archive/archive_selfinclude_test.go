// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package archive

import (
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/mholt/archives"
)

// An archive written inside its source directory is left out of itself, so a
// step that runs again, as a retry or a repeat does, does not pack the
// archive it wrote before.
func TestArchiveCreateLeavesDestinationOutOfItself(t *testing.T) {
	workDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workDir, "data"), 0o755); err != nil {
		t.Fatalf("mkdir data: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "data", "a.txt"), []byte("alpha"), 0o644); err != nil {
		t.Fatalf("write a.txt: %v", err)
	}

	for run := 1; run <= 2; run++ {
		step := ir.Step{
			Name:     "create",
			Commands: []ir.CommandEntry{{Command: opCreate}},
			ExecutorConfig: ir.ExecutorConfig{
				Type:   executorType,
				Config: map[string]any{"source": "data", "destination": "data/data.tar.gz"},
			},
		}
		dag := &ir.DAG{Name: "archive-test", WorkingDir: workDir, WorkingDirExplicit: true}
		ctx := runtime.NewContext(context.Background(), dag, "run-1", "")
		ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))
		exec, err := newExecutor(ctx, step)
		if err != nil {
			t.Fatalf("newExecutor: %v", err)
		}
		exec.SetStdout(io.Discard)
		if err := exec.Run(ctx); err != nil {
			t.Fatalf("create run %d: %v", run, err)
		}
	}

	fsys, err := archives.FileSystem(context.Background(), filepath.Join(workDir, "data", "data.tar.gz"), nil)
	if err != nil {
		t.Fatalf("FileSystem: %v", err)
	}
	if _, err := fs.Stat(fsys, "data/a.txt"); err != nil {
		t.Fatalf("data/a.txt missing from the archive: %v", err)
	}
	if _, err := fs.Stat(fsys, "data/data.tar.gz"); err == nil {
		t.Fatal("the archive holds a copy of itself")
	}
}
