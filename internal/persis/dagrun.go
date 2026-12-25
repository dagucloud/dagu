// Copyright The Dagu Authors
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
	// LatestAttempt returns the newest visible attempt of the query's DAG
	// that holds a status. It returns dagrun.ErrDAGRunIDNotFound when the
	// DAG has no run in the query's range, and dagrun.ErrNoStatusData when
	// it has runs but none of them holds a status.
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
	FindSubAttempt(ctx context.Context, root ir.DAGRunRef, childRunID string) (dagrun.Attempt, error)
	// RemoveOldDAGRuns removes the runs of a DAG beyond the newest KeepRuns
	// when that is set, and its expired runs otherwise.
	RemoveOldDAGRuns(ctx context.Context, req DAGRunRetentionRequest) ([]ir.DAGRunRef, error)
	// RemoveExpiredDAGRuns removes the finished runs of a DAG that were
	// created and last updated before the request's time, oldest first. A
	// run it cannot remove does not stop it: the error reports how many
	// were left.
	RemoveExpiredDAGRuns(ctx context.Context, req DAGRunExpiryRequest) (DAGRunExpiryResult, error)
	// SweepExpiredDAGRuns removes the finished runs past retention in every
	// run history of the store, whether or not its DAG is defined.
	SweepExpiredDAGRuns(ctx context.Context, req DAGRunSweepRequest) (DAGRunSweepResult, error)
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
	Mutate             func(*ir.DAGRunStatus) error
	// Answer, when set, gets the commands that the owner of a parked run left
	// unanswered, before Mutate. When it returns true, the store writes the
	// status without calling Mutate and reports no swap. For a running run that
	// Mutate parks, it gets the commands after Mutate.
	Answer func(*ir.DAGRunStatus, []dagrun.Command) bool
}

// DAGRunRetentionRequest describes normalized DAG-run cleanup policy.
type DAGRunRetentionRequest struct {
	Name      string
	OlderThan TimeInUTC
	KeepRuns  int
	DryRun    bool
}

// DAGRunRetention is how long a run history keeps its finished runs.
type DAGRunRetention struct {
	// Days is the age past which a finished run is removed.
	Days int
	// KeepRuns marks a history that keeps a number of runs, which no
	// removal by age touches.
	KeepRuns bool
	// KeepNewest is how many of the newest runs a removal by age leaves,
	// whatever their age.
	KeepNewest int
}

// NewDAGRunRetention returns the retention of the runs of dag on a server
// that keeps runs for serverDays. The server's days never shorten the DAG's.
// A DAG with a restart policy keeps its ir.RestartRecentRuns newest runs: its
// next run follows them, and they record whether an operator stopped it.
func NewDAGRunRetention(dag *ir.DAG, serverDays int) DAGRunRetention {
	service := dag.RestartPolicy.Enabled()
	days, runs := ir.HistRetention(dag.HistRetentionDays, dag.HistRetentionRuns, service)
	if runs > 0 {
		return DAGRunRetention{KeepRuns: true}
	}
	retention := DAGRunRetention{Days: max(days, serverDays)}
	if service {
		retention.KeepNewest = ir.RestartRecentRuns
	}
	return retention
}

// Merge returns the retention of a history that two DAGs share: the longer
// of the two, and a number of runs when either keeps one.
func (r DAGRunRetention) Merge(other DAGRunRetention) DAGRunRetention {
	return DAGRunRetention{
		Days:       max(r.Days, other.Days),
		KeepRuns:   r.KeepRuns || other.KeepRuns,
		KeepNewest: max(r.KeepNewest, other.KeepNewest),
	}
}

// DAGRunRemoval is a top-level run that a removal by age found expired.
type DAGRunRemoval struct {
	DAGRun ir.DAGRunRef
	// Status is the latest status of the run.
	Status *ir.DAGRunStatus
	// SubStatuses are the latest statuses of its sub-runs.
	SubStatuses []*ir.DAGRunStatus
}

// DAGRunRemovalHooks are called for each run a removal by age removes, while
// no attempt of the run can be created.
type DAGRunRemovalHooks struct {
	// Prepare is called before the run is removed. An error keeps the run.
	// A dry run does not call it.
	Prepare func(ctx context.Context, removal DAGRunRemoval) error
	// Removed is called once the run is removed, and in a dry run for each
	// run that would be. Its error is reported, and the run still counts as
	// removed.
	Removed func(ctx context.Context, removal DAGRunRemoval) error
}

// DAGRunExpiryRequest selects the expired runs of one DAG.
type DAGRunExpiryRequest struct {
	Name string
	// OlderThan is the time before which a run was created and last
	// updated to count as expired.
	OlderThan TimeInUTC
	DryRun    bool
	Hooks     DAGRunRemovalHooks
}

// DAGRunExpiryResult counts what a removal by age did.
type DAGRunExpiryResult struct {
	Removed int
	// Skipped counts the expired runs that hold no status to judge them by.
	Skipped int
	// Failed counts the expired runs that could not be read or removed.
	Failed int
}

// DAGRunSweepRequest describes a removal by age over every run history.
type DAGRunSweepRequest struct {
	Now TimeInUTC
	// ServerDays is the server's retention: no history keeps its runs for
	// fewer days.
	ServerDays int
	// Definitions is the retention of each defined DAG by name. A history
	// without one keeps what its newest run recorded.
	Definitions map[string]DAGRunRetention
	Hooks       DAGRunRemovalHooks
}

// DAGRunSweepResult counts what a sweep did.
type DAGRunSweepResult struct {
	DAGRunExpiryResult
	// Unknown counts the histories left alone because neither a definition
	// nor a run tells their retention.
	Unknown int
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
	// SharedStores are stores whose runs also write to the artifact root.
	// Their runs keep their entries, as the runs of the store do. They may
	// repeat each other or the store itself.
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
	// RetentionDays is the server's retention of finished runs. A DAG
	// keeps its runs at least this long, and 0 leaves each DAG its own.
	RetentionDays   int
	RemovalEnqueuer DAGRunRemovalEnqueuer
	// EphemeralStore holds ephemeral runs apart from the history. Without it
	// the repository cannot create an ephemeral run.
	EphemeralStore DAGRunStore
	// Conversations and EphemeralConversations keep the agent conversations
	// of the root runs of the store and of the ephemeral store. Without
	// them the repository keeps no conversation.
	Conversations          dagrun.ConversationStore
	EphemeralConversations dagrun.ConversationStore
	// ResumeWatches keeps the watches of manual actions whose runs are about
	// to resume. Without it such a resume is not watched.
	ResumeWatches dagrun.ResumeWatchStore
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
	// Ephemeral creates the run in the ephemeral store, where no listing,
	// retention pass or event reaches it. It applies only to a new root run.
	Ephemeral bool
}

// newRoot reports whether the options create a new root run, rather than a
// retry or a child run, which follow a root that already exists.
func (o DAGRunCreateAttemptOptions) newRoot() bool {
	return !o.Retry && o.RootDAGRun.Zero()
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
	// FromRetriedOutcome makes the update count as a change from the outcome
	// that a queued retry replaced, as ir.DAGRunStatus.Retried holds it, rather
	// than from the expected status. So its event does not announce that
	// outcome again, and a root that it ends from a wait has the sub-DAG-runs
	// that wait with it ended, as a stop of the wait ends them.
	FromRetriedOutcome bool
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
