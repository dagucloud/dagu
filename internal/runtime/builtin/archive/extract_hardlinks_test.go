// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package archive

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"testing"
)

// tarFormats are the test archive formats that store hard links.
var tarFormats = []string{"tar", "tar.gz"}

// writeTestFile writes body to path, creating its parent directories, as a
// file the destination holds before extraction.
func writeTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// A hard link entry shares the data of an earlier entry, through a chain of
// links too, and keeps doing so when path options rename both entries. The
// shared data counts once in the result.
func TestExtractHardlinks(t *testing.T) {
	t.Parallel()
	const payload = "important payload\n"
	entries := []archiveEntry{
		{name: "package/lib/original.txt", body: payload},
		{name: "package/bin/alias.txt", hardlink: "package/lib/original.txt"},
		{name: "package/chain.txt", hardlink: "package/bin/alias.txt"},
	}
	cases := []struct {
		name  string
		opts  map[string]any
		paths []string
	}{
		{"paths", nil, []string{"package/lib/original.txt", "package/bin/alias.txt", "package/chain.txt"}},
		{"strip", map[string]any{"strip_components": 1}, []string{"lib/original.txt", "bin/alias.txt", "chain.txt"}},
		{"flatten", map[string]any{"preserve_paths": false}, []string{"original.txt", "alias.txt", "chain.txt"}},
	}
	for _, format := range tarFormats {
		for _, tc := range cases {
			t.Run(format+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				tempDir := t.TempDir()
				dest := filepath.Join(tempDir, "out")
				source := filepath.Join(tempDir, "links."+format)
				writeTestArchive(t, source, format, entries)

				result, err := extractTestArchiveWith(t, source, dest, tc.opts)

				if err != nil {
					t.Fatalf("extract: %v", err)
				}
				original, err := os.Stat(filepath.Join(dest, tc.paths[0]))
				if err != nil {
					t.Fatalf("stat: %v", err)
				}
				for _, path := range tc.paths {
					requireContent(t, filepath.Join(dest, path), payload)
					info, err := os.Stat(filepath.Join(dest, path))
					if err != nil || !os.SameFile(original, info) {
						t.Fatalf("%s is not a hard link to %s (%v)", path, tc.paths[0], err)
					}
				}
				if result.FilesExtracted != 3 || result.BytesExtracted != int64(len(payload)) {
					t.Fatalf("result %+v, want 3 files and %d bytes", result, len(payload))
				}
			})
		}
	}
}

// A file the destination already holds at a hard link's name stays without
// overwrite, and gives way to the link with it.
func TestExtractHardlinkOverwrite(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		overwrite bool
		wantErr   error
		want      string
	}{
		{"disabled", false, ErrDestination, "previous"},
		{"enabled", true, nil, "payload"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tempDir := t.TempDir()
			dest := filepath.Join(tempDir, "out")
			alias := filepath.Join(dest, "alias.txt")
			writeTestFile(t, alias, "previous")
			source := filepath.Join(tempDir, "links.tar")
			writeTestArchive(t, source, "tar", []archiveEntry{
				{name: "original.txt", body: "payload"},
				{name: "alias.txt", hardlink: "original.txt"},
			})

			_, err := extractTestArchiveWith(t, source, dest, map[string]any{"overwrite": tc.overwrite})

			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("extract error %v, want %v", err, tc.wantErr)
			}
			requireContent(t, alias, tc.want)
		})
	}
}

// With overwrite, a later file entry replaces the name it extracts to instead
// of writing into the data that name shares with a hard link, so the other
// name keeps its contents.
func TestExtractHardlinkReplacedByFile(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		replace string
		want    map[string]string
	}{
		{"link", "b", map[string]string{"a": "old", "b": "new"}},
		{"target", "a", map[string]string{"a": "new", "b": "old"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tempDir := t.TempDir()
			dest := filepath.Join(tempDir, "out")
			source := filepath.Join(tempDir, "links.tar")
			writeTestArchive(t, source, "tar", []archiveEntry{
				{name: "a", body: "old"},
				{name: "b", hardlink: "a"},
				{name: tc.replace, body: "new"},
			})

			if _, err := extractTestArchiveWith(t, source, dest, map[string]any{"overwrite": true}); err != nil {
				t.Fatalf("extract: %v", err)
			}
			for name, want := range tc.want {
				requireContent(t, filepath.Join(dest, name), want)
			}
		})
	}
}

// A hard link fails unless its target, after path options, names an earlier
// entry inside the destination. The file already at its name stays.
func TestExtractHardlinkInvalidTarget(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		entries []archiveEntry
		opts    map[string]any
	}{
		{"missing", []archiveEntry{{name: "alias.txt", hardlink: "missing.txt"}}, nil},
		{"forward", []archiveEntry{{name: "alias.txt", hardlink: "later.txt"}, {name: "later.txt", body: "later"}}, nil},
		{"parent", []archiveEntry{{name: "alias.txt", hardlink: "../outside.txt"}}, nil},
		{"absolute", []archiveEntry{{name: "alias.txt", hardlink: "/outside.txt"}}, nil},
		{"stripped", []archiveEntry{{name: "root/alias.txt", hardlink: "root"}}, map[string]any{"strip_components": 1}},
		{"excluded", []archiveEntry{{name: "later.txt", body: "later"}, {name: "alias.txt", hardlink: "later.txt"}},
			map[string]any{"exclude": []string{"later.txt"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tempDir := t.TempDir()
			dest := filepath.Join(tempDir, "out")
			alias := filepath.Join(dest, "alias.txt")
			writeTestFile(t, alias, "previous")
			source := filepath.Join(tempDir, "links.tar")
			writeTestArchive(t, source, "tar", tc.entries)
			opts := map[string]any{"overwrite": true}
			maps.Copy(opts, tc.opts)

			_, err := extractTestArchiveWith(t, source, dest, opts)

			if err == nil {
				t.Fatal("extract succeeded, want a hard link target error")
			}
			requireContent(t, alias, "previous")
		})
	}
}

// A hard link whose name already holds its target, once path options and
// links in its path resolve, leaves the target intact.
func TestExtractHardlinkSameFile(t *testing.T) {
	t.Parallel()
	original := archiveEntry{name: "original.txt", body: "payload"}
	cases := []struct {
		name     string
		symlinks bool
		entries  []archiveEntry
		opts     map[string]any
	}{
		{name: "same path", entries: []archiveEntry{original, {name: "original.txt", hardlink: "original.txt"}}},
		{
			name:    "flattened path",
			entries: []archiveEntry{original, {name: "other/original.txt", hardlink: "original.txt"}},
			opts:    map[string]any{"preserve_paths": false},
		},
		{
			name:     "linked parent",
			symlinks: true,
			entries:  []archiveEntry{original, {name: "current", link: "."}, {name: "current/original.txt", hardlink: "original.txt"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.symlinks {
				requireSymlinks(t)
			}
			t.Parallel()
			tempDir := t.TempDir()
			dest := filepath.Join(tempDir, "out")
			source := filepath.Join(tempDir, "links.tar")
			writeTestArchive(t, source, "tar", tc.entries)
			opts := map[string]any{"overwrite": true}
			maps.Copy(opts, tc.opts)

			if _, err := extractTestArchiveWith(t, source, dest, opts); err != nil {
				t.Fatalf("extract: %v", err)
			}
			requireContent(t, filepath.Join(dest, "original.txt"), "payload")
		})
	}
}

// With continue_on_error, a hard link that cannot be made is reported, leaves
// nothing at its name, and lets later entries extract.
func TestExtractHardlinkContinueOnError(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	dest := filepath.Join(tempDir, "out")
	source := filepath.Join(tempDir, "links.tar")
	writeTestArchive(t, source, "tar", []archiveEntry{
		{name: "alias.txt", hardlink: "missing.txt"},
		{name: "later.txt", body: "later"},
	})

	result, err := extractTestArchiveWith(t, source, dest, map[string]any{"continue_on_error": true})

	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if len(result.Errors) != 1 || result.FilesExtracted != 1 {
		t.Fatalf("result %+v, want one error and one file", result)
	}
	requireContent(t, filepath.Join(dest, "later.txt"), "later")
	if _, err := os.Lstat(filepath.Join(dest, "alias.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("alias.txt exists after a failed link (%v)", err)
	}
}

// A dry run counts a hard link as a file without counting its data again, and
// writes nothing.
func TestExtractHardlinkDryRun(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	dest := filepath.Join(tempDir, "out")
	source := filepath.Join(tempDir, "links.tar")
	writeTestArchive(t, source, "tar", []archiveEntry{
		{name: "original.txt", body: "payload"},
		{name: "alias.txt", hardlink: "original.txt"},
	})

	result, err := extractTestArchiveWith(t, source, dest, map[string]any{"dry_run": true})

	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if result.FilesExtracted != 2 || result.BytesExtracted != int64(len("payload")) {
		t.Fatalf("result %+v, want 2 files and %d bytes", result, len("payload"))
	}
	if _, err := os.Lstat(dest); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("dry run created %s (%v)", dest, err)
	}
}

// A hard link to a directory or to a symbolic link fails. A second name for a
// symbolic link would resolve its relative target from another directory.
func TestExtractHardlinkRejectsNonRegularTarget(t *testing.T) {
	t.Parallel()
	alias := archiveEntry{name: "alias.txt", hardlink: "target"}
	cases := []struct {
		name     string
		symlinks bool
		entries  []archiveEntry
	}{
		{name: "directory", entries: []archiveEntry{{name: "target/file.txt", body: "payload"}, alias}},
		{
			name:     "symbolic link",
			symlinks: true,
			entries:  []archiveEntry{{name: "file.txt", body: "payload"}, {name: "target", link: "file.txt"}, alias},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.symlinks {
				requireSymlinks(t)
			}
			t.Parallel()
			tempDir := t.TempDir()
			dest := filepath.Join(tempDir, "out")
			source := filepath.Join(tempDir, "links.tar")
			writeTestArchive(t, source, "tar", tc.entries)

			_, err := extractTestArchiveWith(t, source, dest, nil)

			if !errors.Is(err, ErrCorrupted) {
				t.Fatalf("extract error %v, want %v", err, ErrCorrupted)
			}
			if _, err := os.Lstat(filepath.Join(dest, "alias.txt")); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("alias.txt exists after a refused link (%v)", err)
			}
		})
	}
}

// A hard link whose target or name passes through a symbolic link the
// destination holds stays inside the destination.
func TestExtractHardlinkParentLinks(t *testing.T) {
	requireSymlinks(t)
	t.Parallel()
	cases := []struct {
		name    string
		target  string
		alias   string
		wantErr bool
	}{
		{"inside", "current/original.txt", "current/alias.txt", false},
		{"target outside", "outside/original.txt", "current/alias.txt", true},
		{"name outside", "current/original.txt", "outside/alias.txt", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tempDir := t.TempDir()
			dest := filepath.Join(tempDir, "out")
			writeTestFile(t, filepath.Join(dest, "inside", "original.txt"), "payload")
			writeTestFile(t, filepath.Join(tempDir, "outside", "original.txt"), "payload")
			if err := os.Symlink("inside", filepath.Join(dest, "current")); err != nil {
				t.Fatalf("symlink: %v", err)
			}
			if err := os.Symlink(filepath.Join("..", "outside"), filepath.Join(dest, "outside")); err != nil {
				t.Fatalf("symlink: %v", err)
			}
			source := filepath.Join(tempDir, "links.tar")
			writeTestArchive(t, source, "tar", []archiveEntry{{name: tc.alias, hardlink: tc.target}})

			_, err := extractTestArchiveWith(t, source, dest, nil)

			if (err != nil) != tc.wantErr {
				t.Fatalf("extract error %v, want error %v", err, tc.wantErr)
			}
			if !tc.wantErr {
				requireContent(t, filepath.Join(dest, "inside", "alias.txt"), "payload")
			}
			if _, err := os.Lstat(filepath.Join(tempDir, "outside", "alias.txt")); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("a link was made outside the destination (%v)", err)
			}
		})
	}
}

// An excluded hard link is skipped like any other entry.
func TestExtractHardlinkExcluded(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	dest := filepath.Join(tempDir, "out")
	source := filepath.Join(tempDir, "links.tar")
	writeTestArchive(t, source, "tar", []archiveEntry{
		{name: "original.txt", body: "payload"},
		{name: "alias.txt", hardlink: "original.txt"},
	})

	result, err := extractTestArchiveWith(t, source, dest, map[string]any{"exclude": []string{"alias.txt"}})

	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if result.FilesExtracted != 1 || result.FilesSkipped != 1 {
		t.Fatalf("result %+v, want one file extracted and one skipped", result)
	}
	if _, err := os.Lstat(filepath.Join(dest, "alias.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("excluded link created (%v)", err)
	}
}
