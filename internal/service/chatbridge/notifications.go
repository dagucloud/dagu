// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package chatbridge

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

const (
	DefaultUrgentNotificationWindow  = 15 * time.Second
	DefaultSuccessNotificationWindow = 2 * time.Minute
	maxNotificationGroups            = 12
	maxNotificationDetailRunes       = 160
)

// NotificationClass controls batching policy.
type NotificationClass int

const (
	NotificationClassUnknown NotificationClass = iota
	NotificationClassInformational
	NotificationClassSuccessDigest
	NotificationClassUrgent
)

// NotificationEvent is a status snapshot buffered for delivery: a DAG
// run's status, or a connection's status change.
type NotificationEvent struct {
	Key    string
	Type   eventstore.EventType
	Status *ir.DAGRunStatus
	// Connection is set, in place of Status, for a connection event, whose
	// Key is its event ID.
	Connection *eventstore.ConnectionChange
	DAGFile    string
	ObservedAt time.Time
}

// Prefixes keep the run keys of connection events apart from those of DAG
// runs, and those of apps apart from those of connections.
const (
	connectionRunKeyPrefix = "connection:"
	appRunKeyPrefix        = "oauth-app:"
)

// deliverable reports whether e has a key and something to report.
func (e NotificationEvent) deliverable() bool {
	return e.Key != "" && (e.Status != nil || e.Connection != nil)
}

// runKey identifies the events that replace one another while pending: the
// statuses of one DAG-run attempt, or of one connection or app. A later
// status replaces an undelivered earlier one, so a channel never gets an
// old status after a new one.
func (e NotificationEvent) runKey() string {
	switch c := e.Connection; {
	case c == nil:
		return NotificationRunKey(e.Status)
	case c.AppID != "":
		return appRunKeyPrefix + c.AppID
	case len(c.Connections) == 1:
		return connectionRunKeyPrefix + c.Connections[0].Key()
	default:
		return connectionRunKeyPrefix + e.Key
	}
}

// DAGRouteKey returns the DAG-scoped configuration key, falling back to the runtime name.
func (e NotificationEvent) DAGRouteKey() string {
	if e.DAGFile != "" {
		return e.DAGFile
	}
	if e.Status != nil {
		return e.Status.Name
	}
	return ""
}

// NotificationBatch is a flushed batch of buffered notification events.
type NotificationBatch struct {
	Class       NotificationClass
	Events      []NotificationEvent
	WindowStart time.Time
	WindowEnd   time.Time
}

// NotificationPendingBatch is a pending batch drained during monitor shutdown.
type NotificationPendingBatch struct {
	Destination string
	Batch       NotificationBatch
}

type notificationBucket struct {
	id          uint64
	destination string
	class       NotificationClass
	windowStart time.Time
	events      map[string]NotificationEvent
	timer       *time.Timer
}

// NotificationBatcher buffers DAG run notifications per destination and flush window.
type NotificationBatcher struct {
	mu            sync.Mutex
	urgentWindow  time.Duration
	successWindow time.Duration
	nextBucketID  uint64
	stopped       bool
	buckets       map[string]*notificationBucket
	runIndex      map[string]string
	ready         []NotificationPendingBatch
	readyCh       chan struct{}
}

// NewNotificationBatcher creates a new notification batcher.
func NewNotificationBatcher(urgentWindow, successWindow time.Duration) *NotificationBatcher {
	if urgentWindow <= 0 {
		urgentWindow = DefaultUrgentNotificationWindow
	}
	if successWindow <= 0 {
		successWindow = DefaultSuccessNotificationWindow
	}
	return &NotificationBatcher{
		urgentWindow:  urgentWindow,
		successWindow: successWindow,
		buckets:       make(map[string]*notificationBucket),
		runIndex:      make(map[string]string),
		readyCh:       make(chan struct{}, 1),
	}
}

// Stop prevents future flushes and stops all pending timers.
func (b *NotificationBatcher) Stop() {
	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		return
	}
	b.stopped = true
	timers := make([]*time.Timer, 0, len(b.buckets))
	for _, bucket := range b.buckets {
		if bucket.timer != nil {
			timers = append(timers, bucket.timer)
		}
	}
	b.buckets = make(map[string]*notificationBucket)
	b.runIndex = make(map[string]string)
	b.ready = nil
	b.mu.Unlock()

	for _, timer := range timers {
		timer.Stop()
	}
}

// DrainAndStop prevents future flushes, stops all pending timers, and returns
// the currently buffered batches for synchronous shutdown delivery.
func (b *NotificationBatcher) DrainAndStop() []NotificationPendingBatch {
	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		return nil
	}

	b.stopped = true
	now := time.Now()
	timers := make([]*time.Timer, 0, len(b.buckets))
	drained := make([]NotificationPendingBatch, 0, len(b.ready)+len(b.buckets))
	drained = append(drained, append([]NotificationPendingBatch(nil), b.ready...)...)
	for _, bucket := range b.buckets {
		if bucket.timer != nil {
			timers = append(timers, bucket.timer)
		}
		batch := notificationBatchFromBucket(bucket, now)
		if len(batch.Events) == 0 {
			continue
		}
		drained = append(drained, NotificationPendingBatch{
			Destination: bucket.destination,
			Batch:       batch,
		})
	}
	b.buckets = make(map[string]*notificationBucket)
	b.runIndex = make(map[string]string)
	b.ready = nil
	b.mu.Unlock()

	for _, timer := range timers {
		timer.Stop()
	}

	sort.Slice(drained, func(i, j int) bool {
		if drained[i].Batch.Class != drained[j].Batch.Class {
			return drained[i].Batch.Class == NotificationClassUrgent
		}
		if !drained[i].Batch.WindowStart.Equal(drained[j].Batch.WindowStart) {
			return drained[i].Batch.WindowStart.Before(drained[j].Batch.WindowStart)
		}
		return drained[i].Destination < drained[j].Destination
	})

	return drained
}

// Enqueue adds a status snapshot into the appropriate destination/window bucket.
func (b *NotificationBatcher) Enqueue(destination string, event NotificationEvent) bool {
	if destination == "" || !event.deliverable() {
		return false
	}
	if shouldSuppressNotificationEvent(event) {
		return false
	}

	eventType := event.Type
	var status ir.Status
	if event.Status != nil {
		status = event.Status.Status
	}
	if eventType == "" {
		var ok bool
		eventType, ok = eventstore.PersistedDAGRunEventTypeForStatus(status)
		if !ok {
			return false
		}
	}

	class, ok := NotificationClassForEvent(eventType, status)
	if !ok {
		return false
	}

	observedAt := event.ObservedAt
	if observedAt.IsZero() {
		observedAt = time.Now().UTC()
	}
	snapshot := cloneNotificationEvent(event)
	snapshot.Type = eventType
	snapshot.ObservedAt = observedAt
	runKey := snapshot.runKey()
	destRunKey := notificationDestinationRunKey(destination, runKey)

	b.mu.Lock()
	defer b.mu.Unlock()

	if b.stopped {
		return false
	}

	// Polling can requeue durable pending events before ready batches are sent.
	for _, pending := range b.ready {
		if pending.Destination != destination {
			continue
		}
		for _, existing := range pending.Batch.Events {
			if existing.Key == snapshot.Key && existing.runKey() == runKey {
				return true
			}
		}
	}

	if existingBucketKey, ok := b.runIndex[destRunKey]; ok {
		if existingBucket := b.buckets[existingBucketKey]; existingBucket != nil {
			if existingEvent, exists := existingBucket.events[runKey]; exists {
				if existingEvent.Key == snapshot.Key {
					return true
				}
				delete(existingBucket.events, runKey)
				delete(b.runIndex, destRunKey)
				if len(existingBucket.events) == 0 {
					if existingBucket.timer != nil {
						existingBucket.timer.Stop()
					}
					delete(b.buckets, existingBucketKey)
				}
			}
		}
	}
	b.removeReadyRunLocked(destination, runKey)

	bucketKey := notificationBucketKey(destination, class)
	bucket, ok := b.buckets[bucketKey]
	if !ok {
		b.nextBucketID++
		bucket = &notificationBucket{
			id:          b.nextBucketID,
			destination: destination,
			class:       class,
			windowStart: observedAt,
			events:      make(map[string]NotificationEvent),
		}
		b.buckets[bucketKey] = bucket
		window := b.windowForClass(class)
		bucketID := bucket.id
		bucket.timer = time.AfterFunc(window, func() {
			b.readyBucket(bucketKey, bucketID)
		})
	}

	bucket.events[runKey] = snapshot
	b.runIndex[destRunKey] = bucketKey
	return true
}

func (b *NotificationBatcher) removeReadyRunLocked(destination, runKey string) {
	if len(b.ready) == 0 {
		return
	}

	filteredReady := b.ready[:0]
	for _, pending := range b.ready {
		if pending.Destination != destination {
			filteredReady = append(filteredReady, pending)
			continue
		}

		filteredEvents := pending.Batch.Events[:0]
		for _, event := range pending.Batch.Events {
			if event.runKey() == runKey {
				continue
			}
			filteredEvents = append(filteredEvents, event)
		}
		pending.Batch.Events = filteredEvents
		if len(pending.Batch.Events) > 0 {
			filteredReady = append(filteredReady, pending)
		}
	}
	b.ready = filteredReady
}

// ReadyC is signaled when one or more batches are ready for delivery.
func (b *NotificationBatcher) ReadyC() <-chan struct{} {
	return b.readyCh
}

// TakeReady returns all batches currently ready for delivery.
func (b *NotificationBatcher) TakeReady() []NotificationPendingBatch {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.ready) == 0 {
		return nil
	}
	ready := append([]NotificationPendingBatch(nil), b.ready...)
	b.ready = nil
	return ready
}

// DiscardDestinations removes buffered and ready batches for destinations that
// are no longer configured.
func (b *NotificationBatcher) DiscardDestinations(destinations []string) {
	if len(destinations) == 0 {
		return
	}

	blocked := make(map[string]struct{}, len(destinations))
	for _, destination := range destinations {
		if destination == "" {
			continue
		}
		blocked[destination] = struct{}{}
	}
	if len(blocked) == 0 {
		return
	}

	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		return
	}

	timers := make([]*time.Timer, 0)
	for bucketKey, bucket := range b.buckets {
		if bucket == nil {
			continue
		}
		if _, ok := blocked[bucket.destination]; !ok {
			continue
		}
		if bucket.timer != nil {
			timers = append(timers, bucket.timer)
		}
		delete(b.buckets, bucketKey)
		for runKey := range bucket.events {
			delete(b.runIndex, notificationDestinationRunKey(bucket.destination, runKey))
		}
	}

	if len(b.ready) > 0 {
		filtered := make([]NotificationPendingBatch, 0, len(b.ready))
		for _, pending := range b.ready {
			if _, ok := blocked[pending.Destination]; ok {
				continue
			}
			filtered = append(filtered, pending)
		}
		b.ready = filtered
	}
	b.mu.Unlock()

	for _, timer := range timers {
		timer.Stop()
	}
}

func (b *NotificationBatcher) discardEvents(destination string, keys map[string]struct{}) {
	if destination == "" || len(keys) == 0 {
		return
	}

	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		return
	}

	var timers []*time.Timer
	for bucketKey, bucket := range b.buckets {
		if bucket == nil || bucket.destination != destination {
			continue
		}
		for runKey, event := range bucket.events {
			if _, ok := keys[event.Key]; !ok {
				continue
			}
			delete(bucket.events, runKey)
			delete(b.runIndex, notificationDestinationRunKey(destination, runKey))
		}
		if len(bucket.events) == 0 {
			if bucket.timer != nil {
				timers = append(timers, bucket.timer)
			}
			delete(b.buckets, bucketKey)
		}
	}

	filteredReady := b.ready[:0]
	for _, pending := range b.ready {
		if pending.Destination != destination {
			filteredReady = append(filteredReady, pending)
			continue
		}
		filteredEvents := pending.Batch.Events[:0]
		for _, event := range pending.Batch.Events {
			if _, ok := keys[event.Key]; ok {
				continue
			}
			filteredEvents = append(filteredEvents, event)
		}
		pending.Batch.Events = filteredEvents
		if len(filteredEvents) > 0 {
			filteredReady = append(filteredReady, pending)
		}
	}
	b.ready = filteredReady
	b.mu.Unlock()

	for _, timer := range timers {
		timer.Stop()
	}
}

// flushBucketsLocked synchronously moves buffered buckets of the given class
// to the ready queue, stopping any pending timers. It is safe to call when the
// batcher has not been stopped.
func (b *NotificationBatcher) flushBucketsLocked(class NotificationClass) {
	b.mu.Lock()
	type bucketRef struct {
		key string
		id  uint64
	}
	refs := make([]bucketRef, 0)
	for key, bucket := range b.buckets {
		if bucket != nil && bucket.class == class {
			if bucket.timer != nil {
				bucket.timer.Stop()
			}
			refs = append(refs, bucketRef{key: key, id: bucket.id})
		}
	}
	b.mu.Unlock()

	for _, ref := range refs {
		b.readyBucket(ref.key, ref.id)
	}
}

func (b *NotificationBatcher) readyBucket(bucketKey string, bucketID uint64) {
	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		return
	}

	bucket := b.buckets[bucketKey]
	if bucket == nil || bucket.id != bucketID {
		b.mu.Unlock()
		return
	}

	delete(b.buckets, bucketKey)
	for runKey := range bucket.events {
		delete(b.runIndex, notificationDestinationRunKey(bucket.destination, runKey))
	}
	batch := notificationBatchFromBucket(bucket, time.Now())
	if len(batch.Events) > 0 {
		b.ready = append(b.ready, NotificationPendingBatch{
			Destination: bucket.destination,
			Batch:       batch,
		})
		select {
		case b.readyCh <- struct{}{}:
		default:
		}
	}
	b.mu.Unlock()
}

func (b *NotificationBatcher) windowForClass(class NotificationClass) time.Duration {
	if class == NotificationClassUrgent {
		return b.urgentWindow
	}
	return b.successWindow
}

// NotificationClassForEvent maps a DAG-run lifecycle event to its notification class.
func NotificationClassForEvent(eventType eventstore.EventType, status ir.Status) (NotificationClass, bool) {
	switch eventType {
	case eventstore.TypeDAGRunFailed, eventstore.TypeDAGRunWaiting:
		return NotificationClassUrgent, true
	case eventstore.TypeDAGRunSucceeded, eventstore.TypeDAGRunPartiallySucceeded:
		return NotificationClassSuccessDigest, true
	case eventstore.TypeDAGRunQueued, eventstore.TypeDAGRunRunning:
		return NotificationClassInformational, true
	case eventstore.TypeDAGRunAborted, eventstore.TypeDAGRunRejected,
		eventstore.TypeConnectionNeedsAttention, eventstore.TypeConnectionRestored:
		return NotificationClassUrgent, true
	case eventstore.TypeDAGRunUpdated, eventstore.TypeLLMUsageRecorded:
		return NotificationClassUnknown, false
	default:
		switch status { //nolint:exhaustive // legacy direct notifications may only pass status
		case ir.Failed, ir.Waiting:
			return NotificationClassUrgent, true
		case ir.Succeeded, ir.PartiallySucceeded:
			return NotificationClassSuccessDigest, true
		default:
			return NotificationClassUnknown, false
		}
	}
}

func shouldSuppressNotificationEvent(event NotificationEvent) bool {
	return dagrun.CanCancelFailedAutoRetryPendingRun(event.Status)
}

// NotificationSeenKey is used by monitors to suppress repeated polling of the same status.
func NotificationSeenKey(status *ir.DAGRunStatus) string {
	if status == nil {
		return ""
	}
	if status.Status == ir.Waiting {
		return eventstore.DAGRunWaitingEventID(status)
	}
	return NotificationRunKey(status) + ":" + status.Status.String()
}

func legacyNotificationSeenKey(status *ir.DAGRunStatus) string {
	if status == nil {
		return ""
	}
	return NotificationRunKey(status) + ":" + status.Status.String()
}

// NotificationRunKey identifies a DAG run attempt independent of the latest status.
func NotificationRunKey(status *ir.DAGRunStatus) string {
	if status == nil {
		return ""
	}
	return status.DAGRunID + ":" + status.AttemptID
}

// NotificationBatchDAGName returns the DAG name when all events share the same DAG.
func NotificationBatchDAGName(batch NotificationBatch) string {
	if len(batch.Events) == 0 || batch.Events[0].Status == nil {
		return ""
	}
	dagName := batch.Events[0].Status.Name
	for _, event := range batch.Events[1:] {
		if event.Status == nil || event.Status.Name != dagName {
			return ""
		}
	}
	return dagName
}

// BuildNotificationPrompt constructs the single-event LLM prompt for urgent notifications.
func BuildNotificationPrompt(status *ir.DAGRunStatus) string {
	if status == nil {
		return ""
	}

	var intro string
	if status.Status == ir.Waiting {
		intro = "A DAG run is waiting for manual action. Please write a brief, urgent notification message for the user. Let them know which steps are waiting and that action is needed. Keep it concise (2-4 sentences)."
	} else {
		intro = "A DAG run just completed. Please write a brief, helpful notification message for the user about this event. Keep it concise (2-4 sentences). Include the key facts and any actionable information."
	}

	var prompt strings.Builder
	fmt.Fprintf(&prompt, `%s

DAG Name: %s
Status: %s
DAG Run ID: %s`, intro, status.Name, status.Status.String(), status.DAGRunID)

	if status.Error != "" {
		fmt.Fprintf(&prompt, "\nError: %s", status.Error)
	}
	if status.StartedAt != "" {
		fmt.Fprintf(&prompt, "\nStarted: %s", status.StartedAt)
	}
	if status.FinishedAt != "" {
		fmt.Fprintf(&prompt, "\nFinished: %s", status.FinishedAt)
	}
	if status.Log != "" {
		fmt.Fprintf(&prompt, "\nLog file: %s", status.Log)
	}
	if len(status.Nodes) > 0 {
		prompt.WriteString("\n\nStep results:")
		for _, node := range status.Nodes {
			line := fmt.Sprintf("\n- %s: %s", node.Step.Name, node.Status.String())
			if node.Error != "" {
				line += fmt.Sprintf(" (error: %s)", node.Error)
			}
			prompt.WriteString(line)
		}
	}
	prompt.WriteString("\n\nWrite a notification message. Do NOT use tools or execute any commands. Just write the message text directly.")
	return prompt.String()
}

// FormatNotificationBatch renders a deterministic notification message for a flushed batch.
func FormatNotificationBatch(batch NotificationBatch) string {
	if len(batch.Events) == 0 {
		return "DAG update."
	}
	if batch.Class == NotificationClassUrgent && len(batch.Events) == 1 {
		return formatSingleNotification(batch.Events[0].Status)
	}

	groups := groupNotificationEvents(batch.Events)
	window := batch.WindowEnd.Sub(batch.WindowStart).Round(time.Second)
	if window <= 0 {
		window = time.Second
	}

	var b strings.Builder
	switch batch.Class {
	case NotificationClassUrgent:
		fmt.Fprintf(&b, "Urgent DAG updates (%d %s in last %s)\n", len(batch.Events), pluralize("run", len(batch.Events)), window)
		writeNotificationGroups(&b, groups, true)
	case NotificationClassInformational:
		fmt.Fprintf(&b, "DAG activity updates (%d %s in last %s)\n", len(batch.Events), pluralize("run", len(batch.Events)), window)
		writeNotificationGroups(&b, groups, false)
	case NotificationClassSuccessDigest:
		fmt.Fprintf(&b, "DAG completion digest (%d %s in last %s)\n", len(batch.Events), pluralize("run", len(batch.Events)), window)
		writeNotificationGroups(&b, groups, false)
	case NotificationClassUnknown:
		fmt.Fprintf(&b, "DAG updates (%d %s)\n", len(batch.Events), pluralize("run", len(batch.Events)))
		writeNotificationGroups(&b, groups, false)
	}

	return strings.TrimSpace(b.String())
}

type notificationGroup struct {
	DAGName          string
	Status           ir.Status
	Count            int
	LatestObservedAt time.Time
	Sample           *ir.DAGRunStatus
}

func groupNotificationEvents(events []NotificationEvent) []notificationGroup {
	type groupKey struct {
		dagName string
		status  ir.Status
	}

	groups := make(map[groupKey]*notificationGroup)
	for _, event := range events {
		if event.Status == nil {
			continue
		}
		key := groupKey{dagName: event.Status.Name, status: event.Status.Status}
		group, ok := groups[key]
		if !ok {
			group = &notificationGroup{
				DAGName:          event.Status.Name,
				Status:           event.Status.Status,
				LatestObservedAt: event.ObservedAt,
				Sample:           event.Status,
			}
			groups[key] = group
		}
		group.Count++
		if event.ObservedAt.After(group.LatestObservedAt) {
			group.LatestObservedAt = event.ObservedAt
			group.Sample = event.Status
		}
	}

	result := make([]notificationGroup, 0, len(groups))
	for _, group := range groups {
		result = append(result, *group)
	}
	sort.Slice(result, func(i, j int) bool {
		if !result[i].LatestObservedAt.Equal(result[j].LatestObservedAt) {
			return result[i].LatestObservedAt.After(result[j].LatestObservedAt)
		}
		if result[i].DAGName != result[j].DAGName {
			return result[i].DAGName < result[j].DAGName
		}
		return result[i].Status.String() < result[j].Status.String()
	})
	return result
}

func writeNotificationGroups(b *strings.Builder, groups []notificationGroup, withDetails bool) {
	visible := groups
	hiddenCount := 0
	if len(groups) > maxNotificationGroups {
		visible = groups[:maxNotificationGroups]
		hiddenCount = len(groups) - maxNotificationGroups
	}

	for idx, group := range visible {
		if idx > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(b, "- %s: %s x%d", group.DAGName, group.Status.String(), group.Count)
		if withDetails {
			if detail := notificationGroupDetail(group); detail != "" {
				fmt.Fprintf(b, ". %s", detail)
			}
		}
	}

	if hiddenCount > 0 {
		if len(visible) > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(b, "and %d more DAG groups", hiddenCount)
	}
}

func formatSingleNotification(status *ir.DAGRunStatus) string {
	if status == nil {
		return "DAG update."
	}

	var b strings.Builder
	emoji := notificationEmoji(status.Status)

	switch status.Status { //nolint:exhaustive // fixed notification policy
	case ir.Queued:
		fmt.Fprintf(&b, "%s DAG `%s` was queued.", emoji, status.Name)
	case ir.Running:
		fmt.Fprintf(&b, "%s DAG `%s` started running.", emoji, status.Name)
	case ir.Waiting:
		fmt.Fprintf(&b, "%s DAG `%s` is waiting for manual action.", emoji, status.Name)
		if detail := waitingNotificationDetail(status); detail != "" {
			fmt.Fprintf(&b, "\n%s", detail)
		}
	case ir.Failed:
		fmt.Fprintf(&b, "%s DAG `%s` failed.", emoji, status.Name)
		if detail := failureNotificationDetail(status); detail != "" {
			fmt.Fprintf(&b, "\n%s", detail)
		}
	case ir.Succeeded:
		fmt.Fprintf(&b, "%s DAG `%s` completed successfully.", emoji, status.Name)
	case ir.PartiallySucceeded:
		fmt.Fprintf(&b, "%s DAG `%s` completed with partial success.", emoji, status.Name)
	default:
		fmt.Fprintf(&b, "%s DAG `%s` status: %s.", emoji, status.Name, status.Status.String())
	}

	return b.String()
}

func notificationGroupDetail(group notificationGroup) string {
	switch group.Status { //nolint:exhaustive // fixed notification policy
	case ir.Waiting:
		return waitingNotificationDetail(group.Sample)
	case ir.Failed:
		return failureNotificationDetail(group.Sample)
	default:
		return ""
	}
}

func failureNotificationDetail(status *ir.DAGRunStatus) string {
	if status == nil {
		return ""
	}
	if detail := strings.TrimSpace(status.Error); detail != "" {
		return "Latest error: " + trimNotificationDetail(detail)
	}
	for _, node := range status.Nodes {
		if node == nil || strings.TrimSpace(node.Error) == "" {
			continue
		}
		return fmt.Sprintf("Latest error at %s: %s", node.Step.Name, trimNotificationDetail(node.Error))
	}
	for _, handler := range []*ir.Node{status.OnFailure, status.OnExit} {
		if handler == nil || strings.TrimSpace(handler.Error) == "" {
			continue
		}
		stepName := handler.Step.Name
		if stepName == "" {
			stepName = "handler"
		}
		return fmt.Sprintf("Latest error at %s: %s", stepName, trimNotificationDetail(handler.Error))
	}
	return ""
}

func waitingNotificationDetail(status *ir.DAGRunStatus) string {
	if status == nil {
		return ""
	}
	var onHold string
	for _, node := range status.Nodes {
		if node == nil || node.Step.Name == "" {
			continue
		}
		if node.Status == ir.NodeWaiting {
			return fmt.Sprintf("Waiting at step %s.", node.Step.Name)
		}
		if node.Status == ir.NodeOnHold && onHold == "" {
			onHold = node.Step.Name
		}
	}
	if onHold != "" {
		return fmt.Sprintf("Step %s is on hold.", onHold)
	}
	if status.OnWait != nil && status.OnWait.Step.Name != "" {
		return fmt.Sprintf("Waiting at step %s.", status.OnWait.Step.Name)
	}
	if detail := strings.TrimSpace(status.Error); detail != "" {
		return trimNotificationDetail(detail)
	}
	return "Action is required to resume the DAG."
}

func cloneNotificationStatus(status *ir.DAGRunStatus) *ir.DAGRunStatus {
	if status == nil {
		return nil
	}
	// Notification batches may stay buffered for minutes, so take an isolated
	// snapshot rather than sharing mutable slices or handler pointers from the
	// store object.
	data, err := json.Marshal(status)
	if err != nil {
		clone := *status
		return &clone
	}

	var clone ir.DAGRunStatus
	if err := json.Unmarshal(data, &clone); err != nil {
		fallback := *status
		return &fallback
	}
	return &clone
}

func cloneNotificationEvent(event NotificationEvent) NotificationEvent {
	clone := event
	clone.Status = cloneNotificationStatus(event.Status)
	if event.Connection != nil {
		change := *event.Connection
		change.Connections = slices.Clone(event.Connection.Connections)
		clone.Connection = &change
	}
	return clone
}

func notificationBatchFromBucket(bucket *notificationBucket, windowEnd time.Time) NotificationBatch {
	events := make([]NotificationEvent, 0, len(bucket.events))
	for _, event := range bucket.events {
		events = append(events, event)
	}
	sortNotificationEvents(events)
	return NotificationBatch{
		Class:       bucket.class,
		Events:      events,
		WindowStart: bucket.windowStart,
		WindowEnd:   windowEnd,
	}
}

func sortNotificationEvents(events []NotificationEvent) {
	sort.Slice(events, func(i, j int) bool {
		if !events[i].ObservedAt.Equal(events[j].ObservedAt) {
			return events[i].ObservedAt.After(events[j].ObservedAt)
		}
		if events[i].Status == nil || events[j].Status == nil {
			return events[i].Key < events[j].Key
		}
		if events[i].Status.Name != events[j].Status.Name {
			return events[i].Status.Name < events[j].Status.Name
		}
		return events[i].Status.DAGRunID < events[j].Status.DAGRunID
	})
}

func notificationBucketKey(destination string, class NotificationClass) string {
	return fmt.Sprintf("%s|%d", destination, class)
}

func notificationDestinationRunKey(destination, runKey string) string {
	return destination + "|" + runKey
}

func trimNotificationDetail(text string) string {
	text = strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	if text == "" {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= maxNotificationDetailRunes {
		return text
	}
	return string(runes[:maxNotificationDetailRunes-1]) + "…"
}

func pluralize(word string, count int) string {
	if count == 1 {
		return word
	}
	return word + "s"
}

func notificationEmoji(status ir.Status) string {
	switch status { //nolint:exhaustive // only notified statuses are handled
	case ir.Succeeded, ir.PartiallySucceeded:
		return "\u2705"
	case ir.Failed:
		return "\u274C"
	case ir.Waiting:
		return "\u23F3"
	default:
		return "\u2139\uFE0F"
	}
}
