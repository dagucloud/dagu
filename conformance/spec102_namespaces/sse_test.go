// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec102_namespaces_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

// streamEvent is one event of an event stream.
type streamEvent struct {
	event string
	data  string
}

// openEventStream opens the event stream of base with query and returns its
// events.
func openEventStream(t *testing.T, base string, query url.Values) <-chan streamEvent {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/events/stream?"+query.Encode(), nil)
	require.NoError(t, err)
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	require.Equal(t, http.StatusOK, resp.StatusCode)
	events := make(chan streamEvent, 64)
	go func() {
		defer close(events)
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 0, 64*1024), 4<<20)
		var current streamEvent
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case line == "":
				if current.data != "" {
					events <- current
				}
				current = streamEvent{}
			case strings.HasPrefix(line, "event: "):
				current.event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				current.data = strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	return events
}

// awaitEvent returns the first event that match accepts.
func awaitEvent(t *testing.T, events <-chan streamEvent, match func(streamEvent) bool) streamEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), harness.WaitTimeout(t))
	defer cancel()
	for {
		select {
		case event, ok := <-events:
			require.True(t, ok, "the event stream ended")
			if match(event) {
				return event
			}
		case <-ctx.Done():
			require.FailNow(t, "no matching stream event")
		}
	}
}

// TestLiveUpdatesChooseNamespace proves Spec 102 "Choosing a Namespace", Live
// Updates: a stream's topics read the namespace it names, a run in that
// namespace wakes them, and a namespace that does not exist refuses each
// namespace topic with invalid_namespace. A stream that names it project, as
// clients of releases with projects do, reads the same namespace.
func TestLiveUpdatesChooseNamespace(t *testing.T) {
	t.Parallel()
	in := newNamespacesInstall(t)
	server, base := startNamespacesServer(t, in)
	defer server.Stop()

	events := openEventStream(t, base, url.Values{
		"namespace": {"Intraday"},
		"topic":     {"dag:forecast", "daghistory:forecast"},
	})
	control := awaitEvent(t, events, func(e streamEvent) bool { return e.event == "control" })
	require.Contains(t, control.data, `"subscribed":["dag:forecast","daghistory:forecast"]`)
	awaitEvent(t, events, func(e streamEvent) bool {
		return e.event == "message" && strings.Contains(e.data, `"topic":"dag:forecast"`) && strings.Contains(e.data, "forecast")
	})

	resp, err := http.Post(base+"/dags/forecast/start?namespace=intraday", "application/json", strings.NewReader("{}"))
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	awaitEvent(t, events, func(e streamEvent) bool {
		return e.event == "message" && strings.Contains(e.data, `"topic":"daghistory:forecast"`) && strings.Contains(e.data, `"dagRunId"`)
	})

	refused := openEventStream(t, base, url.Values{"project": {"nowhere"}, "topic": {"dag:forecast"}})
	control = awaitEvent(t, refused, func(e streamEvent) bool { return e.event == "control" })
	var parsed struct {
		Subscribed []string `json:"subscribed"`
		Errors     []struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	require.NoError(t, json.Unmarshal([]byte(control.data), &parsed))
	require.Empty(t, parsed.Subscribed)
	require.Len(t, parsed.Errors, 1)
	require.Equal(t, "invalid_namespace", parsed.Errors[0].Code)
	require.Equal(t, `namespace "nowhere" not found`, parsed.Errors[0].Message)
}
