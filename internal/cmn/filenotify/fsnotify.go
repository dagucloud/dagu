// Package filenotify is adapted from https://github.com/moby/moby/tree/master/pkg/filenotify, Apache-2.0 License.
// Hopefully this can be replaced with an external package sometime in the future, see https://github.com/fsnotify/fsnotify/issues/9
package filenotify

import (
	"errors"
	"sync"

	"github.com/fsnotify/fsnotify"
)

// Bounds of the queues between fsnotify and the consumer. Events beyond
// maxQueuedEvents are dropped and reported as fsnotify.ErrEventOverflow, as
// fsnotify reports its own overflow; errors beyond maxQueuedErrors are
// dropped.
const (
	maxQueuedEvents = 4096
	maxQueuedErrors = 64
)

// fsNotifyWatcher wraps the fsnotify package to satisfy the FileNotifier
// interface. It reads fsnotify's events and errors as they come and queues
// them for the consumer, so Add, Remove, and Close never wait on a consumer.
// On Windows, fsnotify serves Add and Remove only once it has delivered the
// events it holds, so a consumer that adds or removes a watch while events
// back up would otherwise wait forever.
type fsNotifyWatcher struct {
	watcher watchBackend
	events  chan fsnotify.Event
	errors  chan error
	// closing ends delivery to the consumer; done closes once the backend
	// has closed its channels and the queues are dropped.
	closing   chan struct{}
	closeOnce sync.Once
	done      chan struct{}
}

// watchBackend is the part of an fsnotify watcher that the wrapper calls.
type watchBackend interface {
	Add(name string) error
	Remove(name string) error
	Close() error
}

var _ FileWatcher = (*fsNotifyWatcher)(nil)

// newFSNotifyWatcher wraps backend, whose events and errors arrive on
// events and errs until Close closes both.
func newFSNotifyWatcher(backend watchBackend, events <-chan fsnotify.Event, errs <-chan error) *fsNotifyWatcher {
	w := &fsNotifyWatcher{
		watcher: backend,
		events:  make(chan fsnotify.Event),
		errors:  make(chan error),
		closing: make(chan struct{}),
		done:    make(chan struct{}),
	}
	go w.pump(events, errs)
	return w
}

// Events returns the channel of the watcher's events. It closes once the
// watcher is closed.
func (w *fsNotifyWatcher) Events() <-chan fsnotify.Event {
	return w.events
}

// Errors returns the channel of the watcher's errors. It closes once the
// watcher is closed.
func (w *fsNotifyWatcher) Errors() <-chan error {
	return w.errors
}

// Add starts watching name.
func (w *fsNotifyWatcher) Add(name string) error {
	return w.watcher.Add(name)
}

// Remove stops watching name.
func (w *fsNotifyWatcher) Remove(name string) error {
	return w.watcher.Remove(name)
}

// Close stops the watcher and drops the events and errors not yet read.
func (w *fsNotifyWatcher) Close() error {
	w.closeOnce.Do(func() { close(w.closing) })
	if err := w.watcher.Close(); err != nil {
		return err
	}
	<-w.done
	return nil
}

// pump moves events and errors from the backend to the consumer through
// bounded queues. After Close begins it only drains the backend, which may
// still be sending, until the backend closes its channels.
func (w *fsNotifyWatcher) pump(events <-chan fsnotify.Event, errs <-chan error) {
	defer close(w.done)
	defer close(w.errors)
	defer close(w.events)
	var (
		eventQueue []fsnotify.Event
		errorQueue []error
		closing    = w.closing
		// overflowed reports events dropped since the consumer last
		// received fsnotify.ErrEventOverflow. The overflow goes out ahead of
		// queued errors and needs no room in the error queue.
		overflowed bool
		// reported reports that the consumer received an overflow since the
		// event queue was last empty. A later overflow then waits for the
		// queue to drain, so a consumer that keeps falling behind gets one
		// per drain rather than one per event it reads.
		reported bool
	)
	for events != nil || errs != nil {
		var (
			sendEvent    chan<- fsnotify.Event
			nextEvent    fsnotify.Event
			sendError    chan<- error
			nextError    error
			sendOverflow = overflowed && !reported
		)
		if closing != nil && len(eventQueue) > 0 {
			sendEvent, nextEvent = w.events, eventQueue[0]
		}
		if closing != nil {
			switch {
			case sendOverflow:
				sendError, nextError = w.errors, fsnotify.ErrEventOverflow
			case len(errorQueue) > 0:
				sendError, nextError = w.errors, errorQueue[0]
			}
		}
		select {
		case event, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			switch {
			case closing == nil:
			case len(eventQueue) < maxQueuedEvents:
				eventQueue = append(eventQueue, event)
			default:
				overflowed = true
			}
		case err, ok := <-errs:
			if !ok {
				errs = nil
				continue
			}
			switch {
			case closing == nil:
			case errors.Is(err, fsnotify.ErrEventOverflow):
				// Events the backend dropped are reported as those the
				// queue drops are, so the report never waits behind a full
				// error queue.
				overflowed = true
			default:
				errorQueue = enqueueError(errorQueue, err)
			}
		case sendEvent <- nextEvent:
			eventQueue = dequeue(eventQueue)
			reported = reported && len(eventQueue) > 0
		case sendError <- nextError:
			if sendOverflow {
				overflowed, reported = false, len(eventQueue) > 0
			} else {
				errorQueue = dequeue(errorQueue)
			}
		case <-closing:
			closing, eventQueue, errorQueue = nil, nil, nil
		}
	}
}

// enqueueError appends err to queue unless the queue is full.
func enqueueError(queue []error, err error) []error {
	if len(queue) >= maxQueuedErrors {
		return queue
	}
	return append(queue, err)
}

// dequeue drops the head of queue, clearing its slot so the dropped value
// is not kept reachable, and releases the backing array once the queue is
// empty.
func dequeue[T any](queue []T) []T {
	var zero T
	queue[0] = zero
	if len(queue) == 1 {
		return nil
	}
	return queue[1:]
}
