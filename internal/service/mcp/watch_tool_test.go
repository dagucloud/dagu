// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	daguapi "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/sse"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// watchFixture serves dagu_watch over runs kept in files. Its live-update
// topics refetch only when the test wakes them, as run events do.
type watchFixture struct {
	api   *frontendapi.API
	runs  *persis.DAGRunRepository
	mux   *sse.Multiplexer
	opens atomic.Int32
}

func newWatchFixture(t *testing.T) *watchFixture {
	t.Helper()
	api, runs, _ := newRunsAPI(t)
	mux := sse.NewMultiplexer(sse.StreamConfig{}, nil)
	for _, topicType := range []sse.TopicType{sse.TopicTypeDAGRun, sse.TopicTypeSubDAGRun, sse.TopicTypeDAG} {
		mux.RegisterFetcher(topicType, func(context.Context, string) (any, error) { return struct{}{}, nil })
		mux.SetRefreshMode(topicType, sse.TopicRefreshModeOnDemand)
	}
	return &watchFixture{api: api, runs: runs, mux: mux}
}

func (f *watchFixture) watchTopic(_ *frontendapi.API, topic string) (*sse.TopicWatch, error) {
	f.opens.Add(1)
	return f.mux.WatchTopic("", topic)
}

// startRun saves a run with status and returns a function that saves its
// next status.
func (f *watchFixture) startRun(t *testing.T, ref ir.DAGRunRef, status ir.Status) func(ir.Status) {
	t.Helper()
	attempt, err := f.runs.CreateAttempt(t.Context(), &ir.DAG{Name: ref.Name}, time.Now(), ref.ID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(t.Context()))
	t.Cleanup(func() { _ = attempt.Close(context.Background()) })
	save := func(status ir.Status) {
		require.NoError(t, attempt.Write(t.Context(), ir.DAGRunStatus{
			Name: ref.Name, DAGRunID: ref.ID, AttemptID: attempt.ID(), Status: status,
		}))
	}
	save(status)
	return save
}

// startWatch starts a watch of the run that read reads, waiting up to
// timeout for a change from its current result, and returns the channel of
// its output.
func startWatch(t *testing.T, svc *Service, read readInput, timeout time.Duration) <-chan map[string]any {
	t.Helper()
	_, since, err := svc.versionedRead(t.Context(), read)
	require.NoError(t, err)
	done := make(chan map[string]any, 1)
	go func() {
		_, output, err := svc.watchRead(t.Context(), watchInput{read: read, since: since, timeout: timeout})
		assert.NoError(t, err)
		done <- output
	}()
	return done
}

// A change that no refetch reports waits for one, as it does for a browser
// tab, and a refetch returns it.
func TestWatchWaitsForRefetch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newWatchFixture(t)
		defer f.mux.Shutdown()
		svc := &Service{api: f.api, watchTopic: f.watchTopic}
		ref := ir.NewDAGRunRef("pipeline", "run-1")
		save := f.startRun(t, ref, ir.Failed)
		done := startWatch(t, svc, readInput{Target: readTargetRun, Name: ref.Name, DAGRunID: ref.ID, URI: runURI(ref.Name, ref.ID)}, time.Minute)

		// Past the read that follows the opening of the watch.
		time.Sleep(2 * watchReadSpacing)
		save(ir.Succeeded)
		time.Sleep(10 * watchReadSpacing)
		synctest.Wait()
		require.Empty(t, done, "a change waits for a refetch")

		f.mux.WakeDAGRun("", ref.Name, "", ref.ID)
		output := <-done
		require.Equal(t, true, output["changed"])
		require.Equal(t, daguapi.StatusLabelSucceeded, output["data"].(map[string]any)["statusLabel"])
	})
}

// The read that follows the opening of a watch sees a change made before
// the watch could hear of it, and waits for the read spacing as later
// reads do.
func TestWatchSpacesReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newWatchFixture(t)
		defer f.mux.Shutdown()
		svc := &Service{api: f.api, watchTopic: f.watchTopic}
		ref := ir.NewDAGRunRef("pipeline", "run-1")
		save := f.startRun(t, ref, ir.Failed)
		start := time.Now()
		done := startWatch(t, svc, readInput{Target: readTargetRun, Name: ref.Name, DAGRunID: ref.ID, URI: runURI(ref.Name, ref.ID)}, time.Minute)

		time.Sleep(watchReadSpacing / 2)
		save(ir.Succeeded)
		output := <-done
		require.Equal(t, watchReadSpacing, time.Since(start))
		require.Equal(t, true, output["changed"])
	})
}

// A wait shorter than the read spacing still reads a change at its end.
func TestWatchReadsAtDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newWatchFixture(t)
		defer f.mux.Shutdown()
		svc := &Service{api: f.api, watchTopic: f.watchTopic}
		ref := ir.NewDAGRunRef("pipeline", "run-1")
		save := f.startRun(t, ref, ir.Failed)
		start := time.Now()
		timeout := watchReadSpacing / 2
		done := startWatch(t, svc, readInput{Target: readTargetRun, Name: ref.Name, DAGRunID: ref.ID, URI: runURI(ref.Name, ref.ID)}, timeout)

		time.Sleep(timeout / 2)
		save(ir.Succeeded)
		output := <-done
		require.Equal(t, timeout, time.Since(start))
		require.Equal(t, true, output["changed"])
	})
}

// Without since, dagu_watch returns the current result and its version at
// once. With that version as since and no change, it returns after the
// timeout without the data, which the caller holds.
func TestWatchToolVersions(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	t.Cleanup(f.mux.Shutdown)
	session := connectTestClient(t, t.Context(), newServer(f.api, nil, f.watchTopic))
	ref := ir.NewDAGRunRef("pipeline", "run-1")
	f.startRun(t, ref, ir.Failed)

	tools, err := session.ListTools(t.Context(), nil)
	require.NoError(t, err)
	require.True(t, findTool(t, tools.Tools, toolWatch).Annotations.ReadOnlyHint)

	args := map[string]any{"target": "run", "name": ref.Name, "dagRunId": ref.ID}
	result := callTool(t, t.Context(), session, toolWatch, args)
	require.False(t, result.IsError, structuredMap(t, result))
	current := structuredMap(t, result)
	require.Equal(t, true, current["changed"])
	require.NotEmpty(t, current["version"])
	require.Equal(t, "failed", current["data"].(map[string]any)["statusLabel"])
	require.Zero(t, f.opens.Load(), "a call without since waits for nothing")

	args["since"] = current["version"]
	args["waitTimeoutSeconds"] = 1
	result = callTool(t, t.Context(), session, toolWatch, args)
	require.False(t, result.IsError, structuredMap(t, result))
	unchanged := structuredMap(t, result)
	require.Equal(t, false, unchanged["changed"])
	require.Equal(t, current["version"], unchanged["version"])
	require.Equal(t, "dagu://runs/pipeline/run-1", unchanged["uri"])
	require.NotContains(t, unchanged, "data")
}

// A watch of a run that cannot be read fails as dagu_read does, and holds
// no topic.
func TestWatchToolMissingRun(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	t.Cleanup(f.mux.Shutdown)
	session := connectTestClient(t, t.Context(), newServer(f.api, nil, f.watchTopic))

	result := callTool(t, t.Context(), session, toolWatch, map[string]any{
		"target": "run", "name": "pipeline", "dagRunId": "missing", "since": "0123456789abcdef",
	})
	require.True(t, result.IsError)
	require.Equal(t, readErrorResourceNotFound, structuredMap(t, result)["code"])
	require.Zero(t, f.opens.Load())
}

// dagu_watch takes the reads whose resource has a live-update topic, by
// fields or by URI, and refuses the others before reading anything.
func TestWatchToolRefusesInput(t *testing.T) {
	t.Parallel()
	unused := func(*frontendapi.API, string) (*sse.TopicWatch, error) {
		return nil, errors.New("no watch expected")
	}
	session := connectTestClient(t, t.Context(), newServer(nil, nil, unused))

	for _, tc := range []struct {
		name  string
		args  map[string]any
		code  string
		field string
	}{
		{"target without a topic", map[string]any{"target": "diagnose", "name": "pipeline", "dagRunId": "run-1"}, readErrorUnsupportedReadTarget, readFieldTarget},
		{"uri without a topic", map[string]any{"uri": "dagu://runs/pipeline/run-1/logs"}, readErrorUnsupportedResource, ""},
		{"latest run with a null uri", map[string]any{"target": "run", "name": "pipeline", "dagRunId": "latest", "uri": nil}, readErrorInvalidToolInput, readFieldDAGRunID},
		{"latest run", map[string]any{"target": "run", "name": "pipeline", "dagRunId": "latest"}, readErrorInvalidToolInput, readFieldDAGRunID},
		{"read field the watch does not take", map[string]any{"target": "run", "name": "pipeline", "dagRunId": "run-1", "query": "tail=10"}, readErrorInvalidToolInput, readFieldQuery},
		{"timeout out of range", map[string]any{"target": "dag", "name": "pipeline", "waitTimeoutSeconds": 301}, readErrorInvalidToolInput, watchFieldWaitTimeoutSeconds},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := callTool(t, t.Context(), session, toolWatch, tc.args)
			require.True(t, result.IsError)
			output := structuredMap(t, result)
			require.Equal(t, tc.code, output["code"], output["message"])
			if tc.field == "" {
				require.NotContains(t, output, "field")
			} else {
				require.Equal(t, tc.field, output["field"])
			}
		})
	}
}

// Clients made for releases with projects name the namespace project.
func TestWatchToolInputNamesNamespaceProject(t *testing.T) {
	t.Parallel()

	input, err := parseWatchToolInput(json.RawMessage(`{"target":"dag","name":"pipeline","project":"infra"}`), true)
	require.Nil(t, err)
	assert.Equal(t, "infra", input.read.Namespace)

	_, err = parseWatchToolInput(json.RawMessage(`{"target":"dag","name":"pipeline","project":"infra","namespace":"ops"}`), true)
	require.NotNil(t, err)
	assert.Equal(t, readErrorInvalidToolInput, err.Code)
	assert.Equal(t, fieldNamespace, err.Field)
}
