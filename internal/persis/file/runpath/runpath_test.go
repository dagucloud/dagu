// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runpath_test

import (
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/persis/file/runpath"
	"github.com/stretchr/testify/assert"
)

// layout is a v2 install and the directories of its default namespace after
// migration.
type layout struct {
	namespace runpath.Dirs
	legacy    runpath.Dirs
}

func newLayout(t *testing.T) layout {
	t.Helper()
	home := t.TempDir()
	state := filepath.Join(home, "data", "namespaces", "default")
	return layout{
		namespace: runpath.Dirs{Log: filepath.Join(state, "logs"), Artifact: filepath.Join(state, "artifacts")},
		legacy:    runpath.Dirs{Log: filepath.Join(home, "logs"), Artifact: filepath.Join(home, "data", "artifacts")},
	}
}

func TestStoreRelative(t *testing.T) {
	l := newLayout(t)
	m := runpath.New(l.namespace, l.legacy, true)

	logFile := filepath.Join(l.namespace.Log, "etl", "dag-run_1", "dag-run_1.log")
	artifactDir := filepath.Join(l.namespace.Artifact, "2026", "11", "25", "120000_etl_0123456789abcdef")

	assert.Equal(t, "./etl/dag-run_1/dag-run_1.log", m.StoreLog(logFile))
	assert.Equal(t, "./2026/11/25/120000_etl_0123456789abcdef", m.StoreArtifact(artifactDir))
	assert.Equal(t, logFile, m.ResolveLog(m.StoreLog(logFile)))
	assert.Equal(t, artifactDir, m.ResolveArtifact(m.StoreArtifact(artifactDir)))
	assert.True(t, m.StoresRelative())
}

// A record of v2's run directories stores every path as given, as v2 does.
func TestStoreAsGiven(t *testing.T) {
	l := newLayout(t)
	m := runpath.New(l.namespace, l.namespace, false)

	logFile := filepath.Join(l.namespace.Log, "etl", "dag-run_1", "dag-run_1.log")
	assert.Equal(t, logFile, m.StoreLog(logFile))
	assert.Equal(t, logFile, m.ResolveLog(logFile))
	assert.False(t, m.StoresRelative())
}

func TestResolveRelativeStoringAsGiven(t *testing.T) {
	l := newLayout(t)
	m := runpath.New(l.namespace, l.namespace, false)

	assert.Equal(t,
		filepath.Join(l.namespace.Log, "etl", "dag-run_1", "dag-run_1.log"),
		m.ResolveLog("./etl/dag-run_1/dag-run_1.log"))
}

func TestResolveLegacy(t *testing.T) {
	l := newLayout(t)
	m := runpath.New(l.namespace, l.legacy, true)

	assert.Equal(t,
		filepath.Join(l.namespace.Log, "etl", "dag-run_1", "step.out"),
		m.ResolveLog(filepath.Join(l.legacy.Log, "etl", "dag-run_1", "step.out")))
	assert.Equal(t,
		filepath.Join(l.namespace.Artifact, "2026", "11", "25", "run"),
		m.ResolveArtifact(filepath.Join(l.legacy.Artifact, "2026", "11", "25", "run")))
}

// A v2 run worked in the directory of work directories or, up to v2.13, in
// its own directory of the run history. Migration moves both.
func TestResolveWorkDir(t *testing.T) {
	home := t.TempDir()
	namespace := runpath.Dirs{Runs: filepath.Join(home, "runs", "namespaces", "default"), Work: filepath.Join(home, "state", "dag-run-work")}
	legacy := runpath.Dirs{Runs: filepath.Join(home, "runs"), Work: filepath.Join(home, "runs", "dag-run-work")}
	m := runpath.New(namespace, legacy, true)

	for name, tc := range map[string]struct{ stored, want string }{
		"WorkDirectory":   {filepath.Join(legacy.Work, "etl", "1", "root"), filepath.Join(namespace.Work, "etl", "1", "root")},
		"RunHistory":      {filepath.Join(legacy.Runs, "etl", "dag-runs", "1", "work"), filepath.Join(namespace.Runs, "etl", "dag-runs", "1", "work")},
		"Namespace":       {filepath.Join(namespace.Work, "etl", "1", "root"), filepath.Join(namespace.Work, "etl", "1", "root")},
		"NamespaceRuns":   {filepath.Join(namespace.Runs, "etl", "dag-runs", "1", "work"), filepath.Join(namespace.Runs, "etl", "dag-runs", "1", "work")},
		"SetByDAG":        {filepath.Join(home, "project"), filepath.Join(home, "project")},
		"SetByDAGAsGiven": {"./project", "./project"},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, m.ResolveWorkDir(tc.stored))
		})
	}
}

// A path a DAG set outside the namespace's directories is stored and read as
// the DAG set it.
func TestKeepPathsOutside(t *testing.T) {
	l := newLayout(t)
	m := runpath.New(l.namespace, l.legacy, true)
	elsewhere := filepath.Join(t.TempDir(), "custom", "etl", "dag-run_1.log")
	// A sibling whose name extends the log directory's is outside it.
	sibling := l.namespace.Log + "-old" + string(filepath.Separator) + "x.log"

	for _, path := range []string{
		elsewhere,
		sibling,
		filepath.Join("logs", "etl", "dag-run_1.log"),
		"",
	} {
		assert.Equal(t, path, m.StoreLog(path))
		assert.Equal(t, path, m.ResolveLog(path))
	}
}

// When paths.log_dir is set, the namespace's log directory lies inside the v2
// one, and a path already under it stays where it is.
func TestResolveSetApart(t *testing.T) {
	logRoot := t.TempDir()
	namespace := runpath.Dirs{Log: filepath.Join(logRoot, "namespaces", "weather")}
	m := runpath.New(namespace, runpath.Dirs{Log: logRoot}, true)

	inNamespace := filepath.Join(namespace.Log, "etl", "dag-run_1.log")
	assert.Equal(t, inNamespace, m.ResolveLog(inNamespace))
	assert.Equal(t, inNamespace, m.ResolveLog(filepath.Join(logRoot, "etl", "dag-run_1.log")))
}

func TestZeroMapper(t *testing.T) {
	var m runpath.Mapper
	assert.Equal(t, "./etl/x.log", m.ResolveLog("./etl/x.log"))
	path := filepath.Join(t.TempDir(), "x.log")
	assert.Equal(t, path, m.StoreLog(path))
	assert.Equal(t, path, m.ResolveLog(path))
}
