// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package sse

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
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

func TestRemoteEventRedaction(t *testing.T) {
	t.Parallel()
	for _, newline := range []string{"\n", "\r\n", "\r"} {
		t.Run(strings.ReplaceAll(strings.ReplaceAll(newline, "\r", "CR"), "\n", "LF"), func(t *testing.T) {
			t.Parallel()
			control := "event: control" + newline + "data: {}" + newline + newline
			heartbeat := ": heartbeat" + newline + newline
			other := "id: 40" + newline + "event: message" + newline + `data: {"topic":"dagrun:demo/run","payload":{"status":2}}` + newline + newline
			input := control + heartbeat + other + "id: 41" + newline + "retry: 5000" + newline + ": comment" + newline + "event: message" + newline +
				`data: {"topic":"dag:demo",` + newline + `data: "payload":{"dummy":"example"},"future":9007199254740993}` + newline + newline
			var calls int
			redact := func(_ context.Context, payload []byte) ([]byte, error) {
				calls++
				assert.JSONEq(t, `{"dummy":"example"}`, string(payload))
				return []byte(`{"dummy":"masked"}`), nil
			}
			recorder := httptest.NewRecorder()
			require.NoError(t, streamRemoteDAGResponse(t.Context(), recorder, recorder, strings.NewReader(input), redact))
			assert.Equal(t, 1, calls)
			want := strings.ReplaceAll(control+heartbeat+other, newline, "\n") + "id: 41\nretry: 5000\n: comment\nevent: message\n" +
				`data: {"future":9007199254740993,"payload":{"dummy":"masked"},"topic":"dag:demo"}` + "\n\n"
			assert.Equal(t, want, recorder.Body.String())
		})
	}
}

func TestRemoteEventRefusesInvalidData(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, input string
		filterError bool
		wantError   bool
	}{
		{name: "invalid JSON", input: "data: {\n\n", wantError: true},
		{name: "invalid topic", input: "data: {\"topic\":123}\n\n", wantError: true},
		{name: "missing payload", input: "data: {\"topic\":\"dag:demo\"}\n\n", filterError: true, wantError: true},
		{name: "redaction failed", input: "data: {\"topic\":\"dag:demo\",\"payload\":{}}\n\n", filterError: true, wantError: true},
		{name: "incomplete frame", input: "data: {\"topic\":\"dag:demo\",\"payload\":{}}\n"},
		{name: "oversized line", input: "data: " + strings.Repeat("x", maxRemoteEventBytes) + "\n\n", wantError: true},
		{name: "oversized frame", input: strings.Repeat(": comment\n", maxRemoteEventBytes/len(": comment\n")+1) + "\n", wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			err := streamRemoteDAGResponse(t.Context(), recorder, recorder, strings.NewReader(test.input), func(_ context.Context, raw []byte) ([]byte, error) {
				if test.filterError {
					return nil, errors.New("dummy processing failure")
				}
				return raw, nil
			})
			if test.wantError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Empty(t, recorder.Body.String(), "no partial event may be forwarded")
		})
	}
}

// Every completed frame is flushed while the remote stream remains open, even
// when the remote splits its writes inside a JSON token or frame delimiter.
func TestRemoteFilteredStreamFlushes(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	frame := "id: 7\nevent: message\ndata: {\"topic\":\"dag:demo\",\"payload\":{\"dummy\":\"example\"}}\n\n"
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, part := range []string{frame[:29], frame[29 : len(frame)-1], frame[len(frame)-1:]} {
			_, _ = io.WriteString(w, part)
			_ = http.NewResponseController(w).Flush()
		}
		select {
		case <-release:
			_, _ = io.WriteString(w, ": heartbeat\n\n")
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(remote.Close)
	mux := NewMultiplexer(StreamConfig{}, nil)
	t.Cleanup(mux.Shutdown)
	handler := NewMultiplexHandler(mux, remotenode.NewResolver([]config.RemoteNode{{Name: "edge", APIBaseURL: remote.URL}}, nil), nil,
		func(_ context.Context, payload []byte) ([]byte, error) {
			var data map[string]string
			if err := json.Unmarshal(payload, &data); err != nil {
				return nil, err
			}
			data["dummy"] = "masked"
			return json.Marshal(data)
		})
	proxy := httptest.NewServer(http.HandlerFunc(handler.HandleStream))
	t.Cleanup(proxy.Close)
	t.Cleanup(func() { close(release) })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, proxy.URL+"?remoteNode=edge", nil)
	require.NoError(t, err)
	resp, err := proxy.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	reader := bufio.NewReader(resp.Body)
	got := readTestFrame(t, reader)
	assert.Equal(t, uint64(7), got.id)
	assert.Equal(t, "message", got.event)
	assert.JSONEq(t, `{"topic":"dag:demo","payload":{"dummy":"masked"}}`, string(got.data))
	select {
	case release <- struct{}{}:
	case <-ctx.Done():
		t.Fatal("remote stream did not finish")
	}
	tail, err := io.ReadAll(reader)
	require.NoError(t, err)
	assert.Equal(t, ": heartbeat\n\n", string(tail))
}

func TestRemoteEventDefaultMessage(t *testing.T) {
	t.Parallel()
	input := "data: {\"topic\":\"dag:demo\",\"payload\":{}}\n\n"
	recorder := httptest.NewRecorder()
	calls := 0
	require.NoError(t, streamRemoteDAGResponse(t.Context(), recorder, recorder, bytes.NewBufferString(input), func(_ context.Context, raw []byte) ([]byte, error) {
		calls++
		return raw, nil
	}))
	assert.Equal(t, 1, calls)
	assert.Contains(t, recorder.Body.String(), `"topic":"dag:demo"`)
}

func TestRemoteMixedLineEndings(t *testing.T) {
	t.Parallel()
	input := "id: 11\revent: message\r\n" +
		"data: {\"topic\":\"dag:demo\",\r" +
		"data: \"payload\":{}}\n\n" +
		"id: 12\nevent: message\ndata: {\"topic\":\"dag:other\",\"payload\":{}}\n\n"
	recorder := httptest.NewRecorder()
	require.NoError(t, streamRemoteDAGResponse(t.Context(), recorder, recorder, strings.NewReader(input), func(_ context.Context, raw []byte) ([]byte, error) {
		return raw, nil
	}))
	reader := bufio.NewReader(recorder.Body)
	first := readTestFrame(t, reader)
	assert.Equal(t, uint64(11), first.id)
	assert.JSONEq(t, `{"topic":"dag:demo","payload":{}}`, string(first.data))
	second := readTestFrame(t, reader)
	assert.Equal(t, uint64(12), second.id)
	assert.JSONEq(t, `{"topic":"dag:other","payload":{}}`, string(second.data))
}

type remoteFrameWriter struct {
	bytes.Buffer
	frames chan string
}

func (w *remoteFrameWriter) Flush() {
	w.frames <- w.String()
	w.Reset()
}

// The upstream deliberately remains idle after its last CR. Dispatch must not
// depend on EOF or another byte, including when CRLF is split across reads.
func TestRemoteCRFlushesWhileOpen(t *testing.T) {
	t.Parallel()
	for _, newline := range []string{"\r", "\r\n"} {
		t.Run(strings.ReplaceAll(newline, "\r", "CR"), func(t *testing.T) {
			t.Parallel()
			reader, writer := io.Pipe()
			t.Cleanup(func() { _ = reader.Close(); _ = writer.Close() })
			out := &remoteFrameWriter{frames: make(chan string, 10)}
			done := make(chan error, 1)
			go func() {
				done <- streamRemoteDAGResponse(t.Context(), out, out, reader, func(_ context.Context, raw []byte) ([]byte, error) {
					return raw, nil
				})
			}()
			sent := make(chan error, 1)
			go func() {
				input := "event: control" + newline + "data: {}" + newline + newline +
					"id: 9" + newline + `data: {"topic":"dag:demo","payload":{}}` + newline + newline
				for _, b := range []byte(input) {
					if _, err := writer.Write([]byte{b}); err != nil {
						sent <- err
						return
					}
				}
				sent <- nil
			}()
			for i := range 2 {
				select {
				case frame := <-out.frames:
					if i == 0 {
						assert.Equal(t, "event: control\ndata: {}\n\n", frame)
					} else {
						assert.Equal(t, "id: 9\ndata: {\"payload\":{},\"topic\":\"dag:demo\"}\n\n", frame)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("completed CR-terminated event was not flushed")
				}
			}
			require.NoError(t, <-sent)
			require.NoError(t, writer.Close())
			require.NoError(t, <-done)
			assert.Empty(t, out.frames, "a split CRLF must not produce another event")
		})
	}
}

func TestRemoteBufferedTerminator(t *testing.T) {
	t.Parallel()
	reader, writer := io.Pipe()
	t.Cleanup(func() { _ = reader.Close(); _ = writer.Close() })
	out := &remoteFrameWriter{frames: make(chan string, 2)}
	done := make(chan error, 1)
	go func() {
		done <- streamRemoteDAGResponse(t.Context(), out, out, reader, func(_ context.Context, raw []byte) ([]byte, error) {
			return raw, nil
		})
	}()
	sent := make(chan error, 1)
	go func() {
		for _, part := range []string{": heartbeat\r", "\n\r"} {
			if _, err := io.WriteString(writer, part); err != nil {
				sent <- err
				return
			}
		}
		sent <- nil
	}()
	select {
	case frame := <-out.frames:
		assert.Equal(t, ": heartbeat\n\n", frame)
	case <-time.After(3 * time.Second):
		t.Fatal("buffered terminator was not dispatched while upstream remained open")
	}
	require.NoError(t, <-sent)
	require.NoError(t, writer.Close())
	require.NoError(t, <-done)

	// A final read may return both bytes and EOF; the optional LF must not
	// hide the complete line that follows it in the same buffer.
	split := splitRemoteEventLine()
	advance, line, err := split([]byte(": heartbeat\r"), false)
	require.NoError(t, err)
	assert.Equal(t, len(": heartbeat\r"), advance)
	assert.Equal(t, ": heartbeat\r", string(line))
	advance, line, err = split([]byte("\n\r"), true)
	require.NoError(t, err)
	assert.Equal(t, 2, advance)
	assert.Equal(t, "\r", string(line))
}

func TestRemoteSplitCRLFBoundary(t *testing.T) {
	t.Parallel()
	reader, writer := io.Pipe()
	t.Cleanup(func() { _ = reader.Close(); _ = writer.Close() })
	out := &remoteFrameWriter{frames: make(chan string, 2)}
	done := make(chan error, 1)
	go func() {
		done <- streamRemoteDAGResponse(t.Context(), out, out, reader, func(_ context.Context, raw []byte) ([]byte, error) {
			return raw, nil
		})
	}()
	sent := make(chan error, 1)
	go func() {
		for _, part := range []string{"event: control\ndata: {}\r", "\n\n"} {
			if _, err := io.WriteString(writer, part); err != nil {
				sent <- err
				return
			}
		}
		sent <- nil
	}()
	select {
	case frame := <-out.frames:
		assert.Equal(t, "event: control\ndata: {}\n\n", frame)
	case <-time.After(3 * time.Second):
		t.Fatal("control event boundary was not dispatched")
	}
	require.NoError(t, <-sent)
	require.NoError(t, writer.Close())
	require.NoError(t, <-done)
}
