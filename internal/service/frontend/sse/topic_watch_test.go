// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sse

import (
	"context"
	"errors"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newCountingMux returns a multiplexer whose run topics count their
// fetches.
func newCountingMux(mode TopicRefreshMode) (*Multiplexer, *atomic.Int32) {
	mux := NewMultiplexer(StreamConfig{}, nil)
	var fetches atomic.Int32
	mux.RegisterFetcher(TopicTypeDAGRun, func(context.Context, string) (any, error) {
		return map[string]int32{"fetch": fetches.Add(1)}, nil
	})
	mux.SetRefreshMode(TopicTypeDAGRun, mode)
	return mux, &fetches
}

func refetched(w *TopicWatch) bool {
	select {
	case <-w.Refetched():
		return true
	default:
		return false
	}
}

// A watch learns of each wake of its topic, without fetching anything
// itself. Wakes it has not taken yet merge into one.
func TestTopicWatchFollowsWakes(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		mux, fetches := newCountingMux(TopicRefreshModeOnDemand)
		defer mux.Shutdown()
		w, err := mux.WatchTopic("", "dagrun:etl/run-1")
		require.NoError(t, err)
		defer w.Close()

		synctest.Wait()
		assert.False(t, refetched(w), "an on-demand topic waits for a wake")

		mux.WakeDAGRun("", "etl", "", "run-2")
		synctest.Wait()
		assert.False(t, refetched(w), "a wake of another run")

		mux.WakeDAGRun("", "etl", "", "run-1")
		synctest.Wait()
		mux.WakeDAGRun("", "etl", "", "run-1")
		synctest.Wait()
		assert.True(t, refetched(w))
		assert.False(t, refetched(w), "wakes not taken merge")
		assert.Zero(t, fetches.Load(), "a watch fetches nothing")
	})
}

// A topic that a watch and a stream share runs one refetch loop, whichever
// came first.
func TestTopicWatchSharesTopicWithStream(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		mux, fetches := newCountingMux(TopicRefreshModePolling)
		defer mux.Shutdown()
		w, err := mux.WatchTopic("", "dagrun:etl/run-1")
		require.NoError(t, err)
		defer w.Close()
		result, err := mux.createSession(context.Background(), httptest.NewRecorder(), []string{"dagrun:etl/run-1"}, 0)
		require.NoError(t, err)
		defer mux.removeSession(result.session)

		synctest.Wait()
		before := fetches.Load()
		time.Sleep(3 * defaultBaseInterval)
		synctest.Wait()
		assert.Equal(t, before+3, fetches.Load(), "one refetch per polling interval")
		assert.True(t, refetched(w))
	})
}

// A topic that a failed fetch for a stream held back keeps its refetch
// interval once only a watch holds it.
func TestTopicWatchOutlivesFailedStream(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		mux := NewMultiplexer(StreamConfig{}, nil)
		defer mux.Shutdown()
		mux.RegisterFetcher(TopicTypeDAGRun, func(context.Context, string) (any, error) {
			return nil, errors.New("unreadable")
		})
		mux.SetRefreshMode(TopicTypeDAGRun, TopicRefreshModePolling)
		w, err := mux.WatchTopic("", "dagrun:etl/run-1")
		require.NoError(t, err)
		defer w.Close()
		result, err := mux.createSession(context.Background(), httptest.NewRecorder(), []string{"dagrun:etl/run-1"}, 0)
		require.NoError(t, err)
		synctest.Wait()
		mux.removeSession(result.session)

		const intervals = 10
		window := time.After(intervals * defaultBaseInterval)
		refetches := 0
	count:
		for refetches <= intervals {
			select {
			case <-w.Refetched():
				refetches++
			case <-window:
				break count
			}
		}
		assert.LessOrEqual(t, refetches, intervals, "at most one refetch per interval")
	})
}

// A watch holds its topic as a subscription does: the watch of the topic's
// namespace runs while the watch is open, and the topic retires once it
// closes.
func TestTopicWatchHoldsTopic(t *testing.T) {
	t.Parallel()
	watches := newScopeWatches()
	mux, _ := newNamespaceMux(t, StreamConfig{WatchScope: watches.watch})

	w, err := mux.WatchTopic("id-a", "dag:etl")
	require.NoError(t, err)
	active, _, _ := watches.state("id-a")
	assert.Equal(t, 1, active)

	w.Close()
	active, _, _ = watches.state("id-a")
	assert.Equal(t, 0, active)
	mux.mu.RLock()
	assert.Empty(t, mux.topics)
	mux.mu.RUnlock()
}

// Ending a namespace ends its watches with the reason, and the namespace's
// watch stays stopped.
func TestTopicWatchEndsWithNamespace(t *testing.T) {
	t.Parallel()
	watches := newScopeWatches()
	mux, _ := newNamespaceMux(t, StreamConfig{WatchScope: watches.watch})
	w, err := mux.WatchTopic("id-a", "dag:etl")
	require.NoError(t, err)
	defer w.Close()

	watches.mu.Lock()
	end := watches.ends["id-a"]
	watches.mu.Unlock()
	end(errors.New(`namespace "a" not found`))

	<-w.Done()
	require.EqualError(t, w.Err(), `namespace "a" not found`)
	active, starts, _ := watches.state("id-a")
	assert.Equal(t, 0, active)
	assert.Equal(t, 1, starts)
}

// A shutdown ends the open watches and refuses new ones.
func TestTopicWatchEndsOnShutdown(t *testing.T) {
	t.Parallel()
	mux, _ := newCountingMux(TopicRefreshModeOnDemand)
	w, err := mux.WatchTopic("", "dagrun:etl/run-1")
	require.NoError(t, err)
	defer w.Close()

	mux.Shutdown()
	<-w.Done()
	require.ErrorIs(t, w.Err(), errStopped)
	_, err = mux.WatchTopic("", "dagrun:etl/run-1")
	require.ErrorIs(t, err, errStopped)
}
