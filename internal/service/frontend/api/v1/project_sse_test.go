// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"bufio"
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
	endpoint := fmt.Sprintf("http://%s:%d/api/v1/events/stream?%s", server.Config.Server.Host, server.Config.Server.Port, query.Encode())
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, endpoint, nil)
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

func streamQuery(project string, topics ...string) url.Values {
	query := url.Values{"topic": topics}
	if project != "" {
		query.Set("project", project)
	}
	return query
}

// A stream reaches the topics of a project only through the caller's access
// to it, as a REST request does. A key with no access to the default
// project once read a default project DAG's details, YAML included, through
// the stream (Spec 102 "Access").
func TestProjectParam_SSEDAGDetailsNeedProjectAccess(t *testing.T) {
	t.Parallel()
	server, token := setupProjectDAGsServer(t)
	viewer := createAPIKey(t, server, token, newProjectAPIKeyRequest("payments-viewer",
		api.ProjectGrant{Project: "payments", Role: api.UserRoleViewer}))
	require.Equal(t, http.StatusNotFound, projectGet(t, server, viewer.Key, "/api/v1/dags/cleanup").Response.StatusCode())

	control, frames := openStream(t, server, viewer.Key, streamQuery("", "dag:cleanup", "dagslist:"))
	assert.Empty(t, control.Subscribed)
	require.Len(t, control.Errors, 2)
	for _, topicErr := range control.Errors {
		assert.Equal(t, "invalid_project", topicErr.Code)
		assert.Equal(t, `project "default" not found`, topicErr.Message)
	}
	select {
	case frame := <-frames:
		assert.Failf(t, "the stream sent an event for a topic it refused", "%+v", frame)
	case <-time.After(time.Second):
	}

	control, _ = openStream(t, server, viewer.Key, streamQuery("infra", "dag:report"))
	require.Len(t, control.Errors, 1)
	assert.Equal(t, `project "infra" not found`, control.Errors[0].Message)

	control, frames = openStream(t, server, viewer.Key, streamQuery("Payments", "dag:etl"))
	assert.Equal(t, []string{"dag:etl"}, control.Subscribed)
	nextFrame(t, frames, topicMessage("dag:etl", "echo hello"))
}

// Topics of the same name in two projects never mix, and each project's
// file changes and runs reach its own topics (Spec 102 "Constraints").
func TestProjectParam_SSETopicsByProject(t *testing.T) {
	t.Parallel()
	server, token := setupProjectDAGsServer(t)
	paths, err := server.Config.ProjectPaths("payments")
	require.NoError(t, err)
	paymentsETL := filepath.Join(paths.DAGsDir, "etl.yaml")
	require.NoError(t, os.WriteFile(paymentsETL, []byte("description: payments etl\n"+projectTestDAG), 0o600))

	_, infra := openStream(t, server, token, streamQuery("infra", "dag:etl", "daghistory:etl"))
	_, payments := openStream(t, server, token, streamQuery("payments", "dag:etl"))
	first := nextFrame(t, infra, topicMessage("dag:etl", "echo hello"))
	assert.NotContains(t, first.data, "payments etl")
	nextFrame(t, payments, topicMessage("dag:etl", "payments etl"))

	// A file change in payments wakes its topic before the 30-second
	// fallback refetch.
	require.NoError(t, os.WriteFile(paymentsETL, []byte("description: payments etl v2\n"+projectTestDAG), 0o600))
	nextFrame(t, payments, topicMessage("dag:etl", "payments etl v2"))

	// A run in infra wakes its history, which refetches only on a wake.
	server.Client().Post("/api/v1/dags/etl/start?project=infra", api.ExecuteDAGJSONRequestBody{}).
		WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t)
	nextFrame(t, infra, topicMessage("daghistory:etl", "dagRunId"))
}

// Deleting a project closes its topics with a topic error, so a page that
// shows it learns of the delete.
func TestProjectParam_SSEProjectDeleteEndsTopics(t *testing.T) {
	t.Parallel()
	server, token := setupProjectDAGsServer(t)
	_, frames := openStream(t, server, token, streamQuery("payments", "dag:etl"))
	nextFrame(t, frames, topicMessage("dag:etl", "echo hello"))

	server.Client().Delete("/api/v1/projects/payments").WithBearerToken(token).
		ExpectStatus(http.StatusNoContent).Send(t)
	frame := nextFrame(t, frames, func(f sseFrame) bool { return f.event == "topic_error" })
	var topicErr struct {
		Topic   string `json:"topic"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	require.NoError(t, json.Unmarshal([]byte(frame.data), &topicErr))
	assert.Equal(t, "dag:etl", topicErr.Topic)
	assert.Equal(t, "invalid_project", topicErr.Code)
	assert.Equal(t, `project "payments" not found`, topicErr.Message)
}
