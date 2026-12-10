// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package filenotify

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A consumer may add and remove watches while events back up, and close the
// watcher without reading its errors. Like fsnotify on Windows, the fake
// backend serves Add, Remove, and Close only once it has delivered a whole
// batch of events, through a channel that holds fewer than the batch, and
// then an error.
func TestEventWatcherServesWatchesWhileEventsBackUp(t *testing.T) {
	t.Parallel()

	const batch = 500
	backend := newBatchBackend(batch)
	w := newFSNotifyWatcher(backend, backend.events, backend.errors)

	finished := make(chan error, 1)
	go func() {
		// The consumer adds a watch for each event, as a reader does for a
		// created directory, and never reads errors.
		for range batch {
			event := <-w.Events()
			if err := w.Add(event.Name); err != nil {
				finished <- err
				return
			}
			if err := w.Remove(event.Name); err != nil {
				finished <- err
				return
			}
		}
		finished <- w.Close()
	}()

	select {
	case err := <-finished:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the watcher stopped serving Add, Remove, or Close")
	}
	assert.Equal(t, 2*batch, backend.served)
	_, open := <-w.Events()
	assert.False(t, open, "Events closes with the watcher")
}

// A consumer that falls behind loses the events beyond the queue's bound,
// and gets one fsnotify.ErrEventOverflow for them, ahead of later errors.
func TestEventWatcherReportsDroppedEvents(t *testing.T) {
	t.Parallel()

	backend := newBatchBackend(maxQueuedEvents + 100)
	w := newFSNotifyWatcher(backend, backend.events, backend.errors)
	assert.ErrorIs(t, <-w.Errors(), fsnotify.ErrEventOverflow)
	// The backend sends its own error after its last event.
	assert.ErrorIs(t, <-w.Errors(), errBackend)
	for i := range maxQueuedEvents {
		require.Equal(t, fmt.Sprintf("dir-%d", i), (<-w.Events()).Name, "the queue keeps the earliest events")
	}
	require.NoError(t, w.Close())
	_, open := <-w.Events()
	assert.False(t, open, "the events beyond the bound are dropped")
}

// errBackend is the error the batch backend sends after its events.
var errBackend = errors.New("backend error")

// batchBackend sends a batch of events and an error from one goroutine, and
// serves requests only after that.
type batchBackend struct {
	events   chan fsnotify.Event
	errors   chan error
	requests chan batchRequest
	// served counts the Add and Remove calls served; only the backend's
	// goroutine writes it, before it ends.
	served int
}

type batchRequest struct {
	close bool
	reply chan error
}

func newBatchBackend(batch int) *batchBackend {
	b := &batchBackend{
		events:   make(chan fsnotify.Event, 50),
		errors:   make(chan error),
		requests: make(chan batchRequest),
	}
	go b.run(batch)
	return b
}

func (b *batchBackend) run(batch int) {
	for i := range batch {
		b.events <- fsnotify.Event{Name: fmt.Sprintf("dir-%d", i), Op: fsnotify.Create}
	}
	b.errors <- errBackend
	for req := range b.requests {
		if req.close {
			close(b.events)
			close(b.errors)
			req.reply <- nil
			return
		}
		b.served++
		req.reply <- nil
	}
}

func (b *batchBackend) call(closing bool) error {
	reply := make(chan error)
	b.requests <- batchRequest{close: closing, reply: reply}
	return <-reply
}

func (b *batchBackend) Add(string) error    { return b.call(false) }
func (b *batchBackend) Remove(string) error { return b.call(false) }
func (b *batchBackend) Close() error        { return b.call(true) }

// Events dropped while the error queue is full are still reported, ahead of
// the queued errors.
func TestEventWatcherReportsOverflowWithFullErrorQueue(t *testing.T) {
	t.Parallel()

	backend := &chanBackend{events: make(chan fsnotify.Event), errors: make(chan error)}
	w := newFSNotifyWatcher(backend, backend.events, backend.errors)
	t.Cleanup(func() { _ = w.Close() })
	for range maxQueuedErrors {
		backend.errors <- errBackend
	}
	backend.overflow()

	require.ErrorIs(t, <-w.Errors(), fsnotify.ErrEventOverflow)
	for range maxQueuedErrors {
		require.ErrorIs(t, <-w.Errors(), errBackend)
	}
}

// Events dropped after the consumer received an overflow raise another one
// once the queue drains, since the consumer may have refreshed before those
// drops.
func TestEventWatcherReportsEachOverflow(t *testing.T) {
	t.Parallel()

	backend := &chanBackend{events: make(chan fsnotify.Event), errors: make(chan error)}
	w := newFSNotifyWatcher(backend, backend.events, backend.errors)
	t.Cleanup(func() { _ = w.Close() })
	backend.overflow()
	require.ErrorIs(t, <-w.Errors(), fsnotify.ErrEventOverflow)

	// Reading one event frees one slot, so the second late event is dropped.
	<-w.Events()
	backend.events <- fsnotify.Event{Name: "late-1"}
	backend.events <- fsnotify.Event{Name: "late-2"}
	for range maxQueuedEvents {
		<-w.Events()
	}
	select {
	case err := <-w.Errors():
		assert.ErrorIs(t, err, fsnotify.ErrEventOverflow)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the events dropped after the first overflow were not reported")
	}
}

// chanBackend is a backend whose events and errors a test sends by hand.
type chanBackend struct {
	events chan fsnotify.Event
	errors chan error
}

// overflow sends one event more than the wrapper queues. Each send returns
// once the wrapper has taken the event, so the wrapper sees them in order.
func (b *chanBackend) overflow() {
	for i := range maxQueuedEvents + 1 {
		b.events <- fsnotify.Event{Name: fmt.Sprintf("dir-%d", i)}
	}
}

func (*chanBackend) Add(string) error    { return nil }
func (*chanBackend) Remove(string) error { return nil }

func (b *chanBackend) Close() error {
	close(b.events)
	close(b.errors)
	return nil
}

// An overflow the backend reports is not lost behind a full error queue.
func TestEventWatcherReportsBackendOverflowWithFullErrorQueue(t *testing.T) {
	t.Parallel()

	backend := &chanBackend{events: make(chan fsnotify.Event), errors: make(chan error)}
	w := newFSNotifyWatcher(backend, backend.events, backend.errors)
	t.Cleanup(func() { _ = w.Close() })
	for range maxQueuedErrors {
		backend.errors <- errBackend
	}
	backend.errors <- fsnotify.ErrEventOverflow

	require.ErrorIs(t, <-w.Errors(), fsnotify.ErrEventOverflow)
	for range maxQueuedErrors {
		require.ErrorIs(t, <-w.Errors(), errBackend)
	}
}
