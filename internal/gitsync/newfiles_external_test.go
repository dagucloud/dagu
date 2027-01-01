// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	gitconfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/gitsync"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	filedag "github.com/dagucloud/dagu/v3/internal/persis/file/dag"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
)

// A new script is listed and published with its execute bit, which a pull on
// another server keeps. On Windows, which keeps no execute bit, the #! that
// starts it makes it executable.
func TestNewScriptStaysExecutableOnAnotherServer(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "etl.yaml", content: "steps: []\n"}})
	writeLocalFile(t, env.dagsDir, "scripts/load.sh", "#!/bin/sh\necho load\n", 0o755)
	writeLocalFile(t, env.dagsDir, "sql/daily.sql", "select 1;\n", 0o644)

	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	for _, id := range []string{"scripts/load.sh", "sql/daily.sql"} {
		require.Contains(t, status.Items, id)
		assert.Equal(t, gitsync.StatusUntracked, status.Items[id].Status, id)
		assert.Equal(t, gitsync.SyncItemKindFile, status.Items[id].Kind, id)
	}

	_, err = env.svc.PublishAll(env.ctx, "add scripts", []string{"scripts/load.sh", "sql/daily.sql"}, nil)
	require.NoError(t, err)
	assert.Equal(t, filemode.Executable, pullExternalHeadFile(t, env.remoteRepo, "scripts/load.sh").Mode)
	assert.Equal(t, filemode.Regular, pullExternalHeadFile(t, env.remoteRepo, "sql/daily.sql").Mode)

	other := pullOnAnotherServer(t, env)
	info, err := os.Stat(filepath.Join(other, "scripts", "load.sh"))
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		assert.NotZero(t, info.Mode().Perm()&0o111)
	}
}

// A .gitignore at the top of the repository counts while only dags/ is
// synced, and the folder it ignores is never opened: an unreadable one would
// be named in the status.
func TestNewFilesLeaveIgnoredFolderUnopened(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder that the test cannot read")
	}

	env := newPullExternalPushTestAt(t, "dags", []pullExternalTestFile{
		{path: ".gitignore", content: "data/\n"},
		{path: "dags/etl.yaml", content: "steps: []\n"},
	})
	writeLocalFile(t, env.dagsDir, "data/x.csv", "1,2\n", 0o644)
	writeLocalFile(t, env.dagsDir, ".env", "TOKEN=secret\n", 0o600)
	writeLocalFile(t, env.dagsDir, "scripts/load.sh", "echo load\n", 0o644)
	dataDir := filepath.Join(env.dagsDir, "data")
	require.NoError(t, os.Chmod(dataDir, 0))
	t.Cleanup(func() { _ = os.Chmod(dataDir, 0o750) })

	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Contains(t, status.Items, "scripts/load.sh")
	assert.NotContains(t, status.Items, "data/x.csv")
	assert.NotContains(t, status.Items, ".env")
	assert.Nil(t, status.NewFiles)
}

// A new file whose item ID a file in Git has is not listed, and the status
// names both. A publish of one that the status listed before the branch had
// the other is refused, so the next pull still works.
func TestNewFileOfTakenName(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "scripts/deploy.yaml", content: "steps: []\n"}})
	writeLocalFile(t, env.dagsDir, "scripts/deploy", "#!/bin/sh\n", 0o755)

	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Equal(t, gitsync.SyncItemKindDAG, status.Items["scripts/deploy"].Kind)
	assert.Equal(t, gitsync.StatusSynced, status.Items["scripts/deploy"].Status)
	require.NotNil(t, status.NewFiles)
	assert.Equal(t, [][]string{{"scripts/deploy", "scripts/deploy.yaml"}}, status.NewFiles.SameName)

	// Dagu stops tracking the DAG, which the branch keeps.
	require.NoError(t, os.Remove(filepath.Join(env.dagsDir, "scripts", "deploy.yaml")))
	_, err = env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	_, err = env.svc.Forget(env.ctx, []string{"scripts/deploy"})
	require.NoError(t, err)
	// The name is free now, which the next look shows.
	env.svc.FilesChanged(env.ctx)
	status, err = env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	require.Equal(t, gitsync.StatusUntracked, status.Items["scripts/deploy"].Status)

	_, err = env.svc.PublishAll(env.ctx, "add deploy", []string{"scripts/deploy"}, nil)
	var validation *gitsync.ValidationError
	require.ErrorAs(t, err, &validation)
	assert.Contains(t, validation.Message, "scripts/deploy.yaml")
	_, err = env.svc.Publish(env.ctx, "scripts/deploy", "add deploy", false)
	require.ErrorAs(t, err, &validation)
	assertPullExternalHeadFileMissing(t, env.remoteRepo, "scripts/deploy")

	_, err = env.svc.Pull(env.ctx)
	require.NoError(t, err)
}

// Names that differ only in case are one name. Where the file system tells
// them apart, the new file is not listed; where it does not, it is the file
// in Git.
func TestNewFileOfNameInAnotherCase(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "scripts/Run.sh", content: "echo run\n"}})
	writeLocalFile(t, env.dagsDir, "scripts/run.sh", "echo other\n", 0o644)
	_, err := os.Stat(filepath.Join(env.dagsDir, "scripts", "RUN.SH"))
	ignoresCase := err == nil

	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.NotContains(t, status.Items, "scripts/run.sh")
	if ignoresCase {
		assert.Equal(t, gitsync.StatusModified, status.Items["scripts/Run.sh"].Status)
		assert.Nil(t, status.NewFiles)
	} else {
		require.NotNil(t, status.NewFiles)
		assert.Equal(t, [][]string{{"scripts/Run.sh", "scripts/run.sh"}}, status.NewFiles.SameName)
	}
}

// A look stops at 1,000 new files or 2,000 folders, and the status says so.
func TestNewFilesLookStopsAtLimits(t *testing.T) {
	t.Parallel()

	t.Run("files", func(t *testing.T) {
		t.Parallel()
		env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "etl.yaml", content: "steps: []\n"}})
		for i := range 1001 {
			writeLocalFile(t, env.dagsDir, fmt.Sprintf("out/%04d.csv", i), "1\n", 0o644)
		}

		status, err := env.svc.GetStatus(env.ctx)
		require.NoError(t, err)
		require.NotNil(t, status.NewFiles)
		assert.Equal(t, gitsync.NewFilesLimitFiles, status.NewFiles.Limit)
		assert.Equal(t, 1000, status.Counts.Untracked)
	})
	t.Run("folders", func(t *testing.T) {
		t.Parallel()
		env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "etl.yaml", content: "steps: []\n"}})
		for i := range 2500 {
			require.NoError(t, os.MkdirAll(filepath.Join(env.dagsDir, "node_modules", fmt.Sprintf("%04d", i)), 0o750))
		}
		cfg, err := env.svc.GetConfig(env.ctx)
		require.NoError(t, err)
		owners := &countedOwnerChecks{}
		svc := gitsync.NewService(cfg, env.dagsDir, filepath.Join(env.dagsDir, "wiki"), env.calendarsDir, env.dataDir,
			gitsync.WithDAGData(owners))

		status, err := svc.GetStatus(env.ctx)
		require.NoError(t, err)
		require.NotNil(t, status.NewFiles)
		assert.Equal(t, gitsync.NewFilesLimitFolders, status.NewFiles.Limit)
		// The folders past the limit are never checked: at most each folder
		// that the look opens, and the file at the top.
		assert.LessOrEqual(t, owners.checks, 2001)
	})
}

// A look reads no new file, so one that cannot be read is listed. A folder
// that cannot be read is named in the status, and its files are not listed.
func TestNewFilesLookReadsNoFile(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs files that the test cannot read")
	}

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "etl.yaml", content: "steps: []\n"}})
	writeLocalFile(t, env.dagsDir, "scripts/secret.sh", "echo\n", 0)
	writeLocalFile(t, env.dagsDir, "data/x.csv", "1\n", 0o644)
	dataDir := filepath.Join(env.dagsDir, "data")
	require.NoError(t, os.Chmod(dataDir, 0))
	t.Cleanup(func() { _ = os.Chmod(dataDir, 0o750) })

	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	require.Contains(t, status.Items, "scripts/secret.sh")
	assert.Equal(t, gitsync.StatusUntracked, status.Items["scripts/secret.sh"].Status)
	assert.NotContains(t, status.Items, "data/x.csv")
	require.NotNil(t, status.NewFiles)
	assert.Equal(t, []string{"data/"}, status.NewFiles.Unreadable)
}

// One look serves the status for a while, also across a pull that changes no
// file. A file added to a subfolder shows after it, and one added at the top
// of the DAG directory shows at once.
func TestStatusLooksForNewFilesOncePerInterval(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "etl.yaml", content: "steps: []\n"}})
	writeLocalFile(t, env.dagsDir, "scripts/load.sh", "echo load\n", 0o644)
	past := time.Now().Add(-time.Minute)
	require.NoError(t, os.Chtimes(env.dagsDir, past, past))
	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	require.Contains(t, status.Items, "scripts/load.sh")

	writeLocalFile(t, env.dagsDir, "scripts/unload.sh", "echo unload\n", 0o644)
	_, err = env.svc.Pull(env.ctx)
	require.NoError(t, err)
	status, err = env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.NotContains(t, status.Items, "scripts/unload.sh")

	writeLocalFile(t, env.dagsDir, "report.yaml", "steps: []\n", 0o644)
	status, err = env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Contains(t, status.Items, "report")
	assert.Contains(t, status.Items, "scripts/unload.sh")
}

// A pull that brings a .gitignore takes the files it ignores off the list at
// once, also when the synced folder has a name that starts with a dot.
func TestPullOfGitignoreLeavesNewFilesOut(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTestAt(t, ".flows", []pullExternalTestFile{{path: ".flows/etl.yaml", content: "steps: []\n"}})
	writeLocalFile(t, env.dagsDir, "out/result.csv", "1\n", 0o644)
	past := time.Now().Add(-time.Minute)
	require.NoError(t, os.Chtimes(env.dagsDir, past, past))
	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	require.Contains(t, status.Items, "out/result.csv")

	pushRemoteFile(t, env, ".gitignore", "/.flows/out/\n")
	_, err = env.svc.Pull(env.ctx)
	require.NoError(t, err)
	status, err = env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.NotContains(t, status.Items, "out/result.csv")
}

// A pull does not meet the record of a new file that was deleted since the
// look: the DAG that the branch adds under its name is pulled.
func TestPullAfterNewFileWasDeleted(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "etl.yaml", content: "steps: []\n"}})
	writeLocalFile(t, env.dagsDir, "scripts/deploy", "#!/bin/sh\n", 0o755)
	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	require.Contains(t, status.Items, "scripts/deploy")
	require.NoError(t, os.Remove(filepath.Join(env.dagsDir, "scripts", "deploy")))

	pushRemoteFile(t, env, "scripts/deploy.yaml", "steps: []\n")
	result, err := env.svc.Pull(env.ctx)
	require.NoError(t, err)
	assert.Empty(t, result.Conflicts)
	assert.FileExists(t, filepath.Join(env.dagsDir, "scripts", "deploy.yaml"))
	status, err = env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Equal(t, gitsync.SyncItemKindDAG, status.Items["scripts/deploy"].Kind)
	assert.Equal(t, gitsync.StatusSynced, status.Items["scripts/deploy"].Status)
}

// A publish of all asks the rules of the moment about a new file. One that a
// .gitignore came to ignore since the look is refused, and the next status
// leaves it out.
func TestPublishOfNewFileIgnoredSinceTheLook(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "etl.yaml", content: "steps: []\n"}})
	writeLocalFile(t, env.dagsDir, ".gitignore", "tmp/\n", 0o644)
	writeLocalFile(t, env.dagsDir, "out/credentials.json", "{}\n", 0o600)
	past := time.Now().Add(-time.Minute)
	require.NoError(t, os.Chtimes(env.dagsDir, past, past))
	status, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	require.Contains(t, status.Items, "out/credentials.json")

	// An edit in place leaves the top of the DAG directory as the look saw it.
	require.NoError(t, os.WriteFile(filepath.Join(env.dagsDir, ".gitignore"), []byte("tmp/\nout/\n"), 0o644))
	var validation *gitsync.ValidationError
	_, err = env.svc.PublishAll(env.ctx, "add files", []string{".gitignore", "out/credentials.json"}, nil)
	require.ErrorAs(t, err, &validation)
	assert.Contains(t, validation.Message, "out/credentials.json")
	assertPullExternalHeadFileMissing(t, env.remoteRepo, ".gitignore")
	assertPullExternalHeadFileMissing(t, env.remoteRepo, "out/credentials.json")

	status, err = env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.NotContains(t, status.Items, "out/credentials.json")
}

// A new file that git sync does not list is no item, and a publish that names
// it, by its revision or by its ID, says why, whether a look recorded the file
// or no look has seen it yet.
func TestNewFileThatIsNotListed(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		rel string
		// look reads the status, which looks for new files, before the file
		// is left out.
		look bool
		// gitignore is written to .gitignore to leave the file out. Without
		// it, another namespace comes to run the file in place.
		gitignore string
		message   string
	}{
		"IgnoredAfterTheLook": {
			rel: "out/report.csv", look: true, gitignore: "out/\n",
			message: "cannot publish out/report.csv: a .gitignore ignores it, so git sync does not list it",
		},
		"OfAnotherNamespace": {
			rel:     "weather.yaml",
			message: "cannot publish weather.yaml: it belongs to another namespace or to the library, so git sync does not list it",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "etl.yaml", content: "steps: []\n"}})
			svc, runInPlace := withNamespaces(t, env)
			writeLocalFile(t, env.dagsDir, tt.rel, "steps: []\n", 0o644)
			selectors := []gitsync.ItemSelector{{Kind: gitsync.SyncItemKindFile, Path: tt.rel}}
			views, err := svc.Items(env.ctx, selectors)
			require.NoError(t, err)
			require.Len(t, views, 1)
			if tt.look {
				status, err := svc.GetStatus(env.ctx)
				require.NoError(t, err)
				require.Contains(t, status.Items, views[0].ID)
			}
			if tt.gitignore != "" {
				writeLocalFile(t, env.dagsDir, ".gitignore", tt.gitignore, 0o644)
			} else {
				runInPlace(tt.rel)
			}

			left, err := svc.Items(env.ctx, selectors)
			require.NoError(t, err)
			assert.Empty(t, left)
			_, err = svc.PublishChanges(env.ctx, gitsync.ChangeSet{
				Items:   []gitsync.ItemRevision{{ID: views[0].ID, Revision: views[0].Revision}},
				Message: "Add the file",
			})
			var validation *gitsync.ValidationError
			require.ErrorAs(t, err, &validation)
			assert.Equal(t, tt.message, validation.Message)
			_, err = svc.Publish(env.ctx, views[0].ID, "Add the file", false)
			require.ErrorAs(t, err, &validation)
			assert.Equal(t, tt.message, validation.Message)
			assertPullExternalHeadFileMissing(t, env.remoteRepo, tt.rel)
		})
	}
}

// A new file can be published by its ID before a status listed it, as right
// after a pull, which does not look for new files.
func TestPublishOfNewFileBeforeAnyStatus(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "etl.yaml", content: "steps: []\n"}})
	writeLocalFile(t, env.dagsDir, "report.yaml", "steps: []\n", 0o644)
	_, err := env.svc.Pull(env.ctx)
	require.NoError(t, err)

	_, err = env.svc.Publish(env.ctx, "report", "add report", false)
	require.NoError(t, err)
	assert.Equal(t, "steps: []\n", pullExternalFileContent(t, env.remoteRepo, "report.yaml"))
}

// A file that git sync does not list hides no other file of its item ID:
// with scripts/deploy.yaml ignored, a receipt and a publish of scripts/deploy
// take the new script. When git sync lists neither, a publish refuses and
// gives the reason of the first.
func TestNewFileBesideUnlistedFileOfItsID(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		gitignore string
		// message is the refusal of the publish, or "" when the script is
		// published.
		message string
	}{
		"ScriptListed": {gitignore: "scripts/deploy.yaml\n"},
		"NeitherListed": {
			gitignore: "scripts/\n",
			message:   "cannot publish scripts/deploy.yaml: a .gitignore ignores it, so git sync does not list it",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "etl.yaml", content: "steps: []\n"}})
			writeLocalFile(t, env.dagsDir, ".gitignore", tt.gitignore, 0o644)
			writeLocalFile(t, env.dagsDir, "scripts/deploy.yaml", "steps: []\n", 0o644)
			writeLocalFile(t, env.dagsDir, "scripts/deploy", "#!/bin/sh\n", 0o755)

			views, err := env.svc.Items(env.ctx, []gitsync.ItemSelector{{Kind: gitsync.SyncItemKindFile, Path: "scripts/deploy"}})
			require.NoError(t, err)
			if tt.message != "" {
				assert.Empty(t, views)
				_, err = env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{
					Items:   []gitsync.ItemRevision{{ID: "scripts/deploy", Revision: "sha256:any"}},
					Message: "Add the deploy script",
				})
				var validation *gitsync.ValidationError
				require.ErrorAs(t, err, &validation)
				assert.Equal(t, tt.message, validation.Message)
				return
			}
			require.Len(t, views, 1)
			assert.Equal(t, gitsync.SyncItemKindFile, views[0].Kind)
			_, err = env.svc.PublishChanges(env.ctx, gitsync.ChangeSet{
				Items:   []gitsync.ItemRevision{{ID: views[0].ID, Revision: views[0].Revision}},
				Message: "Add the deploy script",
			})
			require.NoError(t, err)
			assert.Equal(t, "#!/bin/sh\n", pullExternalFileContent(t, env.remoteRepo, "scripts/deploy"))
			assertPullExternalHeadFileMissing(t, env.remoteRepo, "scripts/deploy.yaml")
		})
	}
}

// A publish by an ID that no status knows yet looks for new files with the
// Wiki folder of the branch, as a status does: with docs/ as that folder, as
// in a new process of the CLI, a file under docs/ of the DAG directory is no
// new file.
func TestPublishOfUnknownIDKnowsWikiOfBranch(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "docs/home.md", content: "# Home\n"}})
	_, err := env.svc.Pull(env.ctx)
	require.NoError(t, err)
	writeLocalFile(t, env.dagsDir, "docs/notes.md", "# Notes\n", 0o644)
	cfg, err := env.svc.GetConfig(env.ctx)
	require.NoError(t, err)
	svc := gitsync.NewService(cfg, env.dagsDir, filepath.Join(env.dagsDir, "wiki"), env.calendarsDir, env.dataDir)

	_, err = svc.Publish(env.ctx, "docs/notes.md", "Add notes", false)

	assert.True(t, gitsync.IsDAGNotFound(err), "error = %v", err)
	assertPullExternalHeadFileMissing(t, env.remoteRepo, "docs/notes.md")
}

// After a migration from v2, a file of the DAG directory may belong to
// another namespace, which runs it in place, or to the library. The look
// leaves such files out.
func TestNewFilesOfAnotherNamespace(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "etl.yaml", content: "steps: []\n"}})
	writeLocalFile(t, env.dagsDir, "report.yaml", "steps: []\n", 0o644)
	writeLocalFile(t, env.dagsDir, "weather.yaml", "steps: []\n", 0o644)
	writeLocalFile(t, env.dagsDir, "lib/shared.yaml", "steps: []\n", 0o644)
	svc, runInPlace := withNamespaces(t, env)
	runInPlace("weather.yaml")

	status, err := svc.GetStatus(env.ctx)
	require.NoError(t, err)
	assert.Contains(t, status.Items, "report")
	assert.NotContains(t, status.Items, "weather")
	assert.NotContains(t, status.Items, "lib/shared")
}

// A pull that brings a file at the path of a new file makes a conflict. The
// new file was never synced, as the diff and the preview say, so that only
// those who may read it see its text.
func TestNewFileInConflictWasNeverSynced(t *testing.T) {
	t.Parallel()

	env := newPullExternalPushTest(t, []pullExternalTestFile{{path: "etl.yaml", content: "steps: []\n"}})
	writeLocalFile(t, env.dagsDir, "scripts/deploy.sh", "TOKEN=secret\n", 0o644)
	_, err := env.svc.GetStatus(env.ctx)
	require.NoError(t, err)
	pushRemoteFile(t, env, "scripts/deploy.sh", "echo deploy\n")
	_, err = env.svc.Pull(env.ctx)
	require.NoError(t, err)

	diff, err := env.svc.GetSyncItemDiff(env.ctx, "scripts/deploy.sh")
	require.NoError(t, err)
	assert.Equal(t, gitsync.StatusConflict, diff.Status)
	assert.True(t, diff.NeverSynced)
	plan, err := env.svc.PlanChanges(env.ctx, gitsync.ChangeSet{
		Items:   []gitsync.ItemRevision{{ID: diff.ItemID, Revision: diff.Revision, Resolves: diff.RemoteCommit}},
		Message: "keep deploy",
	})
	require.NoError(t, err)
	require.Len(t, plan.Items, 1)
	assert.True(t, plan.Items[0].NeverSynced)

	synced, err := env.svc.GetSyncItemDiff(env.ctx, "etl")
	require.NoError(t, err)
	assert.False(t, synced.NeverSynced)
}

// withNamespaces returns a service of env that knows the namespaces of a
// migration from v2, with the library at lib/, and a func that makes the
// namespace legacy run the file at rel of the DAG directory in place.
func withNamespaces(t *testing.T, env *pullExternalPushTest) (gitsync.Service, func(rel string)) {
	t.Helper()

	registry := namespaceregistry.New(t.TempDir())
	namespacesDir := t.TempDir()
	owners := filedag.NewOwners(filedag.OwnerDirs{
		DAGsDir:       env.dagsDir,
		NamespacesDir: namespacesDir,
		Library:       filepath.Join(env.dagsDir, "lib"),
	}, registry, registry.InPlace(namespacesDir))
	store := filedag.NewStore(env.dagsDir, filedag.WithNamespace(namespace.DefaultName, owners),
		filedag.WithSkipExamples(true), filedag.WithIndexDir(t.TempDir()))
	cfg, err := env.svc.GetConfig(env.ctx)
	require.NoError(t, err)
	svc := gitsync.NewService(cfg, env.dagsDir, filepath.Join(env.dagsDir, "wiki"), env.calendarsDir, env.dataDir,
		gitsync.WithDAGData(persis.NewDAGRepository(store, persis.DAGRepositoryOptions{})))
	runInPlace := func(rel string) {
		real, err := filepath.EvalSymlinks(filepath.Join(env.dagsDir, rel))
		require.NoError(t, err)
		_, err = registry.RegisterMigrated(env.ctx, namespace.CreateInput{
			Name: "legacy", MigratedFrom: "legacy", InPlaceFiles: []string{real},
		})
		require.NoError(t, err)
	}
	return svc, runInPlace
}

// countedOwnerChecks is the DAGData of a look: it counts the checks of the
// owner of a file or folder, and places each in the namespace.
type countedOwnerChecks struct {
	// DAGData is nil, since a look needs only CheckVisible.
	gitsync.DAGData
	checks int
}

func (c *countedOwnerChecks) CheckVisible(context.Context, string) error {
	c.checks++
	return nil
}

// writeLocalFile writes content to rel in dir with perm, and the folders
// before it.
func writeLocalFile(t *testing.T, dir, rel, content string, perm os.FileMode) {
	t.Helper()
	filePath := filepath.Join(dir, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(filePath), 0o750))
	require.NoError(t, os.WriteFile(filePath, []byte(content), perm))
	require.NoError(t, os.Chmod(filePath, perm))
}

// pullOnAnotherServer pulls the branch of env into a DAG directory of its
// own, as another server that syncs the repository does, and returns it.
func pullOnAnotherServer(t *testing.T, env *pullExternalPushTest) string {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	dagsDir := filepath.Join(root, "dags")
	clonePullExternalTestRepo(env.ctx, t, dataDir, env.remotePath)
	svc := gitsync.NewService(&gitsync.Config{
		Enabled:    true,
		Repository: env.remotePath,
		Branch:     "main",
	}, dagsDir, filepath.Join(dagsDir, "wiki"), filepath.Join(root, "calendars"), dataDir)
	_, err := svc.Pull(env.ctx)
	require.NoError(t, err)
	return dagsDir
}

// pushRemoteFile commits content as the file at rel of the branch, as
// another server that publishes it does.
func pushRemoteFile(t *testing.T, env *pullExternalPushTest, rel, content string) {
	t.Helper()
	commitPullExternalTestFile(t, env.seedRepo, env.seedPath, rel, content, "add "+rel)
	require.NoError(t, env.seedRepo.Push(&git.PushOptions{
		RemoteName: "upstream",
		RefSpecs:   []gitconfig.RefSpec{"refs/heads/main:refs/heads/main"},
	}))
}
