// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dispatch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

var (
	ErrDispatchTaskNotFound                   = errors.New("dispatch task claim not found")
	ErrDispatchAdmissionNotFound              = errors.New("dispatch admission not found")
	ErrDispatchAdmissionConflict              = errors.New("dispatch admission conflict")
	ErrDispatchAdmissionLivenessNotConfigured = errors.New("dispatch admission liveness not configured")
	ErrDAGRunLeaseNotFound                    = errors.New("dag-run lease not found")
	ErrDAGRunLeaseConflict                    = errors.New("dag-run lease identity conflict")
	ErrActiveRunNotFound                      = errors.New("active distributed run not found")
	ErrWorkerHeartbeatNotFound                = errors.New("worker heartbeat not found")
)

// DefaultStaleWorkerHeartbeatThreshold is the default duration after which a
// worker heartbeat is no longer considered healthy.
const DefaultStaleWorkerHeartbeatThreshold = 30 * time.Second

// CoordinatorEndpoint identifies a coordinator instance that owns a
// distributed task or run.
type CoordinatorEndpoint struct {
	ID   string `json:"id,omitempty"`
	Host string `json:"host,omitempty"`
	Port int    `json:"port,omitempty"`
}

// DispatchTaskClaim describes a worker poller's attempt to claim a shared
// distributed task.
type DispatchTaskClaim struct {
	WorkerID     string
	PollerID     string
	Labels       map[string]string
	Owner        CoordinatorEndpoint
	ClaimTimeout time.Duration
	// ConnectionConsumers are the connection consumers the worker runs. It
	// claims only a task whose consumers it all runs.
	ConnectionConsumers []string
	// Namespaces is set for a worker that runs the tasks of every namespace.
	// Without it, the worker claims only tasks of the default namespace's own
	// DAGs.
	Namespaces bool
}

// ClaimedDispatchTask is a shared pending task that has been claimed by a
// specific worker poller and must be acknowledged before execution begins.
type ClaimedDispatchTask struct {
	Task       *DispatchTask
	ClaimToken string
	ClaimedAt  time.Time
	WorkerID   string
	PollerID   string
	Owner      CoordinatorEndpoint
}

// DispatchAdmissionRequest describes a queue admission reservation request.
type DispatchAdmissionRequest struct {
	QueueName             string
	MaxConcurrency        int
	NonAdmissionOccupancy int
	AttemptKey            string
	AttemptID             string
	DAGRun                ir.DAGRunRef
	StaleThreshold        time.Duration
	// Namespace is the namespace whose queue QueueName names. Queues of the
	// same name in two namespaces are counted apart.
	Namespace NamespaceScope
}

// DispatchAdmissionRejectReason identifies why a reservation was not granted.
type DispatchAdmissionRejectReason string

const (
	DispatchAdmissionRejectedDuplicate  DispatchAdmissionRejectReason = "duplicate"
	DispatchAdmissionRejectedNoCapacity DispatchAdmissionRejectReason = "no_capacity"
)

// DispatchAdmissionDecision is the durable queue admission result.
type DispatchAdmissionDecision struct {
	Reserved         bool
	Reason           DispatchAdmissionRejectReason
	ReservationToken string
}

// DispatchAdmissionBindRequest describes a coordinator bind for a reservation.
type DispatchAdmissionBindRequest struct {
	ReservationToken string
	Task             *DispatchTask
}

// DispatchAdmissionStore reserves queue capacity and binds reservations to tasks.
type DispatchAdmissionStore interface {
	ReserveAdmission(ctx context.Context, req DispatchAdmissionRequest) (*DispatchAdmissionDecision, error)
	BindAdmission(ctx context.Context, req DispatchAdmissionBindRequest) error
	ReleaseAdmissionToken(ctx context.Context, reservationToken string) error
	FinalizeAdmissionAttempt(ctx context.Context, attemptKey string) error
	CleanupAdmissions(ctx context.Context, staleThreshold time.Duration) error
}

// DispatchTaskStore manages the shared distributed dispatch queue.
type DispatchTaskStore interface {
	Enqueue(ctx context.Context, task *DispatchTask) error
	ClaimNext(ctx context.Context, claim DispatchTaskClaim) (*ClaimedDispatchTask, error)
	GetClaim(ctx context.Context, claimToken string) (*ClaimedDispatchTask, error)
	ReleaseClaim(ctx context.Context, claimToken string) error
	DeleteClaim(ctx context.Context, claimToken string) error
	// MarkClaimLeasing marks the claim claimToken as having an acceptance
	// that writes the attempt's lease, so the claim's expiry does not
	// return its task to the queue meanwhile. It returns
	// [ErrDispatchTaskNotFound] when the claim is gone.
	MarkClaimLeasing(ctx context.Context, claimToken string) error
	ListBundleDigests(ctx context.Context) ([]string, error)
	// CountOutstandingByQueue counts the pending and claimed tasks of
	// scope's runs in the queue queueName, or in every queue when it is
	// empty.
	CountOutstandingByQueue(ctx context.Context, scope NamespaceScope, queueName string, claimTimeout time.Duration) (int, error)
	HasOutstandingAttempt(ctx context.Context, attemptKey string, claimTimeout time.Duration) (bool, error)
	// HasOutstandingAttemptUncached is HasOutstandingAttempt read from the
	// shared records, so it sees tasks other coordinators queued since the
	// store last reconciled its cache.
	HasOutstandingAttemptUncached(ctx context.Context, attemptKey string) (bool, error)
	// NamespaceTask returns a pending, held, or claimed task that starts or
	// retries a run of the namespace with the given ID, or of its library
	// DAGs, including tasks other coordinators queued since the store last
	// reconciled its cache. It returns nil when there is none.
	NamespaceTask(ctx context.Context, namespaceID string) (*DispatchTask, error)
	// ListExpiredHeld returns the pending tasks whose HoldUntil has passed at
	// now. They are no longer claimable; the coordinator fails their runs and
	// removes them with DeletePending.
	ListExpiredHeld(ctx context.Context, now time.Time) ([]*DispatchTask, error)
	// ListStalePending returns the pending tasks, held ones aside, enqueued
	// before cutoff. They stay claimable; the coordinator removes, with
	// DeletePending, the ones whose runs no longer await them.
	ListStalePending(ctx context.Context, cutoff time.Time) ([]*DispatchTask, error)
	// ListBoundPending returns the pending tasks bound to a worker node, and
	// those that resume a sub DAG-run, held ones aside, enqueued before
	// cutoff.
	ListBoundPending(ctx context.Context, cutoff time.Time) ([]*DispatchTask, error)
	// ExpirePending ends the wait of the pending task of an attempt, enqueued
	// before cutoff, at now: the task becomes unclaimable and ListExpiredHeld
	// returns it, with reason, which must not be empty, as its ExpiredReason.
	// It reports false when no such task remains to expire, as when a worker
	// claimed it first or it was requeued at or after cutoff, and is
	// repeatable for a task already expired.
	ExpirePending(ctx context.Context, attemptKey, reason string, cutoff, now time.Time) (bool, error)
	// DeletePending removes the pending task of an attempt, if any. A task
	// already claimed is left alone.
	DeletePending(ctx context.Context, attemptKey string) error
	// NotifyLeaseRelease tells the store that a run's lease was removed, so
	// its next read sees the tasks other coordinators claimed or finished
	// since the store last reconciled its cache.
	NotifyLeaseRelease()
}

// ResumesSubRun reports whether the task continues a waiting sub DAG-run that
// any matching worker may take: one that resumes, or one that waits on the way
// to the sub DAG-run that a person acted on.
func (t *DispatchTask) ResumesSubRun() bool {
	if t.ParentDAGRunID == "" || t.TargetWorkerID != "" || t.PreviousStatus == nil {
		return false
	}
	if t.PreviousStatus.Status == ir.Queued && t.PreviousStatus.Resume {
		return true
	}
	path, err := dagrun.ParseRetryPath(t.RetryPath)
	return err == nil && path.ContinuesRuns() && t.PreviousStatus.Status == ir.Waiting
}

// WorkerHeartbeatRecord is the shared presence record for a worker.
type WorkerHeartbeatRecord struct {
	WorkerID        string            `json:"workerId"`
	Labels          map[string]string `json:"labels,omitempty"`
	Stats           *WorkerStats      `json:"stats,omitempty"`
	LastHeartbeatAt int64             `json:"lastHeartbeatAt"`
	// Host names the machine the worker runs on; empty when unknown.
	Host string `json:"host,omitempty"`
	// Machine is the worker's latest machine sample; nil when the worker
	// sends none.
	Machine *MachineSample `json:"machine,omitempty"`
	// Version is the Dagu version the worker runs; empty when it reports none.
	Version string `json:"version,omitempty"`
	// ConnectionTokens is set when the worker runs any connection consumer,
	// for a reader that predates ConnectionConsumers.
	ConnectionTokens bool `json:"connectionTokens,omitempty"`
	// ConnectionConsumers are the connection consumers the worker runs.
	ConnectionConsumers []string `json:"connectionConsumers,omitempty"`
	// Namespaces is set for a worker that runs the tasks of every namespace.
	// The keys of namespaces in these records keep their old name, project,
	// so releases on either side of the rename read each other's records.
	Namespaces bool `json:"projects,omitempty"`
	// SharesScreen is set for a worker that sends its screen when asked to.
	SharesScreen bool `json:"sharesScreen,omitempty"`
	// Connection is how the heartbeat reached the coordinator; empty when
	// a coordinator that predates it wrote the record.
	Connection WorkerConnection `json:"connection,omitempty"`
	// PlaintextReason is why a plaintext worker uses h2c.
	PlaintextReason string `json:"plaintextReason,omitempty"`
	// Environment is where the worker runs: host, container, or
	// kubernetes. Empty when the worker reports none.
	Environment string `json:"environment,omitempty"`
	// CertificateID is the worker certificate the heartbeat arrived with,
	// or empty for a worker on the peer token.
	CertificateID string `json:"certificateId,omitempty"`
	// InviteID is the invite that certificate names.
	InviteID string `json:"inviteId,omitempty"`
	// SandboxHost is the folder of the named sandboxes of the worker's host,
	// which the worker manages when the server asks; nil for a worker that
	// does not.
	SandboxHost *SandboxHost `json:"sandboxHost,omitempty"`
}

// SandboxHost is the folder of the named sandboxes of a worker's host.
type SandboxHost struct {
	// ID is the folder's ID, which every process that shares it reports.
	ID string `json:"id"`
	// Name is what people know the host by.
	Name string `json:"name"`
	// Ready is set once the host passed its check.
	Ready bool `json:"ready,omitempty"`
}

// WorkerConnection is how a worker's heartbeat reaches the coordinator.
type WorkerConnection string

const (
	// WorkerConnectionCertificate is TLS with a worker certificate.
	WorkerConnectionCertificate WorkerConnection = "certificate"
	// WorkerConnectionTLS is TLS without a worker certificate.
	WorkerConnectionTLS WorkerConnection = "tls"
	// WorkerConnectionPlaintext is h2c.
	WorkerConnectionPlaintext WorkerConnection = "plaintext"
)

// MachineSample is a reading of the resources of the machine a worker runs
// on, or of its container when the container has limits. A part whose
// reading failed is nil.
type MachineSample struct {
	// CPUs counts the machine's logical CPUs, and CPULimit the CPUs the
	// container may use, zero without a limit.
	CPUs     int     `json:"cpus,omitempty"`
	CPULimit float64 `json:"cpuLimit,omitempty"`
	// CPUPercent is how busy the CPUs were over the last minute, from 0 to
	// 100 of CPULimit when there is one, and CPUPeakPercent the highest
	// sample in that minute.
	CPUPercent     *float64      `json:"cpuPercent,omitempty"`
	CPUPeakPercent *float64      `json:"cpuPeakPercent,omitempty"`
	Memory         *MachineUsage `json:"memory,omitempty"`
	// Disk is the disk that holds the data directory, and LogDisk the one
	// that holds the log directory when that is another disk.
	Disk    *MachineUsage `json:"disk,omitempty"`
	LogDisk *MachineUsage `json:"logDisk,omitempty"`
	Load    *MachineLoad  `json:"load,omitempty"`
}

// MachineUsage is how much of a memory or a disk is in use.
type MachineUsage struct {
	UsedPercent float64 `json:"usedPercent"`
	UsedBytes   uint64  `json:"usedBytes"`
	TotalBytes  uint64  `json:"totalBytes"`
	// Limited is set for the memory of a container with a memory limit.
	Limited bool `json:"limited,omitempty"`
	// InodesUsedPercent is nil where the filesystem does not say.
	InodesUsedPercent *float64 `json:"inodesUsedPercent,omitempty"`
}

// MachineLoad is the system load averaged over 1, 5, and 15 minutes.
type MachineLoad struct {
	Load1  float64 `json:"load1"`
	Load5  float64 `json:"load5"`
	Load15 float64 `json:"load15"`
}

// WorkerStats describes worker poller capacity and running distributed tasks.
type WorkerStats struct {
	TotalPollers int32          `json:"totalPollers,omitempty"`
	BusyPollers  int32          `json:"busyPollers,omitempty"`
	RunningTasks []*RunningTask `json:"runningTasks,omitempty"`
}

// RunningTask describes one task currently executing on a worker.
type RunningTask struct {
	DAGRunID         string `json:"dagRunId,omitempty"`
	DAGName          string `json:"dagName,omitempty"`
	StartedAt        int64  `json:"startedAt,omitempty"`
	RootDAGRunName   string `json:"rootDagRunName,omitempty"`
	RootDAGRunID     string `json:"rootDagRunId,omitempty"`
	ParentDAGRunName string `json:"parentDagRunName,omitempty"`
	ParentDAGRunID   string `json:"parentDagRunId,omitempty"`
	AttemptKey       string `json:"attemptKey,omitempty"`
	// Namespace is the namespace whose run the task runs.
	Namespace NamespaceScope `json:"project,omitzero"`
}

// LastHeartbeatTime returns the last heartbeat as a time.
func (r WorkerHeartbeatRecord) LastHeartbeatTime() time.Time {
	if r.LastHeartbeatAt == 0 {
		return time.Time{}
	}
	return time.UnixMilli(r.LastHeartbeatAt).UTC()
}

// WorkerHeartbeatFresh reports whether a worker heartbeat is within the given freshness threshold.
func WorkerHeartbeatFresh(record WorkerHeartbeatRecord, now time.Time, staleThreshold time.Duration) bool {
	if staleThreshold <= 0 {
		return false
	}
	lastHeartbeat := record.LastHeartbeatTime()
	return !lastHeartbeat.IsZero() && now.Sub(lastHeartbeat) <= staleThreshold
}

// WorkerHeartbeatMatches reports whether a worker satisfies the selector and target worker requirements.
func WorkerHeartbeatMatches(record WorkerHeartbeatRecord, selector map[string]string, targetWorkerID string) bool {
	if targetWorkerID != "" && record.WorkerID != targetWorkerID {
		return false
	}
	return ir.MatchWorkerSelector(record.Labels, selector)
}

// RunsConnectionConsumers reports whether a worker that runs the connection
// consumers have runs each of need.
func RunsConnectionConsumers(have, need []string) bool {
	for _, consumer := range need {
		if !slices.Contains(have, consumer) {
			return false
		}
	}
	return true
}

// WorkerHeartbeatStore persists shared worker presence across coordinators.
type WorkerHeartbeatStore interface {
	Upsert(ctx context.Context, record WorkerHeartbeatRecord) error
	Get(ctx context.Context, workerID string) (*WorkerHeartbeatRecord, error)
	List(ctx context.Context) ([]WorkerHeartbeatRecord, error)
	DeleteStale(ctx context.Context, before time.Time) (int, error)
}

// RunStarter is who started a run on a worker. The zero value is the server.
type RunStarter struct {
	// CertificateID is the worker certificate that dispatched the run, unless
	// the coordinator's records showed that a run of that worker calls its DAG.
	CertificateID string `json:"certificateId,omitempty"`
	// CallPath is how the worker says that the run came about.
	CallPath ir.CallPath `json:"callPath,omitzero"`
}

// DAGRunLease is the shared liveness record for an accepted worker claim.
type DAGRunLease struct {
	AttemptKey            string              `json:"attemptKey"`
	DAGRun                ir.DAGRunRef        `json:"dagRun"`
	Root                  ir.DAGRunRef        `json:"root,omitzero"`
	AttemptID             string              `json:"attemptId"`
	ProfileName           string              `json:"profileName,omitempty"`
	QueueName             string              `json:"queueName"`
	WorkerID              string              `json:"workerId"`
	Owner                 CoordinatorEndpoint `json:"owner"`
	ClaimToken            string              `json:"claimToken,omitempty"`
	WorkspaceBundleDigest string              `json:"workspaceBundleDigest,omitempty"`
	// CertificateID is the worker certificate the claim was accepted with,
	// or empty for a worker on the peer token or a lease that a
	// coordinator predating it wrote.
	CertificateID string `json:"certificateId,omitempty"`
	// Starter is who started the run. It is nil in a lease that a coordinator
	// predating it wrote, and a worker certificate then gets no identity token
	// (Spec 116).
	Starter *RunStarter `json:"starter,omitempty"`
	// StopRequested is set once a removal with stop asked the attempt to
	// stop.
	StopRequested   bool  `json:"stopRequested,omitempty"`
	ClaimedAt       int64 `json:"claimedAt"`
	LastHeartbeatAt int64 `json:"lastHeartbeatAt"`
	// Namespace is the namespace whose run the claim runs.
	Namespace NamespaceScope `json:"project,omitzero"`
}

// MatchesClaim reports whether the lease identifies the worker claim.
func (l *DAGRunLease) MatchesClaim(claimKey, workerID string) bool {
	return l != nil && claimKey != "" && workerID != "" &&
		l.AttemptKey == claimKey && l.WorkerID == workerID
}

// LastHeartbeatTime returns the last run heartbeat time.
func (l DAGRunLease) LastHeartbeatTime() time.Time {
	if l.LastHeartbeatAt == 0 {
		return time.Time{}
	}
	return time.UnixMilli(l.LastHeartbeatAt).UTC()
}

// IsFresh reports whether the lease is still alive.
func (l DAGRunLease) IsFresh(now time.Time, staleThreshold time.Duration) bool {
	if staleThreshold <= 0 || l.LastHeartbeatAt == 0 {
		return false
	}
	return now.Sub(l.LastHeartbeatTime()) < staleThreshold
}

// DAGRunLeaseStore persists live worker-claim leases.
type DAGRunLeaseStore interface {
	Upsert(ctx context.Context, lease DAGRunLease) error
	Touch(ctx context.Context, attemptKey string, observedAt time.Time) error
	Delete(ctx context.Context, attemptKey string) error
	Get(ctx context.Context, attemptKey string) (*DAGRunLease, error)
	ListByQueue(ctx context.Context, queueName string) ([]DAGRunLease, error)
	ListAll(ctx context.Context) ([]DAGRunLease, error)
	// RequestStop marks the lease of attemptKey as asked to stop when, as
	// the mark is written, it names the worker certificate certificateID,
	// and reports whether it did. A lease that names another certificate
	// or none, or that is gone, stays as it is.
	RequestStop(ctx context.Context, attemptKey, certificateID string) (bool, error)
}

// LeaseReleaseWatcher reports the removal of run leases, including those
// another process removes.
type LeaseReleaseWatcher interface {
	// WatchReleases calls onRelease after a lease is removed, until ctx ends
	// or the returned stop function is called. Several removals may share
	// one call, and a removal may go unreported, so a caller must not rely
	// on the calls alone.
	WatchReleases(ctx context.Context, onRelease func()) (stop func(), err error)
}

// ActiveDistributedRun is the durable active-set record for a remote attempt.
type ActiveDistributedRun struct {
	AttemptKey string       `json:"attemptKey"`
	DAGRun     ir.DAGRunRef `json:"dagRun"`
	Root       ir.DAGRunRef `json:"root,omitzero"`
	AttemptID  string       `json:"attemptId"`
	WorkerID   string       `json:"workerId"`
	Status     ir.Status    `json:"status"`
	UpdatedAt  int64        `json:"updatedAt"`
	// Namespace is the namespace whose run the attempt runs.
	Namespace NamespaceScope `json:"project,omitzero"`
}

// ActiveDistributedRunStore persists the coordinator-owned active distributed
// attempt index used by the zombie detector.
type ActiveDistributedRunStore interface {
	Upsert(ctx context.Context, record ActiveDistributedRun) error
	Delete(ctx context.Context, attemptKey string) error
	Get(ctx context.Context, attemptKey string) (*ActiveDistributedRun, error)
	ListAll(ctx context.Context) ([]ActiveDistributedRun, error)
}

// IsRemoteWorkerID reports whether the status originated from a distributed
// worker instead of the local process runtime.
func IsRemoteWorkerID(workerID string) bool {
	return workerID != "" && workerID != "local"
}

// AttemptKeyForStatus resolves the authoritative attempt key for a persisted
// status. When older statuses omit AttemptKey, it is regenerated from the
// stored DAG-run identity and attempt ID.
func AttemptKeyForStatus(status *ir.DAGRunStatus, fallbackAttemptID string) string {
	if status == nil {
		return ""
	}
	if status.AttemptKey != "" {
		return status.AttemptKey
	}

	attemptID := status.AttemptID
	if attemptID == "" {
		attemptID = fallbackAttemptID
	}
	if attemptID == "" {
		return ""
	}

	root := status.Root
	if root.Zero() {
		// Older root-run snapshots may omit Root entirely, but legacy sub-DAG
		// snapshots can also be missing Root/AttemptKey. Reconstructing a
		// self-rooted key is only safe when the status has no parent.
		if !status.Parent.Zero() {
			return ""
		}
		root = status.DAGRun()
	}

	return ir.GenerateAttemptKey(root.Name, root.ID, status.Name, status.DAGRunID, attemptID)
}

// LeaseMatchesStatus reports whether the lease still authoritatively belongs to
// the exact distributed attempt represented by the persisted status.
func LeaseMatchesStatus(
	lease *DAGRunLease,
	status *ir.DAGRunStatus,
	fallbackAttemptID string,
	now time.Time,
	staleThreshold time.Duration,
) bool {
	if lease == nil || status == nil {
		return false
	}
	if !lease.IsFresh(now, staleThreshold) {
		return false
	}
	return LeaseIdentityMatchesStatus(lease, status, fallbackAttemptID)
}

// LeaseIdentityMatchesStatus reports whether the lease belongs to the same
// persisted distributed attempt as status, independent of freshness.
func LeaseIdentityMatchesStatus(
	lease *DAGRunLease,
	status *ir.DAGRunStatus,
	fallbackAttemptID string,
) bool {
	if lease == nil || status == nil {
		return false
	}
	attemptKey := AttemptKeyForStatus(status, fallbackAttemptID)
	if attemptKey != "" && lease.AttemptKey != attemptKey {
		return false
	}

	attemptID := status.AttemptID
	if attemptID == "" {
		attemptID = fallbackAttemptID
	}
	if attemptID != "" && lease.AttemptID != "" && lease.AttemptID != attemptID {
		return false
	}

	if status.DAGRunID != "" && lease.DAGRun != status.DAGRun() {
		return false
	}
	if !status.Root.Zero() && !lease.Root.Zero() && lease.Root != status.Root {
		return false
	}
	if status.WorkerID != "" && lease.WorkerID != "" && lease.WorkerID != status.WorkerID {
		return false
	}

	return true
}

// DistributedLeaseExpiredReason is the canonical failure reason for a
// distributed attempt that lost authoritative worker ownership.
func DistributedLeaseExpiredReason(workerID string) string {
	return fmt.Sprintf(
		"distributed run lease expired: worker %s accepted the task claim but stopped reporting to the owner coordinator",
		workerID,
	)
}
