// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sse

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/remotenode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A proxied stream rewrites only the payload of dag topic messages, and
// forwards each event while the remote node keeps the stream open.
func TestRemoteStreamRedaction(t *testing.T) {
	t.Parallel()
	const (
		control   = "event: control\ndata: {\"sessionID\":\"s1\"}\n\n"
		heartbeat = ": heartbeat\n\n"
		dagRun    = "id: 1\nevent: message\ndata: {\"topic\":\"dagrun:demo/r1\",\"payload\":{\"env\":[\"A=1\"]}}\n\n"
		dag       = "id: 2\nevent: message\ndata: {\"topic\":\"dag:demo\",\"payload\":{\"env\":[\"A=1\"]}}\n\n"
	)
	release := make(chan struct{})
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, control+heartbeat+dagRun+dag)
		_ = http.NewResponseController(w).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(remote.Close)
	mux := NewMultiplexer(StreamConfig{RedactRemoteDAG: func(_ context.Context, payload []byte) ([]byte, error) {
		return bytes.ReplaceAll(payload, []byte("A=1"), []byte("A=*")), nil
	}}, nil)
	t.Cleanup(mux.Shutdown)
	resolver := remotenode.NewResolver([]config.RemoteNode{{Name: "edge", APIBaseURL: remote.URL}}, nil)
	proxy := httptest.NewServer(http.HandlerFunc(NewMultiplexHandler(mux, resolver, nil).HandleStream))
	t.Cleanup(proxy.Close)
	t.Cleanup(func() { close(release) })

	client := proxy.Client()
	client.Timeout = 5 * time.Second
	resp, err := client.Get(proxy.URL + "?remoteNode=edge")
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	want := control + heartbeat + dagRun + "id: 2\nevent: message\ndata: {\"payload\":{\"env\":[\"A=*\"]},\"topic\":\"dag:demo\"}\n\n"
	got := make([]byte, len(want))
	_, err = io.ReadFull(resp.Body, got)
	require.NoError(t, err)
	assert.Equal(t, want, string(got))
}

// An event that cannot be parsed or redacted ends the stream unsent.
func TestRemoteStreamRefusesInvalidEvent(t *testing.T) {
	t.Parallel()
	keep := func(_ context.Context, payload []byte) ([]byte, error) { return payload, nil }
	fail := func(context.Context, []byte) ([]byte, error) { return nil, errors.New("redaction failed") }
	for _, test := range []struct {
		name   string
		input  string
		redact func(context.Context, []byte) ([]byte, error)
	}{
		{name: "invalid JSON", input: "data: {\n\n", redact: keep},
		{name: "redaction error", input: "data: {\"topic\":\"dag:demo\",\"payload\":{}}\n\n", redact: fail},
		{name: "bare CR", input: "id: 1\rdata: {\"topic\":\"dag:demo\",\"payload\":{}}\n\n", redact: keep},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			recorder := httptest.NewRecorder()
			err := streamRemoteEvents(t.Context(), recorder, recorder, strings.NewReader(test.input), test.redact)
			require.Error(t, err)
			assert.Empty(t, recorder.Body.String())
		})
	}
}
