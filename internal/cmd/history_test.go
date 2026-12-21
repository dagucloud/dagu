// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseRelativeDuration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected time.Duration
		wantErr  bool
	}{
		{
			name:     "7 days",
			input:    "7d",
			expected: 7 * 24 * time.Hour,
			wantErr:  false,
		},
		{
			name:     "24 hours",
			input:    "24h",
			expected: 24 * time.Hour,
			wantErr:  false,
		},
		{
			name:     "1 week",
			input:    "1w",
			expected: 7 * 24 * time.Hour,
			wantErr:  false,
		},
		{
			name:     "30 days",
			input:    "30d",
			expected: 30 * 24 * time.Hour,
			wantErr:  false,
		},
		{
			name:     "single hour",
			input:    "1h",
			expected: 1 * time.Hour,
			wantErr:  false,
		},
		{
			name:     "2 weeks",
			input:    "2w",
			expected: 14 * 24 * time.Hour,
			wantErr:  false,
		},
		{
			name:    "invalid format - no unit",
			input:   "7",
			wantErr: true,
		},
		{
			name:    "invalid format - invalid unit",
			input:   "7x",
			wantErr: true,
		},
		{
			name:    "invalid format - no number",
			input:   "d",
			wantErr: true,
		},
		{
			name:    "invalid format - spaces",
			input:   "7 d",
			wantErr: true,
		},
		{
			name:    "empty string",
			input:   "",
			wantErr: true,
		},
		{
			name:    "negative number",
			input:   "-7d",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := parseRelativeDuration(tt.input)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestParseAbsoluteDateTime(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected time.Time
		wantErr  bool
	}{
		{
			name:     "RFC3339 format",
			input:    "2026-02-01T12:00:00Z",
			expected: time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC),
			wantErr:  false,
		},
		{
			name:     "date only format (midnight UTC)",
			input:    "2026-02-01",
			expected: time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC),
			wantErr:  false,
		},
		{
			name:     "datetime without timezone (UTC assumed)",
			input:    "2026-02-01T15:04:05",
			expected: time.Date(2026, 2, 1, 15, 4, 5, 0, time.UTC),
			wantErr:  false,
		},
		{
			name:    "invalid format",
			input:   "2026-13-01",
			wantErr: true,
		},
		{
			name:    "invalid format - wrong separator",
			input:   "2026/02/01",
			wantErr: true,
		},
		{
			name:    "empty string",
			input:   "",
			wantErr: true,
		},
		{
			name:    "invalid day",
			input:   "2026-02-30",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := parseAbsoluteDateTime(tt.input)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expected.UTC(), got.UTC())
		})
	}
}

func TestParseStatus(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected ir.Status
		wantErr  bool
	}{
		{
			name:     "running",
			input:    "running",
			expected: ir.Running,
			wantErr:  false,
		},
		{
			name:     "succeeded",
			input:    "succeeded",
			expected: ir.Succeeded,
			wantErr:  false,
		},
		{
			name:     "success (alias)",
			input:    "success",
			expected: ir.Succeeded,
			wantErr:  false,
		},
		{
			name:     "failed",
			input:    "failed",
			expected: ir.Failed,
			wantErr:  false,
		},
		{
			name:     "failure (alias)",
			input:    "failure",
			expected: ir.Failed,
			wantErr:  false,
		},
		{
			name:     "aborted",
			input:    "aborted",
			expected: ir.Aborted,
			wantErr:  false,
		},
		{
			name:     "canceled (alias)",
			input:    "canceled",
			expected: ir.Aborted,
			wantErr:  false,
		},
		{
			name:     "cancelled (alias)",
			input:    "cancelled",
			expected: ir.Aborted,
			wantErr:  false,
		},
		{
			name:     "cancel (alias)",
			input:    "cancel",
			expected: ir.Aborted,
			wantErr:  false,
		},
		{
			name:     "queued",
			input:    "queued",
			expected: ir.Queued,
			wantErr:  false,
		},
		{
			name:     "waiting",
			input:    "waiting",
			expected: ir.Waiting,
			wantErr:  false,
		},
		{
			name:     "not_started",
			input:    "not_started",
			expected: ir.NotStarted,
			wantErr:  false,
		},
		{
			name:     "uppercase input",
			input:    "RUNNING",
			expected: ir.Running,
			wantErr:  false,
		},
		{
			name:     "mixed case input",
			input:    "Failed",
			expected: ir.Failed,
			wantErr:  false,
		},
		{
			name:     "input with spaces",
			input:    "  succeeded  ",
			expected: ir.Succeeded,
			wantErr:  false,
		},
		{
			name:    "invalid status",
			input:   "invalid",
			wantErr: true,
		},
		{
			name:    "empty string",
			input:   "",
			wantErr: true,
		},
		{
			name:    "finished (not a valid status)",
			input:   "finished",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := parseStatus(tt.input)
			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), "invalid status")
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestParseStatuses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected []ir.Status
		wantErr  bool
	}{
		{
			name:     "comma-separated statuses",
			input:    "running,queued",
			expected: []ir.Status{ir.Running, ir.Queued},
		},
		{
			name:     "trims spaces",
			input:    " running, succeeded ",
			expected: []ir.Status{ir.Running, ir.Succeeded},
		},
		{
			name:     "ignores empty entries",
			input:    "running,,queued,",
			expected: []ir.Status{ir.Running, ir.Queued},
		},
		{
			name:    "rejects empty list",
			input:   ",,",
			wantErr: true,
		},
		{
			name:    "rejects mixed invalid status",
			input:   "running,unknown",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := parseStatuses(tt.input)
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "invalid status")
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestParseLabels(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected []string
	}{
		{
			name:     "single label",
			input:    "prod",
			expected: []string{"prod"},
		},
		{
			name:     "multiple labels",
			input:    "prod,critical",
			expected: []string{"prod", "critical"},
		},
		{
			name:     "labels with spaces",
			input:    "prod, critical, backend",
			expected: []string{"prod", "critical", "backend"},
		},
		{
			name:     "labels with extra whitespace",
			input:    "  prod  ,  critical  ",
			expected: []string{"prod", "critical"},
		},
		{
			name:     "empty string",
			input:    "",
			expected: nil,
		},
		{
			name:     "only commas",
			input:    ",,",
			expected: nil,
		},
		{
			name:     "empty labels between commas",
			input:    "prod,,critical",
			expected: []string{"prod", "critical"},
		},
		{
			name:     "single label with trailing comma",
			input:    "prod,",
			expected: []string{"prod"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := parseLabels(tt.input)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestFormatStatusText(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		status   ir.Status
		expected string
	}{
		{
			name:     "NotStarted",
			status:   ir.NotStarted,
			expected: "Not Started",
		},
		{
			name:     "Running",
			status:   ir.Running,
			expected: "Running",
		},
		{
			name:     "Succeeded",
			status:   ir.Succeeded,
			expected: "Succeeded",
		},
		{
			name:     "Failed",
			status:   ir.Failed,
			expected: "Failed",
		},
		{
			name:     "Aborted",
			status:   ir.Aborted,
			expected: "Aborted",
		},
		{
			name:     "Queued",
			status:   ir.Queued,
			expected: "Queued",
		},
		{
			name:     "PartiallySucceeded",
			status:   ir.PartiallySucceeded,
			expected: "Partially Succeeded",
		},
		{
			name:     "Waiting",
			status:   ir.Waiting,
			expected: "Waiting",
		},
		{
			name:     "Rejected",
			status:   ir.Rejected,
			expected: "Rejected",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := formatStatusText(tt.status)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestFormatTimestamp(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "RFC3339 format",
			input:    "2026-02-01T12:00:00Z",
			expected: "2026-02-01 12:00:00",
		},
		{
			name:     "Alternative format",
			input:    "2026-02-01 15:04:05",
			expected: "2026-02-01 15:04:05",
		},
		{
			name:     "empty string",
			input:    "",
			expected: "-",
		},
		{
			name:     "dash",
			input:    "-",
			expected: "-",
		},
		{
			name:     "invalid format (returned as-is)",
			input:    "invalid",
			expected: "invalid",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := formatTimestamp(tt.input)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestFormatDurationHuman(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		duration time.Duration
		expected string
	}{
		{
			name:     "negative duration",
			duration: -5 * time.Second,
			expected: "-",
		},
		{
			name:     "sub-second",
			duration: 500 * time.Millisecond,
			expected: "< 1s",
		},
		{
			name:     "seconds only",
			duration: 45 * time.Second,
			expected: "45s",
		},
		{
			name:     "minutes and seconds",
			duration: 2*time.Minute + 30*time.Second,
			expected: "2m30s",
		},
		{
			name:     "minutes only",
			duration: 5 * time.Minute,
			expected: "5m",
		},
		{
			name:     "hours and minutes",
			duration: 1*time.Hour + 5*time.Minute,
			expected: "1h5m",
		},
		{
			name:     "hours only",
			duration: 3 * time.Hour,
			expected: "3h",
		},
		{
			name:     "days and hours",
			duration: 2*24*time.Hour + 3*time.Hour,
			expected: "2d3h",
		},
		{
			name:     "days only",
			duration: 5 * 24 * time.Hour,
			expected: "5d",
		},
		{
			name:     "exactly one hour",
			duration: time.Hour,
			expected: "1h",
		},
		{
			name:     "exactly one day",
			duration: 24 * time.Hour,
			expected: "1d",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := formatDurationHuman(tt.duration)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestFormatParams(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "empty params",
			input:    "",
			expected: "-",
		},
		{
			name:     "short params",
			input:    "key=value",
			expected: "key=value",
		},
		{
			name:     "params at max length",
			input:    strings.Repeat("a", 40),
			expected: strings.Repeat("a", 40),
		},
		{
			name:     "params over max length (truncated)",
			input:    strings.Repeat("a", 50),
			expected: strings.Repeat("a", 37) + "...",
		},
		{
			name:     "long params with spaces",
			input:    "key1=value1 key2=value2 key3=value3 key4=value4",
			expected: "key1=value1 key2=value2 key3=value3 k...",
		},
		{
			// The byte cut must not split a multibyte rune.
			name:     "multibyte rune at cut boundary",
			input:    strings.Repeat("a", 36) + "界界",
			expected: strings.Repeat("a", 36) + "...",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := formatParams(tt.input)
			assert.Equal(t, tt.expected, got)
			assert.True(t, utf8.ValidString(got))
		})
	}
}

func TestRunIDNeverTruncated(t *testing.T) {
	// Note: not parallel - manipulates os.Stdout

	// This test verifies that run IDs are NEVER truncated in table output
	// This is critical for usability as users need to copy-paste full run IDs

	longRunID := "dag-run_20260201_120000Z_" + strings.Repeat("abcdef123456", 10)

	// Create a mock DAGRunStatus with the long run ID
	statuses := []*ir.DAGRunStatus{
		{
			Name:      "test-dag",
			DAGRunID:  longRunID,
			Status:    ir.Succeeded,
			StartedAt: "2026-02-01T12:00:00Z",
			Params:    "param1=value1",
		},
	}

	// Capture stdout to verify table output
	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stdout = w

	// Render table
	err = renderHistoryTable(statuses)
	require.NoError(t, err)

	// Restore stdout and read captured output
	require.NoError(t, w.Close())
	os.Stdout = oldStdout
	var buf bytes.Buffer
	_, err = io.Copy(&buf, r)
	require.NoError(t, err)

	output := buf.String()

	// Verify the full run ID appears in the output without truncation
	assert.Contains(t, output, longRunID, "Run ID must appear in full without any truncation")
	assert.Equal(t, strings.Count(output, longRunID), 1, "Run ID should appear exactly once in output")
}

func TestCSVOutput(t *testing.T) {
	// Note: not parallel - manipulates os.Stdout

	statuses := []*ir.DAGRunStatus{
		{
			Name:      "test-dag",
			DAGRunID:  "run-001",
			Status:    ir.Succeeded,
			StartedAt: "2026-02-01T12:00:00Z",
			Params:    "param1=value1",
		},
		{
			Name:      "another-dag",
			DAGRunID:  "run-002",
			Status:    ir.Failed,
			StartedAt: "2026-02-01T13:00:00Z",
			Params:    "",
		},
	}

	// Capture stdout
	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stdout = w

	// Render CSV
	err = renderHistoryCSV(statuses)
	require.NoError(t, err)

	// Restore stdout and read output
	require.NoError(t, w.Close())
	os.Stdout = oldStdout
	var buf bytes.Buffer
	_, err = io.Copy(&buf, r)
	require.NoError(t, err)

	output := buf.String()

	// Verify header
	assert.Contains(t, output, "DAG NAME,RUN ID,STATUS,STARTED (UTC),DURATION,PARAMS")

	// Verify data rows
	assert.Contains(t, output, "test-dag,run-001,Succeeded")
	assert.Contains(t, output, "another-dag,run-002,Failed")
}

func TestCSVEscaping(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "no escaping needed",
			input:    "simple-value",
			expected: "simple-value",
		},
		{
			name:     "contains comma",
			input:    "value,with,commas",
			expected: `"value,with,commas"`,
		},
		{
			name:     "contains double quote",
			input:    `value"with"quotes`,
			expected: `"value""with""quotes"`,
		},
		{
			name:     "contains newline",
			input:    "value\nwith\nnewlines",
			expected: "\"value\nwith\nnewlines\"",
		},
		{
			name:     "contains comma and quote",
			input:    `value,"with",both`,
			expected: `"value,""with"",both"`,
		},
		{
			name:     "empty string",
			input:    "",
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := escapeCSV(tt.input)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestHistoryJSONShowsIndexedRunError(t *testing.T) {
	// Note: not parallel - manipulates os.Stdout
	repo := persis.NewDAGRunRepository(filedagrun.NewStore(t.TempDir()), nil, persis.DAGRunRepositoryOptions{})
	dag := &ir.DAG{Name: "sync", Steps: []ir.Step{{Name: "upload"}}}
	day := time.Now().UTC().Truncate(24 * time.Hour).Add(-24 * time.Hour)

	for i := range 10 {
		runID := fmt.Sprintf("run-%02d", i)
		attempt, err := repo.CreateAttempt(t.Context(), dag, day.Add(time.Duration(i)*time.Minute), runID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, attempt.Open(t.Context()))

		status := ir.InitialStatus(dag)
		status.DAGRunID = runID
		status.AttemptID = attempt.ID()
		status.Status = ir.Failed
		if i == 0 {
			status.Error = "run-level failure"
		} else {
			status.Nodes[0].Status = ir.NodeFailed
			status.Nodes[0].Error = "destination is full"
		}
		require.NoError(t, attempt.Write(t.Context(), status))
		require.NoError(t, attempt.Close(t.Context()))
	}

	command := History()
	require.NoError(t, command.Flags().Set("format", "json"))
	ctx := &Context{
		Context:     t.Context(),
		Command:     command,
		Persistence: Persistence{DAGRunRepository: repo},
	}

	out, err := os.Create(filepath.Join(t.TempDir(), "history.json"))
	require.NoError(t, err)
	defer func() { _ = out.Close() }()

	oldStdout := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = oldStdout }()

	require.NoError(t, runHistory(ctx, []string{"sync"}))

	_, err = out.Seek(0, 0)
	require.NoError(t, err)

	var rows []struct {
		DAGRunID string `json:"dagRunId"`
		Error    string `json:"error"`
	}
	require.NoError(t, json.NewDecoder(out).Decode(&rows))
	require.Len(t, rows, 10)

	errorsByRun := make(map[string]string, len(rows))
	for _, row := range rows {
		errorsByRun[row.DAGRunID] = row.Error
	}
	assert.Equal(t, "run-level failure", errorsByRun["run-00"])
	assert.Equal(t, "upload: destination is full", errorsByRun["run-09"])
}
