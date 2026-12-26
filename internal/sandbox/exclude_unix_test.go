// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package sandbox_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// defaultExclude is the default of exclude (Spec 117, "The Field sandbox").
var defaultExclude = []string{"node_modules", ".venv"}

// makeTree makes below dir an empty file at each of paths that ends in
// package.json, and a folder at each other one.
func makeTree(t *testing.T, dir string, paths ...string) {
	t.Helper()
	for _, p := range paths {
		p = filepath.Join(dir, p)
		if filepath.Base(p) != "package.json" {
			require.NoError(t, os.MkdirAll(p, 0o750))
			continue
		}
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o750))
		require.NoError(t, os.WriteFile(p, nil, 0o600))
	}
}

func TestExcluded(t *testing.T) {
	folders := sandbox.NewFolders(tempDir(t))
	excluded := func(t *testing.T, dir string, exclude ...string) ([]string, error) {
		t.Helper()
		return folders.Excluded(t.Context(), dir, exclude)
	}

	// A name names each folder of that name below the working directory,
	// the place at the top, and for node_modules the place beside each
	// package.json. The look does not enter excluded folders or .git.
	t.Run("NamesFoldersAtAnyDepth", func(t *testing.T) {
		dir := tempDir(t)
		makeTree(t, dir,
			"node_modules/a/node_modules",
			"web/package.json", "web/node_modules/b",
			"api/package.json",
			"docs/guide",
			"tools/py/.venv",
			"lib/a/b/node_modules",
			".git/hooks/package.json",
		)

		got, err := excluded(t, dir, defaultExclude...)
		require.NoError(t, err)
		assert.Equal(t, []string{".venv", "api/node_modules", "lib/a/b/node_modules", "node_modules", "tools/py/.venv", "web/node_modules"}, got)
		for _, made := range []string{".venv", "api/node_modules"} {
			assert.DirExists(t, filepath.Join(dir, made))
		}
		for _, absent := range []string{"docs/node_modules", "docs/guide/.venv", ".git/hooks/node_modules", "web/node_modules/b/node_modules"} {
			assert.NoDirExists(t, filepath.Join(dir, absent))
		}
	})
	// An entry with a slash names one path, which is made where missing.
	t.Run("PathNamesOneFolder", func(t *testing.T) {
		dir := tempDir(t)
		makeTree(t, dir, "web/package.json", "web/node_modules")

		got, err := excluded(t, dir, "./node_modules", "web/build/cache")
		require.NoError(t, err)
		assert.Equal(t, []string{"node_modules", "web/build/cache"}, got)
		assert.DirExists(t, filepath.Join(dir, "web", "build", "cache"))
	})
	// A path in a folder that another entry names is the sandbox's with
	// that folder, and the host's folder stays as it is.
	t.Run("LeavesOutPathInExcludedFolder", func(t *testing.T) {
		dir := tempDir(t)
		makeTree(t, dir, "node_modules", "web/node_modules")

		got, err := excluded(t, dir, "node_modules", "node_modules/.cache", "web/node_modules/.cache", "./out", "out/gen")
		require.NoError(t, err)
		assert.Equal(t, []string{"node_modules", "out", "web/node_modules"}, got)
		for _, absent := range []string{"node_modules/.cache", "web/node_modules/.cache", "out/gen"} {
			assert.NoDirExists(t, filepath.Join(dir, absent))
		}
	})
	// A link is never followed: one named node_modules elsewhere than a
	// place that must have a folder is shared as it is, and no folder is
	// looked through or made where a link leads.
	t.Run("FollowsNoLink", func(t *testing.T) {
		dir, outside := tempDir(t), tempDir(t)
		makeTree(t, outside, "package.json", "pkg/node_modules")
		makeTree(t, dir, "docs")
		require.NoError(t, os.Symlink(outside, filepath.Join(dir, "linked")))
		require.NoError(t, os.Symlink(outside, filepath.Join(dir, "docs", "node_modules")))

		got, err := excluded(t, dir, "node_modules")
		require.NoError(t, err)
		assert.Equal(t, []string{"node_modules"}, got)
		assert.NoDirExists(t, filepath.Join(outside, "node_modules"))
	})
	t.Run("RefusesFileOrLinkWhereFolderMustBe", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			exclude []string
			make    func(dir, outside string)
			text    string
		}{
			{"FileAtTop", []string{".venv"}, func(dir, _ string) {
				require.NoError(t, os.WriteFile(filepath.Join(dir, ".venv"), nil, 0o600))
			}, "/.venv is a file, not a folder"},
			{"LinkBesidePackage", []string{"node_modules"}, func(dir, outside string) {
				makeTree(t, dir, "web/package.json")
				require.NoError(t, os.Symlink(outside, filepath.Join(dir, "web", "node_modules")))
			}, "/web/node_modules is a symbolic link, not a folder"},
			{"LinkOnPath", []string{"web/node_modules"}, func(dir, outside string) {
				require.NoError(t, os.Symlink(outside, filepath.Join(dir, "web")))
			}, "/web is a symbolic link, not a folder"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dir, outside := tempDir(t), tempDir(t)
				tc.make(dir, outside)

				_, err := excluded(t, dir, tc.exclude...)
				require.ErrorContains(t, err, dir+tc.text)
				entries, err := os.ReadDir(outside)
				require.NoError(t, err)
				assert.Empty(t, entries, "a folder was made where a link leads")
			})
		}
	})
	// The working directory itself can pass through a link of the host.
	t.Run("FollowsLinkAboveWorkingDirectory", func(t *testing.T) {
		dir, project := tempDir(t), tempDir(t)
		require.NoError(t, os.Symlink(project, filepath.Join(dir, "shop")))

		got, err := excluded(t, filepath.Join(dir, "shop"), "node_modules")
		require.NoError(t, err)
		assert.Equal(t, []string{"node_modules"}, got)
		assert.DirExists(t, filepath.Join(project, "node_modules"))
	})
	// The working directory cannot pass through a link that a sandbox can
	// have made.
	t.Run("RefusesWorkingDirectoryThroughSharedLink", func(t *testing.T) {
		folders, shop := shared(t)
		link := filepath.Join(shop, "web")
		require.NoError(t, os.Symlink(tempDir(t), link))

		_, err := folders.Excluded(t.Context(), link, defaultExclude)
		requireRefused(t, err, link, shop)
	})
	// A folder that Dagu may not read is not looked through, and one that
	// it may not write to gets no folder: no program writes there.
	t.Run("LeavesOutFoldersOutOfReach", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads and writes every folder")
		}
		dir := tempDir(t)
		makeTree(t, dir, "locked/node_modules", "readonly/package.json", "web/package.json")
		for name, mode := range map[string]os.FileMode{"locked": 0, "readonly": 0o500} {
			require.NoError(t, os.Chmod(filepath.Join(dir, name), mode))
			t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, name), 0o700) })
		}

		got, err := excluded(t, dir, "node_modules")
		require.NoError(t, err)
		assert.Equal(t, []string{"node_modules", "web/node_modules"}, got)
	})
	t.Run("StopsWithItsContext", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		dir := tempDir(t)
		makeTree(t, dir, "a/b")

		_, err := folders.Excluded(ctx, dir, defaultExclude)
		require.ErrorIs(t, err, context.Canceled)
	})
}

// The look through a tree of many packages finds each, as several folders
// are read at once.
func TestExcludedManyPackages(t *testing.T) {
	const packages = 300
	dir := tempDir(t)
	want := []string{".venv", "node_modules"}
	for i := range packages {
		pkg := fmt.Sprintf("packages/p%03d", i)
		makeTree(t, dir, pkg+"/package.json", pkg+"/src/lib", pkg+"/test")
		want = append(want, pkg+"/node_modules")
	}

	got, err := sandbox.NewFolders(tempDir(t)).Excluded(t.Context(), dir, defaultExclude)
	require.NoError(t, err)
	assert.Equal(t, want, got)
}
