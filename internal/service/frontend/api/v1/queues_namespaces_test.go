// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	localapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const sharedQueueDAG = "queue: shared\n" + namespaceTestDAG

// enqueueNamespaceRun queues a run of the DAG in the namespace and waits until
// it reads as queued.
func enqueueNamespaceRun(t *testing.T, server test.Server, token, namespaceName, dagName string) string {
	t.Helper()
	resp := server.Client().Post("/api/v1/dags/"+dagName+"/enqueue?namespace="+namespaceName, api.EnqueueDAGDAGRunJSONRequestBody{}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	var queued api.EnqueueDAGDAGRun200JSONResponse
	resp.Unmarshal(t, &queued)
	waitNamespaceRun(t, server, token, namespaceName, dagName, queued.DagRunId, queuedRun)
	return queued.DagRunId
}

func queuedPage(t *testing.T, server test.Server, token, path string) (api.ListQueueItems200JSONResponse, string) {
	t.Helper()
	resp := server.Client().Get(path).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	var page api.ListQueueItems200JSONResponse
	resp.Unmarshal(t, &page)
	return page, resp.Body
}

func summaryRuns(summaries []api.DAGRunSummary) (ids, namespaces []string) {
	for _, s := range summaries {
		ids = append(ids, s.DagRunId)
		namespaces = append(namespaces, valueOf(s.Namespace))
	}
	return ids, namespaces
}

// A queue defined in config.yaml lists the runs of every namespace the caller
// can see, and counts those of the others without naming them: the same
// count on every page and on the queue list. A run admitted to a slot holds
// it, as running when its namespace is visible and as a count otherwise, and
// no longer waits (Spec 102 "Queues").
func TestSharedQueue_ListsVisibleNamespaces(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServerWith(t, func(cfg *config.Config) {
		cfg.Queues.Enabled = true
		cfg.Queues.Config = []config.QueueConfig{{Name: "shared", MaxActiveRuns: 2}}
	})
	writeNamespaceSpec(t, server, "payments", "etl", sharedQueueDAG)
	writeNamespaceSpec(t, server, "infra", "etl", sharedQueueDAG)
	writeNamespaceSpec(t, server, "default", "cleanup", sharedQueueDAG)
	first := enqueueNamespaceRun(t, server, token, "payments", "etl")
	hiddenRun := enqueueNamespaceRun(t, server, token, "infra", "etl")
	defaultRun := enqueueNamespaceRun(t, server, token, "default", "cleanup")
	second := enqueueNamespaceRun(t, server, token, "payments", "etl")
	viewer := createAPIKey(t, server, token, newNamespaceAPIKeyRequest("payments-viewer",
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer})).Key

	page, body1 := queuedPage(t, server, viewer, "/api/v1/queues/shared/items?namespace=payments&limit=1")
	ids, namespaces := summaryRuns(page.Items)
	assert.Equal(t, []string{first}, ids)
	assert.Equal(t, []string{"payments"}, namespaces)
	assert.Equal(t, 2, valueOf(page.HiddenQueuedCount))
	require.NotNil(t, page.NextCursor)
	page, body2 := queuedPage(t, server, viewer,
		"/api/v1/queues/shared/items?namespace=payments&limit=1&cursor="+url.QueryEscape(*page.NextCursor))
	ids, _ = summaryRuns(page.Items)
	assert.Equal(t, []string{second}, ids)
	assert.Equal(t, 2, valueOf(page.HiddenQueuedCount), "every page counts the whole queue")
	for _, hidden := range []string{hiddenRun, defaultRun, "infra", "cleanup"} {
		assert.NotContains(t, body1+body2, hidden)
	}

	resp := server.Client().Get("/api/v1/queues?namespace=payments").WithBearerToken(viewer).ExpectStatus(http.StatusOK).Send(t)
	var list api.ListQueues200JSONResponse
	resp.Unmarshal(t, &list)
	require.Len(t, list.Queues, 1)
	assert.Equal(t, 2, list.Queues[0].QueuedCount)
	assert.Equal(t, 2, valueOf(list.Queues[0].HiddenQueuedCount), "the queue list counts what the pages count")
	assert.Equal(t, 0, valueOf(list.Queues[0].HiddenRunningCount))
	assert.Equal(t, 2, valueOf(list.Summary.TotalHiddenQueued))
	// The viewer has no role in the default namespace, whose queues a request
	// that names no namespace reads.
	assert.Equal(t, http.StatusNotFound, namespaceGet(t, server, viewer, "/api/v1/queues").Response.StatusCode())

	page, _ = queuedPage(t, server, token, "/api/v1/queues/shared/items")
	ids, namespaces = summaryRuns(page.Items)
	assert.Equal(t, []string{first, hiddenRun, defaultRun, second}, ids)
	assert.Equal(t, []string{"payments", "infra", "default", "payments"}, namespaces)
	assert.Equal(t, 0, valueOf(page.HiddenQueuedCount))

	admit(t, server, first, hiddenRun)
	resp = server.Client().Get("/api/v1/queues/shared?namespace=payments").WithBearerToken(viewer).ExpectStatus(http.StatusOK).Send(t)
	var shared api.GetQueue200JSONResponse
	resp.Unmarshal(t, &shared)
	ids, _ = summaryRuns(shared.Running)
	assert.Equal(t, []string{first}, ids)
	assert.Equal(t, api.StatusRunning, shared.Running[0].Status, "a run admitted to a slot is starting")
	assert.Equal(t, 1, valueOf(shared.HiddenRunningCount))
	assert.Equal(t, 1, shared.QueuedCount)
	assert.Equal(t, 1, valueOf(shared.HiddenQueuedCount), "a starting run no longer waits")

	resp = server.Client().Get("/api/v1/queues?namespace=payments").WithBearerToken(viewer).ExpectStatus(http.StatusOK).Send(t)
	resp.Unmarshal(t, &list)
	assert.InDelta(t, 100, list.Summary.UtilizationPercentage, 0.01, "the hidden run holds a slot")

	// A visible slot holder whose status cannot be read is not listed, but
	// it holds its slot all the same.
	ctx := context.Background()
	store := file.NewServerStores(server.Config).QueueStore
	admitted, err := store.Admitted(ctx, "shared")
	require.NoError(t, err)
	for _, run := range admitted {
		if run.DAGRun.ID != first {
			continue
		}
		require.NoError(t, store.Release(ctx, "shared", run))
		run.DAGRun.ID, run.ItemID = "unreadable", ""
		_, err := store.Admit(ctx, "shared", run)
		require.NoError(t, err)
	}
	resp = server.Client().Get("/api/v1/queues?namespace=payments").WithBearerToken(viewer).ExpectStatus(http.StatusOK).Send(t)
	var unreadable api.ListQueues200JSONResponse
	resp.Unmarshal(t, &unreadable)
	require.Len(t, unreadable.Queues, 1)
	assert.Empty(t, unreadable.Queues[0].Running)
	assert.InDelta(t, 100, unreadable.Summary.UtilizationPercentage, 0.01, "every slot holder counts")
}

// The activity leaves a run of a shared queue out as a service DAG's run by
// the service DAGs of the run's own namespace, not of the namespace it reads.
func TestSharedQueue_ActivitySkipsServiceDAGsOfEachNamespace(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServerWith(t, func(cfg *config.Config) {
		cfg.Queues.Enabled = true
		cfg.Queues.Config = []config.QueueConfig{{Name: "shared", MaxActiveRuns: 1}}
	})
	const serviceDAG = "queue: shared\nrestart_policy: always\nrestart_wait_sec: 5\n" + namespaceTestDAG
	writeNamespaceSpec(t, server, "payments", "etl", serviceDAG)
	writeNamespaceSpec(t, server, "infra", "etl", sharedQueueDAG)
	writeNamespaceSpec(t, server, "infra", "report", serviceDAG)
	// A listing reads the DAG files that changed outside the store.
	for _, name := range []string{"payments", "infra"} {
		server.Client().Get("/api/v1/dags?namespace=" + name).WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	}
	enqueueNamespaceRun(t, server, token, "infra", "etl")
	enqueueNamespaceRun(t, server, token, "infra", "etl")
	enqueueNamespaceRun(t, server, token, "infra", "report")

	resp := server.Client().Get("/api/v1/dag-run-activity?namespace=payments&excludeServiceDAGRuns=true").
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	var activity api.GetDAGRunActivity200JSONResponse
	resp.Unmarshal(t, &activity)
	require.Len(t, activity.Queues, 1)
	assert.Equal(t, 2, activity.Queues[0].Queued, "infra's etl runs wait; its report is a service DAG")
}

// A queue page's stream reads a shared queue with the access its caller
// holds at each update: a change in another namespace updates it, and a
// grant revoked mid-stream turns that namespace's runs into counts at the
// next update (Spec 102 "Queues").
func TestSharedQueue_StreamFollowsAccess(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServerWith(t, func(cfg *config.Config) {
		cfg.Queues.Enabled = true
		cfg.Queues.Config = []config.QueueConfig{{Name: "shared", MaxActiveRuns: 2}}
		// The stream checks its caller again at each heartbeat, well within
		// the time a queue change takes to wake the stream's topics.
		cfg.Server.SSE.HeartbeatInterval = 50 * time.Millisecond
	})
	writeNamespaceSpec(t, server, "payments", "etl", sharedQueueDAG)
	writeNamespaceSpec(t, server, "infra", "etl", sharedQueueDAG)
	running := enqueueNamespaceRun(t, server, token, "infra", "etl")
	admit(t, server, running)
	key := createAPIKey(t, server, token, newNamespaceAPIKeyRequest("viewer",
		api.NamespaceGrant{Namespace: "infra", Role: api.UserRoleViewer},
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer}))
	_, frames := openStream(t, server, key.Key, streamQuery("payments", "queues:"))
	sharedQueueUpdate(t, frames, func(q api.Queue) bool { return len(q.Running) == 1 })

	waiting := enqueueNamespaceRun(t, server, token, "infra", "etl")
	shared := sharedQueueUpdate(t, frames, func(q api.Queue) bool { return q.QueuedCount == 1 })
	assert.Equal(t, 0, valueOf(shared.HiddenQueuedCount))

	paymentsOnly := api.NamespaceGrants{{Namespace: "payments", Role: api.UserRoleViewer}}
	server.Client().Patch("/api/v1/api-keys/"+key.ApiKey.Id, api.UpdateAPIKeyRequest{NamespaceGrants: &paymentsOnly}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	enqueueNamespaceRun(t, server, token, "payments", "etl")
	shared = sharedQueueUpdate(t, frames, func(q api.Queue) bool {
		return q.QueuedCount+valueOf(q.HiddenQueuedCount) == 2
	})
	assert.Empty(t, shared.Running)
	assert.Equal(t, 1, valueOf(shared.HiddenRunningCount))
	assert.Equal(t, 1, shared.QueuedCount)
	assert.Equal(t, 1, valueOf(shared.HiddenQueuedCount))
	raw, err := json.Marshal(shared)
	require.NoError(t, err)
	for _, hidden := range []string{running, waiting, "infra"} {
		assert.NotContains(t, string(raw), hidden)
	}
}

// sharedQueueUpdate returns the queue shared from the next update of the
// queues topic in which match accepts it.
func sharedQueueUpdate(t *testing.T, frames <-chan sseFrame, match func(api.Queue) bool) api.Queue {
	t.Helper()
	var shared api.Queue
	nextFrame(t, frames, func(f sseFrame) bool {
		var message struct {
			Topic   string                        `json:"topic"`
			Payload api.ListQueues200JSONResponse `json:"payload"`
		}
		if f.event != "message" || json.Unmarshal([]byte(f.data), &message) != nil || message.Topic != "queues:" {
			return false
		}
		for _, q := range message.Payload.Queues {
			if q.Name == "shared" && match(q) {
				shared = q
				return true
			}
		}
		return false
	})
	return shared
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
				NamespaceID: item.(queue.NamespaceItem).NamespaceID(),
				DAGRun:      *ref,
				ItemID:      item.ID(),
				AdmittedAt:  time.Now(),
			})
			require.NoError(t, err)
		}
	}
}

// setupSharedQueueServer starts a server with namespaces on and a shared
// queue called shared, which the DAG cleanup of the default namespace uses.
// The queue paths read the shared queues through wrap's result. It returns
// the server and an admin token.
func setupSharedQueueServer(t *testing.T, wrap func(*store.ServerQueueStore) queue.SharedQueues) (test.Server, string) {
	t.Helper()
	shared := &sharedQueuesProxy{}
	server := setupBuiltinAuthServerWith(t,
		test.WithConfigMutator(func(cfg *config.Config) {
			cfg.NamespacesEnabled = true
			cfg.Core.SkipExamples = true
			cfg.Queues.Enabled = true
			cfg.Queues.Config = []config.QueueConfig{{Name: "shared", MaxActiveRuns: 1}}
		}),
		test.WithBeforeServe(func(helper test.Helper) {
			shared.SharedQueues = wrap(file.NewServerStores(helper.Config).QueueStore)
		}),
		test.WithServerOptions(frontend.WithAPIOption(localapi.WithSharedQueues(shared))),
	)
	token := getAdminToken(t, server)
	writeNamespaceDAG(t, server, "default", "cleanup")
	writeNamespaceSpec(t, server, "default", "cleanup", sharedQueueDAG)
	return server, token
}

// sharedQueuesProxy passes on to the store that the server reads once it
// exists.
type sharedQueuesProxy struct {
	queue.SharedQueues
}

// countingSharedQueues counts the lines of shared queues that requests read.
type countingSharedQueues struct {
	queue.SharedQueues
	lines atomic.Int32
}

func (c *countingSharedQueues) ReadShared(ctx context.Context, name string, visible func(string) bool) (queue.SharedLine, error) {
	c.lines.Add(1)
	return c.SharedQueues.ReadShared(ctx, name, visible)
}

// A page that skips many runs of a shared queue reads the queue's line, one
// listing of its slot holders and one walk of its index, once.
func TestSharedQueue_ReadsLineOncePerPage(t *testing.T) {
	t.Parallel()
	counting := &countingSharedQueues{}
	server, token := setupSharedQueueServer(t, func(s *store.ServerQueueStore) queue.SharedQueues {
		counting.SharedQueues = s
		return counting
	})
	const queued = 4
	for range queued {
		enqueueNamespaceRun(t, server, token, "default", "cleanup")
	}

	// No run is a backfill run, so the page skips every run, one at a time.
	counting.lines.Store(0)
	page, _ := queuedPage(t, server, token, "/api/v1/queues/shared/items?limit=1&backfill=only")
	assert.Empty(t, page.Items)
	assert.Nil(t, page.NextCursor)
	assert.Equal(t, 0, valueOf(page.HiddenQueuedCount))
	assert.Equal(t, int32(1), counting.lines.Load(), "the page skipped %d runs", queued)
}

// releasingSharedQueues frees every slot of a shared queue as soon as a
// request has read who holds them.
type releasingSharedQueues struct {
	*store.ServerQueueStore
}

func (r releasingSharedQueues) ReadShared(ctx context.Context, name string, visible func(string) bool) (queue.SharedLine, error) {
	line, err := r.ServerQueueStore.ReadShared(ctx, name, visible)
	if err != nil {
		return nil, err
	}
	return releasingLine{SharedLine: line, store: r.ServerQueueStore, name: name}, nil
}

type releasingLine struct {
	queue.SharedLine
	store *store.ServerQueueStore
	name  string
}

func (l releasingLine) Admitted() []queue.AdmittedRun {
	runs := l.SharedLine.Admitted()
	for _, run := range runs {
		if err := l.store.Release(context.Background(), l.name, run); err != nil {
			panic(err)
		}
	}
	return runs
}

// A response lists the runs that hold a shared queue's slots and the runs
// that wait from one read of the slot holders, so a slot freed while the
// response is built never shows its run both running and waiting.
func TestSharedQueue_ReadsSlotHoldersOnce(t *testing.T) {
	t.Parallel()
	server, token := setupSharedQueueServer(t, func(s *store.ServerQueueStore) queue.SharedQueues {
		return releasingSharedQueues{ServerQueueStore: s}
	})
	runID := enqueueNamespaceRun(t, server, token, "default", "cleanup")
	admit(t, server, runID)

	resp := server.Client().Get("/api/v1/queues/shared").WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	var shared api.GetQueue200JSONResponse
	resp.Unmarshal(t, &shared)
	ids, _ := summaryRuns(shared.Running)
	assert.Equal(t, []string{runID}, ids)
	assert.Equal(t, 0, shared.QueuedCount, "the starting run does not also wait")
}

// failingSharedQueues cannot read any shared queue.
type failingSharedQueues struct {
	queue.SharedQueues
}

func (failingSharedQueues) ReadShared(context.Context, string, func(string) bool) (queue.SharedLine, error) {
	return nil, errors.New("permission denied")
}

// A shared queue that cannot be read fails its own page, and the queue
// list still shows the other queues.
func TestSharedQueue_ListSurvivesUnreadableQueue(t *testing.T) {
	t.Parallel()
	server, token := setupSharedQueueServer(t, func(s *store.ServerQueueStore) queue.SharedQueues {
		return failingSharedQueues{SharedQueues: s}
	})
	writeNamespaceDAG(t, server, "default", "report")
	enqueueNamespaceRun(t, server, token, "default", "report")

	resp := server.Client().Get("/api/v1/queues").WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	var list api.ListQueues200JSONResponse
	resp.Unmarshal(t, &list)
	queued := map[string]int{}
	for _, q := range list.Queues {
		queued[q.Name] = q.QueuedCount
	}
	assert.Equal(t, 1, queued["report"])
	server.Client().Get("/api/v1/queues/shared").WithBearerToken(token).ExpectStatus(http.StatusInternalServerError).Send(t)
}
