// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"io"
	"strconv"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

const (
	// runListingMaxAge bounds how long the live run lists and activity reuse
	// what they read of the runs. It bounds the changes that no run event
	// reports, such as a run that another process removes.
	runListingMaxAge = 5 * time.Minute
	// runListingIdle is how long a listing that no refetch reuses is kept. A
	// live topic that someone views refetches at least every 30 seconds.
	runListingIdle = time.Minute
	// runListingLimit bounds the listings kept, one for each query of a live
	// run list or activity.
	runListingLimit = 16
	// runListingRunBytes bounds from above the bytes of a run as a run list
	// shows it with every field set, besides its text that varies from run to
	// run, such as its params and labels. An activity's run holds less.
	runListingRunBytes = 1024
	// runListingMaxBytes bounds the approximate bytes that the kept listings
	// hold in all. A listing over it is not kept.
	runListingMaxBytes = 1 << 20
	// runListingUnreportedOff is how long no listing is reused once a read
	// showed a change that no run event reported. It also ends what a normal
	// server meets, such as a run that another process removed.
	runListingUnreportedOff = time.Hour
	// runListingSettle is how long after a change of the runs no listing is
	// kept. A client of shared storage such as NFS caches file attributes and
	// directory listings, by default for up to 60 seconds, so a read soon
	// after a change may still see the runs as they were before it.
	runListingSettle = 90 * time.Second
)

// runListings keeps what the live run lists and activity read of the runs, as
// their responses show them, so that a refetch that no run change caused, such
// as a timed one, does not read the runs of every DAG again. A listing is kept
// only when its read began runListingSettle after the last change of the
// runs, and is reused while the run events are followed and none was read
// since. Each change of the runs, and the end of the following, releases every
// listing, and a timer, armed only while one is kept, releases each once it
// expires.
//
// A digest of each listing outlives it until the next change. A later read of
// the same query that differs from it shows a change that no run event
// reported, as from a process that writes the runs but records their events
// elsewhere or not at all, and that the server could not recognise before.
// Unless a run event follows within runListingSettle, as one that was only
// late, no listing is reused for runListingUnreportedOff.
type runListings struct {
	// reuse reports whether the run events that the API follows report the
	// changes that this server makes to its runs, so that listings may be
	// reused.
	reuse bool
	// runsWithoutEvents reports that a process writes the runs without run
	// events, so that no listing may be reused; nil reports none.
	runsWithoutEvents func() bool
	// logUnreported logs that no listing is reused for
	// runListingUnreportedOff; nil logs nothing.
	logUnreported func()
	// now is the clock; nil means time.Now.
	now func() time.Time
	// afterFunc calls f after d unless the returned stop is called first; nil
	// means time.AfterFunc.
	afterFunc func(d time.Duration, f func()) (stop func() bool)

	// mu guards the fields below.
	mu sync.Mutex
	// version counts the reads of the run events that held one, and the
	// changes of runs that this process makes without an event.
	version uint64
	// changedAt is when version last went up.
	changedAt time.Time
	// followedAt is when the run events were last read, or zero before the
	// first read and once they are no longer read.
	followedAt time.Time
	// closed reports that the API's context ended, so nothing is kept again.
	closed bool
	// unseenAt is when a read showed a change that no run event reported, or
	// zero. Nothing is reused or kept meanwhile.
	unseenAt time.Time
	// unreportedUntil is when listings may be reused again, once the run
	// events missed a change of the runs.
	unreportedUntil time.Time
	// entries holds the kept listings and digests by key, all read at version.
	entries map[string]*keptListing
	// bytes approximates the bytes that entries hold, keys included.
	bytes int
	// stopRelease stops the timer that releases the expired listings. It is
	// nil while no timer is armed, as always while no listing is kept.
	stopRelease func() bool
	// releases counts the timers armed, so that one that fires after it was
	// stopped does nothing.
	releases uint64
}

// keptListing is a listing that live topics share, so nothing modifies it
// once kept.
type keptListing struct {
	readAt time.Time
	usedAt time.Time
	// digest holds what in the listing reveals a change of the runs.
	digest uint64
	// listing is nil once released, or when it did not fit; bytes is then 0.
	listing any
	bytes   int
}

// expiresAt is when the listing may no longer be reused: runListingMaxAge
// after its read, or runListingIdle after its last use.
func (e *keptListing) expiresAt() time.Time {
	expires := e.readAt.Add(runListingMaxAge)
	if idle := e.usedAt.Add(runListingIdle); idle.Before(expires) {
		return idle
	}
	return expires
}

func (l *runListings) clock() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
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
	l.unseenAt = time.Time{}
	l.release()
}

// changed records a change of runs that no run event reports, such as a run
// that this process removed.
func (l *runListings) changed() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.bump(l.clock())
}

// close releases every listing and keeps none again.
func (l *runListings) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	l.release()
}

// bump records a change of the runs at now, after which no kept listing can
// be reused. A change that a read showed before may be the one recorded.
func (l *runListings) bump(now time.Time) {
	l.version++
	l.changedAt = now
	l.unseenAt = time.Time{}
	l.release()
}

// forget releases every kept listing and digest.
func (l *runListings) forget() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.release()
}

// release drops every kept listing and digest, and stops the timer.
func (l *runListings) release() {
	l.entries = nil
	l.bytes = 0
	if l.stopRelease != nil {
		l.stopRelease()
		l.stopRelease = nil
	}
}

// current returns the version of the runs, the time, and whether a listing
// read now may be kept and reused: the run events are followed, report every
// change of the runs as far as is known, and the last change settled.
func (l *runListings) current() (uint64, time.Time, bool) {
	l.mu.Lock()
	now := l.clock()
	following := l.followingAt(now)
	unreported := following && !l.unseenAt.IsZero() && now.Sub(l.unseenAt) >= runListingSettle
	if unreported {
		l.unreportedUntil = now.Add(runListingUnreportedOff)
		l.unseenAt = time.Time{}
	}
	reusable := following && !now.Before(l.unreportedUntil) && l.unseenAt.IsZero() && now.Sub(l.changedAt) >= runListingSettle
	version := l.version
	l.mu.Unlock()
	if unreported && l.logUnreported != nil {
		l.logUnreported()
	}
	return version, now, reusable
}

// followingAt reports whether the run events were read so lately at now that
// a change of a run is in the version, or reaches it with the next read.
func (l *runListings) followingAt(now time.Time) bool {
	return !l.followedAt.IsZero() && now.Sub(l.followedAt) < activityFollowGrace
}

// reused returns the listing kept for key at version, unless it expired.
func (l *runListings) reused(key string, version uint64, now time.Time) (any, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	kept, ok := l.entries[key]
	if !ok || kept.listing == nil || version != l.version || now.Before(kept.readAt) || !now.Before(kept.expiresAt()) {
		return nil, false
	}
	kept.usedAt = now
	return kept.listing, true
}

// keep keeps listing, of about bytes bytes and with digest, for key, unless
// the runs changed since its read began at version and readAt. A listing over
// runListingMaxBytes keeps only its digest. It releases the least recently
// used listings until the new one fits. A digest kept for key that differs
// shows a change that no run event reported.
func (l *runListings) keep(key string, version uint64, readAt time.Time, bytes int, digest uint64, listing any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock()
	if l.closed || now.Before(l.unreportedUntil) || !l.unseenAt.IsZero() || version != l.version || !l.followingAt(now) {
		return
	}
	if kept, ok := l.entries[key]; ok && kept.digest != digest {
		l.unseenAt = now
		l.release()
		return
	}
	if len(key)+bytes > runListingMaxBytes {
		listing, bytes = nil, 0
	}
	if len(key) > runListingMaxBytes {
		return
	}
	l.remove(key)
	for len(l.entries) > 0 && (len(l.entries) >= runListingLimit || l.bytes+len(key)+bytes > runListingMaxBytes) {
		l.remove(l.leastRecentlyUsed())
	}
	if l.entries == nil {
		l.entries = make(map[string]*keptListing)
	}
	l.entries[key] = &keptListing{readAt: readAt, usedAt: now, digest: digest, listing: listing, bytes: bytes}
	l.bytes += len(key) + bytes
	l.arm(now)
}

func (l *runListings) remove(key string) {
	if kept, ok := l.entries[key]; ok {
		l.bytes -= len(key) + kept.bytes
		delete(l.entries, key)
	}
}

func (l *runListings) leastRecentlyUsed() string {
	var oldest string
	var usedAt time.Time
	for key, kept := range l.entries {
		if oldest == "" || kept.usedAt.Before(usedAt) {
			oldest, usedAt = key, kept.usedAt
		}
	}
	return oldest
}

// arm arms the timer for the first listing to expire, unless one is armed or
// no listing is kept. An armed timer fires no later than a listing kept
// since, which expires at the earliest runListingIdle after it is kept.
func (l *runListings) arm(now time.Time) {
	if l.stopRelease != nil {
		return
	}
	var next time.Time
	for _, kept := range l.entries {
		if expires := kept.expiresAt(); kept.listing != nil && (next.IsZero() || expires.Before(next)) {
			next = expires
		}
	}
	if next.IsZero() {
		return
	}
	l.releases++
	armed := l.releases
	fire := func() { l.expire(armed) }
	if l.afterFunc != nil {
		l.stopRelease = l.afterFunc(next.Sub(now), fire)
	} else {
		l.stopRelease = time.AfterFunc(next.Sub(now), fire).Stop
	}
}

// expire releases the listings that expired, keeping their digests, and arms
// the timer for the next, when the timer armed as armed fires.
func (l *runListings) expire(armed uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if armed != l.releases || l.stopRelease == nil {
		return
	}
	l.stopRelease = nil
	now := l.clock()
	for _, kept := range l.entries {
		if kept.listing != nil && !now.Before(kept.expiresAt()) {
			l.bytes -= kept.bytes
			kept.listing, kept.bytes = nil, 0
		}
	}
	l.arm(now)
}

// reuseRunListing returns what read reads of the runs that options select
// for a topic of kind, as the response shows them. For a live topic, it
// reuses what read returned for the same kind and query while no run changed
// since that read began, once the change before it settled. measure returns
// the approximate bytes of a listing and the digest of what in it reveals a
// change of the runs. ctx is the context of the read. What it returns may be
// shared, so callers do not modify it.
func reuseRunListing[T any](ctx context.Context, a *API, live bool, kind string, options persis.DAGRunListOptions, read func() (T, error), measure func(T) (int, uint64)) (T, error) {
	l := &a.runListings
	if !live || !l.reuse {
		return read()
	}
	if l.runsWithoutEvents != nil && l.runsWithoutEvents() {
		l.forget()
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
	if kept, ok := l.reused(key, version, now); ok {
		if listing, ok := kept.(T); ok {
			return listing, nil
		}
	}
	listing, err := read()
	// A read that its context ended may have skipped runs without an error.
	if err == nil && ctx.Err() == nil {
		bytes, digest := measure(listing)
		l.keep(key, version, now, bytes, digest, listing)
	}
	return listing, err
}

// measureRunList returns the approximate bytes of a run list and its digest.
func measureRunList(response api.DAGRunsPageResponse) (int, uint64) {
	var digest uint64
	for _, run := range response.DagRuns {
		digest += runDigest("", run.Name, run.DagRunId, run.Status, digestTime(run.StartedAt), digestTime(run.FinishedAt))
	}
	return runListBytes(response.DagRuns), digest
}

// measureActivityListing returns the approximate bytes of an activity listing
// and its digest.
func measureActivityListing(listing activityListing) (int, uint64) {
	var digest uint64
	for part, runs := range map[string][]api.DAGRunActivityRun{
		"runs":      listing.runs,
		"attention": listing.attention,
		"active":    listing.active,
	} {
		for _, run := range runs {
			digest += runDigest(part, run.Name, run.DagRunId, run.Status,
				strconv.FormatInt(valueOf(run.StartedAt), 10), strconv.FormatInt(valueOf(run.FinishedAt), 10))
		}
	}
	return activityRunsBytes(listing.runs, listing.attention, listing.active), digest
}

// digestTime returns the instant of a run time in seconds, the precision of
// the day index, so that a run digests alike whether the store read it from
// the index or from its status file. A time that does not parse counts as
// none, as in the index.
func digestTime(value string) string {
	parsed, _ := stringutil.ParseTime(value)
	return strconv.FormatInt(parsed.Unix(), 10)
}

// runDigest returns a digest of what reveals a change of a run, the run as a
// part of a listing shows it. The digests of the runs of a listing add up to
// its digest, whatever their order.
func runDigest(part, name, id string, status api.Status, startedAt, finishedAt string) uint64 {
	h := fnv.New64a()
	for _, field := range []string{part, name, id, strconv.Itoa(int(status)), startedAt, finishedAt} {
		_, _ = io.WriteString(h, field)
		_, _ = h.Write([]byte{0})
	}
	return h.Sum64()
}

// runListBytes approximates the bytes that runs of a run list hold.
func runListBytes(runs []api.DAGRunSummary) int {
	bytes := 0
	for _, run := range runs {
		bytes += runListingRunBytes + len(valueOf(run.Params))
		// Tags is the same slice as Labels.
		for _, label := range valueOf(run.Labels) {
			bytes += len(label)
		}
		for _, condition := range valueOf(run.Conditions) {
			bytes += len(condition.Type) + len(condition.Reason) + len(condition.Message)
			for key, value := range valueOf(condition.WorkerSelector) {
				bytes += len(key) + len(value)
			}
		}
	}
	return bytes
}

// activityRunsBytes approximates the bytes that runs of an activity hold.
func activityRunsBytes(lists ...[]api.DAGRunActivityRun) int {
	bytes := 0
	for _, runs := range lists {
		for _, run := range runs {
			bytes += runListingRunBytes + len(valueOf(run.Error)) + len(valueOf(run.FailedStep)) +
				len(valueOf(run.WaitingStep)) + len(valueOf(run.Queue))
		}
	}
	return bytes
}
