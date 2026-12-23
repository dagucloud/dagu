// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package backfill

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// OnFailure is what a backfill does after a slot fails.
type OnFailure string

const (
	// OnFailureStop enqueues nothing more after a slot fails.
	OnFailureStop OnFailure = "stop"
	// OnFailureContinue goes on to the next slot.
	OnFailureContinue OnFailure = "continue"
)

// ParseOnFailure parses an --on-failure value.
func ParseOnFailure(value string) (OnFailure, error) {
	switch onFailure := OnFailure(value); onFailure {
	case OnFailureStop, OnFailureContinue:
		return onFailure, nil
	}
	return "", fmt.Errorf("invalid on-failure %q: use stop or continue", value)
}

// Options are what an operator chose when submitting a backfill.
type Options struct {
	// From and To are the range as given; To is zero when it defaulted to
	// now. Both are zero when Slots names the slots.
	From  time.Time   `json:"from,omitzero"`
	To    time.Time   `json:"to,omitzero"`
	Slots []time.Time `json:"slots,omitempty"`
	// By names the dates entry a range selects by, and FromDate and ToDate
	// are its dates in YYYY-MM-DD. ToDate is empty when it defaulted to now.
	By       string `json:"by,omitempty"`
	FromDate string `json:"fromDate,omitempty"`
	ToDate   string `json:"toDate,omitempty"`
	Rerun    Rerun  `json:"rerun"`
	// MaxConcurrency bounds the runs of the backfill that are queued,
	// running, or waiting at once.
	MaxConcurrency int       `json:"maxConcurrency"`
	OnFailure      OnFailure `json:"onFailure"`
	Params         string    `json:"params,omitempty"`
	Profile        string    `json:"profile,omitempty"`
}

// Equal reports whether two submits asked for the same backfill.
func (o Options) Equal(other Options) bool {
	return o.From.Equal(other.From) && o.To.Equal(other.To) &&
		slices.EqualFunc(o.Slots, other.Slots, time.Time.Equal) &&
		o.By == other.By && o.FromDate == other.FromDate && o.ToDate == other.ToDate &&
		o.Rerun == other.Rerun && o.MaxConcurrency == other.MaxConcurrency &&
		o.OnFailure == other.OnFailure && o.Params == other.Params && o.Profile == other.Profile
}

// Record is a submitted backfill.
type Record struct {
	ID      string `json:"id"`
	DAGName string `json:"dagName"`
	// DAGFile locates the DAG's definition.
	DAGFile string `json:"dagFile"`
	// Definition is the DAG's YAML pinned at submit; later slots run it
	// whatever edits follow.
	Definition []byte `json:"definition"`
	// SourceFile is the file that Definition was read from, which names the
	// DAG in the workload identities of its runs. A backfill that an earlier
	// version recorded has none.
	SourceFile string `json:"sourceFile,omitempty"`
	// Labels are the DAG's labels with its definition. They place the
	// backfill in the DAG's workspace, also once the DAG is gone.
	Labels    ir.Labels `json:"labels,omitempty"`
	Options   Options   `json:"options"`
	Actor     string    `json:"actor,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	// PlannedAt is when the slots were last planned, at submit or resume. A
	// run recorded later can make a slot skip at its turn.
	PlannedAt time.Time `json:"plannedAt"`
	// Slots are the slots the backfill runs, oldest first, each with the
	// window it owns.
	Slots    []RecordSlot `json:"slots"`
	Revision string       `json:"revision"`
	// Generation counts the resumes of the backfill. Each gives its slots
	// new runs.
	Generation int `json:"generation,omitempty"`
	// Status is how the backfill ended; empty while it is open.
	Status Status `json:"status,omitempty"`
	// EndedAt is set when the backfill has ended.
	EndedAt time.Time `json:"endedAt,omitzero"`
	// Dismissal is set once the failure's notice is dismissed, and cleared
	// when the backfill opens again.
	Dismissal Dismissal `json:"dismissal,omitzero"`
}

// Dismissal records who hid a failed backfill's notice and when.
type Dismissal struct {
	At time.Time `json:"at"`
	By string    `json:"by,omitempty"`
}

// Dismissed reports whether the failure notice was dismissed.
func (r *Record) Dismissed() bool { return !r.Dismissal.At.IsZero() }

// Status is how a backfill ended.
type Status string

const (
	// StatusSucceeded is a backfill whose every slot succeeded or was
	// skipped at its turn.
	StatusSucceeded Status = "succeeded"
	// StatusFailed is a backfill with a slot that did not succeed.
	StatusFailed Status = "failed"
	// StatusCancelled is a backfill an operator cancelled.
	StatusCancelled Status = "cancelled"
)

// ProgressKind is what happened to a slot of a backfill.
type ProgressKind string

const (
	// ProgressEnqueued records that the slot's run was queued.
	ProgressEnqueued ProgressKind = "enqueued"
	// ProgressSkipped records that the slot gained a run after planning
	// that --rerun skips, so the backfill ran nothing for it.
	ProgressSkipped ProgressKind = "skipped"
	// ProgressNotRun records that the backfill stopped before the slot.
	ProgressNotRun ProgressKind = "not_run"
	// ProgressCancelled records that the backfill was cancelled before the
	// slot's run started.
	ProgressCancelled ProgressKind = "cancelled"
	// ProgressSucceeded records that the slot's run ended successfully.
	ProgressSucceeded ProgressKind = "succeeded"
	// ProgressFailed records that the slot's run ended without success.
	ProgressFailed ProgressKind = "failed"
)

// Progress is one event of a backfill's slots.
type Progress struct {
	Slot  time.Time    `json:"slot"`
	Kind  ProgressKind `json:"kind"`
	RunID string       `json:"runId,omitempty"`
	// Generation is the resume the event belongs to.
	Generation int `json:"generation,omitempty"`
	// At is when the event happened. For an outcome, it is when the run's
	// status was read; for a retry, when the retry queued the slot.
	At time.Time `json:"at"`
	// Step and Error tell how a failed run failed: its first failed step
	// and that step's error, or the run's own error when no step failed.
	Step  string `json:"step,omitempty"`
	Error string `json:"error,omitempty"`
	// Digest identifies the definition an ended run ran.
	Digest string `json:"digest,omitempty"`
}

// ended reports whether the event records how the slot's run ended.
func (p Progress) ended() bool {
	return p.Kind == ProgressSucceeded || p.Kind == ProgressFailed
}

// currentProgress returns the last event of each slot in the record's
// current generation.
func currentProgress(record *Record, events []Progress) map[time.Time]Progress {
	byslot := make(map[time.Time]Progress, len(events))
	for _, slot := range record.Slots {
		if slot.RunID != "" {
			byslot[slot.At.UTC()] = Progress{Slot: slot.At, Kind: ProgressEnqueued, RunID: slot.RunID, Generation: record.Generation}
		}
	}
	for _, event := range events {
		if event.Generation != record.Generation {
			continue
		}
		byslot[event.Slot.UTC()] = event
	}
	return byslot
}

// RecordSlot is one slot a backfill runs.
type RecordSlot struct {
	At     time.Time         `json:"slot"`
	Window ir.ScheduleWindow `json:"window"`
	// RunID is a run a resume found active for the slot, which the
	// resumed backfill follows instead of queueing a new one.
	RunID string `json:"runId,omitempty"`
}

// Open reports whether the backfill has not ended.
func (r *Record) Open() bool {
	return r.EndedAt.IsZero()
}

// SlotPosition returns the place of the slot at among the backfill's slots,
// from 1, or false when the backfill has no such slot.
func (r *Record) SlotPosition(at time.Time) (int, bool) {
	i := slices.IndexFunc(r.Slots, func(slot RecordSlot) bool { return slot.At.Equal(at) })
	return i + 1, i >= 0
}

// Store persists backfill records.
type Store interface {
	// Create stores a new record. It fails with ErrExists when the ID is
	// taken.
	Create(ctx context.Context, record *Record) error
	// Get returns the record of a backfill, or ErrNotFound.
	Get(ctx context.Context, id string) (*Record, error)
	// List returns the records of a DAG, or of every DAG when dagName is
	// empty, oldest first.
	List(ctx context.Context, dagName string) ([]*Record, error)
	// Open returns the records of every open backfill, oldest first, without
	// reading those that ended.
	Open(ctx context.Context) ([]*Record, error)
	// LockDAG holds a lock that serializes submits for a DAG across
	// processes until unlock is called.
	LockDAG(ctx context.Context, dagName string) (unlock func(), err error)
	// LockRecord holds a lock on one backfill across processes until unlock
	// is called. A retry that queues a slot again and the end of the
	// backfill take it, so neither misses the other. Its holder takes no
	// other lock.
	LockRecord(ctx context.Context, id string) (unlock func(), err error)
	// Append adds progress events to a backfill.
	Append(ctx context.Context, id string, events ...Progress) error
	// Progress returns a backfill's progress events in the order appended.
	Progress(ctx context.Context, id string) ([]Progress, error)
	// End records how a backfill ended.
	End(ctx context.Context, id string, status Status, at time.Time) error
	// Update rewrites an existing record, as a resume does, and marks it
	// open while it has not ended.
	Update(ctx context.Context, record *Record) error
	// Delete removes a backfill: its record, its progress, and its marks.
	// A backfill without a record is no error. The caller holds the
	// backfill's lock.
	Delete(ctx context.Context, id string) error
	// Summaries returns the summary of each open backfill and of each that
	// ended failed and was not cleared, without reading their records.
	// Create and Update keep the summary of an open backfill, and End
	// keeps it for a backfill that failed only.
	Summaries(ctx context.Context) ([]Summary, error)
	// SaveSummary records how far an open backfill has come. A summary
	// that did not change is not written.
	SaveSummary(ctx context.Context, summary Summary) error
	// ClearSummary removes a backfill's summary.
	ClearSummary(ctx context.Context, id string) error
}

var (
	// ErrNotFound is returned for a backfill ID with no record.
	ErrNotFound = errors.New("backfill not found")
	// ErrExists is returned when a record's ID is taken.
	ErrExists = errors.New("backfill already exists")
)

// idAlphabet makes IDs easy to read and type: lowercase letters and digits
// without the ones that look alike.
const idAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

// idLength keeps backfill run IDs within the 64-character limit.
const idLength = 8

// NewID returns a random backfill ID, each character equally likely.
func NewID() string {
	// Bytes at or above limit are dropped so every character is as likely.
	limit := byte(256 - 256%len(idAlphabet))
	id := make([]byte, 0, idLength)
	buf := make([]byte, idLength)
	for len(id) < idLength {
		_, _ = rand.Read(buf)
		for _, b := range buf {
			if b < limit && len(id) < idLength {
				id = append(id, idAlphabet[int(b)%len(idAlphabet)])
			}
		}
	}
	return string(id)
}
