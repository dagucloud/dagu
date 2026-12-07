// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const sharedQueueDAG = "queue: shared\n" + projectTestDAG

// enqueueProjectRun queues a run of the DAG in the project and waits until
// it reads as queued.
func enqueueProjectRun(t *testing.T, server test.Server, token, projectName, dagName string) string {
	t.Helper()
	resp := server.Client().Post("/api/v1/dags/"+dagName+"/enqueue?project="+projectName, api.EnqueueDAGDAGRunJSONRequestBody{}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	var queued api.EnqueueDAGDAGRun200JSONResponse
	resp.Unmarshal(t, &queued)
	waitProjectRun(t, server, token, projectName, dagName, queued.DagRunId, queuedRun)
	return queued.DagRunId
}

func queuedPage(t *testing.T, server test.Server, token, path string) (api.ListQueueItems200JSONResponse, string) {
	t.Helper()
	resp := server.Client().Get(path).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	var page api.ListQueueItems200JSONResponse
	resp.Unmarshal(t, &page)
	return page, resp.Body
}

func summaryRuns(summaries []api.DAGRunSummary) (ids, projects []string) {
	for _, s := range summaries {
		ids = append(ids, s.DagRunId)
		projects = append(projects, valueOf(s.Project))
	}
	return ids, projects
}

// A queue defined in config.yaml lists the runs of every project the caller
// can see, and counts those of the others without naming them: the same
// count on every page and on the queue list. A run admitted to a slot holds
// it, as running when its project is visible and as a count otherwise, and
// no longer waits (Spec 102 "Queues").
func TestSharedQueue_ListsVisibleProjects(t *testing.T) {
	t.Parallel()
	server, token := setupProjectDAGsServerWith(t, func(cfg *config.Config) {
		cfg.Queues.Enabled = true
		cfg.Queues.Config = []config.QueueConfig{{Name: "shared", MaxActiveRuns: 2}}
	})
	writeProjectSpec(t, server, "payments", "etl", sharedQueueDAG)
	writeProjectSpec(t, server, "infra", "etl", sharedQueueDAG)
	writeProjectSpec(t, server, "default", "cleanup", sharedQueueDAG)
	first := enqueueProjectRun(t, server, token, "payments", "etl")
	hiddenRun := enqueueProjectRun(t, server, token, "infra", "etl")
	defaultRun := enqueueProjectRun(t, server, token, "default", "cleanup")
	second := enqueueProjectRun(t, server, token, "payments", "etl")
	viewer := createAPIKey(t, server, token, newProjectAPIKeyRequest("payments-viewer",
		api.ProjectGrant{Project: "payments", Role: api.UserRoleViewer})).Key

	page, body1 := queuedPage(t, server, viewer, "/api/v1/queues/shared/items?project=payments&limit=1")
	ids, projects := summaryRuns(page.Items)
	assert.Equal(t, []string{first}, ids)
	assert.Equal(t, []string{"payments"}, projects)
	assert.Equal(t, 2, valueOf(page.HiddenQueuedCount))
	require.NotNil(t, page.NextCursor)
	page, body2 := queuedPage(t, server, viewer,
		"/api/v1/queues/shared/items?project=payments&limit=1&cursor="+url.QueryEscape(*page.NextCursor))
	ids, _ = summaryRuns(page.Items)
	assert.Equal(t, []string{second}, ids)
	assert.Equal(t, 2, valueOf(page.HiddenQueuedCount), "every page counts the whole queue")
	for _, hidden := range []string{hiddenRun, defaultRun, "infra", "cleanup"} {
		assert.NotContains(t, body1+body2, hidden)
	}

	resp := server.Client().Get("/api/v1/queues?project=payments").WithBearerToken(viewer).ExpectStatus(http.StatusOK).Send(t)
	var list api.ListQueues200JSONResponse
	resp.Unmarshal(t, &list)
	require.Len(t, list.Queues, 1)
	assert.Equal(t, 2, list.Queues[0].QueuedCount)
	assert.Equal(t, 2, valueOf(list.Queues[0].HiddenQueuedCount), "the queue list counts what the pages count")
	assert.Equal(t, 0, valueOf(list.Queues[0].HiddenRunningCount))
	assert.Equal(t, 2, valueOf(list.Summary.TotalHiddenQueued))
	// The viewer has no role in the default project, whose queues a request
	// that names no project reads.
	assert.Equal(t, http.StatusNotFound, projectGet(t, server, viewer, "/api/v1/queues").Response.StatusCode())

	page, _ = queuedPage(t, server, token, "/api/v1/queues/shared/items")
	ids, projects = summaryRuns(page.Items)
	assert.Equal(t, []string{first, hiddenRun, defaultRun, second}, ids)
	assert.Equal(t, []string{"payments", "infra", "default", "payments"}, projects)
	assert.Equal(t, 0, valueOf(page.HiddenQueuedCount))

	admit(t, server, first, hiddenRun)
	resp = server.Client().Get("/api/v1/queues/shared?project=payments").WithBearerToken(viewer).ExpectStatus(http.StatusOK).Send(t)
	var shared api.GetQueue200JSONResponse
	resp.Unmarshal(t, &shared)
	ids, _ = summaryRuns(shared.Running)
	assert.Equal(t, []string{first}, ids)
	assert.Equal(t, api.StatusRunning, shared.Running[0].Status, "a run admitted to a slot is starting")
	assert.Equal(t, 1, valueOf(shared.HiddenRunningCount))
	assert.Equal(t, 1, shared.QueuedCount)
	assert.Equal(t, 1, valueOf(shared.HiddenQueuedCount), "a starting run no longer waits")

	resp = server.Client().Get("/api/v1/queues?project=payments").WithBearerToken(viewer).ExpectStatus(http.StatusOK).Send(t)
	resp.Unmarshal(t, &list)
	assert.InDelta(t, 100, list.Summary.UtilizationPercentage, 0.01, "the hidden run holds a slot")
}

// admit admits the queued runs with the given IDs to slots of the queue
// shared, as the scheduler does when it starts them.
func admit(t *testing.T, server test.Server, runIDs ...string) {
	t.Helper()
	ctx := context.Background()
	store := file.NewServerStores(server.Config).QueueStore
	items, err := store.List(ctx, "shared")
	require.NoError(t, err)
	for _, item := range items {
		ref, err := item.Data()
		require.NoError(t, err)
		for _, id := range runIDs {
			if ref.ID != id {
				continue
			}
			_, err := store.Admit(ctx, "shared", queue.AdmittedRun{
				ProjectID:  item.(queue.ProjectItem).ProjectID(),
				DAGRun:     *ref,
				ItemID:     item.ID(),
				AdmittedAt: time.Now(),
			})
			require.NoError(t, err)
		}
	}
}
