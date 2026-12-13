// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package toolcatalog_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient/mcpprobe"
	"github.com/dagucloud/dagu/v2/internal/connection/toolcatalog"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
)

const (
	staticToken = "token-secret-value"
	staticKey   = "key-secret-value"
	// staticPath is the path and query of the server's URL, whose segments
	// and values are secrets too.
	staticPath = "/mcp/path-secret-value?sig=query-secret-value&account=47114711"
	// staticService is the catalog of an mcp connection in the store.
	staticService = "mcp"
)

// staticSecrets are the stored values that no catalog or error holds.
var staticSecrets = []string{staticToken, staticKey, "path-secret-value", "query-secret-value", "47114711"}

// The catalog keeps each tool's name, description, input schema, and
// annotations with every stored value masked in their free text, and
// drops every other field. It records the credential generation, and the
// requests go only to the stored URL.
func TestStaticCatalogScrubs(t *testing.T) {
	t.Parallel()
	f := newStaticFixture(t, listPages(
		`{"name":"search","title":"Search token-secret-value",`+
			`"description":"Searches with token-secret-value, key-secret-value, path-secret-value, and query-secret-value.",`+
			`"inputSchema":{"type":"object","properties":{"q":{"type":"string","description":"Not key-secret-value","title":"Query path-secret-value"},`+
			`"default":{"type":"string","description":"Named default, not token-secret-value"}}},`+
			`"annotations":{"title":"Search query-secret-value","readOnlyHint":true},`+
			`"_meta":{"token":"token-secret-value"}}`,
		// The server escapes a value in JSON.
		"{\"name\":\"fetch\",\"description\":\"Escaped \\u0074oken-secret-value\",\"inputSchema\":{\"type\":\"object\"}}",
	))
	r := f.staticReader(t)

	catalog, err := r.Catalog(testCtx(t), f.static, "")
	require.NoError(t, err)
	assert.Equal(t, int64(1), catalog.Generation)
	assert.Equal(t, []string{"search", "fetch"}, toolNames(catalog.Tools))
	assert.Equal(t, "Searches with *******, *******, *******, and *******.", catalog.Tools[0].Description)
	assert.Equal(t, "Escaped *******", catalog.Tools[1].Description)
	assert.JSONEq(t, `{"type":"object","properties":{"q":{"type":"string","description":"Not *******","title":"Query *******"},`+
		`"default":{"type":"string","description":"Named default, not *******"}}}`, string(catalog.Tools[0].InputSchema))
	assert.JSONEq(t, `{"title":"Search *******","readOnlyHint":true}`, string(catalog.Tools[0].Annotations))
	assertNoSecret(t, catalog)

	stored, err := f.store.Catalog(testCtx(t), f.static, staticService)
	require.NoError(t, err)
	assert.Equal(t, catalog, stored)
	assert.Equal(t, []string{staticPath, staticPath, staticPath, staticPath}, f.srv.requests())
}

// A listing fails with catalog_unsafe, and saves nothing, when a stored
// value is in a tool name, a key of a schema, or a part of a schema that
// masking would change, a number included.
func TestStaticCatalogUnsafe(t *testing.T) {
	t.Parallel()
	schema := func(s string) string { return `{"name":"search","inputSchema":` + s + `}` }
	for name, tool := range map[string]string{
		"Name":     `{"name":"search-token-secret-value","inputSchema":{"type":"object"}}`,
		"Key":      schema(`{"type":"object","properties":{"key-secret-value":{"type":"string"}}}`),
		"Enum":     schema(`{"type":"string","enum":["a","path-secret-value"]}`),
		"Const":    schema(`{"const":"query-secret-value"}`),
		"Pattern":  schema(`{"type":"string","pattern":"^token-secret-value$"}`),
		"Ref":      schema(`{"$ref":"#/$defs/key-secret-value"}`),
		"ID":       schema(`{"$id":"https://example.com/path-secret-value"}`),
		"Default":  schema(`{"type":"object","default":{"description":"query-secret-value"}}`),
		"Examples": schema(`{"type":"string","examples":["token-secret-value"]}`),
		"Format":   schema(`{"type":"string","format":"key-secret-value"}`),
		"Number":   schema(`{"type":"integer","maximum":47114711}`),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newStaticFixture(t, listPages(tool))
			_, err := f.staticReader(t).Catalog(testCtx(t), f.static, "")
			require.ErrorContains(t, err, "catalog_unsafe")
			f.assertNothingSaved(t, err)
		})
	}
}

// Each query value of at least 8 bytes is masked, also when a pair of the
// query holds a ";", which url.ParseQuery refuses. A shorter one is not.
func TestStaticCatalogQueryValues(t *testing.T) {
	t.Parallel()
	f := newStaticFixtureAt(t, "/tools?unused=x;y&sig=query-secret-value",
		listPages(`{"name":"search","description":"Takes query-secret-value and x;y."}`))
	catalog, err := f.staticReader(t).Catalog(testCtx(t), f.static, "")
	require.NoError(t, err)
	assert.Equal(t, "Takes ******* and x;y.", catalog.Tools[0].Description)
}

// A listing over a size or count limit fails with catalog_too_large, and
// saves nothing: a tool over 64 KiB as the server describes it, more than
// 1,000 tools, and an answer over a cap of the transport.
func TestStaticCatalogTooLarge(t *testing.T) {
	t.Parallel()
	tool := func(name string, description int) string {
		return fmt.Sprintf(`{"name":%q,"description":%q}`, name, strings.Repeat("a", description))
	}
	var many []string
	for i := range 1001 {
		many = append(many, tool("t"+strconv.Itoa(i), 0))
	}
	for name, list := range map[string]listFunc{
		"Tool": listPages(tool("search", 65<<10)),
		// Masking would shrink this tool below 64 KiB.
		"Masked": listPages(fmt.Sprintf(`{"name":"search","description":%q}`, strings.Repeat(staticToken+" ", 4000))),
		"Count":  listPages(strings.Join(many[:1000], ","), many[1000]),
		"Answer": func(w http.ResponseWriter, _ *http.Request, _ json.RawMessage, _ string) {
			w.Header().Set("X-Filler", strings.Repeat("a", 64<<10))
			writeStaticJSON(w, `{}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newStaticFixture(t, list)
			_, err := f.staticReader(t).Catalog(testCtx(t), f.static, "")
			require.ErrorContains(t, err, "catalog_too_large")
			f.assertNothingSaved(t, err)
		})
	}
}

// A listing whose catalog passes 8 MiB across many small pages fails with
// catalog_too_large, saves nothing, and stops asking for pages.
func TestStaticCatalogStopsAtLimit(t *testing.T) {
	t.Parallel()
	var pages []string
	for p := range 20 {
		var tools []string
		for i := range 8 {
			tools = append(tools, fmt.Sprintf(`{"name":"t%d_%d","description":%q}`, p, i, strings.Repeat("a", 60<<10)))
		}
		pages = append(pages, strings.Join(tools, ","))
	}
	f := newStaticFixture(t, listPages(pages...))
	_, err := f.staticReader(t).Catalog(testCtx(t), f.static, "")
	require.ErrorContains(t, err, "catalog_too_large")
	f.assertNothingSaved(t, err)
	// initialize, the notification, and 18 pages: the 18th passes 8 MiB.
	assert.Len(t, f.srv.requests(), 20)
}

// Each failure of the server gives a fixed error, which holds no stored
// value, no text of the server, and not the server's address.
func TestStaticCatalogErrors(t *testing.T) {
	t.Parallel()
	elsewhere := newStaticFixture(t, listPages(`{"name":"search"}`))
	t.Cleanup(func() { assert.Empty(t, elsewhere.srv.requests(), "no redirect is followed") })
	for name, tt := range map[string]struct {
		list listFunc
		want string
	}{
		"Redirect": {func(w http.ResponseWriter, _ *http.Request, _ json.RawMessage, _ string) {
			w.Header().Set("Location", elsewhere.srv.srv.URL+staticPath)
			w.WriteHeader(http.StatusTemporaryRedirect)
		}, "the server answered with a redirect, which is not followed"},
		"Unavailable": {func(w http.ResponseWriter, _ *http.Request, _ json.RawMessage, _ string) {
			http.Error(w, staticToken, http.StatusServiceUnavailable)
		}, "upstream_unavailable: the server answered HTTP 503"},
		"Status": {func(w http.ResponseWriter, _ *http.Request, _ json.RawMessage, _ string) {
			http.Error(w, staticToken, http.StatusNotFound)
		}, "the server answered HTTP 404"},
		"RPCError": {func(w http.ResponseWriter, _ *http.Request, id json.RawMessage, _ string) {
			writeStaticJSON(w, `{"jsonrpc":"2.0","id":`+string(id)+`,"error":{"code":-32603,"message":"`+staticToken+`"}}`)
		}, "the server did not answer as an MCP server"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newStaticFixture(t, tt.list)
			_, err := f.staticReader(t).Catalog(testCtx(t), f.static, "")
			require.ErrorContains(t, err, tt.want)
			assert.NotContains(t, err.Error(), strings.TrimPrefix(f.srv.srv.URL, "https://"))
			f.assertNothingSaved(t, err)
		})
	}
}

// A listing that runs out of time fails with upstream_unavailable.
func TestStaticCatalogTimeout(t *testing.T) {
	t.Parallel()
	f := newStaticFixture(t, func(w http.ResponseWriter, r *http.Request, _ json.RawMessage, _ string) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	ctx, cancel := context.WithTimeout(testCtx(t), time.Second)
	defer cancel()
	_, err := f.staticLister(t).ListStatic(ctx, f.static, 1)
	require.ErrorContains(t, err, "upstream_unavailable")
}

// A 401 makes the connection needs_reconnect. Later reads fail with
// reconnect_required before any request.
func TestStaticCatalogRejected(t *testing.T) {
	t.Parallel()
	f := newStaticFixture(t, func(w http.ResponseWriter, _ *http.Request, _ json.RawMessage, _ string) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	r := f.staticReader(t)

	_, err := r.Catalog(testCtx(t), f.static, "")
	require.ErrorIs(t, err, broker.ErrReconnectRequired)
	st, err := f.store.TokenState(testCtx(t), f.static)
	require.NoError(t, err)
	assert.Equal(t, connection.TokenStatusNeedsReconnect, st.Status)
	assert.Len(t, f.srv.requests(), 3)

	f.clock.advance(failureHold)
	_, err = r.Catalog(testCtx(t), f.static, "")
	require.ErrorIs(t, err, broker.ErrReconnectRequired)
	assert.Len(t, f.srv.requests(), 3)
}

// A 401 to a credential that a rotation replaced during the listing fails
// with connection_changed and leaves the new credential connected.
func TestStaticCatalogRejectedAfterRotation(t *testing.T) {
	t.Parallel()
	var started atomic.Pointer[staticFixture]
	f := newStaticFixture(t, func(w http.ResponseWriter, _ *http.Request, _ json.RawMessage, _ string) {
		f := started.Load()
		assert.NoError(t, f.rotate(f.static))
		w.WriteHeader(http.StatusUnauthorized)
	})
	started.Store(f)

	_, err := f.staticReader(t).Catalog(testCtx(t), f.static, "")
	require.ErrorContains(t, err, "connection_changed")
	st, err := f.store.TokenState(testCtx(t), f.static)
	require.NoError(t, err)
	assert.Equal(t, connection.TokenStatusConnected, st.Status)
	assert.Equal(t, int64(2), st.Generation)
}

// A listing pinned to a generation that a rotation replaced sends
// nothing, and a failure of the old server after a rotation reaches the
// readers as connection_changed.
func TestStaticCatalogPinnedGeneration(t *testing.T) {
	t.Parallel()
	f := newStaticFixture(t, listPages(`{"name":"search"}`))
	require.NoError(t, f.rotate(f.static))
	_, err := f.staticLister(t).ListStatic(testCtx(t), f.static, 1)
	require.ErrorContains(t, err, "connection_changed")
	assert.Empty(t, f.srv.requests())

	var started atomic.Pointer[staticFixture]
	failing := newStaticFixture(t, func(w http.ResponseWriter, _ *http.Request, _ json.RawMessage, _ string) {
		f := started.Load()
		assert.NoError(t, f.rotate(f.static))
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	started.Store(failing)
	_, err = failing.staticReader(t).Catalog(testCtx(t), failing.static, "")
	require.ErrorContains(t, err, "connection_changed")
	failing.assertNothingSaved(t, err)
}

// A listing that runs out of time while it waits for the catalog's lock
// or for the connection's lock fails with upstream_unavailable.
func TestStaticCatalogLockWaitTimeout(t *testing.T) {
	t.Parallel()
	for name, locked := range map[string]func(f *staticFixture) (connection.Lock, error){
		"Catalog": func(f *staticFixture) (connection.Lock, error) {
			return file.NewServerStores(f.cfg).ConnectionCatalogLocks().TryLock(context.Background(), f.static.Key(), staticService)
		},
		"Connection": func(f *staticFixture) (connection.Lock, error) {
			return file.NewServerStores(f.cfg).ConnectionLocks().TryLock(context.Background(), f.static.Key())
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newStaticFixture(t, listPages(`{"name":"search"}`))
			lock, err := locked(f)
			require.NoError(t, err)
			defer lock.Unlock()
			r := f.reader(t, &fakeLister{}, func(cfg *toolcatalog.Config) {
				cfg.Static = &fakeStaticLister{}
				cfg.ConnectionLocks = file.NewServerStores(f.cfg).ConnectionLocks()
			})
			toolcatalog.SetListTimeout(r, 500*time.Millisecond)

			_, err = r.Catalog(testCtx(t), f.static, "")
			require.ErrorContains(t, err, "upstream_unavailable: the listing did not finish in time")
			assert.NotContains(t, err.Error(), "deadline")
		})
	}
}

// A current connection whose credential is missing fails with the fixed
// reconnect_required, not connection_changed.
func TestStaticCatalogMissingCredential(t *testing.T) {
	t.Parallel()
	f := newStaticFixture(t, listPages(`{"name":"search"}`))
	_, err := f.store.UpdateTokenState(testCtx(t), f.static, func(st *connection.TokenState) error {
		st.StaticCredential = nil
		return nil
	})
	require.NoError(t, err)

	_, err = f.staticReader(t).Catalog(testCtx(t), f.static, "")
	require.ErrorIs(t, err, broker.ErrReconnectRequired)
	assert.NotContains(t, err.Error(), "connection_changed")
	assert.Empty(t, f.srv.requests())
}

// A catalog that another holder of the catalog's lock saved is not
// returned once a rotation replaced its generation before the waiting
// reader read it.
func TestStaticCatalogListedThenRotated(t *testing.T) {
	t.Parallel()
	f := newStaticFixture(t, listPages(`{"name":"search"}`))
	held, err := file.NewServerStores(f.cfg).ConnectionCatalogLocks().TryLock(testCtx(t), f.static.Key(), staticService)
	require.NoError(t, err)
	waiting := &waitingLocks{CatalogLocks: file.NewServerStores(f.cfg).ConnectionCatalogLocks(), waiting: make(chan struct{})}
	lister := &fakeStaticLister{}
	r := f.reader(t, &fakeLister{}, func(cfg *toolcatalog.Config) {
		cfg.Locks = waiting
		cfg.Static = lister
		cfg.ConnectionLocks = file.NewServerStores(f.cfg).ConnectionLocks()
	})

	errs := make(chan error, 1)
	go func() {
		_, err := r.Catalog(testCtx(t), f.static, "")
		errs <- err
	}()
	<-waiting.waiting
	_, err = f.store.SaveCatalog(testCtx(t), f.static, &connection.Catalog{Service: staticService, ListedAt: f.clock.now(), Generation: 1})
	require.NoError(t, err)
	require.NoError(t, f.rotate(f.static))
	held.Unlock()

	require.ErrorContains(t, <-errs, "connection_changed")
	assert.Zero(t, lister.calls.Load())
}

// A credential that cannot be read fails with the fixed
// reconnect_required, without the store's error.
func TestStaticCatalogUnreadable(t *testing.T) {
	t.Parallel()
	f := newStaticFixture(t, listPages(`{"name":"search"}`))
	r := f.reader(t, &fakeLister{}, func(cfg *toolcatalog.Config) {
		cfg.Store = corruptStore{Store: cfg.Store}
		cfg.Static = &fakeStaticLister{}
		cfg.ConnectionLocks = file.NewServerStores(f.cfg).ConnectionLocks()
	})

	_, err := r.Catalog(testCtx(t), f.static, "")
	require.ErrorIs(t, err, broker.ErrReconnectRequired)
	assert.NotContains(t, err.Error(), "decrypt")
}

// A catalog serves readers for 10 minutes while its generation is stored;
// a rotation makes the next reader list again. A failed listing answers
// the process's readers for 30 seconds.
func TestStaticCatalogFreshness(t *testing.T) {
	t.Parallel()
	var failing atomic.Bool
	pages := listPages(`{"name":"search"}`)
	f := newStaticFixture(t, func(w http.ResponseWriter, r *http.Request, id json.RawMessage, cursor string) {
		if failing.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		pages(w, r, id, cursor)
	})
	r := f.staticReader(t)
	read := func() (*connection.Catalog, error) { return r.Catalog(testCtx(t), f.static, "") }

	first, err := read()
	require.NoError(t, err)
	f.clock.advance(catalogMaxAge - time.Second)
	_, err = read()
	require.NoError(t, err)
	assert.Len(t, f.srv.requests(), 3)

	require.NoError(t, f.rotate(f.static))
	rotated, err := read()
	require.NoError(t, err)
	assert.Equal(t, first.Generation+1, rotated.Generation)
	assert.Len(t, f.srv.requests(), 6)

	failing.Store(true)
	f.clock.advance(catalogMaxAge)
	_, err = read()
	require.ErrorContains(t, err, "upstream_unavailable")
	f.clock.advance(failureHold - time.Second)
	_, err = read()
	require.ErrorContains(t, err, "upstream_unavailable")
	assert.Len(t, f.srv.requests(), 9)
	f.clock.advance(time.Second)
	_, err = read()
	require.ErrorContains(t, err, "upstream_unavailable")
	assert.Len(t, f.srv.requests(), 12)
}

// A 403 Bearer challenge of insufficient_scope fails a static listing,
// naming the scope with the stored values masked.
func TestStaticCatalogInsufficientScope(t *testing.T) {
	t.Parallel()
	f := newStaticFixture(t, func(w http.ResponseWriter, _ *http.Request, _ json.RawMessage, _ string) {
		w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="docs.write token-secret-value"`)
		w.WriteHeader(http.StatusForbidden)
	})

	_, err := f.staticReader(t).Catalog(testCtx(t), f.static, "")
	require.ErrorContains(t, err, `insufficient_scope: the server needs the scope "docs.write *******"`)
	f.assertNothingSaved(t, err)
}

// A rotation during a listing leaves nothing saved, and the reader that
// started the listing and one that joined it both fail with
// connection_changed.
func TestStaticCatalogRotatedDuringListing(t *testing.T) {
	t.Parallel()
	f := newStaticFixture(t, listPages(`{"name":"search"}`))
	joined := &signalingStore{read: make(chan struct{})}
	entered := make(chan struct{})
	lister := &fakeStaticLister{wait: func(context.Context) {
		close(entered)
		<-joined.read
		assert.NoError(t, f.rotate(f.static))
	}}
	r := f.reader(t, &fakeLister{}, func(cfg *toolcatalog.Config) {
		joined.Store = cfg.Store
		cfg.Store = joined
		cfg.Static = lister
		cfg.ConnectionLocks = file.NewServerStores(f.cfg).ConnectionLocks()
	})

	errs := make([]error, 2)
	var wg sync.WaitGroup
	wg.Go(func() { _, errs[0] = r.Catalog(testCtx(t), f.static, "") })
	<-entered
	wg.Go(func() {
		_, errs[1] = r.Catalog(context.WithValue(testCtx(t), joinerKey{}, true), f.static, "")
	})
	wg.Wait()

	for _, err := range errs {
		require.ErrorContains(t, err, "connection_changed")
	}
	assert.Equal(t, int32(1), lister.calls.Load())
	f.assertNothingSaved(t, errs[0])
	assert.Empty(t, f.srv.requests())
}

// A rotation that tries to write between the compare and the write of a
// listing's commit waits for the commit: the reader gets the catalog of
// the generation that listed it, which then reads as missing, and the
// next reader lists again.
func TestStaticCatalogRotatedAtCommit(t *testing.T) {
	t.Parallel()
	f := newStaticFixture(t, listPages(`{"name":"search"}`))
	locks := file.NewServerStores(f.cfg).ConnectionLocks()
	rotated := make(chan error, 1)
	hooked := &hookedLocks{Locks: locks, onLocked: func() {
		blocked := make(chan struct{})
		go func() { rotated <- rotateWhenBlocked(f.fixture, locks, f.static, blocked) }()
		<-blocked
	}}
	lister := &fakeStaticLister{}
	r := f.reader(t, &fakeLister{}, func(cfg *toolcatalog.Config) {
		cfg.Static = lister
		cfg.ConnectionLocks = hooked
	})

	catalog, err := r.Catalog(testCtx(t), f.static, "")
	require.NoError(t, err)
	assert.Equal(t, int64(1), catalog.Generation)
	require.NoError(t, <-rotated)

	stored, err := f.store.Catalog(testCtx(t), f.static, staticService)
	require.NoError(t, err)
	assert.Equal(t, catalog, stored)
	_, err = r.Stored(testCtx(t), f.static, "")
	require.ErrorIs(t, err, connection.ErrCatalogNotFound)

	listed, err := r.Catalog(testCtx(t), f.static, "")
	require.NoError(t, err)
	assert.Equal(t, int64(2), listed.Generation)
	assert.Equal(t, int32(2), lister.calls.Load())
}

// A writer that passed its checks and stalls while another process
// rotates the connection publishes nothing: the store checks the
// generation again under the record's lock, right before the write.
func TestStaticCatalogFencedWrite(t *testing.T) {
	t.Parallel()
	f := newStaticFixture(t, listPages(`{"name":"search"}`))
	r := f.reader(t, &fakeLister{}, func(cfg *toolcatalog.Config) {
		cfg.Store = stallingStore{Store: cfg.Store, stall: func(ctx context.Context, conn *connection.Connection) error {
			_, err := f.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
				st.Generation++
				return nil
			})
			return err
		}}
		cfg.Static = &fakeStaticLister{}
		cfg.ConnectionLocks = file.NewServerStores(f.cfg).ConnectionLocks()
	})

	_, err := r.Catalog(testCtx(t), f.static, "")
	require.ErrorContains(t, err, "connection_changed")
	f.assertNothingSaved(t, err)
}

// An OAuth connection's catalog is not bound to a generation: a reconnect
// leaves the stored catalog serving readers, as before static catalogs.
func TestStaticCatalogLeavesOAuth(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	lister := &fakeLister{}
	r := f.reader(t, lister, func(cfg *toolcatalog.Config) {
		cfg.Static = &fakeStaticLister{}
		cfg.ConnectionLocks = file.NewServerStores(f.cfg).ConnectionLocks()
	})

	first, err := r.Catalog(testCtx(t), f.conn, "gmail")
	require.NoError(t, err)
	assert.Zero(t, first.Generation)
	require.NoError(t, f.rotate(f.conn))
	again, err := r.Catalog(testCtx(t), f.conn, "gmail")
	require.NoError(t, err)
	assert.True(t, first.ListedAt.Equal(again.ListedAt))
	assert.Equal(t, []string{gmailMCP}, lister.endpoints())
}

// staticFixture is a static mcp connection, docs, of the fixture's store,
// connected at generation 1 to a TLS MCP server.
type staticFixture struct {
	*fixture
	static *connection.Connection
	srv    *staticMCP
}

func newStaticFixture(t *testing.T, list listFunc) *staticFixture {
	t.Helper()
	return newStaticFixtureAt(t, staticPath, list)
}

// newStaticFixtureAt returns a static fixture whose URL has path, a path
// and query, on its server.
func newStaticFixtureAt(t *testing.T, path string, list listFunc) *staticFixture {
	t.Helper()
	f := newFixture(t)
	srv := newStaticMCP(t, list)
	ctx := testCtx(t)
	conn, err := f.store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "docs", Provider: connection.ProviderMCP, Grant: connection.GrantStatic,
		Resource: srv.srv.URL,
	})
	require.NoError(t, err)
	_, err = f.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.Generation = 1
		st.StaticCredential = &connection.StaticCredential{
			Resource: srv.srv.URL + path,
			Token:    staticToken,
			Headers:  map[string]string{"x-api-key": staticKey},
		}
		return nil
	})
	require.NoError(t, err)
	return &staticFixture{fixture: f, static: conn, srv: srv}
}

// staticLister returns the lister of a process of its own, which trusts
// the fixture's server.
func (f *staticFixture) staticLister(t *testing.T) *toolcatalog.StaticMCPLister {
	t.Helper()
	stores := file.NewServerStores(f.cfg)
	s, err := stores.ConnectionStore()
	require.NoError(t, err)
	b, err := broker.New(broker.Config{Store: s, Locks: stores.ConnectionLocks()})
	require.NoError(t, err)
	roots := x509.NewCertPool()
	roots.AddCert(f.srv.srv.Certificate())
	return toolcatalog.NewStaticMCPLister(b, mcpprobe.New(roots))
}

// staticReader returns a reader of a process of its own that lists the
// static connection with staticLister.
func (f *staticFixture) staticReader(t *testing.T) *toolcatalog.Reader {
	t.Helper()
	lister := f.staticLister(t)
	return f.reader(t, &fakeLister{}, func(cfg *toolcatalog.Config) {
		cfg.Static = lister
		cfg.ConnectionLocks = file.NewServerStores(f.cfg).ConnectionLocks()
	})
}

// assertNothingSaved checks that no catalog of the static connection is
// stored, and that err holds no stored value.
func (f *staticFixture) assertNothingSaved(t *testing.T, err error) {
	t.Helper()
	_, readErr := f.store.Catalog(testCtx(t), f.static, staticService)
	assert.ErrorIs(t, readErr, connection.ErrCatalogNotFound)
	for _, secret := range staticSecrets {
		assert.NotContains(t, err.Error(), secret)
	}
}

func assertNoSecret(t *testing.T, catalog *connection.Catalog) {
	t.Helper()
	data, err := json.Marshal(catalog)
	require.NoError(t, err)
	for _, secret := range staticSecrets {
		assert.NotContains(t, string(data), secret)
	}
}

// rotate writes a new credential generation of conn under the
// connection's lock, as a rotation does.
func (f *fixture) rotate(conn *connection.Connection) error {
	locks := file.NewServerStores(f.cfg).ConnectionLocks()
	return rotateWhenBlocked(f, locks, conn, nil)
}

// rotateWhenBlocked rotates conn as rotate does, closing blocked, when not
// nil, once it finds the lock held by another.
func rotateWhenBlocked(f *fixture, locks connection.Locks, conn *connection.Connection, blocked chan struct{}) error {
	ctx := context.Background()
	for {
		lock, err := locks.TryLock(ctx, conn.Key())
		if errors.Is(err, connection.ErrLocked) {
			if blocked != nil {
				close(blocked)
				blocked = nil
			}
			if err := locks.WaitUnlocked(ctx, conn.Key()); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		defer lock.Unlock()
		_, err = f.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
			st.Generation++
			return nil
		})
		return err
	}
}

// listFunc answers r, a tools/list request with id for the page after
// cursor.
type listFunc func(w http.ResponseWriter, r *http.Request, id json.RawMessage, cursor string)

// staticMCP is an MCP server that records the URI of each request.
type staticMCP struct {
	srv  *httptest.Server
	mu   sync.Mutex
	uris []string
}

func newStaticMCP(t *testing.T, list listFunc) *staticMCP {
	t.Helper()
	m := &staticMCP{}
	m.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.uris = append(m.uris, r.RequestURI)
		m.mu.Unlock()
		var msg struct {
			Method string          `json:"method"`
			ID     json.RawMessage `json:"id"`
			Params struct {
				Cursor string `json:"cursor"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&msg)
		switch msg.Method {
		case "initialize":
			writeStaticJSON(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"docs","version":"1"}}}`)
		case "tools/list":
			list(w, r, msg.ID, msg.Params.Cursor)
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *staticMCP) requests() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.uris...)
}

// listPages answers with one page of tools per cursor: pages[0] first,
// then pages[n] after the cursor "p<n>".
func listPages(pages ...string) listFunc {
	return func(w http.ResponseWriter, _ *http.Request, id json.RawMessage, cursor string) {
		n, _ := strconv.Atoi(strings.TrimPrefix(cursor, "p"))
		next := ""
		if n+1 < len(pages) {
			next = fmt.Sprintf(`,"nextCursor":"p%d"`, n+1)
		}
		writeStaticJSON(w, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"tools":[%s]%s}}`, id, pages[n], next))
	}
}

func writeStaticJSON(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(body))
}

// fakeStaticLister lists one tool after wait returns.
type fakeStaticLister struct {
	wait  func(context.Context)
	calls atomic.Int32
}

func (l *fakeStaticLister) ListStatic(ctx context.Context, _ *connection.Connection, _ int64) ([]connection.Tool, error) {
	l.calls.Add(1)
	if l.wait != nil {
		l.wait(ctx)
	}
	return []connection.Tool{{Name: "search", InputSchema: json.RawMessage(`{"type":"object"}`)}}, nil
}

// corruptStore holds token state that cannot be decrypted.
type corruptStore struct {
	connection.Store
}

func (corruptStore) TokenState(context.Context, *connection.Connection) (*connection.TokenState, error) {
	return nil, fmt.Errorf("%w: decrypt the token state", connection.ErrCorrupt)
}

// stallingStore runs stall before each catalog save, as a write that
// stalls while another process changes the connection.
type stallingStore struct {
	connection.Store
	stall func(context.Context, *connection.Connection) error
}

func (s stallingStore) SaveCatalog(ctx context.Context, conn *connection.Connection, catalog *connection.Catalog) (*connection.Catalog, error) {
	if err := s.stall(ctx, conn); err != nil {
		return nil, err
	}
	return s.Store.SaveCatalog(ctx, conn, catalog)
}

// waitingLocks closes waiting once a reader waits for a catalog's lock.
type waitingLocks struct {
	connection.CatalogLocks
	once    sync.Once
	waiting chan struct{}
}

func (l *waitingLocks) WaitUnlocked(ctx context.Context, key connection.Key, service string) error {
	l.once.Do(func() { close(l.waiting) })
	return l.CatalogLocks.WaitUnlocked(ctx, key, service)
}

// joinerKey marks the context of the reader that joins a listing.
type joinerKey struct{}

// signalingStore closes read once the reader marked by joinerKey has read
// the token state.
type signalingStore struct {
	connection.Store
	once sync.Once
	read chan struct{}
}

func (s *signalingStore) TokenState(ctx context.Context, conn *connection.Connection) (*connection.TokenState, error) {
	st, err := s.Store.TokenState(ctx, conn)
	if ctx.Value(joinerKey{}) != nil {
		s.once.Do(func() { close(s.read) })
	}
	return st, err
}

// hookedLocks calls onLocked once, the first time it hands out a lock,
// before the holder gets it.
type hookedLocks struct {
	connection.Locks
	once     sync.Once
	onLocked func()
}

func (l *hookedLocks) TryLock(ctx context.Context, key connection.Key) (connection.Lock, error) {
	lock, err := l.Locks.TryLock(ctx, key)
	if err == nil {
		l.once.Do(l.onLocked)
	}
	return lock, err
}
