// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package archive

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/mholt/archives"
)

func TestNewExecutorRequiresCommandMessage(t *testing.T) {
	t.Parallel()

	_, err := newExecutor(context.Background(), ir.Step{
		ExecutorConfig: ir.ExecutorConfig{Type: executorType},
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if got, want := err.Error(), "field 'command': archive: configuration error: command must specify archive operation"; got != want {
		t.Fatalf("unexpected error:\nwant: %s\n got: %s", want, got)
	}
	if !errors.Is(err, ErrConfig) {
		t.Fatalf("expected error to wrap ErrConfig, got %v", err)
	}
}

func TestRunExtractZip(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	sourceArchive := filepath.Join(tempDir, "sample.zip")
	makeZip(t, sourceArchive, map[string]string{
		"greetings/hello.txt": "hello world",
	})

	destDir := filepath.Join(tempDir, "out")

	step := ir.Step{
		Name:     "extract-zip",
		Commands: []ir.CommandEntry{{Command: opExtract}},
		ExecutorConfig: ir.ExecutorConfig{
			Type: executorType,
			Config: map[string]any{
				"source":      sourceArchive,
				"destination": destDir,
				"overwrite":   true,
			},
		},
	}

	exec, err := newExecutor(context.Background(), step)
	if err != nil {
		t.Fatalf("newExecutor: %v", err)
	}

	buf := &bytes.Buffer{}
	exec.SetStdout(buf)

	if err := exec.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	var result extractionResult
	if err := json.Unmarshal(buf.Bytes(), &result); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if result.FilesExtracted != 1 {
		t.Fatalf("expected 1 file extracted, got %d", result.FilesExtracted)
	}

	extracted, err := os.ReadFile(filepath.Join(destDir, "greetings", "hello.txt"))
	if err != nil {
		t.Fatalf("read extracted file: %v", err)
	}
	if string(extracted) != "hello world" {
		t.Fatalf("unexpected file contents %q", extracted)
	}
}

// Setuid, setgid, and sticky bits, which os.Root cannot create files with, do
// not stop the extraction.
func TestExtractFileWithSetuidBit(t *testing.T) {
	t.Parallel()

	for _, format := range testArchiveFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()

			tempDir := t.TempDir()
			dest := filepath.Join(tempDir, "out")
			source := filepath.Join(tempDir, "setuid."+format)
			writeTestArchive(t, source, format, []archiveEntry{
				{name: "bin/tool", body: "echo tool", mode: fs.ModeSetuid | 0o755},
			})

			if err := extractTestArchive(t, source, dest); err != nil {
				t.Fatalf("extract: %v", err)
			}
			got, err := os.ReadFile(filepath.Join(dest, "bin", "tool"))
			if err != nil || string(got) != "echo tool" {
				t.Fatalf("read bin/tool: %q (%v)", got, err)
			}
		})
	}
}

func TestRunCreateTarGzAndList(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	sourceDir := filepath.Join(tempDir, "data")
	if err := os.Mkdir(sourceDir, 0o755); err != nil {
		t.Fatalf("mkdir source: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sourceDir, "a.txt"), []byte("alpha"), 0o644); err != nil {
		t.Fatalf("write a.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sourceDir, "b.txt"), []byte("beta"), 0o644); err != nil {
		t.Fatalf("write b.txt: %v", err)
	}

	destArchive := filepath.Join(tempDir, "bundle.tar.gz")

	createStep := ir.Step{
		Name:     "create-tar",
		Commands: []ir.CommandEntry{{Command: opCreate}},
		ExecutorConfig: ir.ExecutorConfig{
			Type: executorType,
			Config: map[string]any{
				"source":      sourceDir,
				"destination": destArchive,
				"format":      "tar.gz",
			},
		},
	}

	createExec, err := newExecutor(context.Background(), createStep)
	if err != nil {
		t.Fatalf("newExecutor(create): %v", err)
	}

	createOut := &bytes.Buffer{}
	createExec.SetStdout(createOut)

	if err := createExec.Run(context.Background()); err != nil {
		t.Fatalf("create Run: %v", err)
	}

	fs, err := archives.FileSystem(context.Background(), destArchive, nil)
	if err != nil {
		t.Fatalf("FileSystem: %v", err)
	}

	checkFile := func(path, expected string) {
		f, err := fs.Open(path)
		if err != nil {
			t.Fatalf("open %s: %v", path, err)
		}
		defer func() { _ = f.Close() }()
		data, err := io.ReadAll(f)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if string(data) != expected {
			t.Fatalf("unexpected contents for %s: %q", path, data)
		}
	}

	checkFile("data/a.txt", "alpha")
	checkFile("data/b.txt", "beta")

	listStep := ir.Step{
		Name:     "list-archive",
		Commands: []ir.CommandEntry{{Command: opList}},
		ExecutorConfig: ir.ExecutorConfig{
			Type: executorType,
			Config: map[string]any{
				"source": destArchive,
			},
		},
	}
	listExec, err := newExecutor(context.Background(), listStep)
	if err != nil {
		t.Fatalf("newExecutor(list): %v", err)
	}
	listBuf := &bytes.Buffer{}
	listExec.SetStdout(listBuf)

	if err := listExec.Run(context.Background()); err != nil {
		t.Fatalf("list Run: %v", err)
	}

	var listRes listResult
	if err := json.Unmarshal(listBuf.Bytes(), &listRes); err != nil {
		t.Fatalf("decode list result: %v", err)
	}
	if listRes.TotalFiles == 0 {
		t.Fatalf("expected list entries, got zero")
	}
}

func makeZip(t *testing.T, path string, files map[string]string) {
	t.Helper()

	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Errorf("close zip: %v", err)
		}
	}()

	zw := zip.NewWriter(f)
	for name, contents := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create entry %s: %v", name, err)
		}
		if _, err := w.Write([]byte(contents)); err != nil {
			t.Fatalf("write entry %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip writer: %v", err)
	}
}

// Relative source and destination paths name files under the step working
// directory, not the Dagu process directory.
func TestArchiveRelativePathsUseWorkingDir(t *testing.T) {
	workDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workDir, "data"), 0o755); err != nil {
		t.Fatalf("mkdir data: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "data", "a.txt"), []byte("alpha"), 0o644); err != nil {
		t.Fatalf("write a.txt: %v", err)
	}

	run := func(op string, cfg map[string]any) {
		t.Helper()
		step := ir.Step{
			Name:           op,
			Commands:       []ir.CommandEntry{{Command: op}},
			ExecutorConfig: ir.ExecutorConfig{Type: executorType, Config: cfg},
		}
		dag := &ir.DAG{Name: "archive-test", WorkingDir: workDir, WorkingDirExplicit: true}
		ctx := runtime.NewContext(context.Background(), dag, "run-1", "")
		ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))
		exec, err := newExecutor(ctx, step)
		if err != nil {
			t.Fatalf("newExecutor(%s): %v", op, err)
		}
		exec.SetStdout(io.Discard)
		if err := exec.Run(ctx); err != nil {
			t.Fatalf("%s Run: %v", op, err)
		}
	}

	run(opCreate, map[string]any{"source": "data", "destination": "out/data.tar.gz"})
	if _, err := os.Stat(filepath.Join(workDir, "out", "data.tar.gz")); err != nil {
		t.Fatalf("archive not created under the working directory: %v", err)
	}

	run(opExtract, map[string]any{"source": "out/data.tar.gz", "destination": "restored"})
	got, err := os.ReadFile(filepath.Join(workDir, "restored", "data", "a.txt"))
	if err != nil {
		t.Fatalf("extracted file not under the working directory: %v", err)
	}
	if string(got) != "alpha" {
		t.Fatalf("extracted content = %q, want %q", got, "alpha")
	}
}

// Archiving the working directory itself keeps its entries at the archive
// root, as with source "." before relative paths resolved.
func TestArchiveCreateDotSourceKeepsRootEntries(t *testing.T) {
	workDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workDir, "a.txt"), []byte("alpha"), 0o644); err != nil {
		t.Fatalf("write a.txt: %v", err)
	}
	destArchive := filepath.Join(t.TempDir(), "dot.tar.gz")

	step := ir.Step{
		Name:     "create-dot",
		Commands: []ir.CommandEntry{{Command: opCreate}},
		ExecutorConfig: ir.ExecutorConfig{
			Type:   executorType,
			Config: map[string]any{"source": ".", "destination": destArchive},
		},
	}
	dag := &ir.DAG{Name: "archive-test", WorkingDir: workDir, WorkingDirExplicit: true}
	ctx := runtime.NewContext(context.Background(), dag, "run-1", "")
	ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))
	exec, err := newExecutor(ctx, step)
	if err != nil {
		t.Fatalf("newExecutor: %v", err)
	}
	out := &bytes.Buffer{}
	exec.SetStdout(out)
	if err := exec.Run(ctx); err != nil {
		t.Fatalf("create Run: %v", err)
	}

	fsys, err := archives.FileSystem(context.Background(), destArchive, nil)
	if err != nil {
		t.Fatalf("FileSystem: %v", err)
	}
	if _, err := fs.Stat(fsys, "a.txt"); err != nil {
		t.Fatalf("a.txt not at the archive root: %v", err)
	}

	var result struct {
		Source string `json:"source"`
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatalf("decode output: %v", err)
	}
	if result.Source != "." {
		t.Fatalf("output source = %q, want the path as written", result.Source)
	}
}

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

func TestRunHonorsContextCancellationAndReleasesInitCancel(t *testing.T) {
	t.Parallel()

	t.Run("run context canceled", func(t *testing.T) {
		t.Parallel()

		tempDir := t.TempDir()
		source := filepath.Join(tempDir, "sample.zip")
		makeZip(t, source, map[string]string{"hello.txt": "hello"})
		dest := filepath.Join(tempDir, "out")

		exec, err := newExecutor(context.Background(), ir.Step{
			Name:     "extract-canceled",
			Commands: []ir.CommandEntry{{Command: opExtract}},
			ExecutorConfig: ir.ExecutorConfig{
				Type: executorType,
				Config: map[string]any{
					"source":      source,
					"destination": dest,
				},
			},
		})
		if err != nil {
			t.Fatalf("newExecutor: %v", err)
		}
		exec.SetStdout(io.Discard)
		exec.SetStderr(io.Discard)

		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()

		err = exec.Run(canceledCtx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run error = %v, want context.Canceled", err)
		}
		impl := exec.(*executorImpl)
		if got := impl.ExitCode(); got != 14 {
			t.Fatalf("ExitCode = %d, want 14", got)
		}
		if _, statErr := os.Stat(filepath.Join(dest, "hello.txt")); !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("expected no extracted file on canceled Run, stat err = %v", statErr)
		}
	})

	t.Run("kill before run", func(t *testing.T) {
		t.Parallel()

		tempDir := t.TempDir()
		source := filepath.Join(tempDir, "sample.zip")
		makeZip(t, source, map[string]string{"hello.txt": "hello"})
		dest := filepath.Join(tempDir, "out")

		exec, err := newExecutor(context.Background(), ir.Step{
			Name:     "extract-killed",
			Commands: []ir.CommandEntry{{Command: opExtract}},
			ExecutorConfig: ir.ExecutorConfig{
				Type: executorType,
				Config: map[string]any{
					"source":            source,
					"destination":       dest,
					"continue_on_error": true,
				},
			},
		})
		if err != nil {
			t.Fatalf("newExecutor: %v", err)
		}
		exec.SetStdout(io.Discard)
		exec.SetStderr(io.Discard)

		if err := exec.Kill(nil); err != nil {
			t.Fatalf("Kill: %v", err)
		}

		err = exec.Run(context.Background())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run error = %v, want context.Canceled", err)
		}
		if got := exec.(*executorImpl).ExitCode(); got != 14 {
			t.Fatalf("ExitCode = %d, want 14", got)
		}
	})

	t.Run("normal run releases init cancel", func(t *testing.T) {
		t.Parallel()

		tempDir := t.TempDir()
		source := filepath.Join(tempDir, "sample.zip")
		makeZip(t, source, map[string]string{"hello.txt": "hello"})
		dest := filepath.Join(tempDir, "out")

		exec, err := newExecutor(context.Background(), ir.Step{
			Name:     "extract-ok",
			Commands: []ir.CommandEntry{{Command: opExtract}},
			ExecutorConfig: ir.ExecutorConfig{
				Type: executorType,
				Config: map[string]any{
					"source":      source,
					"destination": dest,
				},
			},
		})
		if err != nil {
			t.Fatalf("newExecutor: %v", err)
		}
		exec.SetStdout(io.Discard)
		exec.SetStderr(io.Discard)

		if err := exec.Run(context.Background()); err != nil {
			t.Fatalf("Run: %v", err)
		}
		impl := exec.(*executorImpl)
		if !errors.Is(impl.ctx.Err(), context.Canceled) {
			t.Fatalf("executor internal context not canceled after Run: err = %v", impl.ctx.Err())
		}
	})
}

func TestExtractSanitizeArchivePathSecurityAndNormalization(t *testing.T) {
	t.Parallel()

	rejectCases := []struct {
		name      string
		entryName string
		opts      map[string]any
	}{
		{
			name:      "traversal with strip_components",
			entryName: "../outside.txt",
			opts:      map[string]any{"strip_components": 1},
		},
		{
			name:      "traversal with preserve_paths false",
			entryName: "../outside.txt",
			opts:      map[string]any{"preserve_paths": false},
		},
		{
			name:      "nested traversal with preserve_paths false",
			entryName: "a/../../outside.txt",
			opts:      map[string]any{"preserve_paths": false},
		},
		{
			name:      "absolute entry path",
			entryName: "/etc/passwd",
			opts:      nil,
		},
		{
			name:      "absolute entry path with preserve_paths false",
			entryName: "/etc/passwd",
			opts:      map[string]any{"preserve_paths": false},
		},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tempDir := t.TempDir()
			source := filepath.Join(tempDir, "unsafe.tar")
			dest := filepath.Join(tempDir, "out")
			writeTestArchive(t, source, "tar", []archiveEntry{
				{name: tc.entryName, body: "payload"},
			})

			_, err := extractTestArchiveWith(t, source, dest, tc.opts)
			if !errors.Is(err, ErrCorrupted) {
				t.Fatalf("extract(%q) error = %v, want ErrCorrupted", tc.entryName, err)
			}
		})
	}

	t.Run("normalizes redundant dot and slash segments before strip_components", func(t *testing.T) {
		t.Parallel()

		tempDir := t.TempDir()
		source := filepath.Join(tempDir, "nested.tar")
		dest := filepath.Join(tempDir, "out")
		writeTestArchive(t, source, "tar", []archiveEntry{
			{name: "././root/alpha.txt", body: "alpha"},
			{name: "root//sub/beta.txt", body: "beta"},
		})

		if _, err := extractTestArchiveWith(t, source, dest, map[string]any{"strip_components": 1}); err != nil {
			t.Fatalf("extract strip=1: %v", err)
		}
		requireContent(t, filepath.Join(dest, "alpha.txt"), "alpha")
		requireContent(t, filepath.Join(dest, "sub", "beta.txt"), "beta")

		dest2 := filepath.Join(tempDir, "out2")
		if _, err := extractTestArchiveWith(t, source, dest2, map[string]any{"strip_components": 2}); err != nil {
			t.Fatalf("extract strip=2: %v", err)
		}
		requireContent(t, filepath.Join(dest2, "beta.txt"), "beta")
	})

	t.Run("stripped directory entry with preserve_paths false is skipped cleanly", func(t *testing.T) {
		t.Parallel()

		if rel, err := sanitizeArchivePath("root/", 1, false); err != nil || rel != "" {
			t.Fatalf("sanitizeArchivePath(\"root/\", 1, false) = (%q, %v), want (\"\", nil)", rel, err)
		}

		tempDir := t.TempDir()
		source := filepath.Join(tempDir, "dir.tar")
		dest := filepath.Join(tempDir, "out")

		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		if err := tw.WriteHeader(&tar.Header{Name: "root/", Mode: 0o755, Typeflag: tar.TypeDir}); err != nil {
			t.Fatalf("write dir header: %v", err)
		}
		const payload = "ok"
		if err := tw.WriteHeader(&tar.Header{Name: "root/file.txt", Mode: 0o644, Typeflag: tar.TypeReg, Size: int64(len(payload))}); err != nil {
			t.Fatalf("write file header: %v", err)
		}
		if _, err := tw.Write([]byte(payload)); err != nil {
			t.Fatalf("write file body: %v", err)
		}
		if err := tw.Close(); err != nil {
			t.Fatalf("close tar: %v", err)
		}
		if err := os.WriteFile(source, buf.Bytes(), 0o600); err != nil {
			t.Fatalf("write archive: %v", err)
		}

		if _, err := extractTestArchiveWith(t, source, dest, map[string]any{
			"strip_components": 1,
			"preserve_paths":   false,
		}); err != nil {
			t.Fatalf("extract: %v", err)
		}
		requireContent(t, filepath.Join(dest, "file.txt"), payload)
	})
}
