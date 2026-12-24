// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sse

import (
	"context"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

const defaultDAGRunInvalidationPollInterval = time.Second

// serviceWakeWindow is the shortest time between two wakes of the DAG list
// that the runs of service DAGs cause. See specs/100-service-run-history.md.
const serviceWakeWindow = 10 * time.Second

// wakeLimiter lets one wake pass in each window. A wake inside the window
// stays pending and fires at the end of the window, so that the last change
// shows. Later wakes while one is pending add nothing.
type wakeLimiter struct {
	mu     sync.Mutex
	window time.Duration
	now    func() time.Time
	after  func(d time.Duration, f func()) (stop func() bool)
	last   time.Time
	// pending stops the wake that waits for the end of the window, or is nil
	// when none waits.
	pending func() bool
}

func newWakeLimiter(window time.Duration) *wakeLimiter {
	return &wakeLimiter{
		window: window,
		now:    time.Now,
		after: func(d time.Duration, f func()) func() bool {
			return time.AfterFunc(d, f).Stop
		},
	}
}

// wake calls fire now, or at the end of the window when the last call is less
// than one window old.
func (l *wakeLimiter) wake(fire func()) {
	l.mu.Lock()
	if l.pending != nil {
		l.mu.Unlock()
		return
	}
	now := l.now()
	if wait := l.last.Add(l.window).Sub(now); wait > 0 {
		l.pending = l.after(wait, func() {
			l.mu.Lock()
			if l.pending == nil {
				l.mu.Unlock()
				return
			}
			l.pending = nil
			l.last = l.now()
			l.mu.Unlock()
			fire()
		})
		l.mu.Unlock()
		return
	}
	l.last = now
	l.mu.Unlock()
	fire()
}

// stop cancels the pending wake.
func (l *wakeLimiter) stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pending != nil {
		l.pending()
		l.pending = nil
	}
}

// runWakes wakes the topics of one scope that run events reach.
type runWakes struct {
	mux   *Multiplexer
	scope string
	// serviceWakes limits the wakes that the runs of the scope's service
	// DAGs cause.
	serviceWakes *wakeLimiter
}

// runTopicTypes are the topics that run events wake.
var runTopicTypes = []TopicType{
	TopicTypeDAGRun,
	TopicTypeSubDAGRun,
	TopicTypeBackfill,
	TopicTypeQueues,
	TopicTypeQueueItems,
	TopicTypeDAGsList,
	TopicTypeServiceDAGs,
	TopicTypeDAG,
	TopicTypeDAGHistory,
	TopicTypeDAGRuns,
	TopicTypeDAGRunActivity,
	TopicTypeDAGRunChanges,
	TopicTypeDAGRunNotices,
}

// wakeAll wakes every topic of the scope that run events wake.
func (w runWakes) wakeAll() {
	for _, topicType := range runTopicTypes {
		w.mux.WakeTopicType(w.scope, topicType)
	}
}

// defaultRunWakes wakes the topics of the default scope.
func defaultRunWakes(mux *Multiplexer) runWakes {
	return runWakes{mux: mux, serviceWakes: mux.serviceWakes}
}

// wakeOrLimit calls fire at once, or through the limiter of the scope when
// the event is of a service DAG.
func (w runWakes) wakeOrLimit(service bool, fire func()) {
	if service {
		w.serviceWakes.wake(fire)
		return
	}
	fire()
}

// ServiceDAGNames returns the names of the DAGs that set a restart policy,
// or false when they are not known without building a DAG listing. It is
// called for each batch of events, so it must not wait on such a build.
type ServiceDAGNames func() ([]string, bool)

// DAGRunsChanged is told, once the cursor of the DAG-run events starts and
// after each read of them, the snapshots of the root runs whose state changed
// in them, in event order, possibly none, and whether the read held any run
// event, such as an update that keeps the state of a run. It hears of a
// change before the topics that show the run wake.
type DAGRunsChanged func(changes []*eventstore.DAGRunStatusSnapshot, runEvents bool)

// StartDAGRunEventInvalidation wakes the topics of scope that show the runs
// of new DAG-run events in service. The empty scope holds the default
// namespace's topics. serviceDAGs tells which events concern a service DAG;
// when it is nil or does not know them, every event counts as one that may.
// changed, when set, is told no changes once the cursor starts, and the DAGs
// whose runs changed after each read.
// connectionsChanged, when set, is told of connection events before the
// connection attention topic wakes.
func StartDAGRunEventInvalidation(
	ctx context.Context,
	scope string,
	service *eventstore.Service,
	mux *Multiplexer,
	serviceDAGs ServiceDAGNames,
	changed DAGRunsChanged,
	connectionsChanged func(),
	logger *slog.Logger,
	pollInterval time.Duration,
) {
	if ctx == nil || service == nil || mux == nil {
		return
	}
	if logger == nil {
		logger = slog.Default()
	}
	if pollInterval <= 0 {
		pollInterval = defaultDAGRunInvalidationPollInterval
	}

	wakes := defaultRunWakes(mux)
	if scope != "" {
		wakes = runWakes{mux: mux, scope: scope, serviceWakes: newWakeLimiter(serviceWakeWindow)}
	}
	// The cursor starts in the background, so slow storage holds up neither
	// startup nor the topics of other scopes, and a stalled read no
	// shutdown.
	go func() {
		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		if scope != "" {
			defer wakes.serviceWakes.stop()
		}

		var (
			cursor       eventstore.DAGRunCursor
			bootstrapped bool
		)

		for {
			if !bootstrapped {
				head, err := service.NotificationHeadCursor(ctx)
				if err != nil {
					logger.Warn("Failed to bootstrap DAG-run event invalidation cursor", slog.String("error", err.Error()))
				} else {
					cursor = head
					bootstrapped = true
					// changed learns at once that the events are followed
					// from the cursor, so its change feed starts there
					// rather than at the first read.
					if changed != nil {
						changed(nil, false)
					}
					// A connection event before the cursor was never read,
					// so counts read before it are read again.
					if connectionsChanged != nil {
						connectionsChanged()
						mux.WakeTopicType(scope, TopicTypeConnectionAttention)
					}
					// A topic that read its snapshot before the cursor
					// started may have missed an event, so each reads again.
					wakes.wakeAll()
				}
			}

			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}

			if !bootstrapped {
				continue
			}

			// One pass reads the run events and the connection events.
			events, nextCursor, err := service.ReadNotificationEvents(ctx, cursor)
			if err != nil {
				logger.Warn("Failed to read DAG-run events for SSE invalidation", slog.String("error", err.Error()))
				continue
			}
			cursor = nextCursor
			events = wakeForConnectionEvents(wakes, events, connectionsChanged)
			handleDAGRunEvents(wakes, events, serviceDAGs, changed)
		}
	}()
}

// wakeForConnectionEvents tells changed of the connection events in events,
// then wakes the connection attention topic, and returns the other events.
func wakeForConnectionEvents(w runWakes, events []*eventstore.Event, changed func()) []*eventstore.Event {
	runEvents := events[:0]
	woken := false
	for _, event := range events {
		if event == nil || event.Kind != eventstore.KindConnection {
			runEvents = append(runEvents, event)
			continue
		}
		if !woken {
			if changed != nil {
				changed()
			}
			w.mux.WakeTopicTypeInEveryScope(TopicTypeConnectionAttention)
			woken = true
		}
	}
	return runEvents
}

// handleDAGRunEvents tells changed the root runs whose state the events
// change, then wakes the topics that show the runs. changed hears first, so
// that a topic it serves reads the changed runs when it wakes.
func handleDAGRunEvents(w runWakes, events []*eventstore.Event, serviceDAGs ServiceDAGNames, changed DAGRunsChanged) {
	changes := changedRootRuns(events)
	if changed != nil {
		changed(changes, len(events) > 0)
	}
	if len(changes) > 0 {
		w.mux.WakeTopicType(w.scope, TopicTypeDAGRunChanges)
		w.mux.WakeTopicType(w.scope, TopicTypeDAGRunNotices)
	}
	if len(events) == 0 {
		return
	}
	wakeTopicsForDAGRunEvents(w, events, readServiceDAGs(serviceDAGs))
}

// changedRootRuns returns the snapshots of the root runs whose state the
// events change, in event order. A sub-DAG run is not a run of a DAG list, so
// its events are left out, and an update that keeps the state of a run changes
// no list.
func changedRootRuns(events []*eventstore.Event) []*eventstore.DAGRunStatusSnapshot {
	var changes []*eventstore.DAGRunStatusSnapshot
	for _, event := range events {
		if event == nil {
			continue
		}
		snapshot, err := eventstore.DAGRunSnapshotFromEvent(event)
		if err != nil || snapshot == nil || snapshot.Name == "" {
			continue
		}
		if root := snapshot.Root; root.DAGRunID != "" && root.DAGRunID != snapshot.DAGRunID {
			continue
		}
		if len(affectedDAGRunListStatuses(event.Type, snapshot.Status)) == 0 {
			continue
		}
		changes = append(changes, snapshot)
	}
	return changes
}

// readServiceDAGs returns the set of service DAG names, or nil when they are
// not known.
func readServiceDAGs(read ServiceDAGNames) map[string]struct{} {
	if read == nil {
		return nil
	}
	names, ok := read()
	if !ok {
		return nil
	}
	set := make(map[string]struct{}, len(names))
	for _, name := range names {
		set[name] = struct{}{}
	}
	return set
}

// wakeTopicsForDAGRunEvents wakes the topics that show the runs of events.
// serviceDAGs holds the names of the service DAGs; nil means they are unknown.
func wakeTopicsForDAGRunEvents(w runWakes, events []*eventstore.Event, serviceDAGs map[string]struct{}) {
	if w.mux == nil {
		return
	}

	affected := listWakeStatuses{
		all:                   make(map[ir.Status]struct{}),
		withoutServiceDAGRuns: make(map[ir.Status]struct{}),
	}
	for _, event := range events {
		statuses, serviceDAGRun := wakeTopicsForDAGRunEvent(w, event, serviceDAGs)
		for _, status := range statuses {
			affected.all[status] = struct{}{}
			if !serviceDAGRun {
				affected.withoutServiceDAGRuns[status] = struct{}{}
			}
		}
	}

	wakeDAGRunListTopics(w, affected)
}

// listWakeStatuses holds the statuses that a batch of events changed. A run
// of a service DAG changes a list only when the list shows service DAG runs,
// so those events count in all but not in withoutServiceDAGRuns.
type listWakeStatuses struct {
	all                   map[ir.Status]struct{}
	withoutServiceDAGRuns map[ir.Status]struct{}
}

// wakeTopicsForDAGRunEvent wakes the topics that show the run of an event. It
// returns the statuses that the event changed in lists, and whether the run
// belongs to a service DAG. A sub-run belongs to the DAG of its root run.
func wakeTopicsForDAGRunEvent(w runWakes, event *eventstore.Event, serviceDAGs map[string]struct{}) ([]ir.Status, bool) {
	if event == nil {
		return nil, false
	}

	snapshot, err := eventstore.DAGRunSnapshotFromEvent(event)
	if err != nil || snapshot == nil {
		return nil, false
	}
	dagName := snapshot.Root.Name
	if dagName == "" {
		dagName = snapshot.Name
	}
	_, serviceDAGRun := serviceDAGs[dagName]

	mux, scope := w.mux, w.scope
	mux.WakeDAGRun(scope, snapshot.Name, snapshot.DAGFile, snapshot.DAGRunID)

	root := snapshot.Root
	if root.Name != "" && root.DAGRunID != "" && (root.Name != snapshot.Name || root.DAGRunID != snapshot.DAGRunID) {
		mux.WakeDAGRun(scope, root.Name, "", root.DAGRunID)
		mux.WakeTopic(scope, TopicTypeSubDAGRun, root.Name+"/"+root.DAGRunID+"/"+snapshot.DAGRunID)
		if snapshot.Parent.Name != "" && snapshot.Parent.DAGRunID != "" {
			mux.WakeTopic(scope, TopicTypeSubDAGRun, root.Name+"/"+root.DAGRunID+"/"+snapshot.Parent.DAGRunID)
		}
	}

	if snapshot.BackfillID != "" {
		mux.WakeTopic(scope, TopicTypeBackfill, snapshot.BackfillID)
	}

	// The current set of service DAGs wins over the flag of the event, which
	// the DAG of the run had when it started. The flag of a sub-DAG run tells
	// about the sub-DAG, not the DAG of its root run, so it is not read.
	service := serviceDAGRun
	if serviceDAGs == nil && (root.DAGRunID == "" || root.DAGRunID == snapshot.DAGRunID) {
		service = eventstore.IsServiceDAGEvent(event)
	}
	mux.WakeTopicType(scope, TopicTypeQueues)
	w.wakeOrLimit(service, func() { mux.WakeTopicType(scope, TopicTypeDAGsList) })
	if serviceDAGs == nil || serviceDAGRun {
		mux.WakeTopicType(scope, TopicTypeServiceDAGs)
	}

	if snapshot.ProcGroup != "" {
		mux.WakeTopic(scope, TopicTypeQueueItems, snapshot.ProcGroup)
	}

	affectedStatuses := affectedDAGRunListStatuses(event.Type, snapshot.Status)
	if snapshot.DAGFile != "" {
		mux.wakeDAGFileTopics(scope, TopicTypeDAG, snapshot.DAGFile)
		mux.wakeDAGFileTopics(scope, TopicTypeDAGHistory, snapshot.DAGFile)
		return affectedStatuses, serviceDAGRun
	}

	mux.WakeTopicType(scope, TopicTypeDAG)
	mux.WakeTopicType(scope, TopicTypeDAGHistory)
	return affectedStatuses, serviceDAGRun
}

func affectedDAGRunListStatuses(eventType eventstore.EventType, current ir.Status) []ir.Status {
	switch eventType {
	case eventstore.TypeDAGRunQueued:
		return []ir.Status{
			ir.NotStarted, ir.Queued, ir.Waiting,
			ir.Succeeded, ir.PartiallySucceeded, ir.Failed, ir.Aborted, ir.Rejected,
		}
	case eventstore.TypeDAGRunRunning:
		return []ir.Status{ir.NotStarted, ir.Queued, ir.Running, ir.Waiting}
	case eventstore.TypeDAGRunWaiting:
		return []ir.Status{ir.Running, ir.Waiting}
	case eventstore.TypeDAGRunSucceeded, eventstore.TypeDAGRunPartiallySucceeded:
		return []ir.Status{ir.Running, ir.Waiting, current}
	case eventstore.TypeDAGRunFailed:
		return []ir.Status{ir.NotStarted, ir.Queued, ir.Running, ir.Waiting, current}
	case eventstore.TypeDAGRunAborted:
		return []ir.Status{ir.NotStarted, ir.Queued, ir.Running, ir.Waiting, ir.Failed, current}
	case eventstore.TypeDAGRunRejected:
		return []ir.Status{ir.Waiting, current}
	case eventstore.TypeDAGRunUpdated, eventstore.TypeLLMUsageRecorded,
		eventstore.TypeConnectionNeedsAttention, eventstore.TypeConnectionRestored:
		return nil
	default:
		return nil
	}
}

func wakeDAGRunListTopics(w runWakes, affected listWakeStatuses) {
	if len(affected.all) == 0 {
		return
	}

	mux := w.mux
	mux.mu.RLock()
	topics := make([]*multiplexTopic, 0, len(mux.topics))
	for _, topic := range mux.topics {
		if topic == nil || topic.scope != w.scope {
			continue
		}
		if topic.topicType == TopicTypeDAGRunActivity && dagRunActivityTopicMatches(topic.identifier, affected) ||
			topic.topicType == TopicTypeDAGRuns && dagRunListTopicMatchesStatuses(topic.identifier, affected) {
			topics = append(topics, topic)
		}
	}
	mux.mu.RUnlock()

	batch := persis.NewDAGRunListReadBatch()
	for _, topic := range topics {
		topic.requestPoll(batch)
	}
}

// dagRunActivityTopicMatches reports whether the changes reach an activity
// topic. Activity has no status filter, so any change does, except changes
// that only concern service DAG runs when the topic leaves them out.
func dagRunActivityTopicMatches(identifier string, affected listWakeStatuses) bool {
	values, err := url.ParseQuery(identifier)
	if err != nil || !excludesServiceDAGRuns(values) {
		return true
	}
	return len(affected.withoutServiceDAGRuns) > 0
}

// excludesServiceDAGRuns reports whether a topic query leaves out the runs of
// the service DAGs.
func excludesServiceDAGRuns(values url.Values) bool {
	exclude, err := strconv.ParseBool(values.Get("excludeServiceDAGRuns"))
	return err == nil && exclude
}

func dagRunListTopicMatchesStatuses(identifier string, affected listWakeStatuses) bool {
	values, err := url.ParseQuery(identifier)
	if err != nil {
		return true
	}
	affectedStatuses := affected.all
	if excludesServiceDAGRuns(values) {
		affectedStatuses = affected.withoutServiceDAGRuns
	}
	if len(affectedStatuses) == 0 {
		return false
	}
	rawStatuses, hasStatusFilter := values["status"]
	if !hasStatusFilter {
		return true
	}

	hasValue := false
	for _, rawStatus := range rawStatuses {
		for part := range strings.SplitSeq(rawStatus, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			hasValue = true
			value, err := strconv.Atoi(part)
			if err != nil {
				return true
			}
			status := ir.Status(value)
			if status < ir.NotStarted || status > ir.Rejected {
				return true
			}
			if _, ok := affectedStatuses[status]; ok {
				return true
			}
		}
	}
	return !hasValue
}
