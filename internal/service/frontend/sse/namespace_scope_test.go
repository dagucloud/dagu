// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sse

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/eventstore"
)

type namespaceKey struct{}

// resolveTestNamespace serves the namespaces a and b under scopes of their
// lowercased names, the default namespace under the empty scope, and refuses
// any other.
func resolveTestNamespace(ctx context.Context, query url.Values) (string, context.Context, error) {
	name := strings.ToLower(query.Get("namespace"))
	switch name {
	case "":
		return "", ctx, nil
	case "a", "b":
		return "id-" + name, context.WithValue(ctx, namespaceKey{}, name), nil
	default:
		return "", ctx, fmt.Errorf("namespace %q not found", name)
	}
}

// newNamespaceMux returns a multiplexer whose DAG topics show the namespace
// they were fetched in and how often each namespace fetched.
func newNamespaceMux(t *testing.T, cfg StreamConfig) (*Multiplexer, *sync.Map) {
	t.Helper()
	mux := NewMultiplexer(cfg, nil)
	t.Cleanup(mux.Shutdown)
	mux.SetRefreshMode(TopicTypeDAG, TopicRefreshModeOnDemand)
	var fetches sync.Map
	mux.RegisterFetcher(TopicTypeDAG, func(ctx context.Context, id string) (any, error) {
		namespace, _ := ctx.Value(namespaceKey{}).(string)
		count, _ := fetches.LoadOrStore(namespace, new(atomic.Int64))
		n := count.(*atomic.Int64).Add(1)
		return map[string]any{"namespace": namespace, "dag": id, "fetch": n}, nil
	})
	return mux, &fetches
}

func fetchCount(fetches *sync.Map, namespace string) int64 {
	count, ok := fetches.Load(namespace)
	if !ok {
		return 0
	}
	return count.(*atomic.Int64).Load()
}

// openNamespaceStream opens a stream of handler with query and returns its
// control event and reader.
func openNamespaceStream(t *testing.T, server *httptest.Server, query url.Values) (StreamControlEvent, *bufio.Reader) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/stream?"+query.Encode(), nil)
	require.NoError(t, err)
	response, err := server.Client().Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = response.Body.Close() })
	require.Equal(t, http.StatusOK, response.StatusCode)
	reader := bufio.NewReader(response.Body)
	frame := readTestFrame(t, reader)
	require.Equal(t, "control", frame.event)
	var control StreamControlEvent
	require.NoError(t, json.Unmarshal(frame.data, &control))
	return control, reader
}

func newNamespaceServer(t *testing.T, mux *Multiplexer) *httptest.Server {
	t.Helper()
	handler := NewMultiplexHandler(mux, nil, resolveTestNamespace)
	router := http.NewServeMux()
	router.HandleFunc("/stream", handler.HandleStream)
	router.HandleFunc("/stream/topics", handler.HandleTopicMutation)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return server
}

// Streams of two namespaces that name the same topic each read their own
// namespace, and a wake of one namespace refetches only its topics.
func TestStreamTopicsByNamespace(t *testing.T) {
	t.Parallel()
	mux, fetches := newNamespaceMux(t, StreamConfig{})
	server := newNamespaceServer(t, mux)

	query := func(namespace string) url.Values {
		return url.Values{"namespace": {namespace}, "topic": {"dag:etl"}}
	}
	controlA, readerA := openNamespaceStream(t, server, query("A"))
	controlB, readerB := openNamespaceStream(t, server, query("b"))
	assert.Equal(t, []string{"dag:etl"}, controlA.Subscribed)
	assert.Equal(t, []string{"dag:etl"}, controlB.Subscribed)
	assert.Contains(t, string(readTestMessage(t, readerA).data), `"topic":"dag:etl","payload":{"dag":"etl","fetch":1,"namespace":"a"}`)
	assert.Contains(t, string(readTestMessage(t, readerB).data), `"namespace":"b"`)

	mux.WakeTopic("id-a", TopicTypeDAG, "etl")
	assert.Contains(t, string(readTestMessage(t, readerA).data), `"fetch":2,"namespace":"a"`)
	assert.Equal(t, int64(1), fetchCount(fetches, "b"))
}

// A wake of every scope refetches the topics of its type in each namespace
// and in the default one.
func TestWakeTopicTypeInEveryScope(t *testing.T) {
	t.Parallel()
	mux, _ := newNamespaceMux(t, StreamConfig{})
	server := newNamespaceServer(t, mux)
	var readers []*bufio.Reader
	for _, namespace := range []string{"", "a", "b"} {
		query := url.Values{"topic": {"dag:etl"}}
		if namespace != "" {
			query.Set("namespace", namespace)
		}
		_, reader := openNamespaceStream(t, server, query)
		assert.Contains(t, string(readTestMessage(t, reader).data), `"fetch":1`)
		readers = append(readers, reader)
	}

	mux.WakeTopicTypeInEveryScope(TopicTypeDAG)
	for _, reader := range readers {
		assert.Contains(t, string(readTestMessage(t, reader).data), `"fetch":2`)
	}
}

// A stream whose namespace cannot be served refuses each topic with the
// reason.
func TestStreamRefusesUnservedNamespace(t *testing.T) {
	t.Parallel()
	mux, _ := newNamespaceMux(t, StreamConfig{})
	server := newNamespaceServer(t, mux)

	control, _ := openNamespaceStream(t, server, url.Values{
		"namespace": {"nowhere"},
		"topic":     {"dag:etl"},
	})
	assert.Empty(t, control.Subscribed)
	assert.Equal(t, []TopicMutationError{{
		Topic:   "dag:etl",
		Code:    "invalid_namespace",
		Message: `namespace "nowhere" not found`,
	}}, control.Errors)
}

// A namespace's stream reads the attention of the namespace's connections, and
// a connection event, which every namespace's connections record in one
// store, wakes it whatever the namespace.
func TestConnectionAttentionInNamespace(t *testing.T) {
	t.Parallel()
	mux, _ := newNamespaceMux(t, StreamConfig{})
	mux.SetRefreshMode(TopicTypeConnectionAttention, TopicRefreshModeOnDemand)
	var fetches atomic.Int64
	mux.RegisterFetcher(TopicTypeConnectionAttention, func(ctx context.Context, _ string) (any, error) {
		namespace, _ := ctx.Value(namespaceKey{}).(string)
		return map[string]any{"namespace": namespace, "fetch": fetches.Add(1)}, nil
	})
	server := newNamespaceServer(t, mux)
	_, reader := openNamespaceStream(t, server, url.Values{"namespace": {"a"}, "topic": {"connectionattention:all"}})
	assert.Contains(t, string(readTestMessage(t, reader).data), `"namespace":"a"`)

	source := eventstore.Source{Service: eventstore.SourceServiceServer, Instance: "test"}
	change := eventstore.ConnectionChange{Connections: []eventstore.ConnectionName{{Namespace: "a", Name: "work"}}}
	wakeForConnectionEvents(defaultRunWakes(mux), []*eventstore.Event{
		eventstore.NewConnectionEvent(source, eventstore.TypeConnectionNeedsAttention, change, time.Now()),
	}, nil)
	assert.Contains(t, string(readTestMessage(t, reader).data), `"fetch":2`)
}

// A topic mutation adds topics in the namespace of its stream, and is refused
// when it names another namespace.
func TestTopicMutationKeepsStreamNamespace(t *testing.T) {
	t.Parallel()
	mux, _ := newNamespaceMux(t, StreamConfig{})
	server := newNamespaceServer(t, mux)
	control, reader := openNamespaceStream(t, server, url.Values{"namespace": {"a"}})

	// mutate adds dag:etl with namespace and returns the status and body.
	mutate := func(namespace string) (int, []byte) {
		body, err := json.Marshal(TopicMutationRequest{SessionID: control.SessionID, Add: []string{"dag:etl"}})
		require.NoError(t, err)
		resp, err := server.Client().Post(server.URL+"/stream/topics?namespace="+namespace, "application/json", bytes.NewReader(body))
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		data, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, data
	}
	status, body := mutate("b")
	assert.Equal(t, http.StatusBadRequest, status)
	var refusal map[string]string
	require.NoError(t, json.Unmarshal(body, &refusal))
	assert.Equal(t, `the stream of this session serves namespace "a"; open a stream with namespace=b to watch topics there`, refusal["message"])

	status, _ = mutate("A")
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, string(readTestMessage(t, reader).data), `"namespace":"a"`)
}

// scopeWatches records the watches that a multiplexer starts and stops.
type scopeWatches struct {
	mu      sync.Mutex
	active  map[string]int
	starts  int
	overlap bool
	ends    map[string]func(error)
}

func (w *scopeWatches) watch(scope string, end func(error)) func() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.starts++
	w.active[scope]++
	w.overlap = w.overlap || w.active[scope] > 1
	w.ends[scope] = end
	return func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.active[scope]--
	}
}

func (w *scopeWatches) state(scope string) (active, starts int, overlap bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.active[scope], w.starts, w.overlap
}

func newScopeWatches() *scopeWatches {
	return &scopeWatches{active: make(map[string]int), ends: make(map[string]func(error))}
}

// A namespace's watch runs exactly while it has topics, whatever the order in
// which streams subscribe and leave.
func TestWatchScopeFollowsTopics(t *testing.T) {
	t.Parallel()
	watches := newScopeWatches()
	mux, _ := newNamespaceMux(t, StreamConfig{WatchScope: watches.watch})
	scope := streamScope{key: "id-a", query: url.Values{"namespace": {"a"}}}
	open := func() *streamSession {
		result, err := mux.createScopedSession(t.Context(), httptest.NewRecorder(), nil, 0, scope)
		require.NoError(t, err)
		return result.session
	}

	first, second := open(), open()
	_, err := mux.mutate(t.Context(), first, []string{"dag:etl"}, nil, nil)
	require.NoError(t, err)
	_, err = mux.mutate(t.Context(), second, []string{"dag:report"}, nil, nil)
	require.NoError(t, err)
	active, starts, _ := watches.state("id-a")
	assert.Equal(t, 1, active)
	assert.Equal(t, 1, starts)

	mux.removeSession(first)
	active, _, _ = watches.state("id-a")
	assert.Equal(t, 1, active, "the watch runs while a topic of the namespace remains")
	mux.removeSession(second)
	active, _, _ = watches.state("id-a")
	assert.Equal(t, 0, active)

	// Topics that open while others of the namespace close never leave two
	// watches running or one running without topics.
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			session := open()
			for range 20 {
				topic := fmt.Sprintf("dag:d%d", i%3)
				_, err := mux.mutate(t.Context(), session, []string{topic}, nil, nil)
				assert.NoError(t, err)
				_, err = mux.mutate(t.Context(), session, nil, []string{topic}, nil)
				assert.NoError(t, err)
			}
			mux.removeSession(session)
		})
	}
	wg.Wait()
	active, _, overlap := watches.state("id-a")
	assert.Equal(t, 0, active)
	assert.False(t, overlap)
}

// Ending a namespace closes its topics with a topic error to each subscriber
// and stops its watch; topics of other namespaces stay.
func TestEndScopeClosesTopics(t *testing.T) {
	t.Parallel()
	watches := newScopeWatches()
	mux, _ := newNamespaceMux(t, StreamConfig{WatchScope: watches.watch})
	server := newNamespaceServer(t, mux)
	_, reader := openNamespaceStream(t, server, url.Values{"namespace": {"a"}, "topic": {"dag:etl"}})
	readTestMessage(t, reader)

	watches.mu.Lock()
	end := watches.ends["id-a"]
	watches.mu.Unlock()
	require.NotNil(t, end)
	end(errors.New(`namespace "a" not found`))

	var frame testStreamFrame
	for frame.event != "topic_error" {
		frame = readTestFrame(t, reader)
	}
	var topicErr TopicMutationError
	require.NoError(t, json.Unmarshal(frame.data, &topicErr))
	assert.Equal(t, TopicMutationError{Topic: "dag:etl", Code: "invalid_namespace", Message: `namespace "a" not found`}, topicErr)
	assert.Zero(t, frame.id, "a topic error moves no event ID")

	active, _, _ := watches.state("id-a")
	assert.Equal(t, 0, active)
	sessions := func() []string {
		mux.mu.RLock()
		defer mux.mu.RUnlock()
		var keys []string
		for _, session := range mux.sessions {
			keys = append(keys, session.topicKeys()...)
		}
		return keys
	}
	assert.Empty(t, sessions())
}

// A stream checks its caller at each heartbeat, with the context its topics
// fetch with. Lost access closes its topics, each with the reason; a caller
// that its credentials no longer authenticate loses the whole stream.
func TestRecheckEndsStream(t *testing.T) {
	t.Parallel()
	var (
		mu      sync.Mutex
		verdict error
	)
	setVerdict := func(err error) {
		mu.Lock()
		defer mu.Unlock()
		verdict = err
	}
	recheck := func(ctx context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		if ctx.Value(namespaceKey{}) != "a" {
			return errors.New("checked outside the stream's namespace")
		}
		return verdict
	}
	mux, _ := newNamespaceMux(t, StreamConfig{HeartbeatInterval: 20 * time.Millisecond, RecheckStream: recheck})
	server := newNamespaceServer(t, mux)
	_, reader := openNamespaceStream(t, server, url.Values{"namespace": {"a"}, "topic": {"dag:etl"}})
	readTestMessage(t, reader)

	setVerdict(errors.New("access to namespace \"a\" ended"))
	var frame testStreamFrame
	for frame.event != "topic_error" {
		frame = readTestFrame(t, reader)
	}
	var topicErr TopicMutationError
	require.NoError(t, json.Unmarshal(frame.data, &topicErr))
	assert.Equal(t, TopicMutationError{Topic: "dag:etl", Code: "invalid_namespace", Message: `access to namespace "a" ended`}, topicErr)
	mux.mu.RLock()
	for _, session := range mux.sessions {
		assert.Empty(t, session.topicKeys())
	}
	mux.mu.RUnlock()

	setVerdict(fmt.Errorf("%w: sign in again", ErrUnauthenticated))
	for {
		if _, err := reader.ReadString('\n'); err != nil {
			assert.ErrorIs(t, err, io.EOF, "the stream did not close")
			break
		}
	}
}

// The authorizer of each topic of a stream is asked again at each heartbeat,
// with the context its topics fetch with. A topic that it refuses ends with
// the code unauthorized, and the stream keeps its other topics.
func TestRecheckReauthorizesTopics(t *testing.T) {
	t.Parallel()
	var revoked atomic.Bool
	mux, _ := newNamespaceMux(t, StreamConfig{
		HeartbeatInterval: 20 * time.Millisecond,
		RecheckStream:     func(context.Context) error { return nil },
	})
	mux.RegisterAuthorizer(TopicTypeDAG, func(ctx context.Context, identifier string) error {
		if ctx.Value(namespaceKey{}) != "a" {
			return errors.New("authorized outside the stream's namespace")
		}
		if identifier == "payroll" && revoked.Load() {
			return errors.New("access to payroll ended")
		}
		return nil
	})
	server := newNamespaceServer(t, mux)
	control, reader := openNamespaceStream(t, server, url.Values{"namespace": {"a"}, "topic": {"dag:etl", "dag:payroll"}})
	require.Equal(t, []string{"dag:etl", "dag:payroll"}, control.Subscribed)

	revoked.Store(true)
	var frame testStreamFrame
	for frame.event != "topic_error" {
		frame = readTestFrame(t, reader)
	}
	var topicErr TopicMutationError
	require.NoError(t, json.Unmarshal(frame.data, &topicErr))
	assert.Equal(t, TopicMutationError{Topic: "dag:payroll", Code: "unauthorized", Message: "access to payroll ended"}, topicErr)
	mux.mu.RLock()
	for _, session := range mux.sessions {
		assert.Equal(t, []string{"dag:etl"}, session.topicKeys())
	}
	mux.mu.RUnlock()
}

// First snapshots that take longer than a heartbeat to read are checked
// before any is sent: a caller whose access ended meanwhile gets the topic
// error and none of them.
func TestSlowSnapshotsAreRechecked(t *testing.T) {
	t.Parallel()
	var revoked atomic.Bool
	recheck := func(context.Context) error {
		if revoked.Load() {
			return errors.New(`access to namespace "a" ended`)
		}
		return nil
	}
	const heartbeat = 20 * time.Millisecond
	mux, _ := newNamespaceMux(t, StreamConfig{HeartbeatInterval: heartbeat, RecheckStream: recheck})
	started, release := make(chan struct{}), make(chan struct{})
	mux.RegisterFetcher(TopicTypeDAG, func(ctx context.Context, _ string) (any, error) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return map[string]any{"spec": "steps: []"}, nil
	})
	server := newNamespaceServer(t, mux)
	_, reader := openNamespaceStream(t, server, url.Values{"namespace": {"a"}, "topic": {"dag:etl"}})

	<-started
	revoked.Store(true)
	time.Sleep(3 * heartbeat)
	close(release)

	for frame := readTestFrame(t, reader); frame.event != "topic_error"; frame = readTestFrame(t, reader) {
		require.NotEqual(t, "message", frame.event, "a snapshot was sent after access ended")
	}
}

// Lost access takes every namespace topic off a stream at once: a topic whose
// fetch stalls on storage holds up neither the others nor the stream's next
// check of its caller.
func TestEndedTopicsLeaveTogether(t *testing.T) {
	t.Parallel()
	mux, _ := newNamespaceMux(t, StreamConfig{})
	started, release := make(chan struct{}), make(chan struct{})
	mux.RegisterFetcher(TopicTypeDAG, func(_ context.Context, id string) (any, error) {
		// The read of dag:a stalls past cancellation, as a hung storage
		// read does.
		if id == "a" {
			close(started)
			<-release
		}
		return map[string]any{"dag": id}, nil
	})
	scope := streamScope{key: "id-a", query: url.Values{"namespace": {"a"}}}
	result, err := mux.createScopedSession(t.Context(), httptest.NewRecorder(), nil, 0, scope)
	require.NoError(t, err)
	session := result.session
	t.Cleanup(func() { mux.removeSession(session) })
	_, err = mux.mutate(t.Context(), session, []string{"dag:a", "dag:b"}, nil, nil)
	require.NoError(t, err)
	mux.WakeTopic("id-a", TopicTypeDAG, "a")
	<-started

	ended := make(chan struct{})
	go func() {
		defer close(ended)
		mux.endSessionTopics(session, errors.New(`access to namespace "a" ended`))
	}()
	select {
	case <-ended:
		assert.Empty(t, session.topicKeys())
	case <-time.After(2 * time.Second):
		assert.Fail(t, "a stalled topic held up the end of the others")
	}
	close(release)
	<-ended
}

// A watch that is slow to start, as on a slow event store, holds up only
// the topics of its own namespace: a stream of another namespace still opens.
func TestSlowWatchHoldsUpOnlyItsNamespace(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	release := make(chan struct{})
	watch := func(scope string, _ func(error)) func() {
		if scope == "id-a" {
			close(started)
			<-release
		}
		return func() {}
	}
	mux, _ := newNamespaceMux(t, StreamConfig{WatchScope: watch})
	server := newNamespaceServer(t, mux)
	// The server closes only once the held stream's watch returns.
	t.Cleanup(func() { close(release) })

	go func() {
		query := url.Values{"namespace": {"a"}, "topic": {"dag:etl"}}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/stream?"+query.Encode(), nil)
		if err != nil {
			return
		}
		if response, err := server.Client().Do(req); err == nil {
			_ = response.Body.Close()
		}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the watch of namespace a did not start")
	}

	control, _ := openNamespaceStream(t, server, url.Values{"namespace": {"b"}, "topic": {"dag:etl"}})
	assert.Equal(t, []string{"dag:etl"}, control.Subscribed)
}

type callerKey struct{}

// A topic that a mutation adds is checked and read as the stream's caller,
// not as the mutation's sender, so a stream never shows what its own caller
// may not read.
func TestTopicMutationReadsAsStreamCaller(t *testing.T) {
	t.Parallel()
	mux := NewMultiplexer(StreamConfig{}, nil)
	t.Cleanup(mux.Shutdown)
	mux.RegisterFetcher(TopicTypeDAG, func(ctx context.Context, _ string) (any, error) {
		return map[string]any{"caller": ctx.Value(callerKey{})}, nil
	})
	mux.RegisterValidator(TopicTypeDAG, func(ctx context.Context, _ string) error {
		if ctx.Value(callerKey{}) != "opener" {
			return errors.New("only the stream's caller may read it")
		}
		return nil
	})
	handler := NewMultiplexHandler(mux, nil, resolveTestNamespace)
	// The caller parameter stands in for the credentials of a request.
	asCaller := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			next(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, r.URL.Query().Get("caller"))))
		}
	}
	router := http.NewServeMux()
	router.HandleFunc("/stream", asCaller(handler.HandleStream))
	router.HandleFunc("/stream/topics", asCaller(handler.HandleTopicMutation))
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	control, reader := openNamespaceStream(t, server, url.Values{"namespace": {"a"}, "caller": {"opener"}})
	body, err := json.Marshal(TopicMutationRequest{SessionID: control.SessionID, Add: []string{"dag:etl"}})
	require.NoError(t, err)
	resp, err := server.Client().Post(server.URL+"/stream/topics?namespace=a&caller=other", "application/json", bytes.NewReader(body))
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, string(readTestMessage(t, reader).data), `"payload":{"caller":"opener"}`)
}

// A client that reconnects after an event gets the snapshot of each topic
// that has published nothing since, as one made again after its last
// subscriber left: it may have changed while no one watched.
func TestReconnectReadsNewTopics(t *testing.T) {
	t.Parallel()
	mux, _ := newNamespaceMux(t, StreamConfig{})
	server := newNamespaceServer(t, mux)

	_, first := openNamespaceStream(t, server, url.Values{"topic": {"dag:etl"}})
	seen := readTestMessage(t, first).id
	require.Positive(t, seen)

	_, again := openNamespaceStream(t, server, url.Values{
		"topic":       {"dag:report"},
		"lastEventId": {strconv.FormatUint(seen, 10)},
	})
	assert.Contains(t, string(readTestMessage(t, again).data), `"dag":"report"`)
}

// The end of a watch that no longer runs closes nothing: a namespace's topics
// stay with the watch that serves them now.
func TestEndOfStoppedWatchKeepsTopics(t *testing.T) {
	t.Parallel()
	watches := newScopeWatches()
	mux, _ := newNamespaceMux(t, StreamConfig{WatchScope: watches.watch})
	server := newNamespaceServer(t, mux)
	query := url.Values{"namespace": {"a"}, "topic": {"dag:etl"}}

	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/stream?"+query.Encode(), nil)
	require.NoError(t, err)
	response, err := server.Client().Do(req)
	require.NoError(t, err)
	readTestMessage(t, bufio.NewReader(response.Body))
	watches.mu.Lock()
	ended := watches.ends["id-a"]
	watches.mu.Unlock()
	cancel()
	_ = response.Body.Close()
	require.Eventually(t, func() bool {
		active, _, _ := watches.state("id-a")
		return active == 0
	}, 5*time.Second, 10*time.Millisecond)

	_, reader := openNamespaceStream(t, server, query)
	readTestMessage(t, reader)
	ended(errors.New(`namespace "a" not found`))

	mux.WakeTopic("id-a", TopicTypeDAG, "etl")
	frame := readTestFrame(t, reader)
	for frame.event != "message" {
		require.NotEqual(t, "topic_error", frame.event, "the stopped watch closed a topic of the running one")
		frame = readTestFrame(t, reader)
	}
}

// A watch that ends closes only the topics it serves. A subscription that
// joins the namespace once the ended watch stopped gets a new watch, not the
// old watch's error.
func TestEndedWatchSparesLaterTopics(t *testing.T) {
	t.Parallel()
	var (
		mu     sync.Mutex
		starts int
		ends   []func(error)
		onStop func()
	)
	watch := func(_ string, end func(error)) func() {
		mu.Lock()
		defer mu.Unlock()
		starts++
		ends = append(ends, end)
		return func() {
			mu.Lock()
			hook := onStop
			onStop = nil
			mu.Unlock()
			if hook != nil {
				hook()
			}
		}
	}
	mux, _ := newNamespaceMux(t, StreamConfig{WatchScope: watch})
	scope := streamScope{key: "id-a", query: url.Values{"namespace": {"a"}}}
	open := func() *streamSession {
		result, err := mux.createScopedSession(t.Context(), httptest.NewRecorder(), nil, 0, scope)
		require.NoError(t, err)
		return result.session
	}
	first, second := open(), open()
	_, err := mux.mutate(t.Context(), first, []string{"dag:etl"}, nil, nil)
	require.NoError(t, err)

	// The ended watch stops once the first session's topic is gone. It is
	// then held, before it closes the first session's topic error, until a
	// second session joins the namespace.
	joined := make(chan struct{})
	mu.Lock()
	onStop = func() {
		first.mu.Lock()
		go func() {
			defer first.mu.Unlock()
			<-joined
		}()
		go func() {
			defer close(joined)
			_, err := mux.mutate(t.Context(), second, []string{"dag:etl"}, nil, nil)
			assert.NoError(t, err)
		}()
	}
	end := ends[0]
	mu.Unlock()
	end(errors.New(`namespace "a" cannot be watched`))

	assert.Equal(t, []string{"dag:etl"}, second.topicKeys(), "the ended watch closed a later topic")
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 2, starts, "a new watch serves the later topic")
}
