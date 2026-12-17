// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/require"
)

func TestExternalJobRecords(t *testing.T) {
	t.Parallel()
	node := NewNode(ir.Step{Name: "submit"}, NodeState{})
	file, err := os.CreateTemp(t.TempDir(), "jobs")
	require.NoError(t, err)
	t.Cleanup(func() { _ = file.Close() })
	jobs := externalJobRecorder{file: file, owner: ir.ExternalJob{ExecutionID: "execution"}}

	_, err = file.WriteString(`{"provider":"batch","id":"a","status":"running"}`)
	require.NoError(t, err)
	require.False(t, jobs.capture(t.Context(), node))
	_, err = file.WriteString("\ninvalid\n" + `{"provider":"batch","id":"b","status":"ready","url":"javascript:alert(1)"}` + "\n")
	require.NoError(t, err)
	require.True(t, jobs.capture(t.Context(), node))
	first := node.State().ExternalJobs
	require.Len(t, first, 2)
	require.Empty(t, first[1].URL)
	require.False(t, jobs.capture(t.Context(), node))

	_, err = file.WriteString(`{"provider":"batch","id":"a","status":"done"}` + "\n")
	require.NoError(t, err)
	require.True(t, jobs.capture(t.Context(), node))
	require.Equal(t, "done", node.State().ExternalJobs[0].Status)
	require.Equal(t, "running", first[0].Status, "old snapshots remain immutable")

	for i := range maxExternalJobs - 2 {
		_, err = fmt.Fprintf(file, "{\"provider\":\"batch\",\"id\":\"job-%d\",\"status\":\"ready\"}\n", i)
		require.NoError(t, err)
	}
	require.True(t, jobs.capture(t.Context(), node))
	require.Len(t, node.State().ExternalJobs, maxExternalJobs)
	require.False(t, node.State().ExternalJobsTruncated)
	_, err = file.WriteString(`{"provider":"batch","id":"job-0","status":"done"}` + "\n")
	require.NoError(t, err)
	require.True(t, jobs.capture(t.Context(), node))
	require.False(t, node.State().ExternalJobsTruncated)
	_, err = file.WriteString(`{"provider":"batch","id":"overflow","status":"done"}` + "\n")
	require.NoError(t, err)
	require.True(t, jobs.capture(t.Context(), node))
	require.True(t, node.State().ExternalJobsTruncated)
	_, err = file.WriteString(`{"provider":"batch","id":"more","status":"done"}` + "\n")
	require.NoError(t, err)
	require.True(t, jobs.capture(t.Context(), node))
	latest := node.State().ExternalJobs
	require.Len(t, latest, maxExternalJobs)
	require.Equal(t, "job-0", latest[0].ID)
	require.Equal(t, "done", latest[0].Status)
	_, err = file.WriteString(strings.Repeat("x", maxExternalJobLine))
	require.NoError(t, err)
	require.False(t, jobs.capture(t.Context(), node))
	require.True(t, jobs.stopped)
}

// The same provider ID in a new execution is an independent registration.
func TestExternalJobsRetainTruncationAcrossExecutions(t *testing.T) {
	t.Parallel()
	node := NewNode(ir.Step{Name: "submit"}, NodeState{})
	for i := range maxExternalJobs + 2 {
		file, err := os.CreateTemp(t.TempDir(), "jobs")
		require.NoError(t, err)
		state := node.State()
		jobs := externalJobRecorder{
			file:      file,
			owner:     ir.ExternalJob{ExecutionID: fmt.Sprint(i)},
			prior:     state.ExternalJobs,
			truncated: state.ExternalJobsTruncated,
		}
		if i <= maxExternalJobs {
			_, err = file.WriteString(`{"provider":"batch","id":"shared","status":"ready"}` + "\n")
			require.NoError(t, err)
			require.True(t, jobs.capture(t.Context(), node))
			require.Len(t, node.State().ExternalJobs, min(i+1, maxExternalJobs))
		} else {
			require.False(t, jobs.capture(t.Context(), node))
		}
		require.Equal(t, i >= maxExternalJobs, node.State().ExternalJobsTruncated)
		require.NoError(t, file.Close())
	}
	require.Equal(t, "1", node.State().ExternalJobs[0].ExecutionID)
}
