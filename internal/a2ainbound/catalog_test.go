// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package a2ainbound

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/a2apub"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (g *rig) catalog(t *testing.T) (int, http.Header, string) {
	t.Helper()
	resp, err := http.Get(g.srv.URL + "/.well-known/ai-catalog.json")
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	var buf bytes.Buffer
	_, err = buf.ReadFrom(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header, buf.String()
}

func TestCatalog(t *testing.T) {
	g := newRig(t, time.Second)

	// given a live agent and a retired one
	code, header, body := g.catalog(t)

	// then only the live agent is listed, with the exact v0.9 shape
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "application/json", header.Get("Content-Type"))
	assert.Equal(t, "private, no-store", header.Get("Cache-Control"))
	card := "https://dagu.example.com/base/a2a/agents/incident/.well-known/agent-card.json"
	assert.JSONEq(t, `{"specVersion":"0.9","host":{"displayName":"Dagu"},"entries":[{
		"identifier":"`+card+`","type":"application/a2a-agent-card+json","url":"`+card+`",
		"displayName":"incident","description":"","tags":[]}]}`, body)

	// when the caller may run nothing
	g.backend.mayRun = false
	_, _, body = g.catalog(t)

	// then entries is an empty array, never null
	assert.Contains(t, body, `"entries":[]`)
}

func TestCatalogOmitsInvalidAndLogsOncePerChange(t *testing.T) {
	g := newRig(t, time.Second)
	var logs bytes.Buffer
	ctx := logger.WithFixedLogger(t.Context(), logger.NewLogger(logger.WithWriter(&logs), logger.WithFormat("json")))
	bad := filepath.Join(g.dir, "bad.yaml")
	get := func() string {
		req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		g.agents.Catalog(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		return rec.Body.String()
	}
	warns := func() int { return strings.Count(logs.String(), "Invalid A2A publishing file") }

	// given an invalid file
	require.NoError(t, os.WriteFile(bad, []byte("nope: 1\n"), 0o600))

	// when requested twice
	body := get()
	get()

	// then it is omitted, not revealed to the client, and warned of once
	assert.NotContains(t, body, "bad")
	assert.Equal(t, 1, warns())

	// when fixed and then broken again
	require.NoError(t, os.WriteFile(bad, []byte("dag: other\n"), 0o600))
	assert.Contains(t, get(), "/agents/bad/")
	require.NoError(t, os.WriteFile(bad, []byte("nope: 2\n"), 0o600))
	get()

	// then it warns again
	assert.Equal(t, 2, warns())
	var doc struct{ Entries []json.RawMessage }
	require.NoError(t, json.Unmarshal([]byte(get()), &doc))
	assert.Len(t, doc.Entries, 1)
}

// A request that ends while DAGs resolve makes every resolution fail. That
// says nothing of the files: no valid agent is warned of, and an invalid
// file already warned of is not warned of again on the next request.
func TestCatalogIgnoresEndedRequest(t *testing.T) {
	g := newRig(t, time.Second)
	var logs bytes.Buffer
	ctx := logger.WithFixedLogger(t.Context(), logger.NewLogger(logger.WithWriter(&logs), logger.WithFormat("json")))
	get := func(ctx context.Context) int {
		rec := httptest.NewRecorder()
		g.agents.Catalog(rec, httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx))
		return rec.Code
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()

	// given a file invalid only once its DAG resolves
	require.NoError(t, os.WriteFile(filepath.Join(g.dir, "bad.yaml"), []byte("dag: other\ntext_param: NOPE\n"), 0o600))

	// when a live request, an ended one, and a live one follow
	get(ctx)
	code := get(ended)
	get(ctx)

	// then the ended request is answered as unavailable, and only the
	// invalid file is warned of, once
	assert.Equal(t, http.StatusServiceUnavailable, code)
	assert.Equal(t, 1, strings.Count(logs.String(), "Invalid A2A publishing file"), logs.String())
}

// namespaceList serves the agents of several namespaces, as while namespaces are
// on.
type namespaceList []Namespace

func (l namespaceList) Get(_ context.Context, name string) (Namespace, error) {
	for _, p := range l {
		if strings.EqualFold(p.Name, name) {
			return p, nil
		}
	}
	return Namespace{}, ErrAgentNotFound
}

func (l namespaceList) List(context.Context) ([]Namespace, error) { return l, nil }

// With namespaces on, a namespace whose publishing folder cannot be read is left
// out of the AI Catalog, and the agents of the other namespaces stay listed.
func TestCatalogLeavesOutUnreadableNamespace(t *testing.T) {
	g := newRig(t, time.Second)
	unreadable := filepath.Join(t.TempDir(), "a2a")
	// A file where the folder belongs cannot be read as one.
	require.NoError(t, os.WriteFile(unreadable, nil, 0o600))
	billing := g.agents.Namespaces.(oneNamespace).Namespace
	billing.Name = "billing"
	g.agents.Namespaces = namespaceList{billing, {Name: "broken", Registry: a2apub.New(unreadable, nil, nil), Backend: g.backend}}
	g.agents.AgentURL = func(namespace, id string) string {
		return "https://dagu.example.com/a2a/agents/" + namespace + "/" + id
	}

	code, _, body := g.catalog(t)

	require.Equal(t, http.StatusOK, code, body)
	var doc struct{ Entries []struct{ URL string } }
	require.NoError(t, json.Unmarshal([]byte(body), &doc))
	require.Len(t, doc.Entries, 1)
	assert.Equal(t, "https://dagu.example.com/a2a/agents/billing/incident/.well-known/agent-card.json", doc.Entries[0].URL)
}
