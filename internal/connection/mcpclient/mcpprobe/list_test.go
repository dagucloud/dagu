// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcpprobe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// listRequest is the ID and cursor of a tools/list request.
func listRequest(r *http.Request) (id json.RawMessage, cursor string) {
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Params struct {
			Cursor string `json:"cursor"`
		} `json:"params"`
	}
	body, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(body, &msg)
	return msg.ID, msg.Params.Cursor
}

// servePages answers tools/list with pages of tools, one page per cursor:
// the page after cursor "" is pages[0], after "p1" pages[1], and so on.
func servePages(pages ...string) http.HandlerFunc {
	return on("tools/list", func(w http.ResponseWriter, r *http.Request) {
		id, cursor := listRequest(r)
		n := 0
		if cursor != "" {
			_, _ = fmt.Sscanf(cursor, "p%d", &n)
		}
		next := ""
		if n+1 < len(pages) {
			next = fmt.Sprintf(`,"nextCursor":"p%d"`, n+1)
		}
		writeJSON(w, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"tools":[%s]%s}}`, id, pages[n], next))
	})
}

func (f *fixture) list(t *testing.T) ([]string, Result) {
	t.Helper()
	var tools []string
	r, err := f.client.List(context.Background(), f.credential(), nil, func(page []json.RawMessage) error {
		for _, tool := range page {
			tools = append(tools, string(tool))
		}
		return nil
	})
	require.NoError(t, err)
	return tools, r
}

// A listing follows the cursor of each page until a page has none, and
// passes each tool as the server wrote it.
func TestListPages(t *testing.T) {
	t.Parallel()
	f := newFixture(t, servePages(`{"name":"a"}`, `{"name":"b","description":"B"},{"name":"c"}`, `{"name":"d"}`))

	tools, r := f.list(t)
	require.Equal(t, Result{}, r)
	assert.Equal(t, []string{`{"name":"a"}`, `{"name":"b","description":"B"}`, `{"name":"c"}`, `{"name":"d"}`}, tools)
	assert.Equal(t, []string{"initialize", "notifications/initialized", "tools/list", "tools/list", "tools/list"}, f.requests())
	for _, s := range f.seen {
		assert.Equal(t, testPath, s.uri)
		assert.Equal(t, "Bearer "+testToken, s.header.Get("Authorization"))
	}
}

// A listing reads an answer larger than a probe's cap, up to 8 MiB. An
// answer past 8 MiB, as JSON or as events, ends it as TooLarge after the
// client read about the cap.
func TestListTooLarge(t *testing.T) {
	t.Parallel()
	large := `{"name":"a","description":"` + strings.Repeat("a", 1<<20) + `"}`
	f := newFixture(t, servePages(large))
	tools, r := f.list(t)
	require.Equal(t, Result{}, r)
	assert.Equal(t, []string{large}, tools)

	const sent = 12 << 20
	for name, handle := range map[string]http.HandlerFunc{
		"JSON": func(w http.ResponseWriter, r *http.Request) {
			id, _ := listRequest(r)
			writeJSON(w, `{"jsonrpc":"2.0","id":`+string(id)+`,"result":{"tools":[{"name":"a","description":"`+strings.Repeat("a", sent)+`"}]}}`)
		},
		"Events": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			line := "data: " + strings.Repeat("a", 1<<10) + "\n"
			for range sent / len(line) {
				if _, err := io.WriteString(w, line); err != nil {
					return
				}
			}
		},
	} {
		f := newFixture(t, on("tools/list", handle))
		tools, r := f.list(t)
		assert.Equal(t, Result{Outcome: TooLarge}, r, name)
		assert.Empty(t, tools, name)
		assert.Less(t, f.bytesRead(), int64(listBodyBytes+1<<20), name)
	}
}

// An answer that does not arrive within the time of one response ends the
// listing as Timeout, as JSON whose body stops and as events that stay
// open without the answer.
func TestListSlowAnswer(t *testing.T) {
	t.Parallel()
	for name, handle := range map[string]http.HandlerFunc{
		"JSON": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0",`)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		},
		"Events": func(w http.ResponseWriter, r *http.Request) {
			writeEvents(w, `data: {"jsonrpc":"2.0","method":"notifications/message","params":{}}`)
			<-r.Context().Done()
		},
	} {
		f := newFixture(t, on("tools/list", handle))
		f.client.listRequestTimeout = time.Second
		start := time.Now()
		_, r := f.list(t)
		assert.Equal(t, Result{Outcome: Timeout}, r, name)
		assert.Less(t, time.Since(start), 10*time.Second, name)
		assert.Equal(t, []string{"initialize", "notifications/initialized", "tools/list"}, f.requests(), name)
	}
}

// A listing follows no redirect: the answer ends it, and the target gets
// no request.
func TestListRedirect(t *testing.T) {
	t.Parallel()
	elsewhere := newFixture(t, servePages(`{"name":"a"}`))
	f := newFixture(t, on("tools/list", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.srv.URL+"/mcp", http.StatusTemporaryRedirect)
	}))
	tools, r := f.list(t)
	assert.Equal(t, Result{Outcome: Redirect}, r)
	assert.Empty(t, tools)
	assert.Empty(t, elsewhere.requests())
}

// An error of current or of page ends the listing with that error, and
// no request follows it.
func TestListStops(t *testing.T) {
	t.Parallel()
	stop := errors.New("credential replaced")
	pages := servePages(`{"name":"a"}`, `{"name":"b"}`)

	f := newFixture(t, pages)
	calls := 0
	_, err := f.client.List(context.Background(), f.credential(), func(context.Context) error {
		if calls++; calls == 4 {
			return stop
		}
		return nil
	}, func([]json.RawMessage) error { return nil })
	require.ErrorIs(t, err, stop)
	assert.Equal(t, []string{"initialize", "notifications/initialized", "tools/list"}, f.requests())

	f = newFixture(t, pages)
	_, err = f.client.List(context.Background(), f.credential(), nil, func([]json.RawMessage) error { return stop })
	require.ErrorIs(t, err, stop)
	assert.Equal(t, []string{"initialize", "notifications/initialized", "tools/list"}, f.requests())
}
