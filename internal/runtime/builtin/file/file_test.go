// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFileExecutorWriteReadAndStat(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()

	writeOut := runFileAction(t, workDir, opWrite, map[string]any{
		"path":        "out/data.txt",
		"content":     "hello",
		"create_dirs": true,
	})

	var writeResult map[string]any
	require.NoError(t, json.Unmarshal(writeOut.Bytes(), &writeResult))
	assert.Equal(t, opWrite, writeResult["operation"])
	assert.Equal(t, float64(len("hello")), writeResult["bytes"])

	content, err := os.ReadFile(filepath.Join(workDir, "out", "data.txt"))
	require.NoError(t, err)
	assert.Equal(t, "hello", string(content))

	readOut := runFileAction(t, workDir, opRead, map[string]any{
		"path": "out/data.txt",
	})
	assert.Equal(t, "hello", readOut.String())

	statOut := runFileAction(t, workDir, opStat, map[string]any{
		"path": "out/data.txt",
	})

	var statResult map[string]any
	require.NoError(t, json.Unmarshal(statOut.Bytes(), &statResult))
	assert.Equal(t, opStat, statResult["operation"])
	assert.Equal(t, true, statResult["exists"])
	assert.Equal(t, "file", statResult["type"])
	assert.Equal(t, float64(len("hello")), statResult["size"])
}

func TestFileExecutorCopyMoveListAndDelete(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(workDir, "input"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "input", "a.txt"), []byte("alpha"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "input", "b.log"), []byte("beta"), 0o600))

	copyOut := runFileAction(t, workDir, opCopy, map[string]any{
		"source":      "input/a.txt",
		"destination": "stage/a.txt",
		"create_dirs": true,
	})
	assertJSONField(t, copyOut, "operation", opCopy)
	assertFileContent(t, filepath.Join(workDir, "stage", "a.txt"), "alpha")

	moveOut := runFileAction(t, workDir, opMove, map[string]any{
		"source":      "stage/a.txt",
		"destination": "stage/moved.txt",
	})
	assertJSONField(t, moveOut, "operation", opMove)
	assert.NoFileExists(t, filepath.Join(workDir, "stage", "a.txt"))
	assertFileContent(t, filepath.Join(workDir, "stage", "moved.txt"), "alpha")

	listOut := runFileAction(t, workDir, opList, map[string]any{
		"path":      ".",
		"recursive": true,
		"pattern":   "**/*.txt",
	})

	var listResult struct {
		Operation string `json:"operation"`
		Entries   []struct {
			Path string `json:"path"`
			Type string `json:"type"`
		} `json:"entries"`
	}
	require.NoError(t, json.Unmarshal(listOut.Bytes(), &listResult))
	assert.Equal(t, opList, listResult.Operation)
	require.Len(t, listResult.Entries, 2)
	assert.Equal(t, "input/a.txt", listResult.Entries[0].Path)
	assert.Equal(t, "file", listResult.Entries[0].Type)
	assert.Equal(t, "stage/moved.txt", listResult.Entries[1].Path)

	deleteOut := runFileAction(t, workDir, opDelete, map[string]any{
		"path": "stage/moved.txt",
	})
	assertJSONField(t, deleteOut, "operation", opDelete)
	assert.NoFileExists(t, filepath.Join(workDir, "stage", "moved.txt"))
}

func TestFileExecutorListsSymlinkedFolder(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(workDir, "releases", "42", "logs"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "releases", "42", "app.txt"), []byte("app"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "releases", "42", "logs", "run.txt"), []byte("run"), 0o600))
	if err := os.Symlink(filepath.Join("releases", "42"), filepath.Join(workDir, "current")); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}

	for _, tt := range []struct {
		name      string
		recursive bool
		want      []string
	}{
		{name: "Direct", want: []string{"app.txt"}},
		{name: "Recursive", recursive: true, want: []string{"app.txt", "logs/run.txt"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			out := runFileAction(t, workDir, opList, map[string]any{
				"path":      "current",
				"recursive": tt.recursive,
			})
			var result opResult
			require.NoError(t, json.Unmarshal(out.Bytes(), &result))
			assert.Equal(t, filepath.Join(workDir, "current"), result.Path)
			var got []string
			for _, entry := range result.Entries {
				got = append(got, entry.Path)
			}
			assert.Equal(t, tt.want, got)
			assert.Equal(t, int64(len(tt.want)), result.Files)
		})
	}
}

func TestFileExecutorConservativeDefaults(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "existing.txt"), []byte("old"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(workDir, "dir"), 0o750))

	writeExec, writeErr := newFileExecutorForTest(t, workDir, opWrite, map[string]any{
		"path":    "existing.txt",
		"content": "new",
	})
	require.NoError(t, writeErr)
	require.Error(t, writeExec.Run(context.Background()))
	assertFileContent(t, filepath.Join(workDir, "existing.txt"), "old")

	deleteExec, err := newFileExecutorForTest(t, workDir, opDelete, map[string]any{
		"path": "dir",
	})
	require.NoError(t, err)
	require.Error(t, deleteExec.Run(context.Background()))
	assert.DirExists(t, filepath.Join(workDir, "dir"))

	rootExec, err := newFileExecutorForTest(t, workDir, opDelete, map[string]any{
		"path":      filepath.VolumeName(workDir) + string(os.PathSeparator),
		"recursive": true,
	})
	require.NoError(t, err)
	require.Error(t, rootExec.Run(context.Background()))
}

func TestFileExecutorRejectsUnknownConfigKeys(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()

	_, err := newFileExecutorForTest(t, workDir, opDelete, map[string]any{
		"path":   "target.txt",
		"dryrun": true,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "dryrun")

	err = registry.ValidateExecutorConfig(executorType, map[string]any{
		"path":   "target.txt",
		"dryrun": true,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "dryrun")
}

func TestFileExecutorRejectsUnsafeCopyMoveTargets(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "same.txt"), []byte("old"), 0o600))

	copyExec, err := newFileExecutorForTest(t, workDir, opCopy, map[string]any{
		"source":      "same.txt",
		"destination": "same.txt",
		"overwrite":   true,
	})
	require.NoError(t, err)
	require.Error(t, copyExec.Run(context.Background()))
	assertFileContent(t, filepath.Join(workDir, "same.txt"), "old")

	moveExec, err := newFileExecutorForTest(t, workDir, opMove, map[string]any{
		"source":      "same.txt",
		"destination": "same.txt",
		"overwrite":   true,
	})
	require.NoError(t, err)
	require.Error(t, moveExec.Run(context.Background()))
	assertFileContent(t, filepath.Join(workDir, "same.txt"), "old")

	require.NoError(t, os.Mkdir(filepath.Join(workDir, "src"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "src", "data.txt"), []byte("data"), 0o600))
	dirCopyExec, err := newFileExecutorForTest(t, workDir, opCopy, map[string]any{
		"source":      "src",
		"destination": "src/nested",
		"recursive":   true,
	})
	require.NoError(t, err)
	require.Error(t, dirCopyExec.Run(context.Background()))
	assert.NoDirExists(t, filepath.Join(workDir, "src", "nested"))
}

// A share that maps every file to one owner refuses the mode change the copy
// asks for. The copy replaces the destination all the same, keeping a mode no
// wider than the source's.
func TestFileExecutorCopyOverwriteModeRefused(t *testing.T) {
	orig := copyPerm
	t.Cleanup(func() { copyPerm = orig })
	copyPerm = func(*os.File, os.FileMode) error { return fs.ErrPermission }

	for _, tt := range []struct {
		name     string
		srcMode  os.FileMode
		wantMode os.FileMode
	}{
		{name: "OwnerWrite", srcMode: 0o644, wantMode: 0o600},
		{name: "OwnerReadOnly", srcMode: 0o400, wantMode: 0o400},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.srcMode&0o200 == 0 && goruntime.GOOS == "windows" {
				t.Skip("a read-only source behaves differently on Windows")
			}

			workDir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(workDir, "source.txt"), []byte("source"), tt.srcMode))
			require.NoError(t, os.WriteFile(filepath.Join(workDir, "destination.txt"), []byte("destination"), 0o600))

			copyOut := runFileAction(t, workDir, opCopy, map[string]any{
				"source":      "source.txt",
				"destination": "destination.txt",
				"overwrite":   true,
			})
			assertJSONField(t, copyOut, "operation", opCopy)
			assertFileContent(t, filepath.Join(workDir, "destination.txt"), "source")

			if goruntime.GOOS == "windows" {
				return
			}
			info, err := os.Stat(filepath.Join(workDir, "destination.txt"))
			require.NoError(t, err)
			assert.Equal(t, tt.wantMode, info.Mode().Perm())
		})
	}
}

// The temporary copy does not lengthen a name the file system just accepts.
func TestFileExecutorCopyOverwriteLongName(t *testing.T) {
	t.Parallel()

	if goruntime.GOOS == "windows" {
		t.Skip("paths this long exceed MAX_PATH on Windows")
	}
	workDir := t.TempDir()
	destination := strings.Repeat("a", 251) + ".txt"
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "source.txt"), []byte("source"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, destination), []byte("destination"), 0o600))

	runFileAction(t, workDir, opCopy, map[string]any{
		"source":      "source.txt",
		"destination": destination,
		"overwrite":   true,
	})
	assertFileContent(t, filepath.Join(workDir, destination), "source")
}

func TestFileExecutorMoveOverwriteReplacesDestination(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "source.txt"), []byte("source"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "destination.txt"), []byte("destination"), 0o600))

	moveOut := runFileAction(t, workDir, opMove, map[string]any{
		"source":      "source.txt",
		"destination": "destination.txt",
		"overwrite":   true,
	})
	assertJSONField(t, moveOut, "operation", opMove)
	assert.NoFileExists(t, filepath.Join(workDir, "source.txt"))
	assertFileContent(t, filepath.Join(workDir, "destination.txt"), "source")
}

func TestFileExecutorMkdirParentsAndMissingOK(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()

	mkdirOut := runFileAction(t, workDir, opMkdir, map[string]any{
		"path": "a/b/c",
	})
	assertJSONField(t, mkdirOut, "operation", opMkdir)
	assert.DirExists(t, filepath.Join(workDir, "a", "b", "c"))

	deleteOut := runFileAction(t, workDir, opDelete, map[string]any{
		"path":       "not-there.txt",
		"missing_ok": true,
	})
	assertJSONField(t, deleteOut, "operation", opDelete)
}

func runFileAction(t *testing.T, workDir, op string, cfg map[string]any) *bytes.Buffer {
	t.Helper()

	exec, err := newFileExecutorForTest(t, workDir, op, cfg)
	require.NoError(t, err)

	out := &bytes.Buffer{}
	exec.SetStdout(out)
	require.NoError(t, exec.Run(context.Background()))
	return out
}

func newFileExecutorForTest(t *testing.T, workDir, op string, cfg map[string]any) (*executorImpl, error) {
	t.Helper()

	step := ir.Step{
		Name:     "file-step",
		Commands: []ir.CommandEntry{{Command: op}},
		ExecutorConfig: ir.ExecutorConfig{
			Type:   executorType,
			Config: cfg,
		},
	}
	dag := &ir.DAG{
		Name:               "file-test",
		WorkingDir:         workDir,
		WorkingDirExplicit: true,
	}
	ctx := runtime.NewContext(context.Background(), dag, "run-1", "")
	ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))

	exec, err := newExecutor(ctx, step)
	if err != nil {
		return nil, err
	}
	fileExec, ok := exec.(*executorImpl)
	require.True(t, ok)
	return fileExec, nil
}

func assertJSONField(t *testing.T, buf *bytes.Buffer, field string, want any) {
	t.Helper()

	var result map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &result))
	assert.Equal(t, want, result[field])
}

func assertFileContent(t *testing.T, path, want string) {
	t.Helper()

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, want, string(content))
}
