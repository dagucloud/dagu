// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/queue"
)

var (
	queueItemIDPattern = regexp.MustCompile(`^item_(high|low)_(\d{8}_\d{6})_(\d{9})Z_(.*)$`)
)

type queueItemPayload struct {
	FileName  string                        `json:"fileName"`
	DAGRun    ir.DAGRunRef                  `json:"dagRun"`
	QueuedAt  time.Time                     `json:"queuedAt"`
	Admission *queue.RetryAdmissionIdentity `json:"admission,omitempty"`
	Watch     *queue.ResumeWatch            `json:"resumeWatch,omitempty"`
	// Namespace is the ID of the namespace whose run the item queues, in the
	// server-wide store; empty for the default namespace.
	Namespace string `json:"namespace,omitempty"`
	// Origin, on an item moved from another store, is "<namespace>/<item>":
	// the ID of the namespace whose own queue held it, empty for the default
	// namespace's, and the item's ID there.
	Origin string `json:"origin,omitempty"`
}

type queueItem struct {
	id        string
	queue     string
	priority  queue.QueuePriority
	queuedAt  time.Time
	dagRun    ir.DAGRunRef
	recordID  string
	dataErr   error
	admission *queue.RetryAdmissionIdentity
	watch     *queue.ResumeWatch
	namespace string
	origin    string
}

var (
	_ queue.QueuedItemData  = (*queueItem)(nil)
	_ queue.NamespaceItem   = (*queueItem)(nil)
	_ queue.ResumeWatchItem = (*queueItem)(nil)
)

// MovedFrom returns where the item was before it was moved, as
// "<namespace>/<item>": the ID of the namespace whose own queue held it, empty
// for the default namespace's, and the item's ID there. It returns "" for an
// item never moved.
func (i *queueItem) MovedFrom() string {
	if i == nil {
		return ""
	}
	return i.origin
}

// NamespaceID returns the ID of the namespace whose run the item queues, or ""
// for the default namespace.
func (i *queueItem) NamespaceID() string {
	if i == nil {
		return ""
	}
	return i.namespace
}

func (i *queueItem) ID() string {
	if i == nil {
		return ""
	}
	return i.id
}

func (i *queueItem) RetryAdmission() *queue.RetryAdmissionIdentity {
	if i == nil || i.admission == nil {
		return nil
	}
	identity := *i.admission
	return &identity
}

func (i *queueItem) ResumeWatch() *queue.ResumeWatch {
	if i == nil || i.watch == nil {
		return nil
	}
	watch := *i.watch
	return &watch
}

func (i *queueItem) Data() (*ir.DAGRunRef, error) {
	if i == nil {
		return nil, fmt.Errorf("queue item is nil")
	}
	if i.dataErr != nil {
		return nil, i.dataErr
	}
	ref := i.dagRun
	return &ref, nil
}

func queueItemFromRecord(rec *persis.Record) (*queueItem, error) {
	if rec == nil {
		return nil, fmt.Errorf("queue store: nil record")
	}
	queueName, fallbackItemID, ok := splitQueueRecordID(rec.ID)
	if !ok {
		return nil, fmt.Errorf("queue store: invalid record ID %q", rec.ID)
	}

	var payload queueItemPayload
	if err := persis.Decode(rec, &payload); err != nil {
		return invalidQueueItem(queueName, fallbackItemID, rec.ID, rec.CreatedAt, fmt.Errorf("queue store: decode %q: %w", rec.ID, err)), nil
	}

	itemID := normalizeQueueItemID(payload.FileName)
	if itemID == "" {
		itemID = fallbackItemID
	}
	priority, queuedAt := queueItemMetadata(itemID, rec.CreatedAt)
	if !payload.QueuedAt.IsZero() {
		queuedAt = payload.QueuedAt.UTC()
	}
	if payload.DAGRun.Name == "" || payload.DAGRun.ID == "" {
		return &queueItem{
			id:        itemID,
			queue:     queueName,
			priority:  priority,
			queuedAt:  queuedAt,
			recordID:  rec.ID,
			namespace: payload.Namespace,
			dataErr:   fmt.Errorf("queue store: invalid dag-run in %q", rec.ID),
		}, nil
	}

	return &queueItem{
		id:        itemID,
		queue:     queueName,
		priority:  priority,
		queuedAt:  queuedAt,
		dagRun:    payload.DAGRun,
		recordID:  rec.ID,
		admission: payload.Admission,
		watch:     payload.Watch,
		namespace: payload.Namespace,
		origin:    payload.Origin,
	}, nil
}

func invalidQueueItem(queueName, itemID, recordID string, fallback time.Time, err error) *queueItem {
	priority, queuedAt := queueItemMetadata(itemID, fallback)
	return &queueItem{
		id:       itemID,
		queue:    queueName,
		priority: priority,
		queuedAt: queuedAt,
		recordID: recordID,
		dataErr:  err,
	}
}

func invalidQueueItemFromRecordID(recordID string, err error) (*queueItem, error) {
	queueName, itemID, ok := splitQueueRecordID(recordID)
	if !ok {
		return nil, fmt.Errorf("queue store: invalid record ID %q", recordID)
	}
	return invalidQueueItem(queueName, itemID, recordID, time.Time{}, err), nil
}

func queueItemsAsData(items []*queueItem) []queue.QueuedItemData {
	out := make([]queue.QueuedItemData, 0, len(items))
	for _, item := range items {
		out = append(out, item)
	}
	return out
}

func sortQueueItems(items []*queueItem) {
	sort.Slice(items, func(i, j int) bool {
		left, right := items[i], items[j]
		if left.priority != right.priority {
			return left.priority < right.priority
		}
		if left.queue != right.queue {
			return left.queue < right.queue
		}
		if !left.queuedAt.Equal(right.queuedAt) {
			return left.queuedAt.Before(right.queuedAt)
		}
		return left.id < right.id
	})
}

func queuePrefix(name string) string {
	if name == "" {
		return ""
	}
	return name + "/"
}

func queueItemPrefix(name string) string {
	return queuePrefix(name) + "item_"
}

func queueNameFromItemRecordID(id string) (string, bool) {
	queueName, itemID, ok := splitQueueRecordID(id)
	if !ok || !strings.HasPrefix(itemID, "item_") {
		return "", false
	}
	return queueName, true
}

func isQueueItemRecordID(id string) bool {
	_, ok := queueNameFromItemRecordID(id)
	return ok
}

func queueRecordID(name, itemID string) string {
	return queuePrefix(name) + normalizeQueueItemID(itemID)
}

func splitQueueRecordID(id string) (queueName, itemID string, ok bool) {
	idx := strings.LastIndex(id, "/")
	if idx < 0 || idx == len(id)-1 {
		return "", "", false
	}
	return id[:idx], normalizeQueueItemID(id[idx+1:]), true
}

func normalizeQueueItemID(itemID string) string {
	itemID = strings.TrimSpace(itemID)
	itemID = filepath.Base(itemID)
	itemID = strings.TrimSuffix(itemID, ".json")
	if itemID == "." || itemID == string(filepath.Separator) {
		return ""
	}
	return itemID
}

func newQueueItemID(priority queue.QueuePriority, dagRunID string, t time.Time) string {
	label := "low"
	if priority == queue.QueuePriorityHigh {
		label = "high"
	}
	t = t.UTC()
	return fmt.Sprintf("item_%s_%s_%09dZ_%s",
		label,
		t.Format(queueDateTimeUTC),
		t.Nanosecond(),
		dagRunID,
	)
}

func queueItemMetadata(itemID string, fallback time.Time) (queue.QueuePriority, time.Time) {
	priority := queue.QueuePriorityLow
	queuedAt := fallback.UTC()
	matches := queueItemIDPattern.FindStringSubmatch(itemID)
	if len(matches) != 5 {
		return priority, queuedAt
	}
	if matches[1] == "high" {
		priority = queue.QueuePriorityHigh
	}
	parsed, err := time.Parse(queueDateTimeUTC, matches[2])
	if err != nil {
		return priority, queuedAt
	}
	nanos, err := time.ParseDuration(matches[3] + "ns")
	if err != nil {
		return priority, queuedAt
	}
	return priority, parsed.Add(nanos).UTC()
}
