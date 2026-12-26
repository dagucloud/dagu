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

// withDependencies is a package.json that declares dependencies.
const withDependencies = `{"name": "web", "dependencies": {"esbuild": "^0.25.0"}}`

// makeTree makes below dir a package.json that declares dependencies at
// each of paths that ends in package.json, and a folder at each other one.
func makeTree(t *testing.T, dir string, paths ...string) {
	t.Helper()
	for _, p := range paths {
		p = filepath.Join(dir, p)
		if filepath.Base(p) != "package.json" {
			require.NoError(t, os.MkdirAll(p, 0o750))
			continue
		}
		writeFile(t, p, withDependencies)
	}
}

// writeFile writes the file p, and the folders on the way to it.
func writeFile(t *testing.T, p, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o750))
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
}

// chmod sets the mode of the folder p until the test ends.
func chmod(t *testing.T, p string, mode os.FileMode) {
	t.Helper()
	require.NoError(t, os.Chmod(p, mode))
	t.Cleanup(func() { _ = os.Chmod(p, 0o700) })
}

func TestExcluded(t *testing.T) {
	folders := sandbox.NewFolders(tempDir(t))
	excluded := func(t *testing.T, dir string, exclude ...string) ([]string, error) {
		t.Helper()
		return folders.Excluded(t.Context(), dir, exclude)
	}

	// A name names each folder of that name below the working directory,
	// the place at the top, and for node_modules each place where an
	// install puts one. The look does not enter excluded folders or .git.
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
	// node_modules has a place where an install puts one: beside the
	// pnpm-workspace.yaml of a pnpm workspace, and beside a package.json
	// that declares dependencies or workspaces, or that Dagu cannot read or
	// decode. A package.json that a build writes to set the module type of
	// its output gets none, so that a later step can remove the output.
	t.Run("PlacesWhereInstallsWrite", func(t *testing.T) {
		dir, outside := tempDir(t), tempDir(t)
		for p, content := range map[string]string{
			"dev/package.json":        `{"devDependencies": {"vitest": "^3.0.0"}}`,
			"peer/package.json":       `{"peerDependencies": {"react": "^19.0.0"}}`,
			"npm/package.json":        `{"private": true, "workspaces": ["packages/*"]}`,
			"yarn/package.json":       `{"private": true, "workspaces": {"packages": ["packages/*"]}}`,
			"unreadable/package.json": withDependencies,
			// The root of a pnpm workspace, with or without a package.json.
			"pnpm/package.json":             `{"private": true}`,
			"pnpm/pnpm-workspace.yaml":      "packages: [packages/*]\n",
			"pnpm-only/pnpm-workspace.yaml": "packages: [packages/*]\n",
			// npm skips a byte order mark, and Bun reads comments and
			// trailing commas.
			"bom/package.json": "\ufeff" + withDependencies,
			"jsonc/package.json": `{
  // Bun reads this.
  "dependencies": {"esbuild": "^0.25.0"},
}`,
			// Valid JSON of another shape is one that Dagu cannot decode.
			"shape/package.json":    `{"dependencies": ["esbuild"]}`,
			"dist/cjs/package.json": `{"type": "commonjs"}`,
			"empty/package.json":    `{"dependencies": {}}`,
			"fixture/package.json":  `{"name": "fixture"}`,
		} {
			writeFile(t, filepath.Join(dir, p), content)
		}
		// A link beside a package.json that declares none is shared.
		require.NoError(t, os.Symlink(outside, filepath.Join(dir, "fixture", "node_modules")))
		if os.Geteuid() != 0 {
			chmod(t, filepath.Join(dir, "unreadable", "package.json"), 0)
		}

		got, err := excluded(t, dir, "node_modules")
		require.NoError(t, err)
		assert.Equal(t, []string{
			"bom/node_modules", "dev/node_modules", "jsonc/node_modules", "node_modules", "npm/node_modules",
			"peer/node_modules", "pnpm-only/node_modules", "pnpm/node_modules", "shape/node_modules", "unreadable/node_modules",
			"yarn/node_modules",
		}, got)
		for _, absent := range []string{"dist/cjs/node_modules", "empty/node_modules"} {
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
	// A path in an excluded folder is the sandbox's with that folder, and
	// the host's folder stays as it is.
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
	// A name names only the folders that it finds or makes, so a path below
	// a folder of that name that is missing names a folder of its own.
	t.Run("KeepsPathBelowMissingFolderOfName", func(t *testing.T) {
		dir := tempDir(t)
		makeTree(t, dir, "web", "tools")

		got, err := excluded(t, dir, "build", "web/build/cache", "node_modules", "tools/node_modules/.cache")
		require.NoError(t, err)
		assert.Equal(t, []string{"build", "node_modules", "tools/node_modules/.cache", "web/build/cache"}, got)
		for _, made := range []string{"web/build/cache", "tools/node_modules/.cache"} {
			assert.DirExists(t, filepath.Join(dir, made))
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
	// it may not write to gets no folder.
	t.Run("LeavesOutFoldersOutOfReach", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads and writes every folder")
		}
		dir := tempDir(t)
		makeTree(t, dir, "locked/node_modules", "readonly/package.json", "web/package.json")
		chmod(t, filepath.Join(dir, "locked"), 0)
		chmod(t, filepath.Join(dir, "readonly"), 0o500)

		got, err := excluded(t, dir, "node_modules")
		require.NoError(t, err)
		assert.Equal(t, []string{"node_modules", "web/node_modules"}, got)
	})
	// A folder that an entry with a slash names is excluded when it exists,
	// also where Dagu may not read it or the folder that holds it. One that
	// Dagu cannot reach fails the look.
	t.Run("ExcludesPathsThatDaguMayNotRead", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads every folder")
		}
		dir := tempDir(t)
		makeTree(t, dir, "node_modules", "web/node_modules", "api/node_modules")
		chmod(t, filepath.Join(dir, "node_modules"), 0)
		// Search and write, but no read.
		chmod(t, filepath.Join(dir, "web"), 0o300)

		got, err := excluded(t, dir, "./node_modules", "web/node_modules")
		require.NoError(t, err)
		assert.Equal(t, []string{"node_modules", "web/node_modules"}, got)

		chmod(t, filepath.Join(dir, "api"), 0o600)
		_, err = excluded(t, dir, "api/node_modules")
		require.ErrorContains(t, err, "reach the excluded folder "+filepath.Join(dir, "api", "node_modules")+": permission denied")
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
