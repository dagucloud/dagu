// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/persis"
	lru "github.com/hashicorp/golang-lru/v2"
)

const (
	// runListingMaxAge bounds how long the live run lists and activity reuse
	// what they read of the runs. It bounds the changes that no run event
	// reports, such as a run that another process removes.
	runListingMaxAge = 5 * time.Minute
	// runListingLimit bounds the listings kept, one for each query of a live
	// run list or activity.
	runListingLimit = 16
	// runListingSettle is how long after a change of the runs no listing is
	// kept. A client of shared storage such as NFS caches file attributes and
	// directory listings, by default for up to 60 seconds, so a read soon
	// after a change may still see the runs as they were before it.
	runListingSettle = 90 * time.Second
)

// runListings keeps what the live run lists and activity read of the runs,
// so that a refetch that no run change caused, such as a timed one, does not
// read the runs of every DAG again. A listing is kept only when its read began
// runListingSettle after the last change of the runs, and is reused while the
// run events are followed and none was read since, for at most
// runListingMaxAge.
type runListings struct {
	// reuse reports whether the run events that the API follows report the
	// changes that this server makes to its runs, so that listings may be
	// reused.
	reuse   bool
	once    sync.Once
	entries *lru.Cache[string, keptListing]
	// mu guards version, changedAt and followedAt.
	mu sync.Mutex
	// version counts the reads of the run events that held one, and the
	// changes of runs that this process makes without an event.
	version uint64
	// changedAt is when version last went up.
	changedAt time.Time
	// followedAt is when the run events were last read, or zero before the
	// first read and once they are no longer read.
	followedAt time.Time
	// now is the clock; nil means time.Now.
	now func() time.Time
}

type keptListing struct {
	version uint64
	readAt  time.Time
	listing any
}

func (l *runListings) clock() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}

func (l *runListings) store() *lru.Cache[string, keptListing] {
	l.once.Do(func() {
		l.entries, _ = lru.New[string, keptListing](runListingLimit)
	})
	return l.entries
}

// eventsRead records a read of the run events; runEvents reports whether it
// held any. The first read after a time without reads may come after events
// that no read saw, and after reads of the runs that were not kept.
func (l *runListings) eventsRead(runEvents bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock()
	if runEvents || !l.followingAt(now) {
		l.bump(now)
	}
	l.followedAt = now
}

// unfollow records that the run events are no longer read.
func (l *runListings) unfollow() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.followedAt = time.Time{}
}

// changed records a change of runs that no run event reports, such as a run
// that this process removed.
func (l *runListings) changed() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.bump(l.clock())
}

// bump records a change of the runs at now.
func (l *runListings) bump(now time.Time) {
	l.version++
	l.changedAt = now
}

// current returns the version of the runs, the time, and whether a listing
// read now may be kept and reused: the run events are followed, and the last
// change of the runs settled.
func (l *runListings) current() (uint64, time.Time, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock()
	return l.version, now, l.followingAt(now) && now.Sub(l.changedAt) >= runListingSettle
}

// followingAt reports whether the run events were read so lately at now that
// a change of a run is in the version, or reaches it with the next read.
func (l *runListings) followingAt(now time.Time) bool {
	return !l.followedAt.IsZero() && now.Sub(l.followedAt) < activityFollowGrace
}

// reuseRunListing returns what read reads of the runs that options select
// for a topic of kind. For a live topic, it reuses what read returned for the
// same kind and query while no run changed since that read began, once the
// change before it settled.
func reuseRunListing[T any](ctx context.Context, a *API, live bool, kind string, options persis.DAGRunListOptions, read func() (T, error)) (T, error) {
	l := &a.runListings
	if !live || !l.reuse {
		return read()
	}
	version, now, reusable := l.current()
	// The query as the store runs it now, so that a list of today reads
	// again once the day turns.
	query, err := json.Marshal(a.dagRunRepository.StatusQuery(options))
	if !reusable || err != nil {
		return read()
	}
	key := kind + "\x00" + string(query)
	if kept, ok := l.store().Get(key); ok && kept.version == version {
		if age := now.Sub(kept.readAt); age >= 0 && age < runListingMaxAge {
			if listing, ok := kept.listing.(T); ok {
				return listing, nil
			}
		}
	}
	listing, err := read()
	// A read that its context ended may have skipped runs without an error.
	if err == nil && ctx.Err() == nil {
		l.store().Add(key, keptListing{version: version, readAt: now, listing: listing})
	}
	return listing, err
}
