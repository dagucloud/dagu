// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestWriter verifies writer persistence to new and existing status files.
func TestWriter(t *testing.T) {
	t.Parallel()

	th := setupTestRepository(t)

	t.Run("WriteStatusToNewFile", func(t *testing.T) {
		dag := th.DAG("test_write_status")
		dagRunID := uuid.Must(uuid.NewV7()).String()
		dagRunStatus := ir.NewStatusBuilder(dag.DAG).Create(dagRunID, ir.Running, 1, time.Now())
		writer := dag.Writer(t, dagRunID, time.Now())
		writer.Write(t, dagRunStatus)

		writer.AssertContent(t, "test_write_status", dagRunID, ir.Running)
	})

	t.Run("WriteStatusToExistingFile", func(t *testing.T) {
		dag := th.DAG("test_append_to_existing")
		dagRunID := uuid.Must(uuid.NewV7()).String()
		startedAt := time.Now()

		writer := dag.Writer(t, dagRunID, startedAt)

		dagRunStatus := ir.NewStatusBuilder(dag.DAG).Create(dagRunID, ir.Aborted, 1, time.Now())

		// Write initial status
		writer.Write(t, dagRunStatus)
		writer.Close(t)
		writer.AssertContent(t, "test_append_to_existing", dagRunID, ir.Aborted)

		// Append to existing file
		dataRoot := NewDataRoot(th.TmpDir, dag.Name)
		run, err := dataRoot.FindByDAGRunID(th.Context, dagRunID)
		require.NoError(t, err)

		latestRun, err := run.LatestAttempt(th.Context, nil)
		require.NoError(t, err)

		err = latestRun.Open(th.Context)
		require.NoError(t, err)
		defer func() {
			_ = latestRun.Close(th.Context)
		}()

		// Append new status
		dagRunStatus.Status = ir.Succeeded
		err = latestRun.Write(th.Context, dagRunStatus)
		require.NoError(t, err)

		// Verify appended data
		writer.AssertContent(t, "test_append_to_existing", dagRunID, ir.Succeeded)
	})
}

// TestWriterErrorHandling verifies writer lifecycle and error paths.
func TestWriterErrorHandling(t *testing.T) {
	t.Parallel()

	th := setupTestRepository(t)

	t.Run("OpenNonExistentDirectory", func(t *testing.T) {
		blocker := filepath.Join(t.TempDir(), "blocked")
		testutil.BlockPathWithFile(t, blocker)

		writer := NewWriter(filepath.Join(blocker, "file.dat"))
		err := writer.Open()
		assert.Error(t, err)
	})

	t.Run("WriteToClosedWriter", func(t *testing.T) {
		writer := NewWriter(filepath.Join(th.TmpDir, "test.dat"))
		require.NoError(t, writer.Open())
		require.NoError(t, writer.close())

		dag := th.DAG("test_write_to_closed_writer")
		dagRunID := uuid.Must(uuid.NewV7()).String()
		dagRunStatus := ir.NewStatusBuilder(dag.DAG).Create(dagRunID, ir.Running, 1, time.Now())
		assert.Error(t, writer.write(dagRunStatus))
	})

	t.Run("CloseMultipleTimes", func(t *testing.T) {
		writer := NewWriter(filepath.Join(th.TmpDir, "test.dat"))
		require.NoError(t, writer.Open())
		require.NoError(t, writer.close())
		assert.NoError(t, writer.close()) // Second close should not return an error
	})

	t.Run("IsOpenTracksLifecycle", func(t *testing.T) {
		writer := NewWriter(filepath.Join(th.TmpDir, "lifecycle.dat"))
		assert.False(t, writer.IsOpen())
		require.NoError(t, writer.Open())
		assert.True(t, writer.IsOpen())
		require.NoError(t, writer.close())
		assert.False(t, writer.IsOpen())
	})

	t.Run("WritesNewlineDelimitedJSON", func(t *testing.T) {
		writerPath := filepath.Join(th.TmpDir, "ndjson.dat")
		writer := NewWriter(writerPath)
		require.NoError(t, writer.Open())

		dag := th.DAG("test_newline_delimited_json")
		dagRunID := uuid.Must(uuid.NewV7()).String()
		dagRunStatus := ir.NewStatusBuilder(dag.DAG).Create(dagRunID, ir.Running, 1, time.Now())

		require.NoError(t, writer.write(dagRunStatus))
		require.NoError(t, writer.close())

		data, err := os.ReadFile(writerPath)
		require.NoError(t, err)
		require.NotEmpty(t, data)

		var decoded map[string]any
		require.NoError(t, json.Unmarshal(bytes.TrimRight(data, "\n"), &decoded))

		assert.Equal(t, byte('\n'), data[len(data)-1])
	})

	// A file whose end cannot be read may end in a partial line, so the next
	// status starts a line of its own.
	t.Run("UnreadableFileEndsPartialLine", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("needs a file that its owner can write but not read")
		}
		writerPath := filepath.Join(th.TmpDir, "unreadable.dat")
		require.NoError(t, os.WriteFile(writerPath, []byte(`{"partial`), 0200))
		writer := NewWriter(writerPath)
		require.NoError(t, writer.Open())

		dag := th.DAG("test_unreadable_partial_line")
		dagRunID := uuid.Must(uuid.NewV7()).String()
		require.NoError(t, writer.write(ir.NewStatusBuilder(dag.DAG).Create(dagRunID, ir.Running, 1, time.Now())))
		require.NoError(t, writer.close())

		require.NoError(t, os.Chmod(writerPath, 0600))
		read, err := ParseStatusFile(writerPath)
		require.NoError(t, err)
		assert.Equal(t, dagRunID, read.DAGRunID)
	})

	// A status that cannot be encoded leaves the file as it was, and the
	// writer keeps writing.
	t.Run("UnencodableStatus", func(t *testing.T) {
		writerPath := filepath.Join(th.TmpDir, "unencodable.dat")
		writer := NewWriter(writerPath)
		require.NoError(t, writer.Open())
		defer func() { _ = writer.close() }()

		dag := th.DAG("test_unencodable_status")
		status := ir.NewStatusBuilder(dag.DAG).Create(uuid.Must(uuid.NewV7()).String(), ir.Running, 1, time.Now())
		require.NoError(t, writer.write(status))
		before, err := os.ReadFile(writerPath)
		require.NoError(t, err)

		bad := status
		bad.AutoRetryBackoff = math.NaN()
		require.Error(t, writer.write(bad))
		after, err := os.ReadFile(writerPath)
		require.NoError(t, err)
		assert.Equal(t, before, after)

		status.Status = ir.Succeeded
		require.NoError(t, writer.write(status))
		read, err := ParseStatusFile(writerPath)
		require.NoError(t, err)
		assert.Equal(t, ir.Succeeded, read.Status)
	})

	t.Run("StoresARepeatedOutputOnce", func(t *testing.T) {
		writerPath := filepath.Join(th.TmpDir, "outputs.dat")
		writer := NewWriter(writerPath)
		require.NoError(t, writer.Open())

		dag := th.DAG("test_outputs_once")
		status := ir.NewStatusBuilder(dag.DAG).Create(uuid.Must(uuid.NewV7()).String(), ir.Succeeded, 1, time.Now())
		large := `{"diff":"` + strings.Repeat("+added line\n", 20000) + `end of diff"}`
		status.Nodes = []*ir.Node{{Step: ir.Step{Name: "fetch"}, Status: ir.NodeSucceeded,
			OutputValue: &large, OutputsValue: &large, StepOutputsValue: &large}}

		require.NoError(t, writer.write(status))
		require.NoError(t, writer.close())

		data, err := os.ReadFile(writerPath)
		require.NoError(t, err)
		assert.Equal(t, 1, bytes.Count(data, []byte("end of diff")))

		read, err := ParseStatusFile(writerPath)
		require.NoError(t, err)
		node := read.Nodes[0]
		for _, value := range []*string{node.OutputValue, node.OutputsValue, node.StepOutputsValue} {
			require.NotNil(t, value)
			assert.Equal(t, large, *value)
		}
	})
}
