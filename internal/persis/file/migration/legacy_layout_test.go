// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	procstore "github.com/dagucloud/dagu/v3/internal/persis/file/proc"
	"github.com/dagucloud/dagu/v3/internal/proc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The state that a release with projects left takes the names of
// namespaces once, whether that release finished its moves or left a plan
// that this one finishes under the old names first.
func TestRunRenamesLegacyLayout(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		// earlier records the journal that the earlier release left for
		// its move of the source a to the destination to.
		earlier func(t *testing.T, j journal, a, to string)
	}{
		{name: "Finished", earlier: func(t *testing.T, j journal, a, to string) {
			require.NoError(t, os.MkdirAll(filepath.Dir(to), 0o750))
			require.NoError(t, os.Rename(a, to))
			require.NoError(t, j.writeStatus(statusFile{
				Progress: Progress{Phase: phaseDone, Moved: 1, Total: 1},
				Version:  planVersion,
			}))
		}},
		{name: "Interrupted", earlier: func(t *testing.T, j journal, a, to string) {
			require.NoError(t, j.writePlan(planFile{Version: planVersion, Moves: []move{{From: a, To: to}}}))
			require.NoError(t, j.writeStatus(statusFile{Progress: Progress{Phase: phaseMoving, Total: 1}}))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			dataDir := filepath.Join(home, "data")
			logDir := filepath.Join(home, "logs")
			cfg := dataDirConfig(dataDir)
			cfg.Paths.LogDir = logDir
			cfg.Paths.Explicit.LogDir = true

			writeFile := func(path, content string) {
				t.Helper()
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
				require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
			}
			write := func(path string) { writeFile(path, "x") }
			writeFile(filepath.Join(dataDir, "projects.json"), `{"schema_version":2,"projects":[]}`)
			write(filepath.Join(dataDir, "projects", "ops", "project.json"))
			write(filepath.Join(dataDir, "projects-removing", "id1"))
			write(filepath.Join(logDir, ".projects", "ops", "project.json"))
			require.NoError(t, os.MkdirAll(filepath.Join(dataDir, "projects.lock"), 0o750))

			m := New(cfg, &fakeServices{}, noLiveRuns)
			m.planMoves = refusePlan(t)
			runs := v2Dir(t, dataDir, "dag-runs", "a", "f")
			tc.earlier(t, m.journal, runs, filepath.Join(dataDir, "projects", "default", "runs", "a"))

			done, err := m.Done()
			require.NoError(t, err)
			require.False(t, done)

			require.NoError(t, m.Run(context.Background()))
			assert.FileExists(t, filepath.Join(dataDir, "namespaces.json"))
			assert.FileExists(t, filepath.Join(dataDir, "namespaces", "ops", "namespace.json"))
			assert.FileExists(t, filepath.Join(dataDir, "namespaces", "default", "runs", "a", "f"))
			assert.FileExists(t, filepath.Join(dataDir, "namespaces-removing", "id1"))
			assert.FileExists(t, filepath.Join(logDir, "namespaces", "ops", "namespace.json"))
			for _, legacy := range []string{
				filepath.Join(dataDir, "projects.json"),
				filepath.Join(dataDir, "projects"),
				filepath.Join(dataDir, "projects-removing"),
				filepath.Join(dataDir, "projects.lock"),
				filepath.Join(logDir, ".projects"),
			} {
				assert.NoFileExists(t, legacy)
				assert.NoDirExists(t, legacy)
			}
			done, err = New(cfg, &fakeServices{}, noLiveRuns).Done()
			require.NoError(t, err)
			assert.True(t, done)
		})
	}
}

// State under both names is not merged: the migration stops and names both.
func TestRunRefusesLegacyLayoutBesideNew(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	for _, dir := range []string{"projects", "namespaces"} {
		require.NoError(t, os.MkdirAll(filepath.Join(dataDir, dir, "ops"), 0o750))
	}
	m, _ := newTestMigrator(t, dataDir, &fakeServices{}, nil)
	require.NoError(t, m.journal.writeStatus(statusFile{Progress: Progress{Phase: phaseDone}, Version: planVersion}))

	err := m.Run(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), filepath.Join(dataDir, "projects"))
	assert.Contains(t, err.Error(), filepath.Join(dataDir, "namespaces"))
}

// A run that a release with projects started writes under the old names, so
// the migration renames nothing until the run's process ends.
func TestRunWaitsForLegacyRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dataDir := t.TempDir()
	m, ticks := newTestMigrator(t, dataDir, &fakeServices{}, nil)
	require.NoError(t, m.journal.writeStatus(statusFile{Progress: Progress{Phase: phaseDone}, Version: planVersion}))
	procs := procstore.New(filepath.Join(dataDir, "projects", "ops", "state", "proc"))
	handle, err := procs.Acquire(ctx, "etl", proc.ProcMeta{
		StartedAt: time.Now().Unix(), Name: "etl", DAGRunID: "r1", AttemptID: "a1", RootName: "etl", RootDAGRunID: "r1",
	})
	require.NoError(t, err)

	done := runAsync(m)
	tickWaiting(t, ticks, done)
	assert.Equal(t, Progress{Phase: phaseWaitingForLegacyRuns, WaitingFor: []string{"etl:r1"}}, m.Progress())
	assert.DirExists(t, filepath.Join(dataDir, "projects", "ops"))

	require.NoError(t, handle.Stop(ctx))
	require.NoError(t, tickUntilDone(ticks, done))
	assert.DirExists(t, filepath.Join(dataDir, "namespaces", "ops"))
	finished, err := New(dataDirConfig(dataDir), &fakeServices{}, noLiveRuns).Done()
	require.NoError(t, err)
	assert.True(t, finished, "the finished status survives the wait")
}

// v2.32 finished version 6 with the state of a path set apart in
// .namespaces/, where a live run still writes. The migration renames the
// folder once the run ends, and only once: a process of v2.32, or the retry
// of a run that it started, may make the folder again.
func TestRunRenamesHiddenFolder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dataDir, logDir := t.TempDir(), t.TempDir()
	cfg := dataDirConfig(dataDir)
	cfg.Paths.LogDir = logDir
	cfg.Paths.Explicit.LogDir = true
	m := New(cfg, &fakeServices{}, noLiveRuns)
	ticks := make(chan time.Time)
	m.pollTicks = func() (<-chan time.Time, func()) { return ticks, func() {} }
	require.NoError(t, m.journal.writeStatus(statusFile{Progress: Progress{Phase: phaseDone}, Version: 6}))
	log := filepath.Join("ops", "etl", "run.log")
	require.NoError(t, os.MkdirAll(filepath.Join(logDir, ".namespaces", "ops", "etl"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(logDir, ".namespaces", log), []byte("x"), 0o600))
	handle, err := procstore.New(filepath.Join(dataDir, "namespaces", "ops", "state", "proc")).Acquire(ctx, "etl", proc.ProcMeta{
		StartedAt: time.Now().Unix(), Name: "etl", DAGRunID: "r1", AttemptID: "a1", RootName: "etl", RootDAGRunID: "r1",
	})
	require.NoError(t, err)

	done := runAsync(m)
	tickWaiting(t, ticks, done)
	assert.Equal(t, Progress{Phase: phaseWaitingForLegacyRuns, WaitingFor: []string{"etl:r1"}}, m.Progress())
	assert.FileExists(t, filepath.Join(logDir, ".namespaces", log))

	require.NoError(t, handle.Stop(ctx))
	require.NoError(t, tickUntilDone(ticks, done))
	assert.FileExists(t, filepath.Join(logDir, "namespaces", log))
	assert.NoDirExists(t, filepath.Join(logDir, ".namespaces"))

	require.NoError(t, os.MkdirAll(filepath.Join(logDir, ".namespaces", "ops", "etl"), 0o750))
	finished, err := New(cfg, &fakeServices{}, noLiveRuns).Done()
	require.NoError(t, err)
	assert.True(t, finished, "a folder made later starts no migration")
}
