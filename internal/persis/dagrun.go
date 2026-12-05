// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package persis

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

var ErrInvalidDAGRunQueryCursor = errors.New("dagrun: invalid query cursor")

// DAGRunStore persists DAG runs and their attempts as one consistency boundary.
type DAGRunStore interface {
	// OpenLog reads a regular log file up to its size when opened. The caller must close it.
	OpenLog(ctx context.Context, path string) (io.ReadCloser, error)
	CreateAttempt(ctx context.Context, req DAGRunCreateAttemptRequest) (dagrun.Attempt, error)
	RecentStatuses(ctx context.Context, name string, limit int) ([]ir.DAGRunStatus, error)
	LatestAttempt(ctx context.Context, query DAGRunLatestAttemptQuery) (dagrun.Attempt, error)
	// LatestStatuses returns the status of each DAG's newest run when that
	// run was created at or after NotBefore and matches the query's filters.
	LatestStatuses(ctx context.Context, query DAGRunLatestStatusesQuery) ([]*ir.DAGRunStatus, error)
	QueryStatuses(ctx context.Context, query DAGRunStatusQuery) (DAGRunStatusPage, error)
	CompareAndSwapLatestAttemptStatus(ctx context.Context, req DAGRunCompareAndSwapStatusRequest) (*ir.DAGRunStatus, bool, error)
	FindAttempt(ctx context.Context, ref ir.DAGRunRef) (dagrun.Attempt, error)
	// ListAttempts returns the visible attempts of a DAG run, newest first in
	// the order the store created them, including attempts that hold no
	// status yet.
	ListAttempts(ctx context.Context, ref ir.DAGRunRef) ([]dagrun.Attempt, error)
	// AttemptExists reports whether a root DAG run holds an attempt with the
	// ID, including a hidden one.
	AttemptExists(ctx context.Context, ref ir.DAGRunRef, attemptID string) (bool, error)
	FindSubAttempt(ctx context.Context, root ir.DAGRunRef, childRunID string) (dagrun.Attempt, error)
	RemoveOldDAGRuns(ctx context.Context, req DAGRunRetentionRequest) ([]ir.DAGRunRef, error)
	RemoveDAGRun(ctx context.Context, req DAGRunRemoveRequest) error
	// PruneArtifacts removes artifact directories and index records that no
	// surviving DAG run points to.
	PruneArtifacts(ctx context.Context, req ArtifactPruneRequest) (*ArtifactPruneResult, error)
}

// DAGRunStatusQuery contains normalized backend filters for listing runs.
// Limit is zero for an unbounded query and positive otherwise.
type DAGRunStatusQuery struct {
	DAGRunID        string
	Name            string
	ExactName       string
	From            TimeInUTC
	To              TimeInUTC
	Statuses        []ir.Status
	Limit           int
	Cursor          string
	Labels          []string
	WorkspaceFilter *workspace.WorkspaceFilter
	// FullStatus returns each status whole, with its nodes, where a run
	// index would serve a summary.
	FullStatus bool
	// SkipStatusCache keeps the statuses that the query reads out of the
	// shared status cache.
	SkipStatusCache bool
	// ExcludeDAGNames drops the runs of these DAGs. A cursor records only
	// whether it is set, so a page stays valid when the names change.
	ExcludeDAGNames []string
	// ExcludeBackfill drops backfill runs.
	ExcludeBackfill bool
	// OnlyBackfill keeps only backfill runs.
	OnlyBackfill bool
	// BackfillID keeps only the runs of this backfill.
	BackfillID string
}

// DAGRunStatusPage is one forward-only page of DAG-run statuses.
type DAGRunStatusPage struct {
	Items      []*ir.DAGRunStatus
	NextCursor string
}

// DAGRunCreateAttemptRequest identifies the run and attempt to create.
// A zero RootDAGRun creates a root run; a nonzero value creates its child.
type DAGRunCreateAttemptRequest struct {
	DAG        *ir.DAG
	RootDAGRun ir.DAGRunRef
	Timestamp  time.Time
	DAGRunID   string
	AttemptID  string
	Retry      bool

	// UniqueAttemptID refuses an AttemptID that an attempt of the run already
	// holds, with dagrun.ErrAttemptIDExists.
	UniqueAttemptID bool
	// ExpectedLatestAttemptID, for a retry, refuses with
	// dagrun.ErrAttemptSuperseded unless it names the run's newest visible
	// attempt, checked atomically with creating the new attempt.
	ExpectedLatestAttemptID string
}

// DAGRunLatestAttemptQuery selects the newest visible attempt for a DAG.
type DAGRunLatestAttemptQuery struct {
	Name      string
	NotBefore TimeInUTC
}

// DAGRunLatestStatusesQuery selects the newest run of every DAG.
type DAGRunLatestStatusesQuery struct {
	NotBefore       TimeInUTC
	Labels          []string
	WorkspaceFilter *workspace.WorkspaceFilter
	// ExcludeDAGNames drops the runs of these DAGs.
	ExcludeDAGNames []string
}

// DAGRunCompareAndSwapStatusRequest describes an atomic latest-attempt status update.
type DAGRunCompareAndSwapStatusRequest struct {
	DAGRun             ir.DAGRunRef
	RootDAGRun         ir.DAGRunRef
	ExpectedAttemptID  string
	ExpectedAttemptKey string
	ExpectedStatus     ir.Status
	// RequireNewestAttempt refuses the swap, returning no status, unless the
	// latest attempt is also the newest, counting one whose status is not
	// written yet.
	RequireNewestAttempt bool
	Mutate               func(*ir.DAGRunStatus) error
}

// DAGRunRetentionRequest describes normalized DAG-run cleanup policy.
type DAGRunRetentionRequest struct {
	Name      string
	OlderThan TimeInUTC
	KeepRuns  int
	DryRun    bool
}

// DAGRunRemoveRequest identifies a DAG run to remove.
type DAGRunRemoveRequest struct {
	DAGRun       ir.DAGRunRef
	RejectActive bool
	// ExpectedAttemptID, when set, refuses the removal with ErrDAGRunActive
	// unless it names the newest attempt of the run.
	ExpectedAttemptID string
}

// ArtifactPruneRequest describes a sweep for orphaned artifact directories.
type ArtifactPruneRequest struct {
	// Root is the artifact tree to sweep; empty uses the store's configured
	// artifact root.
	Root string
	// ProtectedDirs are directories the sweep must never reach. A root that
	// equals or contains one of them, or the store's run history, is refused.
	ProtectedDirs []string
	// OlderThan bounds removal to entries created before it. Stores clamp it
	// to a minimum age, because a run's artifact directory exists before its
	// record does.
	OlderThan TimeInUTC
	// DryRun reports what would be removed without removing it.
	DryRun bool
	// SharedStores are other stores whose runs write to the same artifact
	// root. Their runs keep their entries, as the runs of the store do.
	SharedStores []DAGRunStore
}

// ArtifactPruneResult reports the paths a sweep removed, or would remove in a
// dry run.
type ArtifactPruneResult struct {
	// Dirs are run artifact directories.
	Dirs []string
	// Records are artifact index sidecars whose run is gone.
	Records []string
}

// DAGRunRepositoryOptions configures application-level DAG-run behavior.
type DAGRunRepositoryOptions struct {
	LatestStatusToday bool
	Location          *time.Location
	Now               func() time.Time
	RemovalEnqueuer   DAGRunRemovalEnqueuer
	// EphemeralStore holds ephemeral runs apart from the history. Without it
	// the repository cannot create an ephemeral run.
	EphemeralStore DAGRunStore
	// SlotIndex records the runs of each schedule slot. Without it no slot
	// is recorded.
	SlotIndex SlotIndex
	// CalendarsDir holds the business calendars the schedules of a run's
	// slot may name.
	CalendarsDir string
	// OnRetry learns that a retry is about to make an ended top-level run
	// active again, with the status the run is about to get: before a retry
	// queues the run, and before the first status write of a retry attempt.
	// An error fails the retry.
	OnRetry func(ctx context.Context, status *ir.DAGRunStatus) error
}

// DAGRunRemovalEnqueuer durably records resources before their DAG-run history is removed.
type DAGRunRemovalEnqueuer interface {
	EnqueueDAGRunRemoval(ctx context.Context, root ir.DAGRunRef, resources []ir.AgentSessionResource) error
}

// DAGRunCreateAttemptOptions configures creation of a run attempt.
type DAGRunCreateAttemptOptions struct {
	// RootDAGRun identifies the root when creating a child attempt.
	RootDAGRun ir.DAGRunRef
	// Retry indicates that the attempt retries an existing DAG run.
	Retry bool
	// AttemptID uses a caller-assigned attempt identifier when non-empty.
	AttemptID string
	// UniqueAttemptID refuses an AttemptID that an attempt of the run already
	// holds, with dagrun.ErrAttemptIDExists.
	UniqueAttemptID bool
	// ExpectedLatestAttemptID, for a retry, refuses with
	// dagrun.ErrAttemptSuperseded unless it names the run's newest visible
	// attempt, including one whose status is not written yet. The check and
	// the new attempt share the lock that serializes attempt creation.
	ExpectedLatestAttemptID string
	// Ephemeral creates the run in the ephemeral store, where no listing,
	// retention pass or event reaches it. It applies only to a new root run.
	Ephemeral bool
}

// DAGRunLatestAttemptOptions configures a latest-attempt lookup.
type DAGRunLatestAttemptOptions struct {
	// AllHistory disables the repository's optional today-only lookup window.
	AllHistory bool
}

// DAGRunListOptions configures status listing.
type DAGRunListOptions struct {
	DAGRunID        string
	Name            string
	ExactName       string
	From            TimeInUTC
	To              TimeInUTC
	Statuses        []ir.Status
	Limit           int
	Cursor          string
	Labels          []string
	WorkspaceFilter *workspace.WorkspaceFilter
	// ExcludeDAGNames drops the runs of these DAGs. A cursor records only
	// whether it is set, so a page stays valid when the names change.
	ExcludeDAGNames []string
	// AllHistory disables the implicit recent-time window when no range is set.
	AllHistory bool
	// Unbounded disables the repository's result limit.
	Unbounded bool
	// FullStatus returns each status whole, with its nodes.
	FullStatus bool
	// SkipStatusCache keeps the statuses that the query reads out of the
	// shared status cache, for a caller that keeps what it needs itself.
	SkipStatusCache bool
	// ExcludeBackfill drops backfill runs.
	ExcludeBackfill bool
	// OnlyBackfill keeps only backfill runs.
	OnlyBackfill bool
	// BackfillID keeps only the runs of this backfill.
	BackfillID string
}

// DAGRunCompareAndSwapOptions configures an atomic latest-attempt status update.
type DAGRunCompareAndSwapOptions struct {
	// RootDAGRun identifies the root containing a child attempt.
	RootDAGRun ir.DAGRunRef
	// ExpectedAttemptKey rejects an update when the persisted key differs.
	ExpectedAttemptKey string
	// RequireNewestAttempt rejects an update when a newer attempt exists
	// whose status is not written yet.
	RequireNewestAttempt bool
}

// DAGRunRetentionOptions configures retention cleanup.
type DAGRunRetentionOptions struct {
	DryRun bool
	// RetentionRuns takes precedence over OlderThan and retention days when set.
	RetentionRuns *int
	// OlderThan takes precedence over retention days when RetentionRuns is unset.
	OlderThan *time.Time
	// DropSlots makes the removed runs stop counting for their schedule
	// slots, as for an operator's delete. Otherwise each slot keeps the
	// final status of its removed run.
	DropSlots bool
}

// DAGRunRemoveOptions configures DAG-run removal.
type DAGRunRemoveOptions struct {
	// RejectActive refuses to remove an active DAG run.
	RejectActive bool
	// ExpectedAttemptID refuses to remove a DAG run whose newest attempt is
	// another one, such as a retry that is starting.
	ExpectedAttemptID string
}

// TimeInUTC wraps a time normalized to UTC.
type TimeInUTC struct{ time.Time }

// NewUTC returns t normalized to UTC.
func NewUTC(t time.Time) TimeInUTC {
	return TimeInUTC{Time: t.UTC()}
}

type dagRunListReadBatchContextKey struct{}

var nextDAGRunListReadBatchID atomic.Uint64

// DAGRunListReadBatch identifies list reads that may share the same storage work.
type DAGRunListReadBatch struct {
	id uint64
}

// NewDAGRunListReadBatch creates a new list-read batch.
func NewDAGRunListReadBatch() *DAGRunListReadBatch {
	return &DAGRunListReadBatch{id: nextDAGRunListReadBatchID.Add(1)}
}

// WithDAGRunListReadBatch associates a list-read batch with a context.
func WithDAGRunListReadBatch(ctx context.Context, batch *DAGRunListReadBatch) context.Context {
	return context.WithValue(ctx, dagRunListReadBatchContextKey{}, batch)
}

// DAGRunListReadBatchID returns the list-read batch ID associated with ctx.
func DAGRunListReadBatchID(ctx context.Context) (uint64, bool) {
	batch, ok := ctx.Value(dagRunListReadBatchContextKey{}).(*DAGRunListReadBatch)
	if !ok {
		return 0, false
	}
	return batch.id, true
}
