// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package archive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

type hardlinkTestEntry struct {
	name   string
	target string
	body   string
}

func writeHardlinkTestArchive(t *testing.T, path, format string, entries []hardlinkTestEntry) {
	t.Helper()
	var buf bytes.Buffer
	var out io.Writer = &buf
	var gz *gzip.Writer
	if format == "tar.gz" {
		gz = gzip.NewWriter(out)
		out = gz
	}
	tw := tar.NewWriter(out)
	for _, entry := range entries {
		header := &tar.Header{Name: entry.name, Mode: 0o644, Size: int64(len(entry.body)), Typeflag: tar.TypeReg}
		if entry.target != "" {
			header.Typeflag = tar.TypeLink
			header.Linkname = entry.target
			header.Size = 0
		}
		if err := tw.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if entry.target == "" {
			if _, err := io.WriteString(tw, entry.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if gz != nil {
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func extractHardlinkTestArchive(t *testing.T, source, dest string, opts map[string]any) (extractionResult, error) {
	t.Helper()
	cfg := map[string]any{"source": source, "destination": dest}
	for name, value := range opts {
		cfg[name] = value
	}
	exec, err := newExecutor(context.Background(), ir.Step{
		Name: "extract-hardlinks", Commands: []ir.CommandEntry{{Command: opExtract}},
		ExecutorConfig: ir.ExecutorConfig{Type: executorType, Config: cfg},
	})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	exec.SetStdout(&out)
	exec.SetStderr(io.Discard)
	err = exec.Run(context.Background())
	var result extractionResult
	if err == nil {
		if decodeErr := json.Unmarshal(out.Bytes(), &result); decodeErr != nil {
			t.Fatal(decodeErr)
		}
	}
	return result, err
}

func TestExtractHardlinks(t *testing.T) {
	t.Parallel()
	for _, format := range []string{"tar", "tar.gz"} {
		for _, tc := range []struct {
			name     string
			opts     map[string]any
			original string
			alias    string
			chain    string
		}{
			{"paths", nil, "package/lib/original.txt", "package/bin/alias.txt", "package/chain.txt"},
			{"strip", map[string]any{"strip_components": 1}, "lib/original.txt", "bin/alias.txt", "chain.txt"},
			{"flatten", map[string]any{"preserve_paths": false}, "original.txt", "alias.txt", "chain.txt"},
		} {
			t.Run(format+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				source := filepath.Join(dir, "fixture."+format)
				dest := filepath.Join(dir, "out")
				const payload = "important payload\n"
				writeHardlinkTestArchive(t, source, format, []hardlinkTestEntry{
					{name: "package/lib/original.txt", body: payload},
					{name: "package/bin/alias.txt", target: "package/lib/original.txt"},
					{name: "package/chain.txt", target: "package/bin/alias.txt"},
				})
				result, err := extractHardlinkTestArchive(t, source, dest, tc.opts)
				if err != nil {
					t.Fatal(err)
				}
				originalInfo, err := os.Stat(filepath.Join(dest, tc.original))
				if err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{tc.original, tc.alias, tc.chain} {
					got, err := os.ReadFile(filepath.Join(dest, name))
					if err != nil || string(got) != payload {
						t.Fatalf("%s: content=%q error=%v, want %q", name, got, err, payload)
					}
					info, err := os.Stat(filepath.Join(dest, name))
					if err != nil || !os.SameFile(originalInfo, info) {
						t.Fatalf("%s is not a hard link to the original: %v", name, err)
					}
				}
				if result.FilesExtracted != 3 {
					t.Fatalf("files extracted = %d, want 3", result.FilesExtracted)
				}
				if result.BytesExtracted != int64(len(payload)) {
					t.Fatalf("bytes extracted = %d, want %d", result.BytesExtracted, len(payload))
				}
			})
		}
	}
}

func TestExtractHardlinkOverwrite(t *testing.T) {
	t.Parallel()
	for _, overwrite := range []bool{false, true} {
		name := "disabled"
		if overwrite {
			name = "enabled"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			source := filepath.Join(dir, "fixture.tar")
			dest := filepath.Join(dir, "out")
			if err := os.Mkdir(dest, 0o700); err != nil {
				t.Fatal(err)
			}
			alias := filepath.Join(dest, "alias.txt")
			if err := os.WriteFile(alias, []byte("previous"), 0o600); err != nil {
				t.Fatal(err)
			}
			writeHardlinkTestArchive(t, source, "tar", []hardlinkTestEntry{
				{name: "original.txt", body: "payload"},
				{name: "alias.txt", target: "original.txt"},
			})
			_, err := extractHardlinkTestArchive(t, source, dest, map[string]any{"overwrite": overwrite})
			if overwrite && err != nil {
				t.Fatal(err)
			}
			if !overwrite && err == nil {
				t.Fatal("expected existing destination error")
			}
			want := "previous"
			if overwrite {
				want = "payload"
			}
			got, readErr := os.ReadFile(alias)
			if readErr != nil || string(got) != want {
				t.Fatalf("content=%q error=%v, want %q", got, readErr, want)
			}
		})
	}
}

func TestExtractHardlinkInvalidTarget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		target string
		opts   map[string]any
	}{
		{"missing", "missing.txt", nil},
		{"forward", "later.txt", nil},
		{"parent", "../outside.txt", nil},
		{"absolute", "/outside.txt", nil},
		{"stripped", "root", map[string]any{"strip_components": 1}},
		{"filtered", "later.txt", map[string]any{"exclude": []string{"later.txt"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			dest := filepath.Join(dir, "out")
			if err := os.Mkdir(dest, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dest, "alias.txt"), []byte("previous"), 0o600); err != nil {
				t.Fatal(err)
			}
			entryName := "alias.txt"
			if tc.name == "stripped" {
				entryName = "root/alias.txt"
			}
			entries := []hardlinkTestEntry{{name: entryName, target: tc.target}, {name: "later.txt", body: "later"}}
			if tc.name == "filtered" {
				entries[0], entries[1] = entries[1], entries[0]
			}
			source := filepath.Join(dir, "fixture.tar")
			writeHardlinkTestArchive(t, source, "tar", entries)
			opts := map[string]any{"overwrite": true}
			for k, v := range tc.opts {
				opts[k] = v
			}
			if _, err := extractHardlinkTestArchive(t, source, dest, opts); err == nil {
				t.Fatal("expected hard link target error")
			}
			got, err := os.ReadFile(filepath.Join(dest, "alias.txt"))
			if err != nil || string(got) != "previous" {
				t.Fatalf("existing destination changed: %q, %v", got, err)
			}
		})
	}
}

func TestExtractHardlinkSameFile(t *testing.T) {
	t.Parallel()
	for _, flatten := range []bool{false, true} {
		t.Run(map[bool]string{false: "same_path", true: "flattened_path"}[flatten], func(t *testing.T) {
			dir := t.TempDir()
			source := filepath.Join(dir, "fixture.tar")
			dest := filepath.Join(dir, "out")
			name := "original.txt"
			if flatten {
				name = "other/original.txt"
			}
			writeHardlinkTestArchive(t, source, "tar", []hardlinkTestEntry{
				{name: "original.txt", body: "payload"}, {name: name, target: "original.txt"},
			})
			_, err := extractHardlinkTestArchive(t, source, dest, map[string]any{"overwrite": true, "preserve_paths": !flatten})
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(dest, "original.txt"))
			if err != nil || string(got) != "payload" {
				t.Fatalf("target content changed: %q, %v", got, err)
			}
		})
	}
}

func TestExtractHardlinkContinueOnErrorAndDryRun(t *testing.T) {
	t.Parallel()
	for _, dry := range []bool{false, true} {
		t.Run(map[bool]string{false: "continue", true: "dry_run"}[dry], func(t *testing.T) {
			dir := t.TempDir()
			source := filepath.Join(dir, "fixture.tar")
			dest := filepath.Join(dir, "out")
			writeHardlinkTestArchive(t, source, "tar", []hardlinkTestEntry{
				{name: "alias.txt", target: "missing.txt"}, {name: "later.txt", body: "later"},
			})
			result, err := extractHardlinkTestArchive(t, source, dest, map[string]any{"continue_on_error": true, "dry_run": dry})
			if err != nil {
				t.Fatal(err)
			}
			if dry {
				if result.FilesExtracted != 2 {
					t.Fatalf("dry-run count: %d", result.FilesExtracted)
				}
				if _, err := os.Stat(filepath.Join(dest, "later.txt")); !os.IsNotExist(err) {
					t.Fatalf("dry run wrote payload: %v", err)
				}
			} else {
				if len(result.Errors) != 1 || result.FilesExtracted != 1 {
					t.Fatalf("unexpected result: %+v", result)
				}
				got, err := os.ReadFile(filepath.Join(dest, "later.txt"))
				if err != nil || string(got) != "later" {
					t.Fatalf("later entry: %q %v", got, err)
				}
			}
			if _, err := os.Lstat(filepath.Join(dest, "alias.txt")); !os.IsNotExist(err) {
				t.Fatalf("failed link created a placeholder: %v", err)
			}
		})
	}
}

func TestExtractHardlinkRejectsNonRegularTarget(t *testing.T) {
	for _, symlink := range []bool{false, true} {
		t.Run(map[bool]string{false: "directory", true: "symlink"}[symlink], func(t *testing.T) {
			if symlink {
				requireSymlinks(t)
			}
			dir := t.TempDir()
			dest := filepath.Join(dir, "out")
			if err := os.Mkdir(dest, 0o700); err != nil {
				t.Fatal(err)
			}
			if symlink {
				if err := os.WriteFile(filepath.Join(dest, "file.txt"), []byte("payload"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("file.txt", filepath.Join(dest, "target")); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Mkdir(filepath.Join(dest, "target"), 0o700); err != nil {
				t.Fatal(err)
			}
			source := filepath.Join(dir, "fixture.tar")
			writeHardlinkTestArchive(t, source, "tar", []hardlinkTestEntry{{name: "alias.txt", target: "target"}})
			if _, err := extractHardlinkTestArchive(t, source, dest, nil); err == nil {
				t.Fatal("expected non-regular target error")
			}
			if _, err := os.Lstat(filepath.Join(dest, "alias.txt")); !os.IsNotExist(err) {
				t.Fatalf("invalid hard link created: %v", err)
			}
		})
	}
}

func TestExtractHardlinkParentLinks(t *testing.T) {
	requireSymlinks(t)
	for _, tc := range []struct {
		name         string
		sourceParent string
		destParent   string
		wantError    bool
	}{
		{"inside", "current", "current", false},
		{"source_outside", "outside", "current", true},
		{"destination_outside", "current", "outside", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			dest := filepath.Join(dir, "out")
			for _, path := range []string{filepath.Join(dest, "inside"), filepath.Join(dir, "outside")} {
				if err := os.MkdirAll(path, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(path, "original.txt"), []byte("payload"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(filepath.Join("..", "outside"), filepath.Join(dest, "outside")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("inside", filepath.Join(dest, "current")); err != nil {
				t.Fatal(err)
			}
			source := filepath.Join(dir, "fixture.tar")
			writeHardlinkTestArchive(t, source, "tar", []hardlinkTestEntry{
				{name: tc.destParent + "/alias.txt", target: tc.sourceParent + "/original.txt"},
			})
			_, err := extractHardlinkTestArchive(t, source, dest, nil)
			if tc.wantError {
				if err == nil {
					t.Fatal("expected root containment error")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				got, err := os.ReadFile(filepath.Join(dest, "inside", "alias.txt"))
				if err != nil || string(got) != "payload" {
					t.Fatalf("content=%q error=%v", got, err)
				}
			}
			if _, err := os.Lstat(filepath.Join(dir, "outside", "alias.txt")); !os.IsNotExist(err) {
				t.Fatalf("outside destination modified: %v", err)
			}
		})
	}
}

func TestExtractHardlinkExcluded(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	source := filepath.Join(dir, "fixture.tar")
	dest := filepath.Join(dir, "out")
	writeHardlinkTestArchive(t, source, "tar", []hardlinkTestEntry{
		{name: "original.txt", body: "payload"}, {name: "alias.txt", target: "original.txt"},
	})
	result, err := extractHardlinkTestArchive(t, source, dest, map[string]any{"exclude": []string{"alias.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	if result.FilesExtracted != 1 || result.FilesSkipped != 1 {
		t.Fatalf("unexpected result: %+v", result)
	}
	if _, err := os.Lstat(filepath.Join(dest, "alias.txt")); !os.IsNotExist(err) {
		t.Fatalf("excluded link created: %v", err)
	}
}
