// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/logpath"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/require"
)

// foreachFixture seeds a root run and a child run whose single step is a
// foreach over four items, with the records and body logs the executor
// writes: item 0 failed, item 1 succeeded and holds a nested foreach, item 2
// never started, and item 3 is retrying a body step.
type foreachFixture struct {
	server  test.Server
	dagName string
	stepDir string
}

func seedForeachRun(t *testing.T) foreachFixture {
	t.Helper()
	server := test.SetupServer(t)
	logDir := t.TempDir()
	stepLog := filepath.Join(logDir, "each.out")
	require.NoError(t, os.WriteFile(stepLog, []byte(`{"summary":{}}`), 0o600))
	stepDir := logpath.ForeachStepDir(filepath.Dir(stepLog), "each", nil)

	writeJSON(t, filepath.Join(stepDir, logpath.ForeachItemsFile), ir.ForeachItems{Total: 4, Items: []ir.ForeachItemRef{
		{Index: 0, Key: "a"}, {Index: 1, Key: "b"}, {Index: 2, Key: "c"}, {Index: 3, Key: "d"},
	}})
	writeJSON(t, filepath.Join(stepDir, "3", logpath.ForeachItemStatusFile), ir.ForeachItemStatus{
		Index: 3, Key: "d", Status: ir.NodeRunning, StartedAt: "2026-10-07T00:00:00Z",
		Steps: []ir.ForeachBodyStepStatus{{Name: "body", ID: "body", Status: ir.NodeRetrying, RetryCount: 1}},
	})
	writeJSON(t, filepath.Join(stepDir, "0", logpath.ForeachItemStatusFile), ir.ForeachItemStatus{
		Index: 0, Key: "a", Status: ir.NodeFailed, Error: "exit status 3",
		StartedAt: "2026-10-07T00:00:00Z", FinishedAt: "2026-10-07T00:00:02Z",
		Steps: []ir.ForeachBodyStepStatus{{
			Name: "body", ID: "body", Status: ir.NodeFailed, Error: "exit status 3",
			Stdout: "body.out", Stderr: "body.err",
		}},
	})
	writeFile(t, filepath.Join(stepDir, "0", "body.out"), "line 1\nline 2\nline 3\n")
	writeFile(t, filepath.Join(stepDir, "0", "body.err"), "real cause for a\n")
	writeJSON(t, filepath.Join(stepDir, "1", logpath.ForeachItemStatusFile), ir.ForeachItemStatus{
		Index: 1, Key: "b", Status: ir.NodeSucceeded,
		Steps: []ir.ForeachBodyStepStatus{
			{
				Name: "body", ID: "body", Status: ir.NodeSucceeded, Stdout: "body.out", Stderr: "body.err",
				AgentSession: &ir.AgentSession{Provider: "browser", State: ir.AgentSessionSucceeded, Events: []ir.AgentSessionEvent{
					{Sequence: 1, ID: "browser-1-1", Type: "tool", Name: "act", Status: "healed", Via: "model", Position: 1, Tokens: 42, Files: []string{"browser/body/01-act.png"}},
					{Sequence: 2, ID: "browser-1-2", Type: "tool", Name: "act", Status: "cache-hit", Via: "element", Position: 2},
				}},
				ModelUsage: &ir.StepModelUsage{Models: []ir.ModelUsage{{Provider: "openrouter", Model: "test/model", Calls: 1, InputTokens: 40, OutputTokens: 2}}},
			},
			{Name: "inner", Status: ir.NodeSucceeded, Foreach: true, Stdout: "inner.out", Stderr: "inner.err"},
		},
	})
	writeFile(t, filepath.Join(stepDir, "1", "body.out"), "item b\n")
	innerDir := filepath.Join(stepDir, "1", logpath.ForeachLogDirName, "inner")
	writeJSON(t, filepath.Join(innerDir, logpath.ForeachItemsFile), ir.ForeachItems{Total: 1, Items: []ir.ForeachItemRef{{Index: 0, Key: "0"}}})
	writeJSON(t, filepath.Join(innerDir, "0", logpath.ForeachItemStatusFile), ir.ForeachItemStatus{
		Index: 0, Key: "0", Status: ir.NodeSucceeded,
		Steps: []ir.ForeachBodyStepStatus{{Name: "deep", Status: ir.NodeSucceeded, Stdout: "deep.out"}},
	})
	writeFile(t, filepath.Join(innerDir, "0", "deep.out"), "deep output\n")

	dag := &ir.DAG{Name: "foreach-api", Steps: []ir.Step{{
		Name:           "each",
		ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeForeach},
		Foreach:        &ir.ForeachConfig{Items: []any{"a", "b", "c", "d"}},
	}}}
	root := ir.NewDAGRunRef(dag.Name, "root")
	for _, runID := range []string{root.ID, "child"} {
		opts := persis.DAGRunCreateAttemptOptions{}
		if runID != root.ID {
			opts.RootDAGRun = root
		}
		attempt, err := server.DAGRunRepository.CreateAttempt(server.Context, dag, time.Now(), runID, opts)
		require.NoError(t, err)
		status := ir.InitialStatus(dag)
		status.DAGRunID = runID
		status.AttemptID = attempt.ID()
		status.Root = root
		status.Status = ir.PartiallySucceeded
		status.Log = stepLog
		status.Nodes[0].Stdout = stepLog
		status.Nodes[0].Status = ir.NodePartiallySucceeded
		if runID == root.ID {
			status.Nodes[0].SubRuns = []ir.SubDAGRun{{DAGRunID: "child", DAGName: dag.Name}}
		}
		require.NoError(t, attempt.Open(server.Context))
		require.NoError(t, attempt.Write(server.Context, status))
		require.NoError(t, attempt.Close(server.Context))
	}
	return foreachFixture{server: server, dagName: dag.Name, stepDir: stepDir}
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	require.NoError(t, err)
	writeFile(t, path, string(data))
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func (f foreachFixture) get(t *testing.T, path string, want int) *test.Response {
	t.Helper()
	return f.server.Client().Get("/api/v1/dag-runs/" + f.dagName + "/root" + path).ExpectStatus(want).Send(t)
}

func TestForeachItems(t *testing.T) {
	t.Parallel()
	f := seedForeachRun(t)

	t.Run("failed items lead, then running, and unstarted items show as not started", func(t *testing.T) {
		var list api.ForeachItemList
		f.get(t, "/steps/each/foreach?remoteNode=local", http.StatusOK).Unmarshal(t, &list)
		require.Equal(t, 4, list.Total)
		require.Equal(t, api.ForeachItemCounts{NotStarted: 1, Running: 1, Succeeded: 1, Failed: 1}, list.Counts)
		require.Len(t, list.Items, 4)
		require.Equal(t, "0", list.Items[0].Item)
		require.Equal(t, api.NodeStatusLabelFailed, list.Items[0].StatusLabel)
		require.Equal(t, "exit status 3", *list.Items[0].Error)
		require.Equal(t, api.NodeStatusLabelRunning, list.Items[1].StatusLabel)
		require.Equal(t, "b", list.Items[2].Key)
		require.Equal(t, api.NodeStatusLabelNotStarted, list.Items[3].StatusLabel)
	})

	t.Run("status filter uses the same buckets as the counts", func(t *testing.T) {
		var list api.ForeachItemList
		f.get(t, "/steps/each/foreach?remoteNode=local&status=succeeded", http.StatusOK).Unmarshal(t, &list)
		require.Equal(t, 4, list.Total)
		require.Len(t, list.Items, 1)
		require.Equal(t, 1, list.Items[0].Index)

		f.get(t, "/steps/each/foreach?remoteNode=local&status=running", http.StatusOK).Unmarshal(t, &list)
		require.Len(t, list.Items, 1)
		require.Equal(t, 3, list.Items[0].Index)

		f.get(t, "/steps/each/foreach?remoteNode=local&status=not_started", http.StatusOK).Unmarshal(t, &list)
		require.Len(t, list.Items, 1)
		require.Equal(t, 2, list.Items[0].Index)
	})

	t.Run("paging", func(t *testing.T) {
		var list api.ForeachItemList
		f.get(t, "/steps/each/foreach?remoteNode=local&page=2&perPage=3", http.StatusOK).Unmarshal(t, &list)
		require.Len(t, list.Items, 1)
		require.Equal(t, 2, list.Items[0].Index)
	})

	t.Run("nested items listed by parent", func(t *testing.T) {
		var item api.ForeachItem
		f.get(t, "/steps/each/foreach/1?remoteNode=local", http.StatusOK).Unmarshal(t, &item)
		require.Len(t, item.Steps, 2)
		require.Nil(t, item.Steps[0].ForeachParent)
		require.NotNil(t, item.Steps[1].ForeachParent)
		parent := *item.Steps[1].ForeachParent
		require.Equal(t, "1.inner", parent)

		var list api.ForeachItemList
		f.get(t, "/steps/each/foreach?remoteNode=local&parent="+parent, http.StatusOK).Unmarshal(t, &list)
		require.Len(t, list.Items, 1)
		require.Equal(t, "1.inner.0", list.Items[0].Item)

		var log api.Log
		f.get(t, "/steps/each/foreach/1.inner.0/steps/deep/log?remoteNode=local", http.StatusOK).Unmarshal(t, &log)
		require.Equal(t, "deep output", log.Content)
	})

	t.Run("item detail reports body steps and log availability", func(t *testing.T) {
		var item api.ForeachItem
		f.get(t, "/steps/each/foreach/0?remoteNode=local", http.StatusOK).Unmarshal(t, &item)
		require.Equal(t, "a", item.Key)
		require.Nil(t, item.Execution)
		require.Nil(t, item.Steps[0].ExternalJobsTruncated)
		require.Equal(t, api.NodeStatusLabelFailed, item.StatusLabel)
		require.Len(t, item.Steps, 1)
		require.Equal(t, "body", item.Steps[0].Name)
		require.True(t, item.Steps[0].HasStdout)
		require.True(t, item.Steps[0].HasStderr)
	})

	t.Run("item detail reports a body step's agent session and model usage", func(t *testing.T) {
		var item api.ForeachItem
		f.get(t, "/steps/each/foreach/1?remoteNode=local", http.StatusOK).Unmarshal(t, &item)
		session := item.Steps[0].AgentSession
		require.NotNil(t, session)
		require.NotNil(t, session.Events)
		events := *session.Events
		require.Len(t, events, 2)
		require.Equal(t, "healed", *events[0].Status)
		require.Equal(t, "model", *events[0].Via)
		require.Equal(t, []string{"browser/body/01-act.png"}, *events[0].Files)
		require.Equal(t, "cache-hit", *events[1].Status)
		require.NotNil(t, item.Steps[0].ModelUsage)
		require.Equal(t, int64(1), (*item.Steps[0].ModelUsage.Models)[0].Calls)

		require.Nil(t, item.Steps[1].AgentSession)
		require.Nil(t, item.Steps[1].ModelUsage)
	})

	t.Run("body step log honours stream and tail", func(t *testing.T) {
		var log api.Log
		f.get(t, "/steps/each/foreach/0/steps/body/log?remoteNode=local&stream=stderr", http.StatusOK).Unmarshal(t, &log)
		require.Equal(t, "real cause for a", log.Content)

		f.get(t, "/steps/each/foreach/0/steps/body/log?remoteNode=local&stream=stdout&tail=1", http.StatusOK).Unmarshal(t, &log)
		require.Equal(t, "line 3", log.Content)
		require.Equal(t, 3, *log.TotalLines)
	})

	t.Run("download streams the file", func(t *testing.T) {
		resp := f.get(t, "/steps/each/foreach/0/steps/body/log/download?remoteNode=local&stream=stderr", http.StatusOK)
		require.Equal(t, "real cause for a\n", resp.Body)
		require.Contains(t, resp.Response.Header().Get("Content-Disposition"), "0-body-stderr.log")
	})

	t.Run("missing records are not found", func(t *testing.T) {
		f.get(t, "/steps/each/foreach/2?remoteNode=local", http.StatusNotFound)
		f.get(t, "/steps/each/foreach/7?remoteNode=local", http.StatusNotFound)
		f.get(t, "/steps/each/foreach/0/steps/nope/log?remoteNode=local", http.StatusNotFound)
		f.get(t, "/steps/missing/foreach?remoteNode=local", http.StatusNotFound)
		f.get(t, "/steps/each/foreach/0.inner/steps/body/log?remoteNode=local", http.StatusBadRequest)
		f.get(t, "/steps/each/foreach?remoteNode=local&parent=1", http.StatusBadRequest)
	})

	t.Run("sub dag-run routes", func(t *testing.T) {
		var list api.ForeachItemList
		f.get(t, "/sub-dag-runs/child/steps/each/foreach?remoteNode=local", http.StatusOK).Unmarshal(t, &list)
		require.Len(t, list.Items, 4)

		var item api.ForeachItem
		f.get(t, "/sub-dag-runs/child/steps/each/foreach/0?remoteNode=local", http.StatusOK).Unmarshal(t, &item)
		require.Equal(t, "a", item.Key)

		var log api.Log
		f.get(t, "/sub-dag-runs/child/steps/each/foreach/0/steps/body/log?remoteNode=local&stream=stderr", http.StatusOK).Unmarshal(t, &log)
		require.Equal(t, "real cause for a", log.Content)

		resp := f.get(t, "/sub-dag-runs/child/steps/each/foreach/0/steps/body/log/download?remoteNode=local", http.StatusOK)
		require.Equal(t, "line 1\nline 2\nline 3\n", resp.Body)
		f.get(t, "/sub-dag-runs/nope/steps/each/foreach?remoteNode=local", http.StatusNotFound)
	})

	t.Run("step logs archive carries the foreach tree", func(t *testing.T) {
		resp := f.get(t, "/steps/log/download?remoteNode=local", http.StatusOK)
		names := zipEntryNames(t, resp.Body)
		require.Contains(t, names, "001-each/stdout.log")
		require.Contains(t, names, "001-each/foreach/items.json")
		require.Contains(t, names, "001-each/foreach/0/body.err")
		require.Contains(t, names, "001-each/foreach/1/foreach/inner/0/deep.out")
	})
}

// The items of a nested foreach stay reachable through the URLs a client
// builds when the body step's name holds characters a file name escapes.
func TestForeachNestedItemsOfEscapedStep(t *testing.T) {
	t.Parallel()
	f := seedForeachRun(t)
	const inner = "inner step.v2"
	itemDir := filepath.Join(f.stepDir, "1")
	writeJSON(t, filepath.Join(itemDir, logpath.ForeachItemStatusFile), ir.ForeachItemStatus{
		Index: 1, Key: "b", Status: ir.NodeSucceeded,
		Steps: []ir.ForeachBodyStepStatus{{Name: inner, Status: ir.NodeSucceeded, Foreach: true}},
	})
	// A run of this version marks the foreach directory it writes.
	writeFile(t, filepath.Join(itemDir, logpath.ForeachLogDirName, logpath.ForeachKeysFile), "")
	innerDir := logpath.ForeachStepDir(itemDir, inner, nil)
	writeJSON(t, filepath.Join(innerDir, logpath.ForeachItemsFile), ir.ForeachItems{Total: 1, Items: []ir.ForeachItemRef{{Index: 0, Key: "0"}}})
	writeJSON(t, filepath.Join(innerDir, "0", logpath.ForeachItemStatusFile), ir.ForeachItemStatus{
		Index: 0, Key: "0", Status: ir.NodeSucceeded,
		Steps: []ir.ForeachBodyStepStatus{{Name: "deep", Status: ir.NodeSucceeded, Stdout: "deep.out"}},
	})
	writeFile(t, filepath.Join(innerDir, "0", "deep.out"), "deep output\n")

	var item api.ForeachItem
	f.get(t, "/steps/each/foreach/1?remoteNode=local", http.StatusOK).Unmarshal(t, &item)
	require.Len(t, item.Steps, 1)
	require.NotNil(t, item.Steps[0].ForeachParent)

	var list api.ForeachItemList
	f.get(t, "/steps/each/foreach?remoteNode=local&parent="+url.QueryEscape(*item.Steps[0].ForeachParent), http.StatusOK).Unmarshal(t, &list)
	require.Len(t, list.Items, 1)
	nested := url.PathEscape(list.Items[0].Item)

	var detail api.ForeachItem
	f.get(t, "/steps/each/foreach/"+nested+"?remoteNode=local", http.StatusOK).Unmarshal(t, &detail)
	require.Equal(t, "deep", detail.Steps[0].Name)

	var log api.Log
	f.get(t, "/steps/each/foreach/"+nested+"/steps/deep/log?remoteNode=local", http.StatusOK).Unmarshal(t, &log)
	require.Equal(t, "deep output", log.Content)
}

func zipEntryNames(t *testing.T, body string) []string {
	t.Helper()
	archive, err := zip.NewReader(strings.NewReader(body), int64(len(body)))
	require.NoError(t, err)
	names := make([]string, 0, len(archive.File))
	for _, entry := range archive.File {
		names = append(names, entry.Name)
	}
	return names
}

func TestForeachExecutionHistory(t *testing.T) {
	t.Parallel()
	f := seedForeachRun(t)
	executions := []ir.ForeachExecution{
		{ID: "f5519a89-5613-401f-afc2-adcaab943ba0", RunAttemptID: "attempt", RetryCount: 0},
		{ID: "8accaaa0-34b0-4af4-810a-18f560e044e3", RunAttemptID: "attempt", RetryCount: 1},
	}
	writeJSON(t, filepath.Join(f.stepDir, logpath.ForeachExecutionsFile), executions)
	for i, execution := range executions {
		key := []string{"original", "replacement"}[i]
		dir := logpath.ForeachExecutionDir(f.stepDir, execution.ID)
		writeJSON(t, filepath.Join(dir, logpath.ForeachItemsFile), ir.ForeachItems{
			Total: 1, Items: []ir.ForeachItemRef{{Index: 0, Key: key}},
		})
		writeJSON(t, filepath.Join(dir, "0", logpath.ForeachItemStatusFile), ir.ForeachItemStatus{
			Index: 0, Key: key, Status: ir.NodeSucceeded, Execution: &execution,
			Steps: []ir.ForeachBodyStepStatus{{
				Name: "body", Status: ir.NodeSucceeded, Stdout: "body.out",
				ExternalJobsTruncated: i == 0,
				ExternalJobs:          []ir.ExternalJob{{ID: key, Provider: "batch", Status: "done", ExecutionID: key}},
			}},
		})
		writeFile(t, filepath.Join(dir, "0", "body.out"), key+"\n")
	}

	const collection = "/steps/each/foreach"
	var latest api.ForeachItemList
	f.get(t, collection+"?remoteNode=local", http.StatusOK).Unmarshal(t, &latest)
	require.NotNil(t, latest.Executions)
	options := *latest.Executions
	require.Len(t, options, 2)
	require.False(t, options[0].IsCurrent)
	require.False(t, options[0].IsSelected)
	require.True(t, options[1].IsCurrent)
	require.True(t, options[1].IsSelected)
	require.Equal(t, "replacement", latest.Items[0].Key)

	var earlier api.ForeachItemList
	f.get(t, collection+"?remoteNode=local&parent="+url.QueryEscape(options[0].Parent), http.StatusOK).Unmarshal(t, &earlier)
	require.True(t, (*earlier.Executions)[0].IsSelected)
	require.Equal(t, "original", earlier.Items[0].Key)
	require.NotEqual(t, earlier.Items[0].Item, latest.Items[0].Item)

	var historical api.ForeachItem
	f.get(t, collection+"/"+earlier.Items[0].Item+"?remoteNode=local", http.StatusOK).Unmarshal(t, &historical)
	require.NotNil(t, historical.Execution)
	require.Equal(t, options[0].Execution, *historical.Execution)
	require.Equal(t, "original", (*historical.Steps[0].ExternalJobs)[0].Id)
	require.NotNil(t, historical.Steps[0].ExternalJobsTruncated)
	require.True(t, *historical.Steps[0].ExternalJobsTruncated)

	var log api.Log
	f.get(t, collection+"/"+historical.Item+"/steps/body/log?remoteNode=local", http.StatusOK).Unmarshal(t, &log)
	require.Equal(t, "original", log.Content)

	var alias api.ForeachItem
	f.get(t, collection+"/0?remoteNode=local", http.StatusOK).Unmarshal(t, &alias)
	require.Equal(t, latest.Items[0].Item, alias.Item)
	require.Equal(t, 1, alias.Execution.RetryCount)
	require.Nil(t, alias.Steps[0].ExternalJobsTruncated)
}

func TestForeachExecutionHistoryPagination(t *testing.T) {
	t.Parallel()
	f := seedForeachRun(t)
	const collection = "/steps/each/foreach?remoteNode=local&perPage=1"
	for i := 1; i <= 10_000; i++ {
		entry := ir.ForeachExecution{ID: fmt.Sprintf("deafbeef-1234-4000-a000-%012d", i), RunAttemptID: "attempt"}
		require.NoError(t, logpath.AppendForeachExecution(f.stepDir, entry))
		if i != 1_000 && i != 10_000 {
			continue
		}
		dir := logpath.ForeachExecutionDir(f.stepDir, entry.ID)
		writeJSON(t, filepath.Join(dir, logpath.ForeachItemsFile), ir.ForeachItems{
			Total: 1, Items: []ir.ForeachItemRef{{Index: 0, Key: "latest"}},
		})
		start := time.Now()
		res := f.get(t, collection, http.StatusOK)
		t.Logf("%d expansions: %d response bytes in %s", i, len(res.Body), time.Since(start))
		var page api.ForeachItemList
		res.Unmarshal(t, &page)
		require.Len(t, *page.Executions, logpath.ForeachExecutionPageSize)
		require.Less(t, len(res.Body), 10_000)
		require.Equal(t, 1+(i-1)/logpath.ForeachExecutionPageSize, *page.ExecutionPages)
		require.Equal(t, entry.ID, (*page.Executions)[len(*page.Executions)-1].Execution.Id)
		require.Len(t, page.Items, 1)
		require.Equal(t, logpath.ForeachItemPath(logpath.ForeachExecutionPath("", entry.ID), 0), page.Items[0].Item)
	}
	var oldest api.ForeachItemList
	f.get(t, collection+"&executionPage=313", http.StatusOK).Unmarshal(t, &oldest)
	require.Equal(t, "deafbeef-1234-4000-a000-000000000001", (*oldest.Executions)[0].Execution.Id)
	require.Len(t, *oldest.Executions, 16)

	// A selector still works on a different history page from the selected item.
	f.get(t, collection+"&executionPage=1&parent="+url.QueryEscape((*oldest.Executions)[0].Parent), http.StatusOK).Unmarshal(t, &oldest)
	require.Len(t, *oldest.Executions, logpath.ForeachExecutionPageSize)
}
