// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	api "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/output"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestToExecStatus_MapsRemoteFieldsExplicitly(t *testing.T) {
	t.Parallel()

	detail := &api.DAGRunDetails{
		Name:           "example",
		DagRunId:       "run-1",
		RootDAGRunName: "example",
		RootDAGRunId:   "run-1",
		Status:         api.Status(ir.Running),
		StartedAt:      "2026-04-02T00:00:00Z",
		FinishedAt:     "",
		Log:            "/tmp/example.log",
		Params:         new("P1=foo"),
		WorkerId:       new("worker-a"),
		Labels:         &[]string{"env=prod"},
		Nodes: []api.Node{
			{
				Step: api.Step{
					Name: "step-1",
					Commands: &[]api.CommandEntry{
						{Command: "echo", Args: &[]string{"hello"}},
					},
				},
				Status:    api.NodeStatus(ir.NodeRunning),
				StartedAt: "2026-04-02T00:00:01Z",
				Stdout:    "/tmp/stdout",
				Stderr:    "/tmp/stderr",
				WaitingFor: &api.StepWait{
					Kind:   api.WaitKindService,
					Target: new("db.example.com:5432"),
					Reason: "dial tcp: lookup db.example.com: no such host",
					Since:  "2026-04-02T00:00:01Z",
				},
			},
		},
	}

	status, err := toExecStatus(detail)
	require.NoError(t, err)
	assert.Equal(t, "example", status.Name)
	assert.Equal(t, "run-1", status.DAGRunID)
	assert.Equal(t, ir.Running, status.Status)
	assert.Equal(t, "/tmp/example.log", status.Log)
	require.Len(t, status.Nodes, 1)
	assert.Equal(t, "step-1", status.Nodes[0].Step.Name)
	require.Len(t, status.Nodes[0].Step.Commands, 1)
	assert.Equal(t, "echo", status.Nodes[0].Step.Commands[0].Command)
	assert.Equal(t, []string{"hello"}, status.Nodes[0].Step.Commands[0].Args)
	assert.Equal(t, &ir.StepWait{
		Kind:   ir.WaitService,
		Target: "db.example.com:5432",
		Reason: "dial tcp: lookup db.example.com: no such host",
		Since:  "2026-04-02T00:00:01Z",
	}, status.Nodes[0].WaitingFor)
}

// The status tree of a remote run names the hold of a step as a local one does.
func TestRemoteStatusTreeNamesHold(t *testing.T) {
	t.Parallel()

	const at = "2026-12-31T09:00:00Z"
	tests := []struct {
		name   string
		status ir.NodeStatus
		hold   *api.StepHold
		want   string
	}{
		{name: "NotStarted", status: ir.NodeNotStarted, hold: &api.StepHold{By: new("alice"), At: at}, want: "load [hold set by alice]"},
		{name: "OnHold", status: ir.NodeOnHold, hold: &api.StepHold{By: new("alice"), At: at}, want: "load [on_hold by alice]"},
		{name: "UnknownUser", status: ir.NodeNotStarted, hold: &api.StepHold{At: at}, want: "load [hold set]"},
		{name: "NoHold", status: ir.NodeNotStarted, want: "load\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			status, err := toExecStatus(&api.DAGRunDetails{
				Name:     "etl",
				DagRunId: "run-1",
				Status:   api.Status(ir.Running),
				Nodes: []api.Node{{
					Step:   api.Step{Name: "load"},
					Status: api.NodeStatus(tc.status),
					Hold:   tc.hold,
				}},
			})
			require.NoError(t, err)
			tree := output.NewRenderer(output.Config{}).RenderDAGStatus(toCoreDAG("etl"), status)
			assert.Contains(t, tree, tc.want)
		})
	}
}

func TestIsLikelyLocalDAGArg(t *testing.T) {
	t.Parallel()

	// A forward slash always reads as a local path. A bare backslash can be a
	// valid character in a remote file ID, so only Windows drive-letter and
	// UNC prefixes read as local.
	tests := []struct {
		name string
		arg  string
		want bool
	}{
		{name: "yaml suffix", arg: "workflow.yaml", want: true},
		{name: "yml suffix", arg: "workflow.yml", want: true},
		{name: "uppercase yaml suffix", arg: "workflow.YAML", want: true},
		{name: "mixed case yml suffix", arg: "workflow.Yml", want: true},
		{name: "misleading yaml suffix", arg: "workflow.yaml.bak", want: false},
		{name: "posix separator", arg: "dir/workflow", want: true},
		{name: "windows drive path", arg: `C:\dags\workflow`, want: true},
		{name: "windows unc path", arg: `\\server\dags\workflow`, want: true},
		{name: "windows forward slashes", arg: "C:/dags/workflow", want: true},
		{name: "remote dag name", arg: "workflow", want: false},
		{name: "remote dag fileName", arg: "etl-dag", want: false},
		{name: "remote id with backslash", arg: `dir\workflow`, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, isLikelyLocalDAGArg(tt.arg))
		})
	}
}

// TestRemoteResolveLocalYAML verifies mixed-case local YAML arguments are rejected before HTTP.
func TestRemoteResolveLocalYAML(t *testing.T) {
	t.Parallel()

	var requested atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requested.Store(true)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	client := &remoteClient{baseURL: server.URL, client: server.Client()}
	_, err := client.resolveDAG(context.Background(), "FLOW.YAML")
	require.ErrorContains(t, err, "remote contexts only operate on DAGs")
	assert.False(t, requested.Load())
}

func TestRemoteStatusValueRejectsNone(t *testing.T) {
	t.Parallel()

	_, err := remoteStatusValue("none")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not supported")
}

func TestBuildRemoteHistoryQueryRejectsMalformedLimit(t *testing.T) {
	t.Parallel()

	command := &cobra.Command{Use: "history"}
	initFlags(command, historyFlags...)
	require.NoError(t, command.Flags().Set("limit", "10foo"))

	ctx := &Context{Command: command}
	_, _, err := buildRemoteHistoryQuery(ctx, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must be an integer")

	require.NoError(t, command.Flags().Set("limit", "0"))
	_, _, err = buildRemoteHistoryQuery(ctx, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "greater than 0")
}

func TestBuildRemoteHistoryQueryParsesMultipleStatuses(t *testing.T) {
	t.Parallel()

	command := &cobra.Command{Use: "history"}
	initFlags(command, historyFlags...)
	require.NoError(t, command.Flags().Set("status", "running,queued"))

	ctx := &Context{Command: command}
	query, limit, err := buildRemoteHistoryQuery(ctx, nil)
	require.NoError(t, err)

	assert.Equal(t, 100, limit)
	assert.Equal(t, []int{int(ir.Running), int(ir.Queued)}, query.Statuses)
}

func TestRemoteClientListDAGRunsUsesRepeatedStatusParams(t *testing.T) {
	t.Parallel()

	statusValues := make(chan []string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		statusValues <- append([]string(nil), r.URL.Query()["status"]...)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"dagRuns":[]}`))
	}))
	defer server.Close()

	client := &remoteClient{
		baseURL: server.URL,
		client:  server.Client(),
	}

	_, err := client.listDAGRuns(context.Background(), remoteHistoryQuery{
		Statuses: []int{int(ir.Running), int(ir.Queued)},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"1", "5"}, <-statusValues)
}

func TestRemoteClientRetryDAGRunSendsChildTarget(t *testing.T) {
	t.Parallel()

	type request struct {
		path string
		body api.RetryDAGRunJSONBody
	}
	requests := make(chan request, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body api.RetryDAGRunJSONBody
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		requests <- request{path: r.URL.Path, body: body}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := &remoteClient{
		baseURL: server.URL,
		client:  server.Client(),
	}
	stepName := "target"
	childRunID := "child-run"
	require.NoError(t, client.retryDAGRun(
		context.Background(),
		"root",
		"root-run",
		api.RetryDAGRunJSONBody{
			DagRunId:    "root-run",
			StepName:    &stepName,
			SubDAGRunId: &childRunID,
		},
	))

	got := <-requests
	assert.Equal(t, "/dag-runs/root/root-run/retry", got.path)
	assert.Equal(t, "root-run", got.body.DagRunId)
	require.NotNil(t, got.body.StepName)
	require.NotNil(t, got.body.SubDAGRunId)
	assert.Equal(t, "target", *got.body.StepName)
	assert.Equal(t, "child-run", *got.body.SubDAGRunId)
}

func TestRemoteClientSetStepHold(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		subDAGRunID, path string
	}{
		"Run":    {"", "/dag-runs/root/root-run/steps/deploy/hold"},
		"SubRun": {"child-run", "/dag-runs/root/root-run/sub-dag-runs/child-run/steps/deploy/hold"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var method, path string
			var body api.SetStepHoldRequest
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				method, path = r.Method, r.URL.Path
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()

			client := &remoteClient{baseURL: server.URL, client: server.Client()}
			require.NoError(t, client.setStepHold(t.Context(), "root", "root-run", tc.subDAGRunID, "deploy", true))
			assert.Equal(t, http.MethodPut, method)
			assert.Equal(t, tc.path, path)
			assert.Equal(t, api.SetStepHoldRequest{Hold: new(true)}, body)
		})
	}
}

func TestRemoteDAGLookup(t *testing.T) {
	t.Parallel()

	details := &api.DAGDetails{Name: "declared"}
	listed := api.DAGFile{FileName: "actual", Dag: api.DAG{Name: "declared"}}
	for _, tt := range []struct {
		name     string
		status   int
		details  *api.DAGDetails
		listed   []api.DAGFile
		fileName string
		wantErr  string
	}{
		{name: "Details", status: http.StatusOK, details: details, fileName: "lookup"},
		{name: "NameFallback", status: http.StatusNotFound, listed: []api.DAGFile{listed}, fileName: "actual"},
		{name: "MissingDetails", status: http.StatusOK, wantErr: "missing DAG identity"},
		{name: "EmptyName", status: http.StatusOK, details: &api.DAGDetails{}, wantErr: "missing DAG identity"},
		{name: "NotFound", status: http.StatusNotFound, wantErr: "was not found"},
		{name: "Ambiguous", status: http.StatusNotFound, listed: []api.DAGFile{listed, listed}, wantErr: "ambiguous"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/dags" {
					assert.Equal(t, "lookup", r.URL.Query().Get("name"))
					assert.NoError(t, json.NewEncoder(w).Encode(struct {
						Dags []api.DAGFile `json:"dags"`
					}{Dags: tt.listed}))
					return
				}
				assert.Equal(t, "/dags/lookup", r.URL.Path)
				w.WriteHeader(tt.status)
				assert.NoError(t, json.NewEncoder(w).Encode(api.GetDAGDetails200JSONResponse{Dag: tt.details}))
			}))
			defer server.Close()
			client := &remoteClient{baseURL: server.URL, client: server.Client()}
			dag, err := client.resolveDAG(context.Background(), "lookup")
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.fileName, dag.FileName)
			assert.Equal(t, "declared", dag.Dag.Name)
		})
	}
}

func TestRemoteStartSendsSteps(t *testing.T) {
	t.Parallel()

	bodies := make(chan api.ExecuteDAGJSONBody, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"dag":{"name":"etl"}}`))
			return
		}
		var body api.ExecuteDAGJSONBody
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		bodies <- body
		_, _ = w.Write([]byte(`{"dagRunId":"run-1"}`))
	}))
	defer server.Close()

	command := &cobra.Command{Use: "start"}
	initFlags(command, startFlags...)
	require.NoError(t, command.Flags().Set("only", "load"))
	require.NoError(t, command.Flags().Set("outputs-from", "source"))
	require.NoError(t, command.Flags().Set("output-from", "extract=run-9"))
	require.NoError(t, command.Flags().Set("output", "transform.rows=3"))
	ctx := &Context{
		Context: context.Background(),
		Command: command,
		Remote:  &remoteClient{baseURL: server.URL, client: server.Client()},
	}

	require.NoError(t, remoteRunStart(ctx, []string{"etl"}))

	body := <-bodies
	require.NotNil(t, body.Steps)
	assert.Equal(t, []string{"load"}, *body.Steps)
	require.NotNil(t, body.OutputsFromRunId)
	assert.Equal(t, "source", *body.OutputsFromRunId)
	require.NotNil(t, body.OutputsFromRuns)
	assert.Equal(t, map[string]string{"extract": "run-9"}, *body.OutputsFromRuns)
	require.NotNil(t, body.Outputs)
	assert.Equal(t, map[string]map[string]string{"transform": {"rows": "3"}}, *body.Outputs)
}

// A start refused for a changed carried step says how to reuse it anyway;
// with --allow-changed it is sent again with that step allowed.
func TestRemoteStartRefusedChangedStep(t *testing.T) {
	t.Parallel()

	const refusal = `{"code":"bad_request","message":"step extract cannot be reused from run source: the step changed since that run",` +
		`"details":{"refusedSteps":[{"step":"extract","runId":"source","status":"changed","changes":["step"],` +
		`"message":"step extract cannot be reused from run source: the step changed since that run"}]}}`
	for _, tc := range []struct {
		name         string
		allowChanged bool
		wantErr      string
		wantAllowed  [][]string
	}{
		{name: "WithoutConsent", wantErr: "the step changed since that run; pass --allow-changed to reuse the changed steps anyway", wantAllowed: [][]string{nil}},
		{name: "WithConsent", allowChanged: true, wantAllowed: [][]string{nil, {"extract"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var allowed [][]string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet {
					_, _ = w.Write([]byte(`{"dag":{"name":"etl"}}`))
					return
				}
				var body api.ExecuteDAGJSONBody
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				if body.AllowChangedSteps == nil {
					allowed = append(allowed, nil)
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(refusal))
					return
				}
				allowed = append(allowed, *body.AllowChangedSteps)
				_, _ = w.Write([]byte(`{"dagRunId":"run-1"}`))
			}))
			defer server.Close()

			command := &cobra.Command{Use: "start"}
			initFlags(command, startFlags...)
			require.NoError(t, command.Flags().Set("only", "load"))
			require.NoError(t, command.Flags().Set("outputs-from", "source"))
			if tc.allowChanged {
				require.NoError(t, command.Flags().Set("allow-changed", "true"))
			}
			var stderr strings.Builder
			command.SetErr(&stderr)
			ctx := &Context{
				Context: context.Background(),
				Command: command,
				Remote:  &remoteClient{baseURL: server.URL, client: server.Client()},
			}

			err := remoteRunStart(ctx, []string{"etl"})
			assert.Equal(t, tc.wantAllowed, allowed)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "reusing step extract from run source although the step changed since that run\n", stderr.String())
		})
	}
}

// A remote start prints no summary, so it rejects the flag that expands one.
func TestRemoteStartRejectsRecursiveOutput(t *testing.T) {
	t.Parallel()

	command := &cobra.Command{Use: "start"}
	initFlags(command, startFlags...)
	require.NoError(t, command.Flags().Set("recursive-output", "true"))
	ctx := &Context{Context: context.Background(), Command: command, Remote: &remoteClient{}}

	err := remoteRunStart(ctx, []string{"etl"})
	require.ErrorContains(t, err, "--recursive-output is only supported in the local context")
}

// Once the budget has passed since the first lookup, later sub-runs are not
// looked up at all.
func TestSubRunLookupBudget(t *testing.T) {
	t.Parallel()

	lookups := 0
	resolve := withSubRunLookupBudget(20*time.Millisecond, func(ir.SubDAGRun) (*ir.DAGRunStatus, error) {
		lookups++
		return &ir.DAGRunStatus{}, nil
	})

	_, err := resolve(ir.SubDAGRun{})
	require.NoError(t, err)
	time.Sleep(40 * time.Millisecond)
	_, err = resolve(ir.SubDAGRun{})
	require.ErrorIs(t, err, errSubRunLookupBudgetSpent)
	require.Equal(t, 1, lookups)
}

// The server resolves the slot, so the CLI sends --scheduled-at as given and
// prints the warnings the server returns.
func TestRemoteStartSendsScheduledAt(t *testing.T) {
	t.Parallel()

	bodies := make(chan api.ExecuteDAGJSONBody, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"dag":{"name":"etl"}}`))
			return
		}
		var body api.ExecuteDAGJSONBody
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		bodies <- body
		_, _ = w.Write([]byte(`{"dagRunId":"run-1","warnings":["off schedule"]}`))
	}))
	defer server.Close()

	command := &cobra.Command{Use: "start"}
	initFlags(command, startFlags...)
	require.NoError(t, command.Flags().Set("scheduled-at", "2026-11-09"))
	var stderr bytes.Buffer
	command.SetErr(&stderr)
	ctx := &Context{
		Context: context.Background(),
		Command: command,
		Remote:  &remoteClient{baseURL: server.URL, client: server.Client()},
	}

	require.NoError(t, remoteRunStart(ctx, []string{"etl"}))

	body := <-bodies
	require.NotNil(t, body.ScheduleTime)
	assert.Equal(t, "2026-11-09", *body.ScheduleTime)
	assert.Equal(t, "Warning: off schedule\n", stderr.String())
}

// A remote rerun goes through reschedule, which carries the slot the flag
// names for the server to resolve.
func TestRemoteRerunSendsScheduledAt(t *testing.T) {
	t.Parallel()

	bodies := make(chan api.RescheduleDAGRunJSONBody, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/reschedule") {
			var body api.RescheduleDAGRunJSONBody
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			bodies <- body
			_, _ = w.Write([]byte(`{"dagRunId":"run-2","queued":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"dag":{"name":"etl"}}`))
	}))
	defer server.Close()

	command := &cobra.Command{Use: "start"}
	initFlags(command, startFlags...)
	require.NoError(t, command.Flags().Set("from-run-id", "run-1"))
	require.NoError(t, command.Flags().Set("scheduled-at", "latest"))
	ctx := &Context{
		Context: context.Background(),
		Command: command,
		Remote:  &remoteClient{baseURL: server.URL, client: server.Client()},
	}

	require.NoError(t, remoteRunStart(ctx, []string{"etl"}))

	body := <-bodies
	require.NotNil(t, body.ScheduleTime)
	assert.Equal(t, "latest", *body.ScheduleTime)
}

// A remote restart checks the replacement with a dry run before it stops the
// run, then reruns for the slot the server resolved.
func TestRemoteRestartSendsScheduledAt(t *testing.T) {
	t.Parallel()

	var events []string
	var mu sync.Mutex
	record := func(event string) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
	}
	newServer := func(t *testing.T, rejectSlot bool) *httptest.Server {
		var stopped atomic.Bool
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.HasSuffix(r.URL.Path, "/stop"):
				stopped.Store(true)
				record("stop")
			case strings.HasSuffix(r.URL.Path, "/reschedule"):
				var body api.RescheduleDAGRunJSONBody
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				if body.DryRun != nil && *body.DryRun {
					record("dry-run " + *body.ScheduleTime)
					if rejectSlot {
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"code":"bad_request","message":"invalid scheduleTime"}`))
						return
					}
					_, _ = w.Write([]byte(`{"dagRunId":"run-2","queued":false,"scheduleTime":"2026-11-09T02:00:00+09:00"}`))
					return
				}
				record("reschedule " + *body.ScheduleTime)
				_, _ = w.Write([]byte(`{"dagRunId":"run-2","queued":true}`))
			case strings.Contains(r.URL.Path, "/dag-runs/"):
				status := ir.Running
				if stopped.Load() {
					status = ir.Aborted
				}
				_, _ = fmt.Fprintf(w, `{"dagRunDetails":{"dagRunId":"run-1","status":%d}}`, status)
			default:
				_, _ = w.Write([]byte(`{"dag":{"name":"etl"}}`))
			}
		}))
	}
	restart := func(server *httptest.Server) error {
		command := &cobra.Command{Use: "restart"}
		initFlags(command, restartFlags...)
		require.NoError(t, command.Flags().Set("scheduled-at", "latest"))
		ctx := &Context{
			Context: context.Background(),
			Command: command,
			Remote:  &remoteClient{baseURL: server.URL, client: server.Client()},
		}
		return remoteRunRestart(ctx, []string{"etl"})
	}

	server := newServer(t, false)
	defer server.Close()
	require.NoError(t, restart(server))
	assert.Equal(t, []string{"dry-run latest", "stop", "reschedule 2026-11-08T17:00:00Z"}, events)

	events = nil
	rejecting := newServer(t, true)
	defer rejecting.Close()
	require.Error(t, restart(rejecting))
	assert.Equal(t, []string{"dry-run latest"}, events, "a rejected slot leaves the run going")
}

// These cases replace process stdin and must remain sequential.
func TestRemoteRunParams(t *testing.T) {
	commands := []struct {
		name  string
		flags []commandLineFlag
		run   func(*Context, []string) error
	}{
		{name: "start", flags: startFlags, run: remoteRunStart},
		{name: "enqueue", flags: enqueueFlags, run: remoteRunEnqueue},
	}
	oversizedInput := strings.Repeat("x", maxStdinParamsSize+1)
	tests := []struct {
		name       string
		args       []string
		stdin      string
		wantParams *string
		wantValues []string
		wantErr    string
		wantUnread bool
		startOnly  bool
		closed     bool
	}{
		{
			name:    "ClosedStdinRejected",
			args:    []string{"--params-stdin", "etl"},
			closed:  true,
			wantErr: "params from stdin",
		},
		{
			name:       "FlagSkipsClosedStdin",
			args:       []string{"--params-stdin", "--params=P1=flag", "etl"},
			closed:     true,
			wantParams: new("P1=flag"),
		},
		{
			name:   "EmptyFlagSkipsClosedStdin",
			args:   []string{"--params-stdin", "--params=", "etl"},
			closed: true,
		},
		{
			name:       "DashSkipsClosedStdin",
			args:       []string{"--params-stdin", "etl", "--", "P1=dash"},
			closed:     true,
			wantParams: new(`P1="dash"`),
		},
		{
			name:   "EmptyDashSkipsClosedStdin",
			args:   []string{"--params-stdin", "etl", "--"},
			closed: true,
		},
		{
			name:       "InheritedStdinIgnored",
			args:       []string{"etl"},
			stdin:      "P1=stdin",
			wantUnread: true,
		},
		{
			name:       "DisabledStdinIgnored",
			args:       []string{"--params-stdin=false", "etl"},
			stdin:      "P1=stdin",
			wantUnread: true,
		},
		{
			name:       "InheritedOversizedStdinIgnored",
			args:       []string{"etl"},
			stdin:      oversizedInput,
			wantUnread: true,
		},
		{
			name:       "NamedStdin",
			args:       []string{"--params-stdin", "etl"},
			stdin:      "P1=foo P2=bar",
			wantParams: new("P1=foo P2=bar"),
		},
		{
			name:      "FromRunIDRejectsStdin",
			args:      []string{"--params-stdin", "--from-run-id=source", "etl"},
			stdin:     "P1=stdin",
			wantErr:   "parameters cannot be provided when using --from-run-id",
			startOnly: true,
		},
		{
			name:      "FromRunIDRejectsNode",
			args:      []string{"--node=web01", "--from-run-id=source", "etl"},
			wantErr:   "--node cannot be combined with --from-run-id",
			startOnly: true,
		},
		{
			name:       "FlagBeatsStdin",
			args:       []string{"--params-stdin", "--params=P1=flag", "etl"},
			stdin:      "P1=stdin",
			wantParams: new("P1=flag"),
		},
		{
			name:  "EmptyFlagBeatsStdin",
			args:  []string{"--params-stdin", "--params=", "etl"},
			stdin: "P1=stdin",
		},
		{
			name:       "DashBeatsFlagAndStdin",
			args:       []string{"--params-stdin", "--params=P1=flag", "etl", "--", "P1=dash"},
			stdin:      "P1=stdin",
			wantParams: new(`P1="dash"`),
		},
		{
			name:  "EmptyDashBeatsFlagAndStdin",
			args:  []string{"--params-stdin", "--params=P1=flag", "etl", "--"},
			stdin: "P1=stdin",
		},
		{
			name:  "EmptyFlagSkipsOversizedStdin",
			args:  []string{"--params-stdin", "--params=", "etl"},
			stdin: oversizedInput,
		},
		{
			name:       "FlagSkipsOversizedStdin",
			args:       []string{"--params-stdin", "--params=P1=flag", "etl"},
			stdin:      oversizedInput,
			wantParams: new("P1=flag"),
		},
		{
			name:       "DashSkipsOversizedStdin",
			args:       []string{"--params-stdin", "etl", "--", "P1=dash"},
			stdin:      oversizedInput,
			wantParams: new(`P1="dash"`),
		},
		{
			name:    "OversizedStdinRejected",
			args:    []string{"--params-stdin", "etl"},
			stdin:   oversizedInput,
			wantErr: "params from stdin exceed",
		},
		{
			name:  "WhitespaceStdin",
			args:  []string{"--params-stdin", "etl"},
			stdin: " \n\t\n",
		},
		{
			name:       "JSONStdin",
			args:       []string{"--params-stdin", "etl"},
			stdin:      `{"P1":"foo","P2":"bar"}`,
			wantParams: new(`{"P1":"foo","P2":"bar"}`),
		},
		{
			name:       "NamedQuotedStdin",
			args:       []string{"--params-stdin", "etl"},
			stdin:      "  P1=\"foo bar\" P2=\"\"\n",
			wantParams: new(`P1="foo bar" P2=""`),
			wantValues: []string{"P1=foo bar", "P2="},
		},
		{
			name:       "QuotedFlag",
			args:       []string{"--params-stdin", `--params="P1=foo P2=bar"`, "etl"},
			stdin:      "P1=stdin",
			wantParams: new("P1=foo P2=bar"),
			wantValues: []string{"P1=foo", "P2=bar"},
		},
		{
			name:       "DashSpacedValue",
			args:       []string{"etl", "--", "hello world"},
			wantParams: new(`"hello world"`),
			wantValues: []string{"P1=default1", "P2=default2", "1=hello world"},
		},
		{
			name:       "DashEmptyValue",
			args:       []string{"etl", "--", ""},
			wantParams: new(`""`),
			wantValues: []string{"P1=default1", "P2=default2", "1="},
		},
		{
			name:       "QuotedValueStdin",
			args:       []string{"--params-stdin", "etl"},
			stdin:      `"hello world"`,
			wantParams: new(`"hello world"`),
			wantValues: []string{"P1=default1", "P2=default2", "1=hello world"},
		},
		{
			name:       "EmptyValueStdin",
			args:       []string{"--params-stdin", "etl"},
			stdin:      `""`,
			wantParams: new(`""`),
			wantValues: []string{"P1=default1", "P2=default2", "1="},
		},
		{
			name:       "SpacedValueStdin",
			args:       []string{"--params-stdin", "etl"},
			stdin:      `" hello world "`,
			wantParams: new(`" hello world "`),
			wantValues: []string{"P1=default1", "P2=default2", "1= hello world "},
		},
	}
	for _, commandSpec := range commands {
		t.Run(commandSpec.name, func(t *testing.T) {
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					if tt.startOnly && commandSpec.name != "start" {
						t.Skip("enqueue does not support --from-run-id")
					}
					if tt.closed {
						stdin, err := os.Open(os.DevNull)
						require.NoError(t, err)
						require.NoError(t, stdin.Close())
						original := os.Stdin
						os.Stdin = stdin
						t.Cleanup(func() { os.Stdin = original })
					} else if len(tt.stdin) > maxStdinParamsSize {
						// Files avoid blocking on pipe capacity before the command reads.
						path := filepath.Join(t.TempDir(), "params.txt")
						require.NoError(t, os.WriteFile(path, []byte(tt.stdin), 0o600))
						file, err := os.Open(path)
						require.NoError(t, err)
						original := os.Stdin
						os.Stdin = file
						t.Cleanup(func() {
							os.Stdin = original
							require.NoError(t, file.Close())
						})
					} else {
						pipeStdin(t, tt.stdin)
					}

					requests := make(chan *string, 1)
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						if r.Method == http.MethodGet {
							_, _ = w.Write([]byte(`{"dag":{"name":"etl"}}`))
							return
						}
						var body struct {
							Params *string `json:"params"`
						}
						if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&body)) {
							w.WriteHeader(http.StatusBadRequest)
							return
						}
						requests <- body.Params
						_, _ = w.Write([]byte(`{"dagRunId":"run-1"}`))
					}))
					defer server.Close()

					command := &cobra.Command{Use: commandSpec.name}
					initFlags(command, commandSpec.flags...)
					require.NoError(t, command.Flags().Parse(tt.args))
					ctx := &Context{
						Context: context.Background(),
						Command: command,
						Remote:  &remoteClient{baseURL: server.URL, client: server.Client()},
					}

					err := commandSpec.run(ctx, command.Flags().Args())
					if tt.wantErr != "" {
						require.ErrorContains(t, err, tt.wantErr)
						select {
						case <-requests:
							t.Fatal("run submitted after invalid stdin")
						default:
						}
						return
					}
					require.NoError(t, err)
					if tt.wantUnread {
						remaining, err := io.ReadAll(os.Stdin)
						require.NoError(t, err)
						assert.Equal(t, tt.stdin, string(remaining))
					}
					select {
					case params := <-requests:
						if tt.wantParams == nil {
							require.Nil(t, params)
							return
						}
						require.NotNil(t, params)
						assert.Equal(t, *tt.wantParams, *params)
						if tt.wantValues != nil {
							source := []byte("params: P1=default1 P2=default2\nsteps:\n  - name: print\n    run: echo ok\n")
							dag, err := spec.LoadYAML(ctx, source, spec.WithParams(*params))
							require.NoError(t, err)
							assert.Equal(t, tt.wantValues, dag.Params)
						}
					default:
						t.Fatal("run was not submitted")
					}
				})
			}
		})
	}
}

func TestWaitForRemoteStopHonorsContextCancellation(t *testing.T) {
	t.Parallel()

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	ctx := &Context{
		Context: cancelled,
		Remote: &remoteClient{
			client: &http.Client{Timeout: time.Minute},
		},
	}

	err := waitForRemoteStop(ctx, "example", "run-1")
	require.Error(t, err)
	assert.True(t, errors.Is(err, context.Canceled))
}

func TestEnrichRemoteHistoryStatusPopulatesErrorAndMetadata(t *testing.T) {
	t.Parallel()

	status := &ir.DAGRunStatus{Name: "example", DAGRunID: "run-1"}
	detail := &api.DAGRunDetails{
		Name:           "example",
		DagRunId:       "run-1",
		RootDAGRunName: "example",
		RootDAGRunId:   "run-1",
		Status:         api.Status(ir.Failed),
		WorkerId:       new("worker-a"),
		Labels:         &[]string{"env=prod"},
		Nodes: []api.Node{
			{
				Step:   api.Step{Name: "step-1"},
				Status: api.NodeStatus(ir.NodeFailed),
				Error:  new("boom"),
			},
		},
	}

	require.NoError(t, enrichRemoteHistoryStatus(status, detail))
	assert.Equal(t, []string{"env=prod"}, status.Labels)
	assert.Equal(t, "worker-a", status.WorkerID)
	assert.Contains(t, status.Error, "boom")
}

func TestRemoteClientDecodesAPIErrorMessage(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"message":"boom"}`))
	}))
	defer server.Close()

	client := &remoteClient{baseURL: server.URL, client: server.Client()}
	_, err := client.getCurrentUser(context.Background())
	require.Error(t, err)

	var rerr *remoteError
	require.ErrorAs(t, err, &rerr)
	assert.Equal(t, http.StatusBadRequest, rerr.StatusCode)
	assert.Equal(t, "boom", rerr.Message)
}

func TestRemoteClientCapsErrorResponseBody(t *testing.T) {
	t.Parallel()

	// Multibyte content makes the byte cap land mid-rune; the surfaced
	// message must stay bounded and valid UTF-8.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(strings.Repeat("界", maxRemoteErrorBodyBytes)))
	}))
	defer server.Close()

	client := &remoteClient{baseURL: server.URL, client: server.Client()}
	_, err := client.getCurrentUser(context.Background())
	require.Error(t, err)

	var rerr *remoteError
	require.ErrorAs(t, err, &rerr)
	assert.Equal(t, http.StatusInternalServerError, rerr.StatusCode)
	assert.LessOrEqual(t, len(rerr.Message), maxRemoteErrorBodyBytes)
	assert.True(t, utf8.ValidString(rerr.Message))
	assert.True(t, strings.HasSuffix(rerr.Message, "…"))
}

func TestRemoteClientPreservesExactLimitErrorResponseBody(t *testing.T) {
	t.Parallel()

	// A body at exactly the limit must pass through unmodified, without the
	// truncation ellipsis.
	body := strings.Repeat("x", maxRemoteErrorBodyBytes)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()

	client := &remoteClient{baseURL: server.URL, client: server.Client()}
	_, err := client.getCurrentUser(context.Background())
	require.Error(t, err)

	var rerr *remoteError
	require.ErrorAs(t, err, &rerr)
	assert.Equal(t, body, rerr.Message)
}

// TestRemoteStatusJSON verifies remote `dagu status --format json` produces the
// same explicit JSON shape as local status for root runs, selects the requested
// run ID, treats failed runs as successful lookups, and preserves remote flag
// rejections without issuing unnecessary requests.
func TestRemoteStatusJSON(t *testing.T) {
	t.Parallel()

	runs := map[string]*api.DAGRunDetails{
		"run-ok": {
			Name:           "etl",
			DagRunId:       "run-ok",
			RootDAGRunName: "etl",
			RootDAGRunId:   "run-ok",
			Status:         api.Status(ir.Succeeded),
			Params:         new("SECRET=remote-secret-1"),
			WorkerId:       new("worker-1"),
			Nodes: []api.Node{
				{
					Step:   api.Step{Name: "extract"},
					Status: api.NodeStatus(ir.NodeSucceeded),
					Stdout: "/var/log/dagu/run-ok/extract.out",
					Stderr: "/var/log/dagu/run-ok/extract.err",
				},
			},
		},
		"run-fail": {
			Name:           "etl",
			DagRunId:       "run-fail",
			RootDAGRunName: "etl",
			RootDAGRunId:   "run-fail",
			Status:         api.Status(ir.Failed),
			Params:         new("SECRET=remote-secret-2"),
			WorkerId:       new("worker-2"),
			Nodes: []api.Node{
				{
					Step:   api.Step{Name: "extract"},
					Status: api.NodeStatus(ir.NodeSucceeded),
					Stdout: "/var/log/dagu/run-fail/extract.out",
					Stderr: "/var/log/dagu/run-fail/extract.err",
				},
				{
					Step:   api.Step{Name: "load"},
					Status: api.NodeStatus(ir.NodeFailed),
					Error:  new("\x1b[31mexit status 2\x1b[0m"),
					Stdout: "/var/log/dagu/run-fail/load.out",
					Stderr: "/var/log/dagu/run-fail/load.err",
				},
			},
			OnExit: &api.Node{
				Step:   api.Step{Name: "onExit"},
				Status: api.NodeStatus(ir.NodeFailed),
				Error:  new("cleanup failed"),
				Stdout: "/var/log/dagu/run-fail/onExit.out",
				Stderr: "/var/log/dagu/run-fail/onExit.err",
			},
		},
		"run-wait": {
			Name:           "etl",
			DagRunId:       "run-wait",
			RootDAGRunName: "etl",
			RootDAGRunId:   "run-wait",
			Status:         api.Status(ir.Running),
			Nodes: []api.Node{
				{
					Step:   api.Step{Name: "extract"},
					Status: api.NodeStatus(ir.NodeRunning),
					Stdout: "/var/log/dagu/run-wait/extract.out",
					Stderr: "/var/log/dagu/run-wait/extract.err",
					WaitingFor: &api.StepWait{
						Kind:   api.WaitKindService,
						Target: new("db:5432"),
						Reason: "dial tcp db:5432: connect: connection refused",
						Since:  "2026-12-31T09:00:00Z",
					},
				},
			},
		},
	}

	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/dags/etl":
			assert.NoError(t, json.NewEncoder(w).Encode(api.GetDAGDetails200JSONResponse{
				Dag: &api.DAGDetails{Name: "etl"},
			}))
		case "/dag-runs/etl/run-ok":
			assert.NoError(t, json.NewEncoder(w).Encode(api.GetDAGRunDetails200JSONResponse{
				DagRunDetails: *runs["run-ok"],
			}))
		case "/dag-runs/etl/run-fail", "/dag-runs/etl/latest":
			assert.NoError(t, json.NewEncoder(w).Encode(api.GetDAGRunDetails200JSONResponse{
				DagRunDetails: *runs["run-fail"],
			}))
		case "/dag-runs/etl/run-wait":
			assert.NoError(t, json.NewEncoder(w).Encode(api.GetDAGRunDetails200JSONResponse{
				DagRunDetails: *runs["run-wait"],
			}))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"dag run not found"}`))
		}
	}))
	defer server.Close()

	runRemoteStatus := func(t *testing.T, flags map[string]string) (string, error) {
		t.Helper()
		command := &cobra.Command{Use: "status"}
		initFlags(command, statusFlags...)
		var stdout bytes.Buffer
		command.SetOut(&stdout)
		for name, val := range flags {
			if err := command.Flags().Set(name, val); err != nil {
				return "", err
			}
		}
		ctx := &Context{
			Context: context.Background(),
			Command: command,
			Remote:  &remoteClient{baseURL: server.URL, client: server.Client()},
		}
		err := runStatus(ctx, []string{"etl"})
		return stdout.String(), err
	}

	decodeSingle := func(t *testing.T, raw string) map[string]any {
		t.Helper()
		dec := json.NewDecoder(strings.NewReader(raw))
		var obj map[string]any
		require.NoError(t, dec.Decode(&obj))
		var extra any
		require.ErrorIs(t, dec.Decode(&extra), io.EOF)
		return obj
	}

	t.Run("SelectsRequestedRun", func(t *testing.T) {
		out, err := runRemoteStatus(t, map[string]string{
			"format": "json",
			"run-id": "run-ok",
		})
		require.NoError(t, err)

		obj := decodeSingle(t, out)
		assert.Equal(t, map[string]any{
			"name":     "etl",
			"dagRunId": "run-ok",
			"status":   "succeeded",
			"steps": []any{
				map[string]any{
					"name":   "extract",
					"status": "succeeded",
					"stdout": "/var/log/dagu/run-ok/extract.out",
					"stderr": "/var/log/dagu/run-ok/extract.err",
				},
			},
		}, obj)
		assert.NotContains(t, out, "remote-secret-1")
		assert.NotContains(t, out, "worker-1")
	})

	t.Run("FailedRunAndLatestParity", func(t *testing.T) {
		byID, err := runRemoteStatus(t, map[string]string{
			"format": "json",
			"run-id": "run-fail",
		})
		require.NoError(t, err)

		latest, err := runRemoteStatus(t, map[string]string{
			"format": "json",
		})
		require.NoError(t, err)
		assert.Equal(t, byID, latest)

		obj := decodeSingle(t, byID)
		assert.Equal(t, map[string]any{
			"name":     "etl",
			"dagRunId": "run-fail",
			"status":   "failed",
			"steps": []any{
				map[string]any{
					"name":   "extract",
					"status": "succeeded",
					"stdout": "/var/log/dagu/run-fail/extract.out",
					"stderr": "/var/log/dagu/run-fail/extract.err",
				},
				map[string]any{
					"name":   "load",
					"status": "failed",
					"error":  "exit status 2",
					"stdout": "/var/log/dagu/run-fail/load.out",
					"stderr": "/var/log/dagu/run-fail/load.err",
				},
				map[string]any{
					"name":   "onExit",
					"status": "failed",
					"error":  "cleanup failed",
					"stdout": "/var/log/dagu/run-fail/onExit.out",
					"stderr": "/var/log/dagu/run-fail/onExit.err",
				},
			},
		}, obj)

		// Verify byte-for-byte parity with the shared local JSON renderer.
		localStatus, err := toExecStatus(runs["run-fail"])
		require.NoError(t, err)
		var localBuf bytes.Buffer
		require.NoError(t, renderStatusJSON(&localBuf, toCoreDAG("etl"), localStatus))
		assert.Equal(t, localBuf.String(), byID)
	})

	t.Run("NamesTheWaitOfAStep", func(t *testing.T) {
		out, err := runRemoteStatus(t, map[string]string{
			"format": "json",
			"run-id": "run-wait",
		})
		require.NoError(t, err)

		obj := decodeSingle(t, out)
		assert.Equal(t, map[string]any{
			"name":     "etl",
			"dagRunId": "run-wait",
			"status":   "running",
			"steps": []any{
				map[string]any{
					"name":   "extract",
					"status": "running",
					"stdout": "/var/log/dagu/run-wait/extract.out",
					"stderr": "/var/log/dagu/run-wait/extract.err",
					"waitingFor": map[string]any{
						"kind":   "service",
						"target": "db:5432",
						"reason": "dial tcp db:5432: connect: connection refused",
						"since":  "2026-12-31T09:00:00Z",
					},
				},
			},
		}, obj)

		localStatus, err := toExecStatus(runs["run-wait"])
		require.NoError(t, err)
		var localBuf bytes.Buffer
		require.NoError(t, renderStatusJSON(&localBuf, toCoreDAG("etl"), localStatus))
		assert.Equal(t, localBuf.String(), out)
	})

	t.Run("MissingRunReturnsError", func(t *testing.T) {
		out, err := runRemoteStatus(t, map[string]string{
			"format": "json",
			"run-id": "no-such-run",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "dag run not found")
		assert.Empty(t, out)
	})

	t.Run("RejectsSubRunIDInJSONMode", func(t *testing.T) {
		before := requests.Load()
		out, err := runRemoteStatus(t, map[string]string{
			"format":     "json",
			"run-id":     "run-ok",
			"sub-run-id": "child-1",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--sub-run-id is not supported for remote contexts")
		assert.Empty(t, out)
		assert.Equal(t, before, requests.Load())
	})

	t.Run("RejectsRecursiveOutputInJSONMode", func(t *testing.T) {
		before := requests.Load()
		out, err := runRemoteStatus(t, map[string]string{
			"format":           "json",
			"recursive-output": "true",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--recursive-output")
		assert.Contains(t, err.Error(), "--format json")
		assert.Empty(t, out)
		assert.Equal(t, before, requests.Load())
	})

	t.Run("RejectsInvalidFormat", func(t *testing.T) {
		before := requests.Load()
		out, err := runRemoteStatus(t, map[string]string{
			"format": "yaml",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--format")
		assert.Contains(t, err.Error(), "use text or json")
		assert.Empty(t, out)
		assert.Equal(t, before, requests.Load())
	})
}

// remoteContextName names the context that newRemoteHome adds.
const remoteContextName = "prod"

// newRemoteHome returns a home with the local namespaces of newNamespacesHome
// and the context prod, whose server serves handler.
func newRemoteHome(t *testing.T, handler http.Handler) namespacesHome {
	t.Helper()
	h := newNamespacesHome(t)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	dataDir := filepath.Join(h.home, "data")
	store, err := newCLIContextStore(dataDir, filepath.Join(dataDir, "contexts"))
	require.NoError(t, err)
	require.NoError(t, store.Create(t.Context(), &cliContext{Name: remoteContextName, ServerURL: server.URL, APIKey: "dagu_test_key"}))
	return h
}

// runRemote runs command with args in the context prod of the home.
func (h namespacesHome) runRemote(t *testing.T, command *cobra.Command, args ...string) error {
	t.Helper()
	root := &cobra.Command{Use: "dagu", SilenceUsage: true}
	root.PersistentFlags().String("context", "", "")
	root.AddCommand(command)
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SetArgs(append(args, "--context="+remoteContextName, "--dagu-home="+h.home, "--config="+h.config))
	return root.ExecuteContext(context.Background())
}

// newRemoteAPI returns a fake API with replies, which records each request.
func newRemoteAPI(replies map[string]any) *fakeConnectionAPI {
	return &fakeConnectionAPI{bodies: map[string]json.RawMessage{}, replies: replies}
}

// serverPaths are the paths of the fake that belong to the whole server, and
// so take no namespace.
var serverPaths = []string{"/auth/me", "/connection-providers", "/identity", "/identity/rotate", "/namespaces", "/oauth-apps"}

// namespacedServer answers as a server with the namespaces default and
// intraday: GET /namespaces lists them, a request that names another gets
// 404, and one to a path of the whole server that names any gets 400. The
// other requests get the replies of fake.
func namespacedServer(fake *fakeConnectionAPI) http.Handler {
	fake.set("GET /namespaces", map[string]any{"namespaces": []map[string]string{{"name": "default"}, {"name": "intraday"}}})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, named := r.URL.Query()["namespace"]
		wide := slices.Contains(serverPaths, r.URL.Path) || strings.HasPrefix(r.URL.Path, "/oauth-apps/")
		switch {
		case named && wide:
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "bad_request", "message": r.URL.Path + " does not take the namespace parameter"})
		case named && !slices.ContainsFunc([]string{"default", "intraday"}, func(n string) bool { return strings.EqualFold(n, name[0]) }):
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "not_found", "message": fmt.Sprintf("namespace %q not found", name[0])})
		default:
			fake.serve(w, r)
		}
	})
}

// startReplies are the replies a server sends to dagu start forecast.
func startReplies() map[string]any {
	return map[string]any{
		"GET /dags/forecast":        map[string]any{"dag": map[string]string{"name": "forecast"}},
		"POST /dags/forecast/start": map[string]string{"dagRunId": "run-1"},
	}
}

// A remote command acts on the namespace that --namespace or DAGU_NAMESPACE
// names on the server, after the server lists it. The default namespace is
// named to no server, and the current directory, which belongs to this host,
// does not choose.
func TestRemoteNamespace(t *testing.T) {
	inIntraday := []string{"GET /namespaces?", "GET /dags/forecast?namespace=intraday&project=intraday", "POST /dags/forecast/start?namespace=intraday&project=intraday"}
	unnamed := []string{"GET /dags/forecast?", "POST /dags/forecast/start?"}
	for _, tc := range []struct {
		name string
		env  string
		args []string
		dir  string
		want []string
	}{
		{name: "Variable", env: "intraday", want: inIntraday},
		{name: "Flag", args: []string{"--namespace=intraday"}, want: inIntraday},
		{name: "FlagOverVariable", env: "weather", args: []string{"--namespace=intraday"}, want: inIntraday},
		{name: "LegacyFlag", args: []string{"--project=intraday"}, want: inIntraday},
		{name: "DefaultVariable", env: "default", want: unnamed},
		{name: "DefaultFlag", env: "intraday", args: []string{"--namespace=default"}, want: unnamed},
		{name: "None", want: unnamed},
		{name: "Directory", dir: "dags/namespaces/weather", want: unnamed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DAGU_NAMESPACE", tc.env)
			fake := newRemoteAPI(startReplies())
			h := newRemoteHome(t, namespacedServer(fake))
			if tc.dir != "" {
				t.Chdir(filepath.Join(h.home, tc.dir))
			}
			err := h.runRemote(t, Start(), append([]string{"start", "forecast"}, tc.args...)...)
			require.NoError(t, err)
			assert.Equal(t, tc.want, fake.sent())
		})
	}
}

// A namespace that the server does not list for the context's API key, or a
// server without namespaces, which would act on its default namespace, fails
// the command before it sends any other request.
func TestRemoteNamespaceRefused(t *testing.T) {
	unnamed := []string{"GET /dags/forecast?", "POST /dags/forecast/start?"}
	for _, tc := range []struct {
		name       string
		namespaces bool
		env        string
		args       []string
		wantErr    string
		want       []string
	}{
		{
			name: "MissingByFlag", namespaces: true, args: []string{"--namespace=nowhere"},
			wantErr: `namespace "nowhere" does not exist on context prod, or the context's API key cannot see it; --namespace names it`,
			want:    []string{"GET /namespaces?"},
		},
		{
			name: "MissingByVariable", namespaces: true, env: "nowhere",
			wantErr: `namespace "nowhere" does not exist on context prod, or the context's API key cannot see it; DAGU_NAMESPACE names it`,
			want:    []string{"GET /namespaces?"},
		},
		{
			name: "ServerWithoutNamespaces", env: "intraday",
			wantErr: `the server of context prod has no namespaces, and DAGU_NAMESPACE names "intraday"; pass --namespace default only if you mean the DAGs of that server`,
			want:    []string{"GET /namespaces?"},
		},
		{name: "ServerWithoutNamespacesDefault", env: "default", want: unnamed},
		{name: "ServerWithoutNamespacesDefaultFlag", env: "intraday", args: []string{"--namespace=default"}, want: unnamed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DAGU_NAMESPACE", tc.env)
			fake := newRemoteAPI(startReplies())
			handler := http.HandlerFunc(fake.serve)
			if tc.namespaces {
				handler = namespacedServer(fake).ServeHTTP
			}
			h := newRemoteHome(t, handler)
			err := h.runRemote(t, Start(), append([]string{"start", "forecast"}, tc.args...)...)
			if tc.wantErr != "" {
				require.EqualError(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.want, fake.sent())
		})
	}
}

// In a step of a namespace, every command that works with a remote context
// acts on that namespace, sub DAG-runs and queues included. A command of the
// whole server names no namespace, which the server would refuse.
func TestRemoteNamespaceCommands(t *testing.T) {
	dag := map[string]any{"dag": map[string]string{"name": "forecast"}}
	details := func(status ir.Status) map[string]any {
		return map[string]any{"dagRunDetails": map[string]any{
			"name": "forecast", "dagRunId": "run-1", "rootDAGRunName": "forecast", "rootDAGRunId": "run-1", "status": status,
		}}
	}
	for _, tc := range []struct {
		name    string
		command func() *cobra.Command
		args    []string
		replies map[string]any
		want    []string
	}{
		{
			name: "Start", command: Start, args: []string{"start", "forecast"},
			replies: startReplies(),
			want:    []string{"GET /dags/forecast?namespace=intraday&project=intraday", "POST /dags/forecast/start?namespace=intraday&project=intraday"},
		},
		{
			name: "Enqueue", command: Enqueue, args: []string{"enqueue", "forecast"},
			replies: map[string]any{"GET /dags/forecast": dag, "POST /dags/forecast/enqueue": map[string]string{"dagRunId": "run-1"}},
			want:    []string{"GET /dags/forecast?namespace=intraday&project=intraday", "POST /dags/forecast/enqueue?namespace=intraday&project=intraday"},
		},
		{
			name: "Stop", command: Stop, args: []string{"stop", "forecast"},
			replies: map[string]any{"GET /dags/forecast": dag, "POST /dags/forecast/stop-all": nil},
			want:    []string{"GET /dags/forecast?namespace=intraday&project=intraday", "POST /dags/forecast/stop-all?namespace=intraday&project=intraday"},
		},
		{
			name: "Restart", command: Restart, args: []string{"restart", "forecast"},
			replies: map[string]any{
				"GET /dags/forecast":                       dag,
				"GET /dag-runs/forecast/latest":            details(ir.Running),
				"GET /dag-runs/forecast/run-1":             details(ir.Aborted),
				"POST /dag-runs/forecast/run-1/stop":       nil,
				"POST /dag-runs/forecast/run-1/reschedule": map[string]string{"dagRunId": "run-2"},
			},
			want: []string{
				"GET /dags/forecast?namespace=intraday&project=intraday", "GET /dag-runs/forecast/latest?namespace=intraday&project=intraday",
				"POST /dag-runs/forecast/run-1/reschedule?namespace=intraday&project=intraday", "POST /dag-runs/forecast/run-1/stop?namespace=intraday&project=intraday",
				"GET /dag-runs/forecast/run-1?namespace=intraday&project=intraday", "POST /dag-runs/forecast/run-1/reschedule?namespace=intraday&project=intraday",
			},
		},
		{
			name: "Retry", command: Retry, args: []string{"retry", "--run-id=run-1", "forecast"},
			replies: map[string]any{"GET /dags/forecast": dag, "POST /dag-runs/forecast/run-1/retry": nil},
			want:    []string{"GET /dags/forecast?namespace=intraday&project=intraday", "POST /dag-runs/forecast/run-1/retry?namespace=intraday&project=intraday"},
		},
		{
			name: "Status", command: Status, args: []string{"status", "forecast"},
			replies: map[string]any{"GET /dags/forecast": dag, "GET /dag-runs/forecast/latest": details(ir.Succeeded)},
			want:    []string{"GET /dags/forecast?namespace=intraday&project=intraday", "GET /dag-runs/forecast/latest?namespace=intraday&project=intraday"},
		},
		{
			name: "History", command: History, args: []string{"history", "forecast"},
			replies: map[string]any{"GET /dag-runs/forecast": map[string]any{"dagRuns": []any{}}},
			want:    []string{"GET /dag-runs/forecast?namespace=intraday&project=intraday"},
		},
		{
			name: "Dequeue", command: Dequeue, args: []string{"dequeue", "ingest"},
			replies: map[string]any{
				"GET /queues/ingest/items":             map[string]any{"items": []map[string]string{{"name": "forecast", "dagRunId": "run-1"}}},
				"GET /dag-runs/forecast/run-1/dequeue": nil,
			},
			want: []string{"GET /queues/ingest/items?limit=1&namespace=intraday&project=intraday", "GET /dag-runs/forecast/run-1/dequeue?namespace=intraday&project=intraday"},
		},
		{
			name: "HoldSubDAGRun", command: Hold, args: []string{"hold", "forecast", "--run-id=run-1", "--sub-run-id=child-1", "--step=load"},
			replies: map[string]any{"GET /dags/forecast": dag, "PUT /dag-runs/forecast/run-1/sub-dag-runs/child-1/steps/load/hold": nil},
			want:    []string{"GET /dags/forecast?namespace=intraday&project=intraday", "PUT /dag-runs/forecast/run-1/sub-dag-runs/child-1/steps/load/hold?namespace=intraday&project=intraday"},
		},
		{
			name: "Release", command: Release, args: []string{"release", "forecast", "--run-id=run-1", "--step=load"},
			replies: map[string]any{"GET /dags/forecast": dag, "PUT /dag-runs/forecast/run-1/steps/load/hold": nil},
			want:    []string{"GET /dags/forecast?namespace=intraday&project=intraday", "PUT /dag-runs/forecast/run-1/steps/load/hold?namespace=intraday&project=intraday"},
		},
		{
			name: "NodesList", command: Nodes, args: []string{"nodes", "list"},
			replies: map[string]any{"GET /nodes": map[string]any{"nodes": []any{}, "pagination": map[string]any{}}},
			want:    []string{"GET /nodes?namespace=intraday&page=1&perPage=200&project=intraday"},
		},
		{
			name: "NodesTest", command: Nodes, args: []string{"nodes", "test"},
			replies: map[string]any{
				"GET /nodes": map[string]any{
					"nodes":      []map[string]any{{"name": "web01", "host": "web01.internal", "timeout": "10s", "inventory": map[string]string{"id": "inv_1", "name": "fleet"}}},
					"pagination": map[string]any{},
				},
				"POST /node-connection-tests": rawReply("event: result\ndata: {\"node\":\"web01\",\"ok\":true}\n\nevent: done\ndata: {}\n\n"),
			},
			want: []string{"GET /nodes?namespace=intraday&page=1&perPage=200&project=intraday", "POST /node-connection-tests?namespace=intraday&project=intraday"},
		},
		{
			name: "ConnectionList", command: Connection, args: []string{"connection", "list"},
			replies: map[string]any{"GET /connections": map[string]any{"connections": []any{}}},
			want:    []string{"GET /connections?namespace=intraday&project=intraday"},
		},
		{
			name: "IdentitySetup", command: Identity, args: []string{"identity", "setup", "forecast"},
			replies: map[string]any{"POST /identity/setup": testIdentitySetup()},
			want:    []string{"POST /identity/setup?namespace=intraday&project=intraday"},
		},
		{
			name: "ConnectionProviders", command: Connection, args: []string{"connection", "providers"},
			replies: map[string]any{"GET /connection-providers": map[string]any{"providers": []any{}, "redirects": []any{}}},
			want:    []string{"GET /connection-providers?"},
		},
		{
			name: "ConnectionApps", command: Connection, args: []string{"connection", "apps", "list"},
			replies: map[string]any{"GET /oauth-apps": map[string]any{"apps": []any{}}},
			want:    []string{"GET /oauth-apps?"},
		},
		{
			name: "IdentityShow", command: Identity, args: []string{"identity", "show"},
			replies: map[string]any{"GET /identity": map[string]any{"serverId": "server-1", "keys": []any{}}},
			want:    []string{"GET /identity?"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DAGU_NAMESPACE", "intraday")
			fake := newRemoteAPI(tc.replies)
			h := newRemoteHome(t, namespacedServer(fake))
			require.NoError(t, h.runRemote(t, tc.command(), tc.args...))
			// A command that names the namespace asks first whether the
			// server lists it.
			want := tc.want
			if strings.Contains(want[0], "namespace=intraday") {
				want = append([]string{"GET /namespaces?"}, want...)
			}
			assert.Equal(t, want, fake.sent())
		})
	}
}

// dequeue of a queue without --dag-run dequeues the first run of the
// namespace that waits in it. A queue of config.yaml lists the runs of every
// namespace that the context's API key can see, so the head may belong to
// another namespace; then the command reads one more page and no further.
func TestRemoteDequeueFirstRunOfNamespace(t *testing.T) {
	// Each head is a run of another namespace than the command's, with the
	// name and ID of a run of the command's namespace that waits in another
	// queue.
	defaultHead := map[string]string{"name": "forecast", "dagRunId": "daily", "namespace": "default"}
	intradayHead := map[string]string{"name": "forecast", "dagRunId": "daily", "namespace": "intraday"}
	moreThanBound := make([]map[string]string, 100)
	for i := range moreThanBound {
		moreThanBound[i] = map[string]string{"name": "etl", "dagRunId": fmt.Sprintf("run-%d", i), "namespace": "default"}
	}
	inIntraday := []string{
		"GET /namespaces?",
		"GET /queues/ingest/items?limit=1&namespace=intraday&project=intraday",
		"GET /queues/ingest/items?cursor=next&limit=100&namespace=intraday&project=intraday",
	}
	for _, tc := range []struct {
		name    string
		env     string
		head    map[string]string
		second  map[string]any
		wantErr string
		want    []string
	}{
		{
			name: "NoRunOfNamespace", env: "intraday", head: defaultHead,
			second:  map[string]any{"items": []any{}},
			wantErr: "no dag-run found in queue ingest",
			want:    inIntraday,
		},
		{
			name: "RunOnSecondPage", env: "intraday", head: defaultHead,
			second: map[string]any{"items": []map[string]string{
				{"name": "etl", "dagRunId": "run-1", "namespace": "default"},
				{"name": "forecast", "dagRunId": "run-2", "namespace": "intraday"},
			}},
			want: append(slices.Clone(inIntraday), "GET /dag-runs/forecast/run-2/dequeue?namespace=intraday&project=intraday"),
		},
		{
			name: "BeyondSecondPage", env: "intraday", head: defaultHead,
			second:  map[string]any{"items": moreThanBound, "nextCursor": "more"},
			wantErr: "none of the first 101 runs that wait in queue ingest is of namespace intraday; name the run with --dag-run",
			want:    inIntraday,
		},
		{
			name: "DefaultNamespace", head: intradayHead,
			second: map[string]any{"items": []map[string]string{{"name": "forecast", "dagRunId": "run-2", "namespace": "default"}}},
			want: []string{
				"GET /queues/ingest/items?limit=1",
				"GET /queues/ingest/items?cursor=next&limit=100",
				"GET /dag-runs/forecast/run-2/dequeue?",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DAGU_NAMESPACE", tc.env)
			fake := newRemoteAPI(map[string]any{
				// The head ends at the cursor "next".
				"GET /queues/ingest/items": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					page := map[string]any{"items": []map[string]string{tc.head}, "nextCursor": "next"}
					if r.URL.Query().Get("cursor") == "next" {
						page = tc.second
					}
					_ = json.NewEncoder(w).Encode(page)
				}),
				"GET /dag-runs/forecast/daily/dequeue": nil,
				"GET /dag-runs/forecast/run-2/dequeue": nil,
			})
			h := newRemoteHome(t, namespacedServer(fake))
			err := h.runRemote(t, Dequeue(), "dequeue", "ingest")
			if tc.wantErr != "" {
				require.EqualError(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.want, fake.sent())
		})
	}
}

// A connection command checks the namespace itself before it registers an
// OAuth app, which belongs to the whole server, and before it decides from
// the tool catalog, whose errors it does not report. A namespace that the
// server does not list then changes nothing and fails as such.
func TestConnectionNamespaceCheckedFirst(t *testing.T) {
	clientFile := filepath.Join(t.TempDir(), "client.json")
	require.NoError(t, os.WriteFile(clientFile, []byte(`{"installed":{"client_id":"dagu"}}`), 0o600))
	for _, tc := range []struct {
		name string
		run  func(c *connectionCLI) error
	}{
		{name: "AddGoogle", run: func(c *connectionCLI) error {
			return c.addGoogle(context.Background(), googleAddRequest{name: "work", services: testServices, clientFile: clientFile, noBrowser: true})
		}},
		{name: "AddOAuth2", run: func(c *connectionCLI) error {
			return c.addOAuth2(context.Background(), oauth2AddRequest{
				name: "reports", scopes: []string{"reports.read"}, boundHosts: []string{"reports.example.com"},
				grant:     api.CreateConnectionRequestGrantClientCredentials,
				endpoints: api.OAuthAppEndpoints{TokenUrl: new("https://auth.example.com/token")},
				clientID:  "dagu", secretStdin: true,
			})
		}},
		{name: "Call", run: func(c *connectionCLI) error {
			return c.call(context.Background(), "work", "gmail", "send_message", "", false)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := newRemoteAPI(map[string]any{
				"POST /oauth-apps":            testApp(api.OAuthClientTypeDesktop),
				"GET /connections/work/tools": callToolsReply(false),
			})
			server := httptest.NewServer(namespacedServer(fake))
			t.Cleanup(server.Close)
			client := &remoteClient{
				baseURL: server.URL, client: server.Client(),
				served: &namespaceCheck{context: remoteContextName, source: "DAGU_NAMESPACE"},
			}
			// The CLI addresses the namespace ops, which the server lacks.
			c, _ := testConnectionCLI(client, strings.NewReader(testClientSecret+"\n"), nil)
			require.EqualError(t, tc.run(c), `namespace "ops" does not exist on context prod, or the context's API key cannot see it; DAGU_NAMESPACE names it`)
			assert.Equal(t, []string{"GET /namespaces?"}, fake.sent())
		})
	}
}
