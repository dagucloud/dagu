// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sse

import (
	"errors"
	"sync"
)

// errStopped ends the topic watches that a shutdown of the multiplexer
// finds open, and refuses new ones.
var errStopped = errors.New("live updates stopped: the server is shutting down")

// TopicWatch tells an in-process reader each time its topic refetches, so
// that the reader reads the topic's resource again only when it may have
// changed. It holds the topic as a stream's subscription does: the topic
// keeps its wakes, its refetch intervals, and the watch of its scope, but
// fetches nothing for the watch.
type TopicWatch struct {
	topic *multiplexTopic
	// refetched holds one signal for the refetches the reader has not
	// taken yet.
	refetched chan struct{}
	ended     chan struct{}
	endOnce   sync.Once
	err       error
}

// WatchTopic opens a watch of topic, named as a stream subscribes to it,
// among the topics of scope. The empty scope holds the default namespace's
// topics. The caller closes the watch once done with it.
func (m *Multiplexer) WatchTopic(scope, topic string) (*TopicWatch, error) {
	parsed, err := ParseTopic(topic)
	if err != nil {
		return nil, err
	}
	w := &TopicWatch{
		refetched: make(chan struct{}, 1),
		ended:     make(chan struct{}),
	}

	m.mu.Lock()
	if m.ctx.Err() != nil {
		m.mu.Unlock()
		return nil, errStopped
	}
	// A topic retires under mu, so the topic found here takes the watch.
	t, created, err := m.getOrCreateTopicLocked(scope, parsed)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	w.topic = t
	t.addWatch(w)
	m.mu.Unlock()

	if created {
		m.syncScope(scope)
	}
	return w, nil
}

// Refetched returns a channel that receives after the topic refetches.
// Refetches that the reader has not taken yet merge into one receive.
func (w *TopicWatch) Refetched() <-chan struct{} {
	return w.refetched
}

// Done returns a channel that is closed when the topic ends before the
// watch closes, as when its namespace becomes unavailable or the server shuts
// down. Err then tells why.
func (w *TopicWatch) Done() <-chan struct{} {
	return w.ended
}

// Err returns why the topic ended once Done is closed, and nil before.
func (w *TopicWatch) Err() error {
	select {
	case <-w.ended:
		return w.err
	default:
		return nil
	}
}

// Close ends the watch. A topic that no stream or watch holds any longer
// retires.
func (w *TopicWatch) Close() {
	w.topic.removeWatch(w)
	w.topic.mux.retireTopicIfUnused(w.topic)
}

func (w *TopicWatch) signal() {
	select {
	case w.refetched <- struct{}{}:
	default:
	}
}

func (w *TopicWatch) end(err error) {
	w.endOnce.Do(func() {
		w.err = err
		close(w.ended)
	})
}

// addWatch makes w a holder of t. The caller holds the multiplexer's mu.
func (t *multiplexTopic) addWatch(w *TopicWatch) {
	t.clientsMu.Lock()
	defer t.clientsMu.Unlock()
	t.watches[w] = struct{}{}
	t.startLocked()
}

func (t *multiplexTopic) removeWatch(w *TopicWatch) {
	t.clientsMu.Lock()
	defer t.clientsMu.Unlock()
	delete(t.watches, w)
}

// endWatches ends the watches of t with err and reports whether it had
// any.
func (t *multiplexTopic) endWatches(err error) bool {
	t.clientsMu.Lock()
	watches := t.watches
	t.watches = make(map[*TopicWatch]struct{})
	t.clientsMu.Unlock()
	for w := range watches {
		w.end(err)
	}
	return len(watches) > 0
}
