// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sse

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/remotenode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/singleflight"
)

func TestParseTopicCanonicalizesQuery(t *testing.T) {
	t.Parallel()

	parsed, err := ParseTopic("dagslist:perPage=100&page=1")
	require.NoError(t, err)

	assert.Equal(t, TopicTypeDAGsList, parsed.Type)
	assert.Equal(t, "page=1&perPage=100", parsed.Identifier)
	assert.Equal(t, "dagslist:page=1&perPage=100", parsed.Key)
}

// Browsers that share a workspace and window share one activity topic, so
// per-connection parameters are dropped from its key.
func TestParseTopicSharesActivityAcrossConnections(t *testing.T) {
	t.Parallel()

	parsed, err := ParseTopic("dagrunactivity:workspace=ops&hours=24&token=secret&remoteNode=edge")
	require.NoError(t, err)

	assert.Equal(t, TopicTypeDAGRunActivity, parsed.Type)
	assert.Equal(t, "dagrunactivity:hours=24&workspace=ops", parsed.Key)
}

// The change feed and the notices of runs each have one topic, with
// a fixed identifier that an older server rejects for that topic alone.
func TestParseTopicTakesOneRunChangesTopic(t *testing.T) {
	t.Parallel()

	for _, topicType := range []TopicType{TopicTypeDAGRunChanges, TopicTypeDAGRunNotices} {
		parsed, err := ParseTopic(string(topicType) + ":all")
		require.NoError(t, err)
		assert.Equal(t, topicType, parsed.Type)
		assert.Equal(t, string(topicType)+":all", parsed.Key)

		for _, bad := range []string{string(topicType) + ":", string(topicType) + ":window=86400"} {
			_, err := ParseTopic(bad)
			assert.Error(t, err, bad)
		}
	}
}

func TestParseTopicRejectsMalformedQuery(t *testing.T) {
	t.Parallel()

	_, err := ParseTopic("dagruns:%ZZ")
	require.Error(t, err)
}

func TestParseTopicAcceptsSubDAGRunIdentifier(t *testing.T) {
	t.Parallel()

	parsed, err := ParseTopic("subdagrun:billing/run-1/sub-1")
	require.NoError(t, err)

	assert.Equal(t, TopicTypeSubDAGRun, parsed.Type)
	assert.Equal(t, "billing/run-1/sub-1", parsed.Identifier)
	assert.Equal(t, "subdagrun:billing/run-1/sub-1", parsed.Key)
}

// A DAG history topic may also list the backfill runs, and takes no other
// parameter.
func TestParseTopicDAGHistoryWithBackfill(t *testing.T) {
	t.Parallel()

	parsed, err := ParseTopic("daghistory:etl.yaml?includeBackfill=true")
	require.NoError(t, err)
	assert.Equal(t, "daghistory:etl.yaml?includeBackfill=true", parsed.Key)

	for _, topic := range []string{
		"daghistory:etl.yaml?limit=5",
		"daghistory:etl.yaml?includeBackfill=true&limit=5",
		"daghistory:..%2Fetl.yaml?includeBackfill=true",
		"dag:etl.yaml?includeBackfill=true",
	} {
		_, err := ParseTopic(topic)
		require.Error(t, err, topic)
	}
}

func TestParseTopicRejectsDAGTraversalIdentifiers(t *testing.T) {
	t.Parallel()

	tests := []string{
		"dag:../../tmp/secret.yaml",
		"daghistory:..%2F..%2Ftmp%2Fsecret.yaml",
		"dag:foo/bar",
	}

	for _, topic := range tests {
		t.Run(topic, func(t *testing.T) {
			_, err := ParseTopic(topic)
			require.Error(t, err)
		})
	}
}

func TestParseInitialTopics(t *testing.T) {
	t.Parallel()

	query := map[string][]string{
		"topic":  {"dag:test.yaml", "queueitems:default"},
		"topics": {"ignored:topic"},
	}

	assert.Equal(t, []string{"dag:test.yaml", "queueitems:default"}, parseInitialTopics(query))

	query = map[string][]string{
		"topics": {"dag:test.yaml,queueitems:default"},
	}
	assert.Equal(t, []string{"dag:test.yaml", "queueitems:default"}, parseInitialTopics(query))
}

func TestMultiplexerCreateSessionFiltersUnauthorizedTopics(t *testing.T) {
	t.Parallel()

	mux := NewMultiplexer(StreamConfig{}, nil)
	t.Cleanup(mux.Shutdown)

	mux.RegisterFetcher(TopicTypeDAG, func(_ context.Context, identifier string) (any, error) {
		return map[string]string{"id": identifier}, nil
	})
	mux.RegisterFetcher(TopicTypeQueueItems, func(_ context.Context, identifier string) (any, error) {
		return map[string]string{"id": identifier}, nil
	})
	mux.RegisterAuthorizer(TopicTypeQueueItems, func(_ context.Context, _ string) error {
		return errors.New("forbidden")
	})

	recorder := httptest.NewRecorder()
	result, err := mux.createSession(
		context.Background(),
		recorder,
		[]string{"dag:test.yaml", "queueitems:default"},
		0,
	)
	require.NoError(t, err)
	require.NotNil(t, result.session)

	assert.Equal(t, []string{"dag:test.yaml"}, result.control.Subscribed)
	require.Len(t, result.control.Errors, 1)
	assert.Equal(t, "queueitems:default", result.control.Errors[0].Topic)
}

func TestStreamSessionKeepsWakeNewerThanConcurrentDAGRunBootstrap(t *testing.T) {
	t.Parallel()

	const timeout = 5 * time.Second

	mux := NewMultiplexer(StreamConfig{}, nil)
	t.Cleanup(mux.Shutdown)

	started := make(chan struct{})
	bootstrapFetchesRegistered := make(chan struct{})
	releaseBootstrap := make(chan struct{})
	var dayLoads atomic.Int32
	var registeredFetches atomic.Int32
	var dayLoadGroup singleflight.Group
	mux.RegisterFetcher(TopicTypeDAGRuns, func(ctx context.Context, identifier string) (any, error) {
		batchID, ok := persis.DAGRunListReadBatchID(ctx)
		if !ok {
			return nil, errors.New("missing DAG-run list read batch")
		}
		load := dayLoadGroup.DoChan(strconv.FormatUint(batchID, 10), func() (any, error) {
			revision := dayLoads.Add(1)
			if revision == 1 {
				close(started)
				select {
				case <-releaseBootstrap:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return revision, nil
		})
		if registeredFetches.Add(1) == 2 {
			close(bootstrapFetchesRegistered)
		}
		result := <-load
		if result.Err != nil {
			return nil, result.Err
		}
		return map[string]any{"id": identifier, "revision": result.Val}, nil
	})
	mux.SetRefreshMode(TopicTypeDAGRuns, TopicRefreshModeOnDemand)

	result, err := mux.createSession(
		context.Background(),
		httptest.NewRecorder(),
		[]string{"dagruns:status=1", "dagruns:status=4"},
		0,
	)
	require.NoError(t, err)
	require.NotNil(t, result.session)
	defer mux.removeSession(result.session)

	done := make(chan struct{})
	go func() {
		result.session.bootstrapTopics(t.Context(), 0, result.topics)
		close(done)
	}()

	select {
	case <-started:
	case <-time.After(timeout):
		require.FailNow(t, "DAG-run snapshot bootstrap did not start")
	}
	select {
	case <-bootstrapFetchesRegistered:
	case <-time.After(timeout):
		require.FailNow(t, "DAG-run snapshot fetches did not join the read batch")
	}

	mux.WakeTopic("", TopicTypeDAGRuns, "status=4")
	require.Eventually(t, func() bool {
		result.session.mu.Lock()
		defer result.session.mu.Unlock()
		return len(result.session.queue) == 1 && result.session.queue[0].topic == "dagruns:status=4"
	}, timeout, 10*time.Millisecond)

	close(releaseBootstrap)

	select {
	case <-done:
	case <-time.After(timeout):
		require.FailNow(t, "DAG-run snapshot bootstrap did not finish")
	}

	first := result.session.popNext()
	second := result.session.popNext()
	require.NotNil(t, first)
	require.NotNil(t, second)
	assert.Less(t, first.eventID, second.eventID)

	messages := map[string]*queuedMessage{
		first.topic:  first,
		second.topic: second,
	}
	require.Contains(t, messages, "dagruns:status=1")
	require.Contains(t, messages, "dagruns:status=4")
	status4Message := messages["dagruns:status=4"]
	var envelope struct {
		Payload struct {
			Revision int `json:"revision"`
		} `json:"payload"`
	}
	require.NoError(t, json.Unmarshal(status4Message.data, &envelope))
	assert.Equal(t, 2, envelope.Payload.Revision)
	assert.EqualValues(t, 2, dayLoads.Load())
}

func TestStreamSessionIgnoresBootstrapFromPreviousTopicAttachment(t *testing.T) {
	t.Parallel()

	const timeout = 5 * time.Second
	const topicKey = "dagruns:status=4"

	mux := NewMultiplexer(StreamConfig{}, nil)
	t.Cleanup(mux.Shutdown)

	started := make(chan struct{})
	releaseBootstrap := make(chan struct{})
	var calls atomic.Int32
	mux.RegisterFetcher(TopicTypeDAGRuns, func(ctx context.Context, _ string) (any, error) {
		revision := calls.Add(1)
		if revision == 1 {
			close(started)
			select {
			case <-releaseBootstrap:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return map[string]any{"revision": revision}, nil
	})
	mux.SetRefreshMode(TopicTypeDAGRuns, TopicRefreshModeOnDemand)

	result, err := mux.createSession(context.Background(), httptest.NewRecorder(), []string{topicKey}, 0)
	require.NoError(t, err)
	defer mux.removeSession(result.session)

	holder, err := mux.createSession(context.Background(), httptest.NewRecorder(), []string{topicKey}, 0)
	require.NoError(t, err)
	defer mux.removeSession(holder.session)

	done := make(chan struct{})
	go func() {
		result.session.bootstrapTopics(t.Context(), 0, result.topics)
		close(done)
	}()

	select {
	case <-started:
	case <-time.After(timeout):
		require.FailNow(t, "initial snapshot did not start")
	}

	_, err = mux.mutateSession(t.Context(), result.session.id, nil, []string{topicKey})
	require.NoError(t, err)
	mutation, err := mux.mutateSession(t.Context(), result.session.id, []string{topicKey}, nil)
	require.NoError(t, err)
	require.Len(t, mutation.added, 1)
	result.session.bootstrapTopics(t.Context(), 0, mutation.added)

	close(releaseBootstrap)
	select {
	case <-done:
	case <-time.After(timeout):
		require.FailNow(t, "initial snapshot did not finish")
	}

	message := result.session.popNext()
	require.NotNil(t, message)
	assert.Equal(t, topicKey, message.topic)
	assert.Nil(t, result.session.popNext())

	var envelope struct {
		Payload struct {
			Revision int `json:"revision"`
		} `json:"payload"`
	}
	require.NoError(t, json.Unmarshal(message.data, &envelope))
	assert.Equal(t, 2, envelope.Payload.Revision)
}

func TestMultiplexerCreateSessionFiltersUnsupportedTopics(t *testing.T) {
	t.Parallel()

	mux := NewMultiplexer(StreamConfig{}, nil)
	t.Cleanup(mux.Shutdown)

	mux.RegisterFetcher(TopicTypeDAGRunLogs, func(_ context.Context, identifier string) (any, error) {
		return map[string]string{"id": identifier}, nil
	})

	recorder := httptest.NewRecorder()
	result, err := mux.createSession(
		context.Background(),
		recorder,
		[]string{"chat:session-1", "dagrunlogs:dag/run-1"},
		0,
	)
	require.NoError(t, err)
	require.NotNil(t, result.session)

	assert.Equal(t, []string{"dagrunlogs:dag/run-1"}, result.control.Subscribed)
	require.Len(t, result.control.Errors, 1)
	assert.Equal(t, "chat:session-1", result.control.Errors[0].Topic)
	assert.Equal(t, "unsupported_topic", result.control.Errors[0].Code)
}

func TestMultiplexerMutateSessionPartialAuthorization(t *testing.T) {
	t.Parallel()

	mux := NewMultiplexer(StreamConfig{}, nil)
	t.Cleanup(mux.Shutdown)

	mux.RegisterFetcher(TopicTypeDAG, func(_ context.Context, identifier string) (any, error) {
		return map[string]string{"id": identifier}, nil
	})
	mux.RegisterFetcher(TopicTypeQueueItems, func(_ context.Context, identifier string) (any, error) {
		return map[string]string{"id": identifier}, nil
	})
	mux.RegisterAuthorizer(TopicTypeQueueItems, func(_ context.Context, _ string) error {
		return errors.New("forbidden")
	})

	recorder := httptest.NewRecorder()
	result, err := mux.createSession(context.Background(), recorder, nil, 0)
	require.NoError(t, err)
	require.NotNil(t, result.session)

	mutation, err := mux.mutateSession(
		context.Background(),
		result.session.id,
		[]string{"dag:test.yaml", "queueitems:default"},
		nil,
	)
	require.NoError(t, err)

	assert.Equal(t, 403, mutation.statusCode)
	assert.Equal(t, []string{"dag:test.yaml"}, mutation.response.Subscribed)
	require.Len(t, mutation.response.Errors, 1)
	assert.Equal(t, "queueitems:default", mutation.response.Errors[0].Topic)
}

func TestMultiplexerMutateSessionPartialUnsupportedTopic(t *testing.T) {
	t.Parallel()

	mux := NewMultiplexer(StreamConfig{}, nil)
	t.Cleanup(mux.Shutdown)

	mux.RegisterFetcher(TopicTypeDAGRunLogs, func(_ context.Context, identifier string) (any, error) {
		return map[string]string{"id": identifier}, nil
	})

	recorder := httptest.NewRecorder()
	result, err := mux.createSession(context.Background(), recorder, nil, 0)
	require.NoError(t, err)
	require.NotNil(t, result.session)

	mutation, err := mux.mutateSession(
		context.Background(),
		result.session.id,
		[]string{"chat:session-1", "dagrunlogs:dag/run-1"},
		nil,
	)
	require.NoError(t, err)

	assert.Equal(t, http.StatusForbidden, mutation.statusCode)
	assert.Equal(t, []string{"dagrunlogs:dag/run-1"}, mutation.response.Subscribed)
	require.Len(t, mutation.response.Errors, 1)
	assert.Equal(t, "chat:session-1", mutation.response.Errors[0].Topic)
	assert.Equal(t, "unsupported_topic", mutation.response.Errors[0].Code)
}

func TestMultiplexerCreateSessionFiltersInvalidTopics(t *testing.T) {
	t.Parallel()

	mux := newInvalidDAGRunsTopicMultiplexer(t)

	recorder := httptest.NewRecorder()
	result, err := mux.createSession(
		context.Background(),
		recorder,
		[]string{"dagruns:limit=10", "dagruns:fromDate=abc"},
		0,
	)
	require.NoError(t, err)
	require.NotNil(t, result.session)

	assert.Equal(t, []string{"dagruns:limit=10"}, result.control.Subscribed)
	require.Len(t, result.control.Errors, 1)
	assert.Equal(t, "dagruns:fromDate=abc", result.control.Errors[0].Topic)
	assert.Equal(t, "invalid_topic", result.control.Errors[0].Code)
	assert.Equal(t, "invalid fromDate", result.control.Errors[0].Message)
}

func TestMultiplexerMutateSessionPartialInvalidTopic(t *testing.T) {
	t.Parallel()

	mux := newInvalidDAGRunsTopicMultiplexer(t)

	recorder := httptest.NewRecorder()
	result, err := mux.createSession(context.Background(), recorder, nil, 0)
	require.NoError(t, err)
	require.NotNil(t, result.session)

	mutation, err := mux.mutateSession(
		context.Background(),
		result.session.id,
		[]string{"dagruns:limit=10", "dagruns:fromDate=abc"},
		nil,
	)
	require.NoError(t, err)

	assert.Equal(t, http.StatusForbidden, mutation.statusCode)
	assert.Equal(t, []string{"dagruns:limit=10"}, mutation.response.Subscribed)
	require.Len(t, mutation.response.Errors, 1)
	assert.Equal(t, "dagruns:fromDate=abc", mutation.response.Errors[0].Topic)
	assert.Equal(t, "invalid_topic", mutation.response.Errors[0].Code)
}

// newInvalidDAGRunsTopicMultiplexer serves dagruns topics but rejects the
// identifier "fromDate=abc".
func newInvalidDAGRunsTopicMultiplexer(t *testing.T) *Multiplexer {
	t.Helper()

	mux := NewMultiplexer(StreamConfig{}, nil)
	t.Cleanup(mux.Shutdown)

	mux.RegisterFetcher(TopicTypeDAGRuns, func(_ context.Context, identifier string) (any, error) {
		return map[string]string{"id": identifier}, nil
	})
	mux.RegisterValidator(TopicTypeDAGRuns, func(_ context.Context, identifier string) error {
		if identifier == "fromDate=abc" {
			return errors.New("invalid fromDate")
		}
		return nil
	})
	return mux
}

func TestMultiplexerMutateSessionIsAtomicOnInvalidTopicFailure(t *testing.T) {
	t.Parallel()

	mux := NewMultiplexer(StreamConfig{}, nil)
	t.Cleanup(mux.Shutdown)

	mux.RegisterFetcher(TopicTypeDAG, func(_ context.Context, identifier string) (any, error) {
		return map[string]string{"id": identifier}, nil
	})

	recorder := httptest.NewRecorder()
	result, err := mux.createSession(context.Background(), recorder, []string{"dag:test.yaml"}, 0)
	require.NoError(t, err)
	require.NotNil(t, result.session)

	_, err = mux.mutateSession(
		context.Background(),
		result.session.id,
		[]string{"invalid-topic"},
		[]string{"dag:test.yaml"},
	)
	require.Error(t, err)

	assert.Equal(t, []string{"dag:test.yaml"}, result.session.topicKeys())
	_, missingTopicExists := mux.topics["invalid-topic"]
	assert.False(t, missingTopicExists)
}

func TestMultiplexerMutateSessionRejectsConflictingTopics(t *testing.T) {
	t.Parallel()

	mux := NewMultiplexer(StreamConfig{}, nil)
	t.Cleanup(mux.Shutdown)

	mux.RegisterFetcher(TopicTypeDAG, func(_ context.Context, identifier string) (any, error) {
		return map[string]string{"id": identifier}, nil
	})

	recorder := httptest.NewRecorder()
	result, err := mux.createSession(context.Background(), recorder, []string{"dag:test.yaml"}, 0)
	require.NoError(t, err)
	require.NotNil(t, result.session)

	_, err = mux.mutateSession(
		context.Background(),
		result.session.id,
		[]string{"dag:test.yaml"},
		[]string{"dag:test.yaml"},
	)
	require.ErrorIs(t, err, ErrConflictingTopicMutation)
	assert.Equal(t, []string{"dag:test.yaml"}, result.session.topicKeys())
}

func TestMultiplexerCreateSessionDoesNotRetainTopicsOnFailure(t *testing.T) {
	t.Parallel()

	mux := NewMultiplexer(StreamConfig{}, nil)
	t.Cleanup(mux.Shutdown)

	mux.RegisterFetcher(TopicTypeDAG, func(_ context.Context, identifier string) (any, error) {
		return map[string]string{"id": identifier}, nil
	})

	recorder := httptest.NewRecorder()
	result, err := mux.createSession(
		context.Background(),
		recorder,
		[]string{"dag:test.yaml", "invalid-topic"},
		0,
	)
	require.Error(t, err)
	assert.Nil(t, result.session)
	assert.Empty(t, mux.sessions)
	assert.Empty(t, mux.topics)
}

func TestMultiplexerRetiresUnusedTopicsBeforeReuse(t *testing.T) {
	t.Parallel()

	mux := NewMultiplexer(StreamConfig{}, nil)
	t.Cleanup(mux.Shutdown)

	mux.RegisterFetcher(TopicTypeDAG, func(_ context.Context, identifier string) (any, error) {
		return map[string]string{"id": identifier}, nil
	})

	parsed, err := ParseTopic("dag:test.yaml")
	require.NoError(t, err)

	topic, created, err := mux.getOrCreateTopicForMutation("", parsed)
	require.NoError(t, err)
	require.True(t, created)

	session, err := newStreamSession(httptest.NewRecorder(), mux, context.Background())
	require.NoError(t, err)
	require.True(t, session.addTopic(topic))
	require.True(t, topic.addSession(session))

	mux.unsubscribeTopic(session, parsed.Key)

	replacement, replacementCreated, err := mux.getOrCreateTopicForMutation("", parsed)
	require.NoError(t, err)
	require.True(t, replacementCreated)
	assert.NotSame(t, topic, replacement)
}

func TestMultiplexTopicSendSnapshotDropsRemovedTopics(t *testing.T) {
	t.Parallel()

	mux := NewMultiplexer(StreamConfig{}, nil)
	t.Cleanup(mux.Shutdown)

	parsed, err := ParseTopic("dag:test.yaml")
	require.NoError(t, err)

	topic := newMultiplexTopic(mux, "", parsed, func(_ context.Context, identifier string) (any, error) {
		return map[string]string{"id": identifier}, nil
	}, TopicRefreshModePolling, false)
	session, err := newStreamSession(httptest.NewRecorder(), mux, context.Background())
	require.NoError(t, err)
	require.True(t, session.addTopic(topic))

	require.NotNil(t, session.removeTopic(parsed.Key))
	require.NoError(t, topic.sendSnapshot(context.Background(), session))
	assert.Nil(t, session.popNext())
}

func TestStreamSessionOversizedMessageKeepsSessionOpen(t *testing.T) {
	t.Parallel()

	mux := NewMultiplexer(StreamConfig{WriteBufferSize: 256}, nil)
	t.Cleanup(mux.Shutdown)

	mux.RegisterFetcher(TopicTypeDAG, func(_ context.Context, identifier string) (any, error) {
		return map[string]string{"id": identifier, "blob": strings.Repeat("x", 1024)}, nil
	})

	result, err := mux.createSession(
		context.Background(),
		httptest.NewRecorder(),
		[]string{"dag:test.yaml"},
		0,
	)
	require.NoError(t, err)
	require.NotNil(t, result.session)
	defer mux.removeSession(result.session)

	topic := mux.topics["dag:test.yaml"]
	require.NotNil(t, topic)

	// A payload larger than the write buffer must not close the multiplexed
	// session: the write buffer bounds queued backlog, not a single message.
	require.NoError(t, topic.sendSnapshot(context.Background(), result.session))
	assert.False(t, result.session.isClosed())

	// The session keeps serving updates for the topic afterwards.
	require.NoError(t, topic.sendSnapshot(context.Background(), result.session))
	assert.False(t, result.session.isClosed())

	msg := result.session.popNext()
	require.NotNil(t, msg)
	assert.Equal(t, "dag:test.yaml", msg.topic)
	assert.Nil(t, result.session.popNext())
}

func TestStreamRecoversEvictedSnapshots(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		topics []string
	}{
		{"large-first", []string{"dag:large.yaml", "dagrun:small/run-1"}},
		{"large-last", []string{"dagrun:small/run-1", "dag:large.yaml"}},
		{"multiple-large", []string{"dag:large.yaml", "dag:large-2.yaml", "dagrun:small/run-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := NewMultiplexer(StreamConfig{}, nil)
			t.Cleanup(mux.Shutdown)
			fetcher := func(_ context.Context, identifier string) (any, error) {
				blob := ""
				if strings.HasPrefix(identifier, "large") {
					blob = strings.Repeat("x", defaultWriteBufferSize+1024)
				}
				return map[string]string{"id": identifier, "blob": blob}, nil
			}
			for _, topicType := range []TopicType{TopicTypeDAG, TopicTypeDAGRun} {
				mux.RegisterFetcher(topicType, fetcher)
				// Recovery must work without payload changes or external wakes.
				mux.SetRefreshMode(topicType, TopicRefreshModeOnDemand)
			}
			reader, _ := openTestStream(t, mux, tc.topics)
			var delivered []string
			var lastID uint64
			for range tc.topics {
				frame := readTestMessage(t, reader)
				require.Greater(t, frame.id, lastID)
				lastID = frame.id
				var envelope messageEnvelope
				require.NoError(t, json.Unmarshal(frame.data, &envelope))
				delivered = append(delivered, envelope.Topic)
			}
			assert.ElementsMatch(t, tc.topics, delivered)
		})
	}
}

type testStreamFrame struct {
	id    uint64
	event string
	data  []byte
}

func openTestStream(t *testing.T, mux *Multiplexer, topics []string) (*bufio.Reader, *streamSession) {
	t.Helper()
	handler := NewMultiplexHandler(mux, nil, nil)
	server := httptest.NewServer(http.HandlerFunc(handler.HandleStream))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	query := url.Values{"topic": topics}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"?"+query.Encode(), nil)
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
	session, err := mux.getSession(control.SessionID)
	require.NoError(t, err)
	return reader, session
}

func readTestMessage(t *testing.T, reader *bufio.Reader) testStreamFrame {
	t.Helper()
	for {
		frame := readTestFrame(t, reader)
		if frame.event == "message" {
			return frame
		}
	}
}

func readTestFrame(t *testing.T, reader *bufio.Reader) testStreamFrame {
	t.Helper()
	var frame testStreamFrame
	for {
		line, err := reader.ReadString('\n')
		require.NoError(t, err)
		line = strings.TrimSuffix(line, "\n")
		switch {
		case line == "":
			return frame
		case strings.HasPrefix(line, "id: "):
			frame.id, err = strconv.ParseUint(strings.TrimPrefix(line, "id: "), 10, 64)
			require.NoError(t, err)
		case strings.HasPrefix(line, "event: "):
			frame.event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			frame.data = []byte(strings.TrimPrefix(line, "data: "))
		}
	}
}

func TestStreamCoalescesOversizedSnapshots(t *testing.T) {
	t.Parallel()

	type userKey struct{}
	fetchCtx := context.WithValue(t.Context(), userKey{}, "alice")
	mux := NewMultiplexer(StreamConfig{WriteBufferSize: 256}, nil)
	t.Cleanup(mux.Shutdown)
	mux.SetRefreshMode(TopicTypeDAG, TopicRefreshModeOnDemand)
	var revision int
	mux.RegisterFetcher(TopicTypeDAG, func(ctx context.Context, id string) (any, error) {
		if ctx.Value(userKey{}) != "alice" {
			return nil, errors.New("missing session user")
		}
		blob := ""
		if id == "a.yaml" && revision > 0 {
			blob = strings.Repeat("x", 1024)
		}
		return map[string]any{"revision": revision, "blob": blob}, nil
	})
	writer := &testFrameWriter{ResponseRecorder: httptest.NewRecorder(), frames: make(chan []byte, 4)}
	result, err := mux.createSession(fetchCtx, writer, []string{"dag:a.yaml", "dag:b.yaml"}, 0)
	require.NoError(t, err)
	t.Cleanup(func() { mux.removeSession(result.session) })
	result.session.bootstrapTopics(fetchCtx, 0, result.topics)
	for revision = 1; revision <= 2; revision++ {
		require.NoError(t, mux.topics["dag:a.yaml"].sendSnapshot(fetchCtx, result.session))
	}
	revision = 2

	// Only one oversized payload is retained; the other topic must still arrive.
	result.session.mu.Lock()
	assert.Len(t, result.session.queue, 1)
	assert.Equal(t, result.session.queue[0].size, result.session.queuedBytes)
	result.session.mu.Unlock()
	startTestSession(t, result.session)
	var delivered []string
	var lastID uint64
	for range 2 {
		frame := readWrittenFrame(t, writer)
		require.Greater(t, frame.id, lastID)
		lastID = frame.id
		var envelope struct {
			Topic   string
			Payload struct{ Revision int }
		}
		require.NoError(t, json.Unmarshal(frame.data, &envelope))
		assert.Equal(t, 2, envelope.Payload.Revision)
		delivered = append(delivered, envelope.Topic)
	}
	assert.Equal(t, []string{"dag:a.yaml", "dag:b.yaml"}, delivered)
}

func TestStreamRetriesRecovery(t *testing.T) {
	t.Parallel()

	mux := NewMultiplexer(StreamConfig{WriteBufferSize: 256}, nil)
	mux.watcherBaseInterval = 20 * time.Millisecond
	t.Cleanup(mux.Shutdown)
	mux.SetRefreshMode(TopicTypeDAG, TopicRefreshModeOnDemand)
	var attempts atomic.Int32
	mux.RegisterFetcher(TopicTypeDAG, func(_ context.Context, id string) (any, error) {
		if id == "retry.yaml" && attempts.Add(1) == 2 {
			return nil, errors.New("temporary fetch failure")
		}
		blob := ""
		if id == "large.yaml" {
			blob = strings.Repeat("x", 1024)
		}
		return map[string]string{"blob": blob}, nil
	})
	reader, _ := openTestStream(t, mux, []string{"dag:retry.yaml", "dag:other.yaml", "dag:large.yaml"})
	var delivered []string
	for range 3 {
		frame := readTestMessage(t, reader)
		var envelope messageEnvelope
		require.NoError(t, json.Unmarshal(frame.data, &envelope))
		delivered = append(delivered, envelope.Topic)
	}
	assert.Equal(t, []string{"dag:large.yaml", "dag:other.yaml", "dag:retry.yaml"}, delivered)
	assert.EqualValues(t, 3, attempts.Load())
}

func TestStreamRecoveryIgnoresStaleFetch(t *testing.T) {
	t.Parallel()

	for _, reattach := range []bool{false, true} {
		t.Run(strconv.FormatBool(reattach), func(t *testing.T) {
			mux := NewMultiplexer(StreamConfig{WriteBufferSize: 256, HeartbeatInterval: 20 * time.Millisecond}, nil)
			t.Cleanup(mux.Shutdown)
			mux.SetRefreshMode(TopicTypeDAG, TopicRefreshModeOnDemand)
			started := make(chan struct{})
			release := make(chan struct{})
			var attempts atomic.Int32
			mux.RegisterFetcher(TopicTypeDAG, func(ctx context.Context, id string) (any, error) {
				if id == "large.yaml" {
					return strings.Repeat("x", 1024), nil
				}
				if id == "barrier.yaml" {
					return "barrier", nil
				}
				revision := attempts.Add(1)
				if revision == 2 {
					close(started)
					select {
					case <-release:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				return map[string]int32{"revision": revision}, nil
			})
			reader, session := openTestStream(t, mux, []string{"dag:small.yaml", "dag:barrier.yaml", "dag:large.yaml"})
			readTestMessage(t, reader)
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("snapshot recovery did not start")
			}
			// The response writer remains usable while recovery is blocked.
			require.Equal(t, EventTypeHeartbeat, readTestFrame(t, reader).event)
			if reattach {
				_, err := mux.mutateSession(t.Context(), session.id, nil, []string{"dag:small.yaml"})
				require.NoError(t, err)
				mutation, err := mux.mutateSession(t.Context(), session.id, []string{"dag:small.yaml"}, nil)
				require.NoError(t, err)
				session.bootstrapTopics(t.Context(), 0, mutation.added)
			} else {
				mux.WakeTopic("", TopicTypeDAG, "small.yaml")
			}
			frame := readTestMessage(t, reader)
			assert.Contains(t, string(frame.data), `"revision":3`)
			close(release)
			// The next recovery can only finish after the stale fetch was rejected.
			frame = readTestMessage(t, reader)
			assert.Contains(t, string(frame.data), `"topic":"dag:barrier.yaml"`)
		})
	}
}

func TestStreamCancelsRecovery(t *testing.T) {
	t.Parallel()

	mux := NewMultiplexer(StreamConfig{WriteBufferSize: 256}, nil)
	t.Cleanup(mux.Shutdown)
	mux.SetRefreshMode(TopicTypeDAG, TopicRefreshModeOnDemand)
	started, canceled := make(chan struct{}), make(chan struct{})
	var attempts atomic.Int32
	mux.RegisterFetcher(TopicTypeDAG, func(ctx context.Context, id string) (any, error) {
		if id == "large.yaml" {
			return strings.Repeat("x", 1024), nil
		}
		if attempts.Add(1) == 2 {
			close(started)
			<-ctx.Done()
			close(canceled)
			return nil, ctx.Err()
		}
		return "small", nil
	})
	_, session := openTestStream(t, mux, []string{"dag:small.yaml", "dag:large.yaml"})
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("snapshot recovery did not start")
	}
	session.close()
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("snapshot recovery was not canceled")
	}
}

func TestStreamStopsOnWriteFailure(t *testing.T) {
	t.Parallel()

	mux := NewMultiplexer(StreamConfig{SlowClientTimeout: time.Second}, nil)
	t.Cleanup(mux.Shutdown)
	mux.RegisterFetcher(TopicTypeDAG, func(context.Context, string) (any, error) { return "data", nil })
	mux.SetRefreshMode(TopicTypeDAG, TopicRefreshModeOnDemand)
	writer := &testFrameWriter{ResponseRecorder: httptest.NewRecorder(), writeErr: context.DeadlineExceeded}
	result, err := mux.createSession(t.Context(), writer, []string{"dag:test.yaml"}, 0)
	require.NoError(t, err)
	t.Cleanup(func() { mux.removeSession(result.session) })
	result.session.bootstrapTopics(t.Context(), 0, result.topics)
	require.ErrorIs(t, result.session.Serve(t.Context()), context.DeadlineExceeded)
	assert.False(t, writer.deadline.IsZero())
	assert.True(t, result.session.isClosed())
}

type testFrameWriter struct {
	*httptest.ResponseRecorder
	frames   chan []byte
	writeErr error
	deadline time.Time
}

func (w *testFrameWriter) Write(data []byte) (int, error) {
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	w.frames <- append([]byte(nil), data...)
	return len(data), nil
}

func (w *testFrameWriter) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return nil
}

func readWrittenFrame(t *testing.T, writer *testFrameWriter) testStreamFrame {
	t.Helper()
	select {
	case data := <-writer.frames:
		return readTestFrame(t, bufio.NewReader(strings.NewReader(string(data))))
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not deliver a frame")
		return testStreamFrame{}
	}
}

func startTestSession(t *testing.T, session *streamSession) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- session.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done)
	})
}

func TestMultiplexerSharesTopicRegistryAcrossSessions(t *testing.T) {
	t.Parallel()

	mux := NewMultiplexer(StreamConfig{}, nil)
	t.Cleanup(mux.Shutdown)

	mux.RegisterFetcher(TopicTypeDAG, func(_ context.Context, identifier string) (any, error) {
		return map[string]string{"id": identifier}, nil
	})

	for range 20 {
		recorder := httptest.NewRecorder()
		result, err := mux.createSession(context.Background(), recorder, []string{"dag:test.yaml"}, 0)
		require.NoError(t, err)
		require.NotNil(t, result.session)
	}

	require.Len(t, mux.topics, 1)
	assert.Contains(t, mux.topics, "dag:test.yaml")
}

func TestBuildRemoteEventURLStripsSensitiveQueryParams(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequest("GET", "/api/v1/events/stream?topic=dag%3Atest.yaml&remoteNode=remote1&token=secret", nil)

	remoteURL := buildRemoteStreamURL("https://remote.example.com/api/v1", req.URL.Query())

	assert.Equal(t, "https://remote.example.com/api/v1/events/stream?topic=dag%3Atest.yaml", remoteURL)
}

func TestBuildRemoteTopicMutationURLStripsSensitiveQueryParams(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequest("POST", "/api/v1/events/stream/topics?remoteNode=remote1&token=secret", nil)

	remoteURL := buildRemoteTopicMutationURL("https://remote.example.com/api/v1", req.URL.Query())

	assert.Equal(t, "https://remote.example.com/api/v1/events/stream/topics", remoteURL)
}

func TestMultiplexHandlerProxyStreamForwardsLastEventID(t *testing.T) {
	t.Parallel()

	var forwardedLastEventID string
	remoteServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwardedLastEventID = r.Header.Get("Last-Event-ID")
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: control\ndata: {}\n\n")
	}))
	defer remoteServer.Close()

	mux := NewMultiplexer(StreamConfig{}, nil)
	t.Cleanup(mux.Shutdown)

	handler := NewMultiplexHandler(mux, remotenode.NewResolver([]config.RemoteNode{
		{
			Name:       "remote1",
			APIBaseURL: remoteServer.URL,
		},
	}, nil), nil)

	req := httptest.NewRequest("GET", "/api/v1/events/stream?remoteNode=remote1&topic=dag%3Atest.yaml", nil)
	req.Header.Set("Last-Event-ID", "47")
	recorder := httptest.NewRecorder()

	handler.proxyStreamToRemoteNode(recorder, req, "remote1")

	assert.Equal(t, "47", forwardedLastEventID)
	assert.Equal(t, http.StatusOK, recorder.Code)
}

// A stream or topic mutation for a remote node that names the connection
// attention topic is refused before anything reaches the node.
func TestMultiplexHandlerRefusesLocalTopicsForRemoteNode(t *testing.T) {
	t.Parallel()

	var reached atomic.Int32
	remoteServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer remoteServer.Close()
	mux := NewMultiplexer(StreamConfig{}, nil)
	t.Cleanup(mux.Shutdown)
	handler := NewMultiplexHandler(mux, remotenode.NewResolver([]config.RemoteNode{
		{Name: "remote1", APIBaseURL: remoteServer.URL},
	}, nil), nil)

	stream := httptest.NewRecorder()
	handler.HandleStream(stream, httptest.NewRequest(http.MethodGet,
		"/api/v1/events/stream?remoteNode=remote1&topic=connectionattention%3Aall", nil))
	mutate := func(body string) int {
		recorder := httptest.NewRecorder()
		handler.HandleTopicMutation(recorder, httptest.NewRequest(http.MethodPost,
			"/api/v1/events/stream/topics?remoteNode=remote1", strings.NewReader(body)))
		return recorder.Code
	}

	assert.Equal(t, http.StatusForbidden, stream.Code)
	assert.Equal(t, http.StatusForbidden, mutate(`{"sessionID":"s1","add":["connectionattention:all"]}`))
	// Trailing data would let the node read an add that this check skipped.
	assert.Equal(t, http.StatusBadRequest, mutate(`{"sessionID":"s1","add":["connectionattention:all"]} {}`))
	assert.Zero(t, reached.Load())
}

func TestMultiplexHandlerHandleStreamAllowsUnsupportedInitialTopics(t *testing.T) {
	t.Parallel()

	mux := NewMultiplexer(StreamConfig{HeartbeatInterval: time.Hour}, nil)
	t.Cleanup(mux.Shutdown)

	mux.RegisterFetcher(TopicTypeDAGRunLogs, func(_ context.Context, identifier string) (any, error) {
		return map[string]string{"id": identifier}, nil
	})

	handler := NewMultiplexHandler(mux, nil, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	req := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/events/stream?topic=chat%3Asession-1&topic=dagrunlogs%3Adag%2Frun-1",
		nil,
	).WithContext(ctx)
	recorder := httptest.NewRecorder()

	handler.HandleStream(recorder, req)

	assert.Equal(t, http.StatusOK, recorder.Code)

	body := recorder.Body.String()
	assert.NotContains(t, body, "unable to open SSE stream")

	control := parseControlEvent(t, body)
	assert.Equal(t, []string{"dagrunlogs:dag/run-1"}, control.Subscribed)
	require.Len(t, control.Errors, 1)
	assert.Equal(t, "chat:session-1", control.Errors[0].Topic)
	assert.Equal(t, "unsupported_topic", control.Errors[0].Code)
}

func TestMultiplexerWakeTopicTriggersImmediateRefetch(t *testing.T) {
	t.Parallel()

	mux := NewMultiplexer(StreamConfig{}, nil)
	t.Cleanup(mux.Shutdown)

	var fetches atomic.Int64
	mux.RegisterFetcher(TopicTypeDAG, func(_ context.Context, identifier string) (any, error) {
		return map[string]any{
			"id":    identifier,
			"count": fetches.Add(1),
		}, nil
	})

	recorder := httptest.NewRecorder()
	result, err := mux.createSession(context.Background(), recorder, []string{"dag:test.yaml"}, 0)
	require.NoError(t, err)
	require.NotNil(t, result.session)
	defer mux.removeSession(result.session)

	require.Eventually(t, func() bool {
		return fetches.Load() > 0
	}, time.Second, 10*time.Millisecond)

	before := fetches.Load()
	mux.WakeTopic("", TopicTypeDAG, "test.yaml")

	require.Eventually(t, func() bool {
		return fetches.Load() > before
	}, time.Second, 10*time.Millisecond)
}

func TestMultiplexerOnDemandTopicOnlyRefetchesOnWake(t *testing.T) {
	t.Parallel()

	mux := NewMultiplexer(StreamConfig{}, nil)
	mux.watcherBaseInterval = 20 * time.Millisecond
	mux.watcherMaxInterval = 20 * time.Millisecond
	t.Cleanup(mux.Shutdown)

	var fetches atomic.Int64
	mux.RegisterFetcher(TopicTypeDAGRun, func(_ context.Context, identifier string) (any, error) {
		return map[string]any{
			"id":    identifier,
			"count": fetches.Add(1),
		}, nil
	})
	mux.SetRefreshMode(TopicTypeDAGRun, TopicRefreshModeOnDemand)

	recorder := httptest.NewRecorder()
	result, err := mux.createSession(context.Background(), recorder, []string{"dagrun:test/run-1"}, 0)
	require.NoError(t, err)
	require.NotNil(t, result.session)
	defer mux.removeSession(result.session)

	topic := mux.topics["dagrun:test/run-1"]
	require.NotNil(t, topic)
	require.NoError(t, topic.sendSnapshot(context.Background(), result.session))
	assert.EqualValues(t, 1, fetches.Load())

	require.Never(t, func() bool {
		return fetches.Load() != 1
	}, 200*time.Millisecond, 20*time.Millisecond, "on-demand topic should not refetch without a wake")

	mux.WakeTopic("", TopicTypeDAGRun, "test/run-1")

	require.Eventually(t, func() bool {
		return fetches.Load() == 2
	}, time.Second, 10*time.Millisecond)
}

func TestMultiplexerWakeTopicFetchesWithDetachedSessionContext(t *testing.T) {
	t.Parallel()

	type ctxKey string
	const userKey ctxKey = "user"

	mux := NewMultiplexer(StreamConfig{}, nil)
	t.Cleanup(mux.Shutdown)

	mux.RegisterFetcher(TopicTypeDAGRuns, func(ctx context.Context, identifier string) (any, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		user, _ := ctx.Value(userKey).(string)
		if user == "" {
			return nil, errors.New("missing user in fetch context")
		}
		return map[string]string{
			"id":   identifier,
			"user": user,
		}, nil
	})
	mux.SetRefreshMode(TopicTypeDAGRuns, TopicRefreshModeOnDemand)

	topicKey := "dagruns:workspace=all"
	aliceCtx, cancelAlice := context.WithCancel(context.WithValue(context.Background(), userKey, "alice"))
	aliceResult, err := mux.createSession(aliceCtx, httptest.NewRecorder(), []string{topicKey}, 0)
	require.NoError(t, err)
	require.NotNil(t, aliceResult.session)
	defer mux.removeSession(aliceResult.session)
	cancelAlice()

	bobCtx, cancelBob := context.WithCancel(context.WithValue(context.Background(), userKey, "bob"))
	bobResult, err := mux.createSession(bobCtx, httptest.NewRecorder(), []string{topicKey}, 0)
	require.NoError(t, err)
	require.NotNil(t, bobResult.session)
	defer mux.removeSession(bobResult.session)
	cancelBob()

	mux.WakeTopic("", TopicTypeDAGRuns, "workspace=all")

	assertSessionPayloadUser := func(session *streamSession, expected string) bool {
		msg := session.popNext()
		if msg == nil {
			return false
		}
		var envelope struct {
			Payload struct {
				User string `json:"user"`
			} `json:"payload"`
		}
		require.NoError(t, json.Unmarshal(msg.data, &envelope))
		return envelope.Payload.User == expected
	}

	require.Eventually(t, func() bool {
		return assertSessionPayloadUser(aliceResult.session, "alice")
	}, time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool {
		return assertSessionPayloadUser(bobResult.session, "bob")
	}, time.Second, 10*time.Millisecond)
}

func TestMultiplexerPublishOnWakeEmitsMessageEvenWhenPayloadHashIsUnchanged(t *testing.T) {
	t.Parallel()

	mux := NewMultiplexer(StreamConfig{}, nil)
	t.Cleanup(mux.Shutdown)

	mux.RegisterFetcher(TopicTypeDAGRuns, func(_ context.Context, identifier string) (any, error) {
		return map[string]any{
			"id":      identifier,
			"dagRuns": []string{"same"},
		}, nil
	})
	mux.SetRefreshMode(TopicTypeDAGRuns, TopicRefreshModeOnDemand)
	mux.SetPublishOnWake(TopicTypeDAGRuns, true)

	recorder := httptest.NewRecorder()
	result, err := mux.createSession(context.Background(), recorder, []string{"dagruns:fromDate=1&toDate=2"}, 0)
	require.NoError(t, err)
	require.NotNil(t, result.session)
	defer mux.removeSession(result.session)

	topic := mux.topics["dagruns:fromDate=1&toDate=2"]
	require.NotNil(t, topic)

	require.NoError(t, topic.sendSnapshot(context.Background(), result.session))
	first := result.session.popNext()
	require.NotNil(t, first)

	mux.WakeTopic("", TopicTypeDAGRuns, "fromDate=1&toDate=2")

	require.Eventually(t, func() bool {
		return result.session.popNext() != nil
	}, time.Second, 10*time.Millisecond)
}

// A wake of every scope sends a topic's payload only when it changed, even
// for a topic that publishes on wake, which a wake of its scope sends
// unchanged.
func TestWakeTopicTypeInEveryScopePublishesChanges(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		mux := NewMultiplexer(StreamConfig{}, nil)
		t.Cleanup(mux.Shutdown)

		var revision atomic.Int32
		mux.RegisterFetcher(TopicTypeQueues, func(context.Context, string) (any, error) {
			return map[string]int32{"revision": revision.Load()}, nil
		})
		mux.SetRefreshMode(TopicTypeQueues, TopicRefreshModeOnDemand)
		mux.SetPublishOnWake(TopicTypeQueues, true)

		result, err := mux.createSession(context.Background(), httptest.NewRecorder(), []string{"queues:"}, 0)
		require.NoError(t, err)
		defer mux.removeSession(result.session)
		result.session.bootstrapTopics(t.Context(), 0, result.topics)
		require.NotNil(t, result.session.popNext())

		mux.WakeTopicTypeInEveryScope(TopicTypeQueues)
		synctest.Wait()
		assert.Nil(t, result.session.popNext(), "an unchanged payload is not sent")

		revision.Add(1)
		mux.WakeTopicTypeInEveryScope(TopicTypeQueues)
		synctest.Wait()
		assert.NotNil(t, result.session.popNext(), "a changed payload is sent")

		mux.WakeTopicType("", TopicTypeQueues)
		synctest.Wait()
		assert.NotNil(t, result.session.popNext(), "a wake of the scope sends the unchanged payload")
	})
}

func parseControlEvent(t *testing.T, body string) StreamControlEvent {
	t.Helper()

	for frame := range strings.SplitSeq(body, "\n\n") {
		if !strings.Contains(frame, "event: control\n") {
			continue
		}

		for line := range strings.SplitSeq(frame, "\n") {
			if !strings.HasPrefix(line, "data: ") {
				continue
			}

			var control StreamControlEvent
			require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &control))
			return control
		}
	}

	t.Fatalf("control event not found in stream body: %q", body)
	return StreamControlEvent{}
}

// A burst of wakes inside the minimum interval costs one immediate refetch and
// one deferred refetch, not one refetch per wake.
func TestMultiplexTopicMinIntervalMergesWakes(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		// Above the 1s adaptive floor, so the minimum interval decides the delay.
		const interval = 1200 * time.Millisecond

		mux := NewMultiplexer(StreamConfig{}, nil)
		t.Cleanup(mux.Shutdown)

		var fetches atomic.Int32
		mux.RegisterFetcher(TopicTypeDAGRuns, func(context.Context, string) (any, error) {
			return map[string]int32{"revision": fetches.Add(1)}, nil
		})
		mux.SetRefreshMode(TopicTypeDAGRuns, TopicRefreshModeOnDemand)
		mux.SetMinInterval(TopicTypeDAGRuns, interval)

		result, err := mux.createSession(context.Background(), httptest.NewRecorder(), []string{"dagruns:status=1"}, 0)
		require.NoError(t, err)
		defer mux.removeSession(result.session)
		result.session.bootstrapTopics(t.Context(), 0, result.topics)
		require.Equal(t, int32(1), fetches.Load())

		mux.WakeTopic("", TopicTypeDAGRuns, "status=1")
		synctest.Wait()
		require.Equal(t, int32(2), fetches.Load(), "the first wake refetches at once")

		for range 5 {
			mux.WakeTopic("", TopicTypeDAGRuns, "status=1")
			time.Sleep(10 * time.Millisecond)
		}
		assert.Equal(t, int32(2), fetches.Load(), "wakes inside the interval wait")

		time.Sleep(interval)
		synctest.Wait()
		require.Equal(t, int32(3), fetches.Load(), "the held-back wakes refetch within the interval")
		time.Sleep(interval)
		synctest.Wait()
		assert.Equal(t, int32(3), fetches.Load(), "the burst becomes one deferred refetch")
	})
}

// An on-demand topic with a maximum interval refetches without wakes, and a
// wake held back by the minimum interval does not wait for that refetch.
func TestMultiplexTopicMaxIntervalRefetchesWithoutWakes(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		// Above the 1s adaptive floor, so the minimum interval decides the delay.
		const minInterval = 1200 * time.Millisecond
		const maxInterval = 3 * time.Second

		mux := NewMultiplexer(StreamConfig{}, nil)
		t.Cleanup(mux.Shutdown)

		var fetches atomic.Int32
		mux.RegisterFetcher(TopicTypeDAGRuns, func(context.Context, string) (any, error) {
			return map[string]int32{"revision": fetches.Add(1)}, nil
		})
		mux.SetRefreshMode(TopicTypeDAGRuns, TopicRefreshModeOnDemand)
		mux.SetMinInterval(TopicTypeDAGRuns, minInterval)
		mux.SetMaxInterval(TopicTypeDAGRuns, maxInterval)

		result, err := mux.createSession(context.Background(), httptest.NewRecorder(), []string{"dagruns:status=1"}, 0)
		require.NoError(t, err)
		defer mux.removeSession(result.session)
		result.session.bootstrapTopics(t.Context(), 0, result.topics)
		require.Equal(t, int32(1), fetches.Load())

		mux.WakeTopic("", TopicTypeDAGRuns, "status=1")
		synctest.Wait()
		require.Equal(t, int32(2), fetches.Load(), "the first wake refetches at once")

		mux.WakeTopic("", TopicTypeDAGRuns, "status=1")
		time.Sleep(minInterval)
		synctest.Wait()
		require.Equal(t, int32(3), fetches.Load(), "the held-back wake refetches at the minimum interval")

		time.Sleep(maxInterval)
		synctest.Wait()
		require.Equal(t, int32(4), fetches.Load(), "the maximum interval refetches without a wake")
	})
}

// A topic refetches at its maximum interval only while its last payload is
// not settled; once settled, only a wake refetches it, and that fetch checks
// again.
func TestMultiplexTopicMaxIntervalStopsWhenSettled(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const maxInterval = 3 * time.Second

		mux := NewMultiplexer(StreamConfig{}, nil)
		t.Cleanup(mux.Shutdown)

		var fetches atomic.Int32
		var ended atomic.Bool
		mux.RegisterFetcher(TopicTypeDAGRun, func(context.Context, string) (any, error) {
			return map[string]any{"revision": fetches.Add(1), "ended": ended.Load()}, nil
		})
		mux.SetRefreshMode(TopicTypeDAGRun, TopicRefreshModeOnDemand)
		mux.SetMaxInterval(TopicTypeDAGRun, maxInterval)
		mux.SetSettledCheck(TopicTypeDAGRun, func(payload []byte) bool {
			var p struct {
				Ended bool `json:"ended"`
			}
			return json.Unmarshal(payload, &p) == nil && p.Ended
		})

		result, err := mux.createSession(context.Background(), httptest.NewRecorder(), []string{"dagrun:test/run-1"}, 0)
		require.NoError(t, err)
		defer mux.removeSession(result.session)
		result.session.bootstrapTopics(t.Context(), 0, result.topics)
		require.Equal(t, int32(1), fetches.Load())

		time.Sleep(maxInterval)
		synctest.Wait()
		require.Equal(t, int32(2), fetches.Load(), "a run in progress refetches at the maximum interval")

		ended.Store(true)
		time.Sleep(maxInterval)
		synctest.Wait()
		require.Equal(t, int32(3), fetches.Load(), "the refetch that sees the end")
		time.Sleep(3 * maxInterval)
		synctest.Wait()
		require.Equal(t, int32(3), fetches.Load(), "an ended run refetches no more without a wake")

		ended.Store(false)
		mux.WakeTopic("", TopicTypeDAGRun, "test/run-1")
		synctest.Wait()
		require.Equal(t, int32(4), fetches.Load(), "a wake refetches")
		time.Sleep(maxInterval)
		synctest.Wait()
		require.Equal(t, int32(5), fetches.Load(), "a run in progress again refetches at the maximum interval")
	})
}

// A topic whose fetch failed for one session stays unsettled, even when the
// other session's payload is settled, so the failed session still gets the
// final state at the next interval.
func TestMultiplexTopicStaysUnsettledAfterAFailedFetch(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		type ctxKey string
		const userKey ctxKey = "user"
		const maxInterval = 3 * time.Second

		mux := NewMultiplexer(StreamConfig{}, nil)
		t.Cleanup(mux.Shutdown)

		var fetches atomic.Int32
		var bobFails atomic.Bool
		mux.RegisterFetcher(TopicTypeDAGRun, func(ctx context.Context, _ string) (any, error) {
			fetches.Add(1)
			if ctx.Value(userKey) == "bob" && bobFails.Load() {
				return nil, errors.New("read failed")
			}
			return map[string]bool{"ended": true}, nil
		})
		mux.SetRefreshMode(TopicTypeDAGRun, TopicRefreshModeOnDemand)
		mux.SetMaxInterval(TopicTypeDAGRun, maxInterval)
		mux.SetSettledCheck(TopicTypeDAGRun, func(payload []byte) bool {
			var p struct {
				Ended bool `json:"ended"`
			}
			return json.Unmarshal(payload, &p) == nil && p.Ended
		})

		for _, user := range []string{"alice", "bob"} {
			ctx := context.WithValue(context.Background(), userKey, user)
			result, err := mux.createSession(ctx, httptest.NewRecorder(), []string{"dagrun:test/run-1"}, 0)
			require.NoError(t, err)
			t.Cleanup(func() { mux.removeSession(result.session) })
		}

		bobFails.Store(true)
		time.Sleep(maxInterval)
		synctest.Wait()
		require.Equal(t, int32(2), fetches.Load(), "one fetch for each session")

		bobFails.Store(false)
		time.Sleep(maxInterval)
		synctest.Wait()
		require.Equal(t, int32(4), fetches.Load(), "the failed fetch keeps the topic unsettled")

		time.Sleep(3 * maxInterval)
		synctest.Wait()
		require.Equal(t, int32(4), fetches.Load(), "settled once every session's fetch shows the end")
	})
}

// A run event wakes the topics of its run whether a client named the DAG by
// its name or by its file, with or without the YAML extension, and leaves
// the topics of other runs alone.
func TestMultiplexerWakeDAGRunMatchesNameOrFile(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		mux := NewMultiplexer(StreamConfig{}, nil)
		t.Cleanup(mux.Shutdown)

		var mu sync.Mutex
		fetches := map[string]int{}
		mux.RegisterFetcher(TopicTypeDAGRun, func(_ context.Context, identifier string) (any, error) {
			mu.Lock()
			defer mu.Unlock()
			fetches[identifier]++
			return map[string]int{identifier: fetches[identifier]}, nil
		})
		mux.SetRefreshMode(TopicTypeDAGRun, TopicRefreshModeOnDemand)

		topics := []string{
			"dagrun:report/run-1",
			"dagrun:report-file/run-1",
			"dagrun:report-file.yaml/run-1",
			"dagrun:report/run-2",
			"dagrun:other/run-1",
		}
		result, err := mux.createSession(context.Background(), httptest.NewRecorder(), topics, 0)
		require.NoError(t, err)
		defer mux.removeSession(result.session)
		result.session.bootstrapTopics(t.Context(), 0, result.topics)

		mux.WakeDAGRun("", "report", "report-file", "run-1")
		synctest.Wait()

		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, map[string]int{
			"report/run-1":           2,
			"report-file/run-1":      2,
			"report-file.yaml/run-1": 2,
			"report/run-2":           1,
			"other/run-1":            1,
		}, fetches)
	})
}

// Topic fetches run on a background goroutine, where an unrecovered panic
// would end the server process. A panicking fetch counts as a failed fetch,
// and the topic keeps refreshing.
func TestMultiplexTopicSurvivesFetchPanic(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		mux := NewMultiplexer(StreamConfig{}, nil)
		t.Cleanup(mux.Shutdown)

		var fetches atomic.Int32
		mux.RegisterFetcher(TopicTypeDAG, func(_ context.Context, identifier string) (any, error) {
			if fetches.Add(1) == 1 {
				panic("fetch failed")
			}
			return map[string]string{"id": identifier}, nil
		})

		result, err := mux.createSession(context.Background(), httptest.NewRecorder(), []string{"dag:test.yaml"}, 0)
		require.NoError(t, err)
		defer mux.removeSession(result.session)

		// The failed fetch backs off for about a second before the retry.
		require.Eventually(t, func() bool {
			return result.session.popNext() != nil
		}, 5*time.Second, 10*time.Millisecond)
		assert.Equal(t, int32(2), fetches.Load())
	})
}

// A stream proxied to a remote node ends once its caller's credentials no
// longer authenticate, as a local stream does, though the node serves it
// with a credential of its own.
func TestRemoteStreamEndsWithCaller(t *testing.T) {
	t.Parallel()

	remoteServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, ": open\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(remoteServer.Close)
	var revoked atomic.Bool
	mux := NewMultiplexer(StreamConfig{
		HeartbeatInterval: 20 * time.Millisecond,
		RecheckStream: func(context.Context) error {
			if revoked.Load() {
				return ErrUnauthenticated
			}
			return nil
		},
	}, nil)
	t.Cleanup(mux.Shutdown)
	handler := NewMultiplexHandler(mux, remotenode.NewResolver([]config.RemoteNode{
		{Name: "remote1", APIBaseURL: remoteServer.URL},
	}, nil), nil)
	server := httptest.NewServer(http.HandlerFunc(handler.HandleStream))
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/stream?remoteNode=remote1&topic=dag%3Aetl", nil)
	require.NoError(t, err)
	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	revoked.Store(true)
	_, err = io.ReadAll(resp.Body)
	require.NoError(t, err, "the proxied stream ends once the caller is gone")
}

// Heartbeats arrive as named SSE events with no id, and the initial control
// event advertises the multiplexer's epoch and heartbeat interval so browser
// clients can detect silently dropped streams.
func TestStreamSendsNamedHeartbeatAndControlMetadata(t *testing.T) {
	t.Parallel()

	mux := NewMultiplexer(StreamConfig{HeartbeatInterval: 20 * time.Millisecond}, nil)
	t.Cleanup(mux.Shutdown)

	handler := NewMultiplexHandler(mux, nil, nil)
	server := httptest.NewServer(http.HandlerFunc(handler.HandleStream))
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/stream", nil)
	require.NoError(t, err)
	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	reader := bufio.NewReader(resp.Body)
	controlFrame := readTestFrame(t, reader)
	require.Equal(t, "control", controlFrame.event)
	var control StreamControlEvent
	require.NoError(t, json.Unmarshal(controlFrame.data, &control))
	assert.NotEmpty(t, control.Epoch)
	assert.Equal(t, int64(20), control.HeartbeatIntervalMs)

	hbFrame := readTestFrame(t, reader)
	assert.Equal(t, EventTypeHeartbeat, hbFrame.event)
	assert.Zero(t, hbFrame.id, "heartbeats must not advance Last-Event-ID")
	assert.Equal(t, "{}", string(hbFrame.data))
}

// Reconnecting after a server restart can carry a lastEventId from the prior
// process while an active topic on the new server has a lower lastChangeEventID.
// A mismatched streamEpoch or an out-of-range lastEventId must still send fresh
// snapshots instead of skipping bootstrap.
func TestReconnectAfterServerRestartBootstrapsSnapshots(t *testing.T) {
	t.Parallel()

	mux := NewMultiplexer(StreamConfig{HeartbeatInterval: time.Hour}, nil)
	t.Cleanup(mux.Shutdown)
	mux.SetRefreshMode(TopicTypeDAG, TopicRefreshModeOnDemand)
	var revision atomic.Int32
	revision.Store(1)
	mux.RegisterFetcher(TopicTypeDAG, func(_ context.Context, id string) (any, error) {
		return map[string]any{"dag": id, "status": "succeeded", "rev": revision.Load()}, nil
	})

	handler := NewMultiplexHandler(mux, nil, nil)
	server := httptest.NewServer(http.HandlerFunc(handler.HandleStream))
	t.Cleanup(server.Close)

	open := func(query string) (StreamControlEvent, *bufio.Reader) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		t.Cleanup(cancel)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/stream?"+query, nil)
		require.NoError(t, err)
		resp, err := server.Client().Do(req)
		require.NoError(t, err)
		t.Cleanup(func() { _ = resp.Body.Close() })
		require.Equal(t, http.StatusOK, resp.StatusCode)
		reader := bufio.NewReader(resp.Body)
		frame := readTestFrame(t, reader)
		require.Equal(t, "control", frame.event)
		var control StreamControlEvent
		require.NoError(t, json.Unmarshal(frame.data, &control))
		return control, reader
	}

	// Tab 2 creates the topic on the restarted server, setting lastChangeEventID = 1.
	control, firstReader := open("topic=dag:demo")
	firstMsg := readTestMessage(t, firstReader)
	require.Equal(t, uint64(1), firstMsg.id)

	// Case 1: Client sends an older server's epoch even if lastEventId <= currentEventID.
	_, staleEpochReader := open("topic=dag:demo&lastEventId=1&streamEpoch=previous-boot")
	staleEpochMsg := readTestMessage(t, staleEpochReader)
	assert.Contains(t, string(staleEpochMsg.data), `"status":"succeeded"`)

	// Case 2: Epoch-less lastEventId (e.g. from an older client or pre-upgrade
	// stream) is rejected even when <= currentEventID so snapshots are not skipped.
	_, epochlessReader := open("topic=dag:demo&lastEventId=1")
	epochlessMsg := readTestMessage(t, epochlessReader)
	assert.Contains(t, string(epochlessMsg.data), `"status":"succeeded"`)

	// Case 3: Out-of-range lastEventId higher than this boot's counter is rejected.
	_, highIDReader := open("topic=dag:demo&lastEventId=99&streamEpoch=" + control.Epoch)
	highIDMsg := readTestMessage(t, highIDReader)
	assert.Contains(t, string(highIDMsg.data), `"status":"succeeded"`)

	// Case 4: Same epoch and valid lastEventId skips redundant bootstrap and
	// delivers only subsequent updates.
	_, sameEpochReader := open("topic=dag:demo&lastEventId=" + strconv.FormatUint(firstMsg.id, 10) + "&streamEpoch=" + control.Epoch)
	revision.Store(2)
	mux.WakeTopic("", TopicTypeDAG, "demo")
	nextMsg := readTestMessage(t, sameEpochReader)
	assert.Contains(t, string(nextMsg.data), `"rev":2`)
}

// Initial snapshot bootstrap that takes longer than multiple heartbeat
// intervals must keep emitting heartbeats so client liveness watchdogs do not
// disconnect before snapshots arrive.
func TestSlowBootstrapEmitsHeartbeatsBeforeSnapshots(t *testing.T) {
	t.Parallel()

	const heartbeat = 20 * time.Millisecond
	mux := NewMultiplexer(StreamConfig{HeartbeatInterval: heartbeat}, nil)
	t.Cleanup(mux.Shutdown)
	mux.SetRefreshMode(TopicTypeDAG, TopicRefreshModeOnDemand)

	started, release := make(chan struct{}), make(chan struct{})
	mux.RegisterFetcher(TopicTypeDAG, func(ctx context.Context, id string) (any, error) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return map[string]string{"dag": id, "state": "ready"}, nil
	})

	handler := NewMultiplexHandler(mux, nil, nil)
	server := httptest.NewServer(http.HandlerFunc(handler.HandleStream))
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/stream?topic=dag:slow", nil)
	require.NoError(t, err)
	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	reader := bufio.NewReader(resp.Body)
	controlFrame := readTestFrame(t, reader)
	require.Equal(t, "control", controlFrame.event)

	<-started
	// Expect at least 4 heartbeats (exceeding the 3x watchdog multiplier) while
	// bootstrap is still blocked, with no premature snapshot frames.
	for range 4 {
		frame := readTestFrame(t, reader)
		require.Equal(t, EventTypeHeartbeat, frame.event)
	}

	close(release)
	msg := readTestMessage(t, reader)
	assert.Contains(t, string(msg.data), `"state":"ready"`)
}

// A slow post-bootstrap authorization recheck must also keep emitting
// heartbeats while withholding snapshots until the recheck succeeds.
func TestSlowBootstrapRecheckEmitsHeartbeats(t *testing.T) {
	t.Parallel()

	const heartbeat = 20 * time.Millisecond
	recheckStarted, releaseRecheck := make(chan struct{}), make(chan struct{})
	mux := NewMultiplexer(StreamConfig{
		HeartbeatInterval: heartbeat,
		RecheckStream: func(ctx context.Context) error {
			select {
			case <-recheckStarted:
				return nil
			default:
				close(recheckStarted)
			}
			select {
			case <-releaseRecheck:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}, nil)
	t.Cleanup(mux.Shutdown)
	mux.SetRefreshMode(TopicTypeDAG, TopicRefreshModeOnDemand)
	mux.RegisterFetcher(TopicTypeDAG, func(ctx context.Context, id string) (any, error) {
		select {
		case <-time.After(2 * heartbeat):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return map[string]string{"dag": id, "state": "authorized"}, nil
	})

	handler := NewMultiplexHandler(mux, nil, nil)
	server := httptest.NewServer(http.HandlerFunc(handler.HandleStream))
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/stream?topic=dag:slow-recheck", nil)
	require.NoError(t, err)
	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	reader := bufio.NewReader(resp.Body)
	controlFrame := readTestFrame(t, reader)
	require.Equal(t, "control", controlFrame.event)

	// Drain any heartbeats emitted during bootstrap until recheck starts, then
	// verify heartbeats continue throughout the blocked recheck with zero
	// snapshots sent beforehand.
	<-recheckStarted
	heartbeatsDuringRecheck := 0
	for heartbeatsDuringRecheck < 4 {
		frame := readTestFrame(t, reader)
		require.Equal(t, EventTypeHeartbeat, frame.event, "snapshots must not flush while recheck is blocked")
		heartbeatsDuringRecheck++
	}

	close(releaseRecheck)
	msg := readTestMessage(t, reader)
	assert.Contains(t, string(msg.data), `"state":"authorized"`)
}

// A permanently stalled initial snapshot fetch or recheck closes the stream at
// BootstrapTimeout instead of keeping clients connected indefinitely via
// heartbeats.
func TestStalledBootstrapClosesStreamAtTimeout(t *testing.T) {
	t.Parallel()

	const (
		heartbeat = 20 * time.Millisecond
		timeout   = 75 * time.Millisecond
	)
	mux := NewMultiplexer(StreamConfig{
		HeartbeatInterval: heartbeat,
		BootstrapTimeout:  timeout,
	}, nil)
	t.Cleanup(mux.Shutdown)
	mux.SetRefreshMode(TopicTypeDAG, TopicRefreshModeOnDemand)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	mux.RegisterFetcher(TopicTypeDAG, func(ctx context.Context, _ string) (any, error) {
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return map[string]string{"state": "late"}, nil
	})

	handler := NewMultiplexHandler(mux, nil, nil)
	server := httptest.NewServer(http.HandlerFunc(handler.HandleStream))
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/stream?topic=dag:hung", nil)
	require.NoError(t, err)
	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	text := string(body)
	assert.Contains(t, text, "event: control\n")
	assert.Contains(t, text, "event: heartbeat\n")
	assert.NotContains(t, text, "event: message\n")
}

// Even when a polling topic's background fetch ignores cancellation and stays
// blocked, hitting BootstrapTimeout closes the HTTP response and releases the
// session slot promptly instead of waiting for topic retirement.
func TestStalledPollingBootstrapClosesStreamAtTimeout(t *testing.T) {
	t.Parallel()

	const (
		heartbeat = 20 * time.Millisecond
		timeout   = 75 * time.Millisecond
	)
	mux := NewMultiplexer(StreamConfig{
		HeartbeatInterval: heartbeat,
		BootstrapTimeout:  timeout,
	}, nil)
	t.Cleanup(mux.Shutdown)
	mux.SetRefreshMode(TopicTypeDAGRunLogs, TopicRefreshModePolling)

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	mux.RegisterFetcher(TopicTypeDAGRunLogs, func(_ context.Context, _ string) (any, error) {
		// Deliberately ignore ctx.Done() to model a synchronous file read
		// that cannot exit until the underlying I/O returns.
		<-release
		return map[string]string{"log": "late"}, nil
	})

	handler := NewMultiplexHandler(mux, nil, nil)
	server := httptest.NewServer(http.HandlerFunc(handler.HandleStream))
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/stream?topic=dagrunlogs:demo/r1", nil)
	require.NoError(t, err)
	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Contains(t, string(body), "event: control\n")
	assert.NotContains(t, string(body), "event: message\n")

	mux.mu.RLock()
	remainingSessions := len(mux.sessions)
	mux.mu.RUnlock()
	assert.Zero(t, remainingSessions, "session slot must be released before blocked poll returns")
}

// Topic errors cannot be dropped as stale snapshots are, so a stream whose
// errors outgrow its write buffer, as one that reads too slowly while its
// subscriptions keep failing, closes rather than grow without bound.
func TestTopicErrorsBeyondBufferCloseStream(t *testing.T) {
	t.Parallel()
	mux := NewMultiplexer(StreamConfig{WriteBufferSize: 1024}, nil)
	t.Cleanup(mux.Shutdown)
	result, err := mux.createSession(context.Background(), httptest.NewRecorder(), nil, 0)
	require.NoError(t, err)
	t.Cleanup(func() { mux.removeSession(result.session) })

	data := []byte(`{"topic":"dag:etl","code":"invalid_project","message":"project \"a\" not found"}`)
	result.session.enqueueTopicError(data)
	require.False(t, result.session.isClosed(), "an error within the buffer is kept")
	for range 1024 / len(data) {
		result.session.enqueueTopicError(data)
	}
	assert.True(t, result.session.isClosed())
}
