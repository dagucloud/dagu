// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sseFrame is one event of a stream.
type sseFrame struct {
	event string
	data  string
}

// sseControl is the first event of a stream.
type sseControl struct {
	SessionID  string   `json:"sessionID"`
	Subscribed []string `json:"subscribed"`
	Errors     []struct {
		Topic   string `json:"topic"`
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
}

// openStream opens the event stream with query as the holder of token, and
// returns its control event and the frames that follow it.
func openStream(t *testing.T, server test.Server, token string, query url.Values) (sseControl, <-chan sseFrame) {
	t.Helper()
	return openStreamUntil(t.Context(), t, server, token, query)
}

// openStreamUntil is openStream for a stream that closes when ctx ends.
func openStreamUntil(ctx context.Context, t *testing.T, server test.Server, token string, query url.Values) (sseControl, <-chan sseFrame) {
	t.Helper()
	endpoint := fmt.Sprintf("http://%s:%d/api/v1/events/stream?%s", server.Config.Server.Host, server.Config.Server.Port, query.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	// A compressed response would hold events back in the compressor.
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	require.Equal(t, http.StatusOK, resp.StatusCode)

	frames := make(chan sseFrame, 64)
	go func() {
		defer close(frames)
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 0, 64*1024), 4<<20)
		var frame sseFrame
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case line == "":
				if frame.data != "" {
					frames <- frame
				}
				frame = sseFrame{}
			case strings.HasPrefix(line, "event: "):
				frame.event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				frame.data = strings.TrimPrefix(line, "data: ")
			}
		}
	}()

	first := nextFrame(t, frames, func(f sseFrame) bool { return f.event == "control" })
	var control sseControl
	require.NoError(t, json.Unmarshal([]byte(first.data), &control))
	return control, frames
}

// nextFrame returns the next frame that match accepts, failing the test
// when none comes in 15 seconds.
func nextFrame(t *testing.T, frames <-chan sseFrame, match func(sseFrame) bool) sseFrame {
	t.Helper()
	timeout := time.After(15 * time.Second)
	for {
		select {
		case frame, ok := <-frames:
			require.True(t, ok, "the stream ended")
			if match(frame) {
				return frame
			}
		case <-timeout:
			require.FailNow(t, "no matching event within 15 seconds")
		}
	}
}

// topicMessage matches a data message of topic whose payload contains text.
func topicMessage(topic, text string) func(sseFrame) bool {
	return func(f sseFrame) bool {
		if f.event != "message" {
			return false
		}
		var message struct {
			Topic   string          `json:"topic"`
			Payload json.RawMessage `json:"payload"`
		}
		return json.Unmarshal([]byte(f.data), &message) == nil &&
			message.Topic == topic && strings.Contains(string(message.Payload), text)
	}
}

func streamQuery(namespace string, topics ...string) url.Values {
	query := url.Values{"topic": topics}
	if namespace != "" {
		query.Set("namespace", namespace)
	}
	return query
}

// A stream reaches the topics of a namespace only through the caller's access
// to it, as a REST request does. A key with no access to the default
// namespace once read a default namespace DAG's details, YAML included, through
// the stream (Spec 102 "Access").
func TestNamespaceParam_SSEDAGDetailsNeedNamespaceAccess(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)
	viewer := createAPIKey(t, server, token, newNamespaceAPIKeyRequest("payments-viewer",
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer}))
	require.Equal(t, http.StatusNotFound, namespaceGet(t, server, viewer.Key, "/api/v1/dags/cleanup").Response.StatusCode())

	control, frames := openStream(t, server, viewer.Key, streamQuery("", "dag:cleanup", "dagslist:"))
	assert.Empty(t, control.Subscribed)
	require.Len(t, control.Errors, 2)
	for _, topicErr := range control.Errors {
		assert.Equal(t, "invalid_namespace", topicErr.Code)
		assert.Equal(t, `namespace "default" not found`, topicErr.Message)
	}
	select {
	case frame := <-frames:
		assert.Failf(t, "the stream sent an event for a topic it refused", "%+v", frame)
	case <-time.After(time.Second):
	}

	control, _ = openStream(t, server, viewer.Key, streamQuery("infra", "dag:report"))
	require.Len(t, control.Errors, 1)
	assert.Equal(t, `namespace "infra" not found`, control.Errors[0].Message)

	control, frames = openStream(t, server, viewer.Key, streamQuery("Payments", "dag:etl"))
	assert.Equal(t, []string{"dag:etl"}, control.Subscribed)
	nextFrame(t, frames, topicMessage("dag:etl", "echo hello"))
}

// Topics of the same name in two namespaces never mix, and each namespace's
// file changes and runs reach its own topics (Spec 102 "Constraints").
func TestNamespaceParam_SSETopicsByNamespace(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)
	paths, err := server.Config.NamespacePaths("payments")
	require.NoError(t, err)
	paymentsETL := filepath.Join(paths.DAGsDir, "etl.yaml")
	require.NoError(t, os.WriteFile(paymentsETL, []byte("description: payments etl\n"+namespaceTestDAG), 0o600))

	_, infra := openStream(t, server, token, streamQuery("infra", "dag:etl", "daghistory:etl"))
	_, payments := openStream(t, server, token, streamQuery("payments", "dag:etl"))
	first := nextFrame(t, infra, topicMessage("dag:etl", "echo hello"))
	assert.NotContains(t, first.data, "payments etl")
	nextFrame(t, payments, topicMessage("dag:etl", "payments etl"))

	// A file change in payments wakes its topic before the 30-second
	// fallback refetch.
	require.NoError(t, os.WriteFile(paymentsETL, []byte("description: payments etl v2\n"+namespaceTestDAG), 0o600))
	nextFrame(t, payments, topicMessage("dag:etl", "payments etl v2"))

	// A run in infra wakes its history, which refetches only on a wake.
	server.Client().Post("/api/v1/dags/etl/start?namespace=infra", api.ExecuteDAGJSONRequestBody{}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	nextFrame(t, infra, topicMessage("daghistory:etl", "dagRunId"))
}

// Deleting a namespace closes its topics with a topic error, so a page that
// shows it learns of the delete.
func TestNamespaceParam_SSENamespaceDeleteEndsTopics(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)
	_, frames := openStream(t, server, token, streamQuery("payments", "dag:etl"))
	nextFrame(t, frames, topicMessage("dag:etl", "echo hello"))

	server.Client().Delete("/api/v1/namespaces/payments").WithBearerToken(token).
		ExpectStatus(http.StatusNoContent).Send(t)
	frame := nextFrame(t, frames, func(f sseFrame) bool { return f.event == "topic_error" })
	var topicErr struct {
		Topic   string `json:"topic"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	require.NoError(t, json.Unmarshal([]byte(frame.data), &topicErr))
	assert.Equal(t, "dag:etl", topicErr.Topic)
	assert.Equal(t, "invalid_namespace", topicErr.Code)
	assert.Equal(t, `namespace "payments" not found`, topicErr.Message)
}

// A namespace whose files cannot be watched, or whose run events cannot be
// read, ends its topics with the reason, rather than leave the topics that
// they wake to go stale.
func TestNamespaceParam_SSEUnwatchedFilesEndTopics(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		// blocked is the directory of infra's live updates that a file
		// takes the place of, so that it cannot be opened.
		blocked func(config.NamespacePaths) string
		want    string
	}{
		"files": {
			blocked: func(paths config.NamespacePaths) string { return filepath.Join(paths.OtherStateDir, "scheduler") },
			want:    `live updates of namespace "infra" stopped: its files cannot be watched`,
		},
		"run events": {
			blocked: func(paths config.NamespacePaths) string { return paths.EventStoreDir },
			want:    `live updates of namespace "infra" stopped: its run events cannot be read`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, token := setupNamespaceDAGsServer(t)
			paths, err := server.Config.NamespacePaths("infra")
			require.NoError(t, err)
			blocked := tc.blocked(paths)
			require.NoError(t, os.RemoveAll(blocked))
			require.NoError(t, os.MkdirAll(filepath.Dir(blocked), 0o750))
			require.NoError(t, os.WriteFile(blocked, nil, 0o600))

			_, frames := openStream(t, server, token, streamQuery("infra", "dag:etl"))
			frame := nextFrame(t, frames, func(f sseFrame) bool { return f.event == "topic_error" })
			var topicErr struct {
				Topic   string `json:"topic"`
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			require.NoError(t, json.Unmarshal([]byte(frame.data), &topicErr))
			assert.Equal(t, "dag:etl", topicErr.Topic)
			assert.Equal(t, "invalid_namespace", topicErr.Code)
			assert.Contains(t, topicErr.Message, tc.want)
		})
	}
}

// A list reads its rows again when a stream watches a namespace again: the
// run events of the time no stream watched it are never read, so the change
// feed starts again and the activity kept before is dropped.
func TestNamespaceParam_SSERereadsRunsMissedUnwatched(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)
	succeeded := func(details api.DAGRunDetails) bool { return details.Status == api.Status(ir.Succeeded) }

	watching, unwatch := context.WithCancel(t.Context())
	_, frames := openStreamUntil(watching, t, server, token, streamQuery("infra", "dagrunchanges:all", "daghistory:report"))
	// The history wakes only once the server read the run's events.
	report := startNamespaceRun(t, server, token, "infra", "report", succeeded)
	nextFrame(t, frames, topicMessage("daghistory:report", report.DagRunId))
	listed := namespaceActivity(t, server, token, "infra", "etl")
	require.Len(t, listed.Dags, 1)
	assert.Empty(t, activityRunIDs(&listed.Dags[0].Activity))
	unwatch()

	missed := startNamespaceRun(t, server, token, "infra", "etl", succeeded)

	_, frames = openStream(t, server, token, streamQuery("infra", "dagrunchanges:all"))
	frame := nextFrame(t, frames, topicMessage("dagrunchanges:all", "since"))
	var message struct {
		Payload api.DAGRunChanges `json:"payload"`
	}
	require.NoError(t, json.Unmarshal([]byte(frame.data), &message))
	feed := message.Payload
	// The rule a list follows to read a row again.
	reread := !feed.Since.Before(listed.ReadAt) || slices.ContainsFunc(feed.Changes, func(change api.DAGRunChange) bool {
		return change.FileName == "etl" && !change.ChangedAt.Before(listed.ReadAt)
	})
	assert.True(t, reread, "the feed since %s tells the list read at %s that etl did not change", feed.Since, listed.ReadAt)

	current := namespaceActivity(t, server, token, "infra", "etl")
	require.Len(t, current.Dags, 1)
	assert.Contains(t, activityRunIDs(&current.Dags[0].Activity), missed.DagRunId)
}

// The notices of every namespace tell of a run of a namespace that no stream
// watches, naming its namespace, and leave out the namespaces the caller
// cannot see, whatever namespace the stream serves (RFC 033 "Notifications").
func TestNamespaceParam_SSENoticesOfEveryNamespace(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServer(t)
	succeeded := func(details api.DAGRunDetails) bool { return details.Status == api.Status(ir.Succeeded) }
	const topic = "dagrunnotices:allnamespaces"
	viewer := createAPIKey(t, server, token, newNamespaceAPIKeyRequest("payments-viewer",
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer}))

	_, every := openStream(t, server, token, streamQuery("", topic))
	_, payments := openStream(t, server, viewer.Key, streamQuery("payments", topic))
	nextFrame(t, every, topicMessage(topic, "changes"))
	nextFrame(t, payments, topicMessage(topic, "changes"))

	infra := startNamespaceRun(t, server, token, "infra", "report", succeeded)
	notices := noticesOf(t, nextFrame(t, every, topicMessage(topic, infra.DagRunId)))
	require.NotEmpty(t, notices.Changes)
	assert.Equal(t, infra.DagRunId, notices.Changes[0].Run.DagRunId)
	assert.Equal(t, "infra", notices.Changes[0].Namespace)

	paid := startNamespaceRun(t, server, token, "payments", "etl", succeeded)
	frame := nextFrame(t, payments, topicMessage(topic, paid.DagRunId))
	assert.NotContains(t, frame.data, infra.DagRunId)

	// A save of a namespace's settings builds its API again, and the notices
	// of its runs go on.
	server.Client().Put("/api/v1/sync/config?namespace=infra", api.UpdateSyncConfigJSONRequestBody{Enabled: new(false)}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	again := startNamespaceRun(t, server, token, "infra", "report", succeeded)
	nextFrame(t, every, topicMessage(topic, again.DagRunId))
}

// noticesOf returns the notices of runs that frame carries.
func noticesOf(t *testing.T, frame sseFrame) api.DAGRunNotices {
	t.Helper()
	var message struct {
		Payload api.DAGRunNotices `json:"payload"`
	}
	require.NoError(t, json.Unmarshal([]byte(frame.data), &message))
	return message.Payload
}

// namespaceActivity reads the activity over the last hour of the DAG of
// fileName in the namespace.
func namespaceActivity(t *testing.T, server test.Server, token, namespaceName, fileName string) api.DAGListActivityPage {
	t.Helper()
	var page api.DAGListActivityPage
	server.Client().Get("/api/v1/dag-list-activity?namespace="+namespaceName+"&"+activityQuery("3600", fileName)).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &page)
	return page
}

// A stream checks its caller again at each heartbeat, so a revoked grant
// ends the topics of its namespace with the way back, and a deleted key
// closes the stream rather than leave it showing what it last read.
func TestNamespaceParam_SSERevokedCallerLosesTopics(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServerWith(t, func(cfg *config.Config) {
		cfg.Server.SSE.HeartbeatInterval = 100 * time.Millisecond
	})
	key := createAPIKey(t, server, token, newNamespaceAPIKeyRequest("viewer",
		api.NamespaceGrant{Namespace: "infra", Role: api.UserRoleViewer},
		api.NamespaceGrant{Namespace: "payments", Role: api.UserRoleViewer}))
	keyPath := "/api/v1/api-keys/" + key.ApiKey.Id
	_, infra := openStream(t, server, key.Key, streamQuery("infra", "dag:etl"))
	_, payments := openStream(t, server, key.Key, streamQuery("payments", "dag:etl"))
	nextFrame(t, infra, topicMessage("dag:etl", "echo hello"))
	nextFrame(t, payments, topicMessage("dag:etl", "echo hello"))

	paymentsOnly := api.NamespaceGrants{{Namespace: "payments", Role: api.UserRoleViewer}}
	server.Client().Patch(keyPath, api.UpdateAPIKeyRequest{NamespaceGrants: &paymentsOnly}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	frame := nextFrame(t, infra, func(f sseFrame) bool { return f.event == "topic_error" })
	var topicErr struct {
		Topic   string `json:"topic"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	require.NoError(t, json.Unmarshal([]byte(frame.data), &topicErr))
	assert.Equal(t, "dag:etl", topicErr.Topic)
	assert.Equal(t, "invalid_namespace", topicErr.Code)
	assert.Equal(t, `access to namespace "infra" ended: it was revoked, or the namespace was deleted; ask an administrator for a grant, or sign in with an account that has one`, topicErr.Message)

	server.Client().Delete(keyPath).WithBearerToken(token).ExpectStatus(http.StatusNoContent).Send(t)
	requireStreamCloses(t, payments)
}

// requireStreamCloses reads frames until the stream closes, failing the test
// when it ends a topic instead or stays open for 15 seconds.
func requireStreamCloses(t *testing.T, frames <-chan sseFrame) {
	t.Helper()
	timeout := time.After(15 * time.Second)
	for {
		select {
		case frame, ok := <-frames:
			if !ok {
				return
			}
			assert.NotEqual(t, "topic_error", frame.event)
		case <-timeout:
			require.FailNow(t, "the stream stayed open")
		}
	}
}

// A stream of the default namespace, which its request does not name, checks
// its caller again at each heartbeat too: it closes once the credentials it
// opened with no longer authenticate, and reads with the role the caller has
// now.
func TestSSERevokedCallerInDefaultNamespace(t *testing.T) {
	t.Parallel()
	server := setupBuiltinAuthServer(t, func(cfg *config.Config) {
		cfg.Server.SSE.HeartbeatInterval = 100 * time.Millisecond
	})
	token := getAdminToken(t, server)
	dagFile := filepath.Join(server.Config.Paths.DAGsDir, "etl.yaml")
	writeDAG := func(t *testing.T, description string) {
		t.Helper()
		spec := "description: " + description + "\nenv:\n  - REGION: tokyo\n" + namespaceTestDAG
		require.NoError(t, os.WriteFile(dagFile, []byte(spec), 0o600))
	}
	writeDAG(t, "first")
	open := func(t *testing.T, credential string) <-chan sseFrame {
		t.Helper()
		_, frames := openStream(t, server, credential, streamQuery("", "dag:etl"))
		nextFrame(t, frames, topicMessage("dag:etl", "REGION=tokyo"))
		return frames
	}
	keyPath := func(key api.CreateAPIKeyResponse) string { return "/api/v1/api-keys/" + key.ApiKey.Id }
	developerKey := func(t *testing.T, name string) api.CreateAPIKeyResponse {
		t.Helper()
		return createAPIKey(t, server, token, newCreateAPIKeyRequest(name, api.UserRoleDeveloper))
	}

	t.Run("DeletedKey", func(t *testing.T) {
		key := developerKey(t, "deleted")
		frames := open(t, key.Key)
		server.Client().Delete(keyPath(key)).WithBearerToken(token).ExpectStatus(http.StatusNoContent).Send(t)
		requireStreamCloses(t, frames)
	})
	t.Run("ExpiredKey", func(t *testing.T) {
		key := developerKey(t, "expired")
		frames := open(t, key.Key)
		past := time.Now().Add(-time.Minute)
		server.Client().Patch(keyPath(key), api.UpdateAPIKeyRequest{ExpiresAt: api.NullableTime{Set: true, Time: &past}}).
			WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
		requireStreamCloses(t, frames)
	})
	t.Run("DisabledUser", func(t *testing.T) {
		user := createUser(t, server, token, api.CreateUserRequest{
			Username: "dev", Password: "testpass123", Role: new(api.UserRoleDeveloper),
		})
		frames := open(t, loginAndGetToken(t, server, "dev", "testpass123"))
		disabled := true
		server.Client().Patch("/api/v1/users/"+user.Id, api.UpdateUserRequest{IsDisabled: &disabled}).
			WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
		requireStreamCloses(t, frames)
	})
	t.Run("KeyWithoutREST", func(t *testing.T) {
		key := developerKey(t, "narrowed")
		frames := open(t, key.Key)
		surfaces := []api.UpdateAPIKeyRequestAllowedSurfaces{api.UpdateAPIKeyRequestAllowedSurfacesMcp}
		server.Client().Patch(keyPath(key), api.UpdateAPIKeyRequest{AllowedSurfaces: &surfaces}).
			WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
		requireStreamCloses(t, frames)
	})
	t.Run("ChangedPassword", func(t *testing.T) {
		createUser(t, server, token, api.CreateUserRequest{
			Username: "changer", Password: "testpass123", Role: new(api.UserRoleDeveloper),
		})
		login := loginAndGetToken(t, server, "changer", "testpass123")
		frames := open(t, login)
		server.Client().Post("/api/v1/auth/change-password", api.ChangePasswordRequest{
			CurrentPassword: "testpass123", NewPassword: "testpass456",
		}).WithBearerToken(login).ExpectStatus(http.StatusOK).Send(t)
		requireStreamCloses(t, frames)
	})
	t.Run("LoweredRole", func(t *testing.T) {
		key := developerKey(t, "lowered")
		frames := open(t, key.Key)
		viewer := api.UserRoleViewer
		server.Client().Patch(keyPath(key), api.UpdateAPIKeyRequest{Role: &viewer}).
			WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
		// Heartbeats from before the change can still wait in frames. Without
		// them, the second one follows a check that began after the change.
		for len(frames) > 0 {
			<-frames
		}
		for range 2 {
			nextFrame(t, frames, func(f sseFrame) bool { return f.event == "heartbeat" })
		}
		writeDAG(t, "second")
		frame := nextFrame(t, frames, topicMessage("dag:etl", `"description":"second"`))
		assert.NotContains(t, frame.data, "REGION=tokyo")
	})
}
