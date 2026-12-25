// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/test/othername"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// overlap formats an overlap as PathOverlaps describes it. An empty otherPath
// stands for one spelled as rootPath, which the description leaves out.
func overlap(root, rootPath, relation, other, otherPath string) string {
	desc := fmt.Sprintf("%s %q %s %s", root, rootPath, relation, other)
	if otherPath != "" {
		desc += fmt.Sprintf(" %q", otherPath)
	}
	return desc
}

func TestPathOverlaps(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		// edit changes the layout below root and returns the overlaps it makes.
		edit func(root string, p *config.PathsConfig) []string
	}{
		{
			name: "DefaultLayout",
			edit: func(string, *config.PathsConfig) []string { return nil },
		},
		{
			name: "DAGsDirIsDataDir",
			edit: func(_ string, p *config.PathsConfig) []string {
				p.DAGsDir = p.DataDir
				return []string{overlap("paths.dags_dir", p.DAGsDir, "is", "paths.data_dir", "")}
			},
		},
		{
			// Containing paths.data_dir accounts for the state roots in it,
			// so they are not listed again. State roots outside it still are.
			name: "DAGsDirContainsDataDir",
			edit: func(root string, p *config.PathsConfig) []string {
				p.DAGsDir = root
				p.CalendarsDir = filepath.Join(root, "calendars")
				return []string{
					overlap("paths.dags_dir", root, "contains", "paths.data_dir", p.DataDir),
					overlap("paths.dags_dir", root, "contains", "paths.calendars_dir", p.CalendarsDir),
				}
			},
		},
		{
			name: "DAGsDirInDataDir",
			edit: func(_ string, p *config.PathsConfig) []string {
				p.DAGsDir = filepath.Join(p.DataDir, "dags")
				return nil
			},
		},
		{
			name: "NamespacesDirIsNamespaceState",
			edit: func(_ string, p *config.PathsConfig) []string {
				p.NamespacesDir = filepath.Join(p.DataDir, "namespaces")
				return []string{overlap("paths.namespaces_dir", p.NamespacesDir, "is", "<data_dir>/namespaces", "")}
			},
		},
		{
			name: "DAGsDirInsideNamespaceState",
			edit: func(_ string, p *config.PathsConfig) []string {
				p.DAGsDir = filepath.Join(p.DataDir, "namespaces", "default")
				return []string{overlap("paths.dags_dir", p.DAGsDir, "lies inside",
					"<data_dir>/namespaces", filepath.Join(p.DataDir, "namespaces"))}
			},
		},
		{
			name: "DAGsDirInsideServerStore",
			edit: func(_ string, p *config.PathsConfig) []string {
				p.DAGsDir = filepath.Join(p.DataDir, "auth", "dags")
				return []string{overlap("paths.dags_dir", p.DAGsDir, "lies inside",
					"<data_dir>/auth", filepath.Join(p.DataDir, "auth"))}
			},
		},
		{
			// The default tunnel state holds the node's keys.
			name: "DAGsDirIsTunnelState",
			edit: func(_ string, p *config.PathsConfig) []string {
				p.DAGsDir = filepath.Join(p.DataDir, "tailscale")
				return []string{overlap("paths.dags_dir", p.DAGsDir, "is", "<data_dir>/tailscale", "")}
			},
		},
		{
			name: "DAGsDirContainsServerStoreSetting",
			edit: func(_ string, p *config.PathsConfig) []string {
				p.UsersDir = filepath.Join(p.DAGsDir, "users")
				return []string{overlap("paths.dags_dir", p.DAGsDir, "contains", "paths.users_dir", p.UsersDir)}
			},
		},
		{
			name: "AltDAGsDirIsServerStoreSetting",
			edit: func(root string, p *config.PathsConfig) []string {
				p.CalendarsDir = filepath.Join(root, "calendars")
				p.AltDAGsDir = p.CalendarsDir
				return []string{overlap("paths.alt_dags_dir", p.AltDAGsDir, "is", "paths.calendars_dir", "")}
			},
		},
		{
			name: "DAGsDirInsidePathSetApart",
			edit: func(_ string, p *config.PathsConfig) []string {
				p.Explicit.LogDir = true
				p.DAGsDir = filepath.Join(p.LogDir, "dags")
				return []string{overlap("paths.dags_dir", p.DAGsDir, "lies inside", "paths.log_dir", p.LogDir)}
			},
		},
		{
			// A default log_dir is no path set apart: namespaces keep their
			// logs in their state directories.
			name: "DAGsDirInsideDefaultLogDir",
			edit: func(_ string, p *config.PathsConfig) []string {
				p.DAGsDir = filepath.Join(p.LogDir, "dags")
				return nil
			},
		},
		{
			name: "DAGRootsSame",
			edit: func(_ string, p *config.PathsConfig) []string {
				p.NamespacesDir = p.DAGsDir
				p.AltDAGsDir = p.DAGsDir
				return []string{
					overlap("paths.dags_dir", p.DAGsDir, "is", "paths.namespaces_dir", ""),
					overlap("paths.dags_dir", p.DAGsDir, "is", "paths.alt_dags_dir", ""),
					overlap("paths.namespaces_dir", p.NamespacesDir, "is", "paths.alt_dags_dir", ""),
				}
			},
		},
		{
			// Discovery skips a DAG root nested in another.
			name: "DAGRootsNested",
			edit: func(_ string, p *config.PathsConfig) []string {
				p.NamespacesDir = filepath.Join(p.DAGsDir, "namespaces")
				p.AltDAGsDir = filepath.Join(p.DAGsDir, "library")
				return nil
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := namespacesTestConfig(t)
			want := tc.edit(filepath.Dir(cfg.Paths.DataDir), &cfg.Paths)
			assert.Equal(t, want, cfg.PathOverlaps())
		})
	}
}

// Each case spells a path differently from the directory it overlaps, on
// disk or not yet created, and the overlap is still found.
func TestPathOverlapsByIdentity(t *testing.T) {
	t.Parallel()

	t.Run("Symlink", func(t *testing.T) {
		t.Parallel()
		cfg := namespacesTestConfig(t)
		root := filepath.Dir(cfg.Paths.DataDir)
		require.NoError(t, os.MkdirAll(cfg.Paths.DataDir, 0750))
		link := filepath.Join(t.TempDir(), "home")
		symlinkOrSkip(t, root, link)
		cfg.Paths.DAGsDir = link

		assert.Equal(t, []string{
			overlap("paths.dags_dir", link, "contains", "paths.data_dir", cfg.Paths.DataDir),
		}, cfg.PathOverlaps())
	})

	t.Run("MissingBelowSymlink", func(t *testing.T) {
		t.Parallel()
		cfg := namespacesTestConfig(t)
		require.NoError(t, os.MkdirAll(cfg.Paths.DataDir, 0750))
		link := filepath.Join(t.TempDir(), "data")
		symlinkOrSkip(t, cfg.Paths.DataDir, link)
		cfg.Paths.NamespacesDir = filepath.Join(link, "namespaces")

		assert.Equal(t, []string{
			overlap("paths.namespaces_dir", cfg.Paths.NamespacesDir, "is",
				"<data_dir>/namespaces", filepath.Join(cfg.Paths.DataDir, "namespaces")),
		}, cfg.PathOverlaps())
	})

	// A link to a directory not created yet places the DAG root at its
	// target, so the first start, which would create the target, refuses.
	t.Run("LinkToMissingDir", func(t *testing.T) {
		t.Parallel()
		cfg := namespacesTestConfig(t)
		root := filepath.Dir(cfg.Paths.DataDir)
		require.NoError(t, os.MkdirAll(cfg.Paths.DataDir, 0750))
		namespacesLink := filepath.Join(t.TempDir(), "namespaces")
		symlinkOrSkip(t, filepath.Join(cfg.Paths.DataDir, "namespaces"), namespacesLink)
		cfg.Paths.NamespacesDir = namespacesLink
		// A relative target resolves from the link's directory.
		authLink := filepath.Join(root, "auth")
		symlinkOrSkip(t, filepath.Join("data", "auth"), authLink)
		cfg.Paths.AltDAGsDir = filepath.Join(authLink, "library")

		assert.Equal(t, []string{
			overlap("paths.namespaces_dir", namespacesLink, "is",
				"<data_dir>/namespaces", filepath.Join(cfg.Paths.DataDir, "namespaces")),
			overlap("paths.alt_dags_dir", cfg.Paths.AltDAGsDir, "lies inside",
				"<data_dir>/auth", filepath.Join(cfg.Paths.DataDir, "auth")),
		}, cfg.PathOverlaps())
	})

	// A ".." after a link in a missing target leaves that link's target, as
	// for a path that exists.
	t.Run("LinkToMissingDirThroughLink", func(t *testing.T) {
		t.Parallel()
		cfg := namespacesTestConfig(t)
		root := filepath.Dir(cfg.Paths.DataDir)
		live := filepath.Join(cfg.Paths.DataDir, "auth", "live")
		require.NoError(t, os.MkdirAll(live, 0750))
		symlinkOrSkip(t, live, filepath.Join(root, "jump"))
		library := filepath.Join(root, "library")
		sep := string(filepath.Separator)
		symlinkOrSkip(t, "jump"+sep+".."+sep+"library", library)
		cfg.Paths.AltDAGsDir = library

		assert.Equal(t, []string{
			overlap("paths.alt_dags_dir", library, "lies inside",
				"<data_dir>/auth", filepath.Join(cfg.Paths.DataDir, "auth")),
		}, cfg.PathOverlaps())
	})

	t.Run("LetterCase", func(t *testing.T) {
		t.Parallel()
		cfg := namespacesTestConfig(t)
		root := filepath.Dir(cfg.Paths.DataDir)
		require.NoError(t, os.MkdirAll(cfg.Paths.DataDir, 0750))
		upper := filepath.Join(root, "DATA")
		skipIfCaseSensitive(t, cfg.Paths.DataDir, upper)
		cfg.Paths.DAGsDir = upper
		// Neither directory exists, so their names decide.
		cfg.Paths.NamespacesDir = filepath.Join(root, "Shared", "DAGs")
		cfg.Paths.AltDAGsDir = filepath.Join(root, "shared", "dags")

		assert.Equal(t, []string{
			overlap("paths.dags_dir", upper, "is", "paths.data_dir", cfg.Paths.DataDir),
			overlap("paths.namespaces_dir", cfg.Paths.NamespacesDir, "is", "paths.alt_dags_dir", cfg.Paths.AltDAGsDir),
		}, cfg.PathOverlaps())
	})

	// The other name is a short name on Windows and the decomposed Unicode
	// form on APFS.
	t.Run("OtherName", func(t *testing.T) {
		t.Parallel()
		cfg := namespacesTestConfig(t)
		root := filepath.Dir(cfg.Paths.DataDir)
		dir, otherName := othername.Mkdir(t, root)
		cfg.Paths.DataDir = dir
		cfg.Paths.DAGsDir = filepath.Join(root, otherName, "namespaces", "default")

		assert.Equal(t, []string{
			overlap("paths.dags_dir", cfg.Paths.DAGsDir, "lies inside",
				"<data_dir>/namespaces", filepath.Join(dir, "namespaces")),
		}, cfg.PathOverlaps())
	})
}

func TestCheckNamespacePaths(t *testing.T) {
	t.Parallel()

	overlapping := func() *config.Config {
		cfg := namespacesTestConfig(t)
		cfg.Paths.NamespacesDir = filepath.Join(cfg.Paths.DataDir, "namespaces")
		cfg.Paths.AltDAGsDir = cfg.Paths.DAGsDir
		return cfg
	}

	t.Run("WithoutOverlap", func(t *testing.T) {
		t.Parallel()
		assert.NoError(t, namespacesTestConfig(t).CheckNamespacePaths())
	})

	t.Run("NamesOverlapsAndFix", func(t *testing.T) {
		t.Parallel()
		cfg := overlapping()
		assert.EqualError(t, cfg.CheckNamespacePaths(),
			"DAG directories must not share a directory with state or with each other:\n"+
				"  "+overlap("paths.dags_dir", cfg.Paths.DAGsDir, "is", "paths.alt_dags_dir", "")+"\n"+
				"  "+overlap("paths.namespaces_dir", cfg.Paths.NamespacesDir, "is", "<data_dir>/namespaces", "")+"\n"+
				"Set paths.namespaces_dir (DAGU_NAMESPACES_DIR) to a directory apart from state and from the other DAG directories, "+
				"such as "+strconv.Quote(filepath.Join(cfg.Paths.DataDir, "dag-namespaces"))+".\n"+
				"Set each DAG directory above to a separate directory outside state, including any left at its default.")
	})

	// A path set apart that is paths.data_dir would share namespaces/ with it.
	// Unset, the same value is only a v2 default and causes no error.
	t.Run("RefusesSetApartDataDir", func(t *testing.T) {
		t.Parallel()
		cfg := namespacesTestConfig(t)
		cfg.Paths.LogDir = cfg.Paths.DataDir
		require.NoError(t, cfg.CheckNamespacePaths())

		cfg.Paths.Explicit.LogDir = true
		desc := overlap("paths.log_dir", cfg.Paths.LogDir, "is", "paths.data_dir", "")
		assert.EqualError(t, cfg.CheckNamespacePaths(),
			"a path that holds logs, artifacts, or runs must not be paths.data_dir:\n  "+desc+
				"\nSet each to a directory of its own, and move the DAG folders it holds there.")
		assert.Equal(t, []string{desc}, cfg.PathOverlaps())
	})

	// An install that keeps paths.data_dir at its Dagu home meets the
	// overlap at the default paths.namespaces_dir, and the fix names it alone.
	t.Run("NamesNamespacesDirFix", func(t *testing.T) {
		t.Parallel()
		cfg := namespacesTestConfig(t)
		cfg.Paths.NamespacesDir = filepath.Join(cfg.Paths.DataDir, "namespaces")
		err := cfg.CheckNamespacePaths()
		require.Error(t, err)
		assert.True(t, strings.HasSuffix(err.Error(), "\nSet paths.namespaces_dir (DAGU_NAMESPACES_DIR) to a directory apart from state "+
			"and from the other DAG directories, such as "+strconv.Quote(filepath.Join(cfg.Paths.DataDir, "dag-namespaces"))+"."), err)
	})
}

func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink creation is unavailable: %v", err)
	}
}

// skipIfCaseSensitive skips the test unless other, which differs from dir
// only in letter case, opens dir.
func skipIfCaseSensitive(t *testing.T, dir, other string) {
	t.Helper()
	require.True(t, strings.EqualFold(dir, other))
	want, err := os.Stat(dir)
	require.NoError(t, err)
	got, err := os.Stat(other)
	if err != nil || !os.SameFile(want, got) {
		t.Skip("the file system tells letter case apart")
	}
}
