// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package archive

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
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

func TestRunCreateZipCompresses(t *testing.T) {
	t.Parallel()

	content := strings.Repeat("2026-12-25 INFO request served\n", 1000)
	for _, tt := range []struct {
		name   string
		config map[string]any
		method uint16
	}{
		{name: "Default", method: zip.Deflate},
		{name: "Level", config: map[string]any{"compression_level": 9}, method: zip.Deflate},
		{name: "LevelZeroStores", config: map[string]any{"compression_level": 0}, method: zip.Store},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tempDir := t.TempDir()
			source := filepath.Join(tempDir, "app.log")
			if err := os.WriteFile(source, []byte(content), 0o600); err != nil {
				t.Fatalf("write source: %v", err)
			}
			destination := filepath.Join(tempDir, "logs.zip")
			config := map[string]any{"source": source, "destination": destination}
			maps.Copy(config, tt.config)

			exec, err := newExecutor(context.Background(), ir.Step{
				Name:           "create-zip",
				Commands:       []ir.CommandEntry{{Command: opCreate}},
				ExecutorConfig: ir.ExecutorConfig{Type: executorType, Config: config},
			})
			if err != nil {
				t.Fatalf("newExecutor: %v", err)
			}
			exec.SetStdout(io.Discard)
			if err := exec.Run(context.Background()); err != nil {
				t.Fatalf("Run: %v", err)
			}

			reader, err := zip.OpenReader(destination)
			if err != nil {
				t.Fatalf("open zip: %v", err)
			}
			defer func() { _ = reader.Close() }()
			if len(reader.File) != 1 {
				t.Fatalf("zip has %d entries, want 1", len(reader.File))
			}
			file := reader.File[0]
			if file.Method != tt.method {
				t.Errorf("method = %d, want %d (%d of %d bytes)", file.Method, tt.method, file.CompressedSize64, file.UncompressedSize64)
			}
			entry, err := file.Open()
			if err != nil {
				t.Fatalf("open entry: %v", err)
			}
			defer func() { _ = entry.Close() }()
			if got, err := io.ReadAll(entry); err != nil || string(got) != content {
				t.Errorf("entry has %d bytes (%v), want the %d of the source", len(got), err, len(content))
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

func TestRunCreateFailsWhenArchiveWriteFails(t *testing.T) {
	t.Parallel()

	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("/dev/full is not available")
	}
	for _, format := range []string{"zip", "tar", "tar.gz"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()

			source := filepath.Join(t.TempDir(), "a.txt")
			if err := os.WriteFile(source, []byte("alpha"), 0o600); err != nil {
				t.Fatalf("write source: %v", err)
			}
			exec, err := newExecutor(context.Background(), ir.Step{
				Name:     "create",
				Commands: []ir.CommandEntry{{Command: opCreate}},
				ExecutorConfig: ir.ExecutorConfig{
					Type: executorType,
					Config: map[string]any{
						"source":      source,
						"destination": "/dev/full",
						"format":      format,
					},
				},
			})
			if err != nil {
				t.Fatalf("newExecutor: %v", err)
			}
			exec.SetStdout(io.Discard)
			if err := exec.Run(context.Background()); !errors.Is(err, ErrCreate) && !errors.Is(err, ErrDestination) {
				t.Fatalf("Run error = %v, want ErrCreate or ErrDestination", err)
			}
		})
	}
}

// A create that fails leaves the archive of an earlier run as it was, and
// leaves no unfinished archive behind.
func TestRunCreateFailureKeepsDestination(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		format string
		files  []archives.FileInfo
	}{
		{name: "SourceFails", format: "tar", files: []archives.FileInfo{failingFile(t)}},
		{name: "FormatCannotCreate", format: "7z"},
	} {
		for _, existing := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/Existing=%t", tt.name, existing), func(t *testing.T) {
				t.Parallel()

				dir := t.TempDir()
				destination := filepath.Join(dir, "backup.tar")
				if existing {
					if err := os.WriteFile(destination, []byte("earlier archive"), 0o600); err != nil {
						t.Fatalf("write destination: %v", err)
					}
				}
				format, err := formatFromString(tt.format, -1)
				if err != nil {
					t.Fatalf("formatFromString: %v", err)
				}

				e := &executorImpl{destPath: destination}
				if err := e.writeArchive(context.Background(), format, tt.files); !errors.Is(err, ErrCreate) {
					t.Fatalf("writeArchive error = %v, want ErrCreate", err)
				}

				entries, err := os.ReadDir(dir)
				if err != nil {
					t.Fatalf("read dir: %v", err)
				}
				if !existing {
					if len(entries) != 0 {
						t.Fatalf("directory holds %v, want nothing", entries)
					}
					return
				}
				if len(entries) != 1 {
					t.Fatalf("directory holds %v, want only the earlier archive", entries)
				}
				if got, err := os.ReadFile(destination); err != nil || string(got) != "earlier archive" {
					t.Fatalf("destination = %q (%v), want the earlier archive", got, err)
				}
			})
		}
	}
}

// failingFile is a source file that disappears before it is packed.
func failingFile(t *testing.T) archives.FileInfo {
	t.Helper()

	path := filepath.Join(t.TempDir(), "gone.txt")
	if err := os.WriteFile(path, []byte("alpha"), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat source: %v", err)
	}
	return archives.FileInfo{
		FileInfo:      info,
		NameInArchive: "gone.txt",
		Open:          func() (fs.File, error) { return nil, fs.ErrNotExist },
	}
}

// Replacing an archive keeps its mode, and a destination that is a symbolic
// link stays one.
func TestRunCreateReplacesThroughSymlink(t *testing.T) {
	t.Parallel()

	if goruntime.GOOS == "windows" {
		t.Skip("file modes and symbolic links differ on Windows")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(source, []byte("alpha"), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	target := filepath.Join(dir, "backup-1.zip")
	if err := os.WriteFile(target, []byte("earlier archive"), 0o600); err != nil {
		t.Fatalf("write target: %v", err)
	}
	if err := os.Chmod(target, 0o662); err != nil { //nolint:gosec // a mode the usual umask would narrow
		t.Fatalf("chmod target: %v", err)
	}
	destination := filepath.Join(dir, "latest.zip")
	if err := os.Symlink(filepath.Base(target), destination); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	exec, err := newExecutor(context.Background(), ir.Step{
		Name:     "create",
		Commands: []ir.CommandEntry{{Command: opCreate}},
		ExecutorConfig: ir.ExecutorConfig{
			Type:   executorType,
			Config: map[string]any{"source": source, "destination": destination},
		},
	})
	if err != nil {
		t.Fatalf("newExecutor: %v", err)
	}
	exec.SetStdout(io.Discard)
	if err := exec.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if link, err := os.Readlink(destination); err != nil || link != filepath.Base(target) {
		t.Errorf("destination links to %q (%v), want %q", link, err, filepath.Base(target))
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatalf("stat target: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o662 {
		t.Errorf("mode = %o, want 662", got)
	}
	reader, err := zip.OpenReader(target)
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	defer func() { _ = reader.Close() }()
	if len(reader.File) != 1 || reader.File[0].Name != "a.txt" {
		t.Errorf("zip entries = %v, want a.txt", reader.File)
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

// Canceling the run context, or calling Kill before Run, stops the step
// before it extracts anything and reports the canceled exit code.
func TestRunCancel(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		run  func(t *testing.T, exec executor.Executor) error
	}{
		{name: "RunContext", run: func(_ *testing.T, exec executor.Executor) error {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return exec.Run(ctx)
		}},
		{name: "KillBeforeRun", run: func(t *testing.T, exec executor.Executor) error {
			if err := exec.Kill(os.Interrupt); err != nil {
				t.Fatalf("Kill: %v", err)
			}
			return exec.Run(context.Background())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tempDir := t.TempDir()
			source := filepath.Join(tempDir, "sample.zip")
			makeZip(t, source, map[string]string{"hello.txt": "hello"})
			dest := filepath.Join(tempDir, "out")
			exec, err := newExecutor(context.Background(), ir.Step{
				Name:     "extract",
				Commands: []ir.CommandEntry{{Command: opExtract}},
				ExecutorConfig: ir.ExecutorConfig{
					Type:   executorType,
					Config: map[string]any{"source": source, "destination": dest},
				},
			})
			if err != nil {
				t.Fatalf("newExecutor: %v", err)
			}
			exec.SetStdout(io.Discard)
			exec.SetStderr(io.Discard)

			if err := tc.run(t, exec); !errors.Is(err, context.Canceled) {
				t.Fatalf("Run: %v, want context.Canceled", err)
			}
			if got := exec.(executor.ExitCoder).ExitCode(); got != 14 {
				t.Fatalf("ExitCode = %d, want 14", got)
			}
			if _, err := os.Stat(filepath.Join(dest, "hello.txt")); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("hello.txt was extracted (%v)", err)
			}
		})
	}
}

// A name that climbs out through ".." fails even when strip_components or
// preserve_paths would turn it into a local path.
func TestExtractRejectsEscapingNames(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		entry string
		opts  map[string]any
	}{
		{name: "Stripped", entry: "../outside.txt", opts: map[string]any{"strip_components": 1}},
		{name: "Flattened", entry: "../outside.txt", opts: map[string]any{"preserve_paths": false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tempDir := t.TempDir()
			source := filepath.Join(tempDir, "unsafe.tar")
			writeTestArchive(t, source, "tar", []archiveEntry{{name: tc.entry, body: "payload"}})

			_, err := extractTestArchiveWith(t, source, filepath.Join(tempDir, "out"), tc.opts)
			if !errors.Is(err, ErrCorrupted) {
				t.Fatalf("extract %q: %v, want ErrCorrupted", tc.entry, err)
			}
		})
	}
}

// strip_components counts the components of the cleaned name, so ".", empty
// components, and the leading "/" of an absolute name are not stripped in
// place of directories.
func TestExtractStripCleansNames(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	source := filepath.Join(tempDir, "names.tar")
	dest := filepath.Join(tempDir, "out")
	writeTestArchive(t, source, "tar", []archiveEntry{
		{name: "././a/b/one.txt", body: "one"},
		{name: "a//b/two.txt", body: "two"},
		{name: "/a/b/three.txt", body: "three"},
	})

	if _, err := extractTestArchiveWith(t, source, dest, map[string]any{"strip_components": 2}); err != nil {
		t.Fatalf("extract: %v", err)
	}
	requireContent(t, filepath.Join(dest, "one.txt"), "one")
	requireContent(t, filepath.Join(dest, "two.txt"), "two")
	requireContent(t, filepath.Join(dest, "three.txt"), "three")
}

// The filters select archive entries even when the directory they match
// is absent from the extracted path.
func TestExtractFiltersArchivePaths(t *testing.T) {
	t.Parallel()

	for _, format := range testArchiveFormats {
		for _, tc := range []struct {
			name string
			opts map[string]any
			want string
		}{
			{"Strip", map[string]any{"strip_components": 1, "include": []string{"release/**/*.txt"}}, "docs/readme.txt"},
			{"Flatten", map[string]any{"preserve_paths": false, "exclude": []string{"drafts/**"}}, "readme.txt"},
		} {
			t.Run(format+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				dir := t.TempDir()
				source := filepath.Join(dir, "bundle."+format)
				dest := filepath.Join(dir, "out")
				writeTestArchive(t, source, format, []archiveEntry{
					{name: "./release/docs/readme.txt", body: "published"},
					{name: "drafts/docs/notes.txt", body: "draft"},
				})

				result, err := extractTestArchiveWith(t, source, dest, tc.opts)
				if err != nil {
					t.Fatalf("extract: %v", err)
				}
				if result.FilesExtracted != 1 || result.FilesSkipped != 1 {
					t.Fatalf("extracted %d, skipped %d, want 1 each", result.FilesExtracted, result.FilesSkipped)
				}
				requireContent(t, filepath.Join(dest, tc.want), "published")
			})
		}
	}
}
