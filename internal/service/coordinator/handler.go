// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/agentsession"
	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/cmn/artifactpath"
	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/inventory"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	profilepkg "github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	runtimeexec "github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/transform"
	"github.com/dagucloud/dagu/v2/internal/runtime/workspacebundle"
	secretpkg "github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/dagucloud/dagu/v2/internal/spec"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type workerInfo struct {
	workerID    string
	pollerID    string
	taskChan    chan *coordinatorv1.Task
	labels      map[string]string
	connectedAt time.Time

	connectionConsumers []string
	// namespaces is set for a poller that runs every namespace's tasks.
	namespaces bool
}

type heartbeatInfo struct {
	workerID        string
	labels          map[string]string
	stats           *coordinatorv1.WorkerStats
	lastHeartbeatAt time.Time
	version         string

	connectionConsumers []string
	connection          peerConnection
	environment         coordinatorv1.HostEnvironment
	// namespaces is the heartbeat's namespaces flag.
	namespaces bool
	// sharesScreen is the heartbeat's shares_screen flag.
	sharesScreen bool
	sandboxHost  *coordinatorv1.SandboxHost

	host string
	// certificateID is the worker certificate the heartbeat arrived with,
	// inviteID the invite it names, and certificatePass the latest pass to
	// its record, which the following heartbeats with that certificate and
	// host share.
	certificateID   string
	inviteID        string
	certificatePass *certificatePass
}

// certificatePass is a heartbeat's pass to its certificate's record. The
// heartbeats that follow share it, so a failed pass is retried by the next
// of them, and a newer pass is another value.
type certificatePass struct {
	// recheckAt is when the next heartbeat passes again. h.mu guards it.
	recheckAt time.Time
}

// defaultStaleHeartbeatThreshold is the default duration after which a worker's heartbeat is considered stale.
const defaultStaleHeartbeatThreshold = dispatch.DefaultStaleWorkerHeartbeatThreshold

// defaultStaleLeaseThreshold is the shared default duration after which a
// distributed run's lease is considered stale.
const defaultStaleLeaseThreshold = dagrun.DefaultStaleLeaseThreshold

// Dispatch wakes every waiting poller immediately, so the poll wait is only a
// fallback for pending records that arrive without an in-process wake, such
// as reservations recycled after expiry or tasks enqueued through another
// coordinator instance. The cap bounds idle timer wakeups per poller.
const (
	defaultDispatchPollInitialWait = 250 * time.Millisecond
	defaultDispatchPollMaxWait     = 5 * time.Second
	workspaceBundleTTL             = time.Hour
	workspaceBundleCleanupInterval = time.Hour
)

// defaultLeaseRefreshWriteInterval is the maximum interval between persisted
// heartbeat-driven lease refreshes for a running distributed task.
const defaultLeaseRefreshWriteInterval = 5 * time.Second

// runHeartbeatRepairTimeout bounds stale-failure repair work that should
// survive caller cancellation after a lease heartbeat has already succeeded.
const runHeartbeatRepairTimeout = 5 * time.Second

const (
	remoteAttemptRejectedLeaseInactive = "stale attempt: lease no longer active"
	remoteAttemptRejectedSuperseded    = "stale attempt: superseded by newer attempt"
	remoteAttemptRejectedTerminal      = "stale attempt: run already terminal"
	remoteAttemptRejectedManualAction  = "stale attempt: completed manual action changed"
	remoteAttemptRejectedSubRun        = "the worker cannot continue a sub DAG-run in its process: upgrade the worker"
)

var (
	errDispatchConflict             = errors.New("dispatch conflicts with the attempt it names")
	errDispatchSuperseded           = errors.New("dispatch names an attempt that is no longer the latest of its run")
	errNoAvailableWorkers           = errors.New("no available workers")
	errNoMatchingWorkers            = errors.New("no workers match the required selector")
	errNoConnectionWorkers          = fmt.Errorf("%w: the DAG declares connections, which no matching worker supports; upgrade the matching workers", errNoMatchingWorkers)
	errNoIdentityWorkers            = fmt.Errorf("%w: the DAG uses an identity, which no matching worker supports; upgrade the matching workers", errNoMatchingWorkers)
	errNoNamespaceWorkers           = fmt.Errorf("%w: the run belongs to another namespace than the default one, and no matching worker has namespaces on", errNoMatchingWorkers)
	errNoAgentRunWorkers            = noMatchError("no worker runs agent.run: upgrade the matching workers")
	errNoChatWorkers                = noMatchError("no worker runs chat steps: upgrade the matching workers")
	errNoSandboxWorkers             = noMatchError(`no matching worker can run a sandbox; "dagu sandbox check" on the host of a worker tells what it lacks`)
	errNoHoldWorkers                = noMatchError("no matching worker can hold steps, and a step of the run is on hold: upgrade the matching workers")
	errNoLiveRetryWorkers           = noMatchError("no matching worker can retry a step of a child run while the root run is running: upgrade the matching workers")
	errRunHeartbeatRepairSkipped    = errors.New("run heartbeat repair skipped")
	errManualActionCheckpointChange = errors.New("completed manual action checkpoint changed")
)

// noMatchError is a refusal for want of a matching worker whose message, as
// Spec 091 states it, leaves out the text of errNoMatchingWorkers.
type noMatchError string

func (e noMatchError) Error() string { return string(e) }

func (noMatchError) Unwrap() error { return errNoMatchingWorkers }

type preparedDispatchAttempt struct {
	attempt      dagrun.Attempt
	newlyCreated bool
	// admitted is set when an earlier dispatch of the attempt reached the
	// queue or a worker, so this one has nothing to add.
	admitted bool
	// holdsIdentity is set when the dispatched definition uses an identity.
	holdsIdentity bool
}

// handoffFailedPrefix starts the error of an attempt whose dispatch the
// coordinator rolled back before any worker took it. A repeat of that
// dispatch admits the attempt again.
const handoffFailedPrefix = "failed to hand off distributed task to a worker"

// dispatchAttemptIDPattern bounds a caller-assigned attempt ID to characters
// safe in a file name on every platform.
var dispatchAttemptIDPattern = regexp.MustCompile(`^[-a-zA-Z0-9_]{1,64}$`)

type runClaim struct {
	attemptID  string
	attemptKey string
	lease      *dispatch.DAGRunLease
}

// runLockSet retains a per-run lock only while callers hold or wait for it.
type runLockSet struct {
	mu      sync.Mutex
	entries map[string]*runLock
}

type runLock struct {
	mu   sync.Mutex
	refs int
}

func (s *runLockSet) lock(dagRunID string) *runLock {
	s.mu.Lock()
	if s.entries == nil {
		s.entries = make(map[string]*runLock)
	}
	entry := s.entries[dagRunID]
	if entry == nil {
		entry = &runLock{}
		s.entries[dagRunID] = entry
	}
	entry.refs++
	s.mu.Unlock()

	entry.mu.Lock()
	return entry
}

func (s *runLockSet) unlock(dagRunID string, entry *runLock) {
	entry.mu.Unlock()

	s.mu.Lock()
	entry.refs--
	if entry.refs == 0 {
		delete(s.entries, dagRunID)
	}
	s.mu.Unlock()
}

type Handler struct {
	coordinatorv1.UnimplementedCoordinatorServiceServer

	mu             sync.Mutex
	waitingPollers map[string]*workerInfo    // pollerID -> worker info
	heartbeats     map[string]*heartbeatInfo // workerID -> heartbeat info
	owner          dispatch.CoordinatorEndpoint
	screens        *screenHub
	sandboxCalls   *sandboxCalls
	// sandboxCallWait is how long a sandbox call waits for its worker.
	sandboxCallWait time.Duration

	dispatchWakeMu          sync.Mutex
	dispatchWakeCh          chan struct{}
	dispatchWakeGeneration  int64
	dispatchPollInitialWait time.Duration
	dispatchPollMaxWait     time.Duration

	// Optional worker runtime services.
	defaults                  NamespaceStores                    // Stores of the default namespace's own DAGs' runs
	namespaces                NamespaceSource                    // Stores of the other namespaces' runs
	workspaceBundleDir        string                             // Root for immutable task workspace bundles and staging
	workspaceBundleStore      *workspacebundle.Store             // For immutable task workspace bundles
	dispatchTaskStore         dispatch.DispatchTaskStore         // Shared distributed dispatch queue
	dispatchAdmissionStore    dispatch.DispatchAdmissionStore    // Shared distributed admission state
	workerHeartbeatStore      dispatch.WorkerHeartbeatStore      // Shared worker presence
	dagRunLeaseStore          dispatch.DAGRunLeaseStore          // Shared distributed run leases
	activeDistributedRunStore dispatch.ActiveDistributedRunStore // Shared active distributed attempt index
	connectionStore           connection.Store                   // Connections that runs on workers declare
	connectionTokens          broker.Source                      // Access tokens of those connections
	connectionsEnabled        bool                               // Whether experimental_connections is on
	modelGateway              *aigateway.Gateway                 // Model gateway of the steps on workers; nil serves none
	mcpGateway                runctx.MCPGateway                  // MCP gateway of the steps on workers; nil serves none
	mcpAttempts               mcpAttempts                        // State of the MCP gateway for each attempt
	mcpStepWait               time.Duration                      // Overrides mcpStartWait when positive
	relayRecheckInterval      time.Duration                      // How often an open relay stream checks its lease; 0 is the default
	relayOpenTimeout          time.Duration                      // How long a relay stream may take to send its open message; 0 is the default
	relayStreams              relayStreams                       // Open relay streams of each attempt
	relayLocalURLs            bool                               // Tests only: the relay calls a base URL that is local to this host
	skillTransfers            skillTransfers                     // Open transfers of skill files and their count per attempt
	namespacesEnabled         bool                               // Resolve secrets and profiles without workspace layers
	workerNodes               *workerNodeRecorder                // Records workers that set an ID as nodes
	h2cCallers                *H2CCallers                        // Hosts that called over h2c; nil lists none
	joinReadiness             JoinReadinessConfig                // Settings reported by GetJoinReadiness
	hostProbe                 hostProbe                          // Where this process runs, for GetJoinReadiness
	peerCA                    *PeerCA                            // Signs worker certificates; nil without built-in TLS
	workerInvites             persis.WorkerInviteStore           // Invites that admit enrollments
	workerCertificates        persis.WorkerCertificateStore      // Records of issued worker certificates
	removals                  workerRemovals                     // Certificates in removal, refused or given no task
	peerMaintenance           sync.WaitGroup                     // The removal reread and the daily prune
	removalStarted            chan struct{}                      // Wakes the stop deadlines for a new one
	stops                     stopDeadlineState                  // The progress of each stop deadline
	clock                     func() time.Time                   // The time removals and certificate heartbeats use
	removalReread             time.Duration                      // How often the removals are reread

	// Open attempts cache for status persistence
	attemptsMu   sync.RWMutex
	openAttempts map[string]dagrun.Attempt // run key (see runKey) -> open attempt

	// Serializes status writes and repairs for each DAG run.
	runLocks runLockSet

	// Serializes the admission of dispatches for each DAG run, so a repeat
	// sees what an earlier call stored.
	admissionLocks runLockSet

	// Running attempts whose run data or lease was found missing, and those
	// that a heartbeat has told their worker to cancel.
	missingRuns   attemptTracker
	missingLeases attemptTracker
	cancelsSent   attemptTracker

	// commandBells tells which running attempts have commands to look for.
	commandBells commandBells

	// Stale heartbeat threshold - configurable
	staleHeartbeatThreshold time.Duration

	// Stale lease threshold - configurable
	staleLeaseThreshold time.Duration

	// How long a dispatch waits for a matching worker; 0 refuses at once.
	workerWaitTimeout time.Duration

	// startedAt is when the handler was created. A coordinator that just
	// started has not heard its workers' heartbeats yet, so it judges none
	// gone before a grace has passed.
	startedAt time.Time

	// Zombie detector shutdown synchronization
	zombieDetectorMu      sync.Mutex
	zombieDetectorStarted bool
	zombieDetectorDone    chan struct{}

	// cleanupCursors pick, for each worker, the namespace whose agent session
	// cleanups its claim checks besides the default namespace's.
	cleanupCursors cleanupCursors

	// admission, while closed, gives pollers no task; nil admits.
	admission *intake.Gate

	eventSourceInstance string
}

// HandlerConfig holds configuration for creating a Handler.
type HandlerConfig struct {
	// DAGRunRepository provides application access to persisted DAG-run statuses.
	// Required for worker status reporting.
	DAGRunRepository *persis.DAGRunRepository

	// LogDir is the directory for streamed worker log storage.
	// Required for worker log streaming.
	LogDir string

	// ArtifactDir is the directory for streamed worker artifact storage.
	// Required for worker artifact streaming.
	ArtifactDir string

	// StateStore is the persistent DAG state store used by state RPCs.
	StateStore dagrun.StateStore

	// WorkspaceBundleDir stores immutable task workspace bundles by digest.
	WorkspaceBundleDir string

	// Owner identifies this coordinator instance for shared task ownership.
	Owner dispatch.CoordinatorEndpoint

	// DispatchTaskStore is the shared store for distributed pending tasks.
	DispatchTaskStore dispatch.DispatchTaskStore

	// DispatchAdmissionStore reserves and binds distributed queue admission.
	DispatchAdmissionStore dispatch.DispatchAdmissionStore

	// WorkerHeartbeatStore is the shared store for worker presence.
	WorkerHeartbeatStore dispatch.WorkerHeartbeatStore

	// DAGRunLeaseStore is the shared store for active distributed attempt leases.
	DAGRunLeaseStore dispatch.DAGRunLeaseStore

	// ActiveDistributedRunStore is the shared store for the coordinator-owned
	// active distributed attempt index used by zombie detection.
	ActiveDistributedRunStore dispatch.ActiveDistributedRunStore

	// DAGRepository serves DAG definitions for the GetDAG RPC.
	// Optional - when nil, GetDAG returns Unimplemented.
	DAGRepository *persis.DAGRepository

	// SecretStore resolves Dagu-managed secret registry refs for workers.
	// Optional - when nil, ResolveSecretReference returns FailedPrecondition.
	SecretStore secretpkg.Store

	// ProfileStore resolves runtime profiles for workers.
	// Optional - when nil, ResolveRuntimeProfile returns FailedPrecondition.
	ProfileStore profilepkg.Store

	// ConnectionStore and ConnectionTokens answer the connection tokens of
	// runs on workers. Optional - when either is nil,
	// ResolveConnectionToken returns Unavailable.
	ConnectionStore  connection.Store
	ConnectionTokens broker.Source
	// ConnectionsEnabled answers connection tokens. While it is off,
	// ResolveConnectionToken refuses every request with PermissionDenied.
	ConnectionsEnabled bool
	// ModelGateway serves the model requests of steps on workers (Spec
	// 094). Optional - when nil, RelayModelRequest refuses each request
	// with connection_unavailable.
	ModelGateway *aigateway.Gateway
	// MCPGateway serves the listings and calls of the MCP servers of steps
	// on workers (Spec 095). Optional - when nil, ListMCPTools and
	// CallMCPTool refuse each request with gateway_unavailable.
	MCPGateway runctx.MCPGateway
	// IdentitySigner signs the identity tokens of the default namespace's runs
	// on workers (Spec 116). Optional - when nil, AdmitIdentities and
	// MintIdentityToken refuse every request.
	IdentitySigner *identity.Signer
	// SkillsDir is the skills directory of the default namespace, from which
	// FetchSkillFiles serves the skills of its steps on workers. Optional -
	// when empty, FetchSkillFiles refuses each request of the namespace.
	SkillsDir string
	// Namespaces finds the stores of the runs of the namespaces other than the
	// default namespace's own DAGs, which the fields above hold. Optional -
	// when nil, a call that addresses another namespace is refused.
	Namespaces NamespaceSource

	// NamespacesEnabled resolves secrets and runtime profiles in the
	// namespace alone: the workspace a request names adds no layer.
	NamespacesEnabled bool

	// NodeInventory finds the namespace's inventory nodes for runs on workers.
	// Optional - when nil, ResolveNodes and node secret refs return
	// FailedPrecondition.
	NodeInventory inventory.Store

	// TrustedHostKeys finds the host keys trusted for inventory nodes.
	// Optional - when nil, ResolveNodes answers no trusted keys.
	TrustedHostKeys runctx.TrustedHostKeys

	// AgentSessionCleanupQueue stores provider cleanup claimed by owning workers.
	AgentSessionCleanupQueue *agentsession.CleanupQueue

	// WorkerNodeStore records the workers that are nodes (RFC 012).
	// Optional - when nil, no worker node is recorded.
	WorkerNodeStore inventory.WorkerNodeStore

	// JoinReadiness holds the settings that GetJoinReadiness reports.
	JoinReadiness JoinReadinessConfig

	// H2CCallers is what GetH2CCallers lists. Optional - when nil, it lists
	// none.
	H2CCallers *H2CCallers

	// PeerCA signs the certificates Enroll issues. Without it, the invite
	// calls and Enroll fail with FailedPrecondition, and WorkerInviteStore
	// and WorkerCertificateStore are unused.
	PeerCA *PeerCA

	// WorkerInviteStore keeps the invites that admit enrollments.
	WorkerInviteStore persis.WorkerInviteStore

	// WorkerCertificateStore records the certificates Enroll issues.
	WorkerCertificateStore persis.WorkerCertificateStore

	// StaleHeartbeatThreshold is the duration after which a worker's heartbeat
	// is considered stale. Defaults to 30 seconds if not set.
	StaleHeartbeatThreshold time.Duration

	// StaleLeaseThreshold is the duration after which a distributed run's
	// lease is considered stale (worker stopped pushing status). Defaults to 90 seconds.
	StaleLeaseThreshold time.Duration

	// WorkerWaitTimeout is how long a dispatch with no healthy matching worker
	// is held, as a queued run, for such a worker to register. 0 refuses the
	// dispatch at once, which is also the default.
	WorkerWaitTimeout time.Duration

	// EventService persists coordinator-originated event envelopes.
	EventService *eventstore.Service

	// EventSourceInstance identifies this coordinator instance in event envelopes.
	EventSourceInstance string
}

// applyDefaults sets default values for optional fields.
func (c *HandlerConfig) applyDefaults() {
	if c.StaleHeartbeatThreshold == 0 {
		c.StaleHeartbeatThreshold = defaultStaleHeartbeatThreshold
	}
	if c.StaleLeaseThreshold == 0 {
		c.StaleLeaseThreshold = defaultStaleLeaseThreshold
	}
}

// NewHandler creates a new Handler with the given configuration.
func NewHandler(cfg HandlerConfig) *Handler {
	cfg.applyDefaults()
	var bundleStore *workspacebundle.Store
	if cfg.WorkspaceBundleDir != "" {
		bundleStore = workspacebundle.NewStore(cfg.WorkspaceBundleDir, workspacebundle.DefaultLimits())
	}
	dispatchAdmissionStore := cfg.DispatchAdmissionStore
	if dispatchAdmissionStore == nil {
		if admissionStore, ok := cfg.DispatchTaskStore.(dispatch.DispatchAdmissionStore); ok {
			dispatchAdmissionStore = admissionStore
		}
	}
	h := &Handler{
		waitingPollers:            make(map[string]*workerInfo),
		heartbeats:                make(map[string]*heartbeatInfo),
		dispatchWakeCh:            make(chan struct{}),
		dispatchPollInitialWait:   defaultDispatchPollInitialWait,
		dispatchPollMaxWait:       defaultDispatchPollMaxWait,
		openAttempts:              make(map[string]dagrun.Attempt),
		owner:                     cfg.Owner,
		screens:                   newScreenHub(),
		sandboxCalls:              newSandboxCalls(),
		sandboxCallWait:           SandboxCallWait,
		namespaces:                cfg.Namespaces,
		workspaceBundleDir:        cfg.WorkspaceBundleDir,
		workspaceBundleStore:      bundleStore,
		dispatchTaskStore:         cfg.DispatchTaskStore,
		dispatchAdmissionStore:    dispatchAdmissionStore,
		workerHeartbeatStore:      cfg.WorkerHeartbeatStore,
		dagRunLeaseStore:          cfg.DAGRunLeaseStore,
		activeDistributedRunStore: cfg.ActiveDistributedRunStore,
		connectionStore:           cfg.ConnectionStore,
		connectionTokens:          cfg.ConnectionTokens,
		connectionsEnabled:        cfg.ConnectionsEnabled,
		modelGateway:              cfg.ModelGateway,
		mcpGateway:                cfg.MCPGateway,
		namespacesEnabled:         cfg.NamespacesEnabled,
		workerNodes:               newWorkerNodeRecorder(cfg.WorkerNodeStore),
		h2cCallers:                cfg.H2CCallers,
		joinReadiness:             cfg.JoinReadiness,
		hostProbe:                 systemHostProbe(),
		peerCA:                    cfg.PeerCA,
		workerInvites:             cfg.WorkerInviteStore,
		workerCertificates:        cfg.WorkerCertificateStore,
		clock:                     time.Now,
		startedAt:                 time.Now(),
		removalReread:             removalRereadInterval,
		removalStarted:            make(chan struct{}, 1),
		staleHeartbeatThreshold:   cfg.StaleHeartbeatThreshold,
		staleLeaseThreshold:       cfg.StaleLeaseThreshold,
		workerWaitTimeout:         cfg.WorkerWaitTimeout,
		eventSourceInstance:       cfg.EventSourceInstance,
		defaults: NamespaceStores{
			DAGRunRepository:         cfg.DAGRunRepository,
			LogDir:                   cfg.LogDir,
			ArtifactDir:              cfg.ArtifactDir,
			StateStore:               cfg.StateStore,
			DAGRepository:            cfg.DAGRepository,
			SecretStore:              cfg.SecretStore,
			ProfileStore:             cfg.ProfileStore,
			NodeInventory:            cfg.NodeInventory,
			TrustedHostKeys:          cfg.TrustedHostKeys,
			AgentSessionCleanupQueue: cfg.AgentSessionCleanupQueue,
			EventService:             cfg.EventService,
			IdentitySigner:           cfg.IdentitySigner,
			SkillsDir:                cfg.SkillsDir,
		},
	}
	h.removals.now = func() time.Time { return h.clock() }
	h.mcpAttempts.leaseGone = h.mcpLeaseGone
	return h
}

// eventContext returns ctx recording run events in the event store of the
// namespace ctx addresses.
func (h *Handler) eventContext(ctx context.Context) context.Context {
	return eventstore.WithContext(ctx, h.stores(ctx).EventService, eventstore.Source{
		Service:  eventstore.SourceServiceCoordinator,
		Instance: h.eventSourceInstance,
	})
}

func (h *Handler) dispatchWakeSnapshot() (int64, <-chan struct{}) {
	h.dispatchWakeMu.Lock()
	defer h.dispatchWakeMu.Unlock()
	if h.dispatchWakeCh == nil {
		h.dispatchWakeCh = make(chan struct{})
	}
	return h.dispatchWakeGeneration, h.dispatchWakeCh
}

func (h *Handler) notifyDispatchAvailable() {
	h.dispatchWakeMu.Lock()
	defer h.dispatchWakeMu.Unlock()
	if h.dispatchWakeCh == nil {
		h.dispatchWakeCh = make(chan struct{})
	}
	h.dispatchWakeGeneration++
	close(h.dispatchWakeCh)
	h.dispatchWakeCh = make(chan struct{})
}

func (h *Handler) waitForDispatchPollRetry(ctx context.Context, pollerID string, observedGeneration int64, wait time.Duration) (bool, error) {
	generation, wakeCh := h.dispatchWakeSnapshot()
	if generation != observedGeneration {
		return true, nil
	}
	timer := time.NewTimer(jitterDispatchPollWait(wait, pollerID, generation))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-wakeCh:
		return true, nil
	case <-timer.C:
		return false, nil
	}
}

func jitterDispatchPollWait(wait time.Duration, pollerID string, generation int64) time.Duration {
	if wait <= 0 {
		return 0
	}
	spread := wait / 10
	if spread <= 0 {
		return wait
	}
	hash := int64(1469598103934665603)
	hash ^= generation
	for i := 0; i < len(pollerID); i++ {
		hash ^= int64(pollerID[i])
		hash *= 1099511628211
	}
	if hash < 0 {
		hash = ^hash
	}
	return wait + time.Duration(hash%(spread.Nanoseconds()+1))
}

func nextDispatchPollWait(current, maxWait time.Duration) time.Duration {
	if current <= 0 {
		return maxWait
	}
	next := current * 2
	if next <= 0 || next > maxWait {
		return maxWait
	}
	return next
}

// SetAdmission makes Poll hand out no task while gate refuses admission,
// as when none is pending. It is called before the coordinator serves.
func (h *Handler) SetAdmission(gate *intake.Gate) {
	h.admission = gate
}

// Close cleans up all resources held by the handler.
// This should be called during coordinator shutdown.
func (h *Handler) Close(ctx context.Context) {
	h.attemptsMu.Lock()
	defer h.attemptsMu.Unlock()

	for dagRunID, attempt := range h.openAttempts {
		if err := attempt.Close(ctx); err != nil {
			logger.Warn(ctx, "Failed to close attempt during handler shutdown",
				tag.RunID(dagRunID), tag.Error(err))
		}
		delete(h.openAttempts, dagRunID)
	}
}

// Poll implements long polling - workers wait until a task is available
func (h *Handler) Poll(ctx context.Context, req *coordinatorv1.PollRequest) (*coordinatorv1.PollResponse, error) {
	if req.PollerId == "" {
		return nil, status.Error(codes.InvalidArgument, "poller_id is required")
	}
	if req.Namespaces && !h.servesNamespaces() {
		// The worker takes no task from a coordinator without namespaces.
		return &coordinatorv1.PollResponse{}, nil
	}
	if h.dispatchTaskStore == nil {
		// Backward-compatible single-coordinator fallback for tests and legacy
		// in-memory coordination paths.
		h.mu.Lock()
		taskChan := make(chan *coordinatorv1.Task, 1)
		h.waitingPollers[req.PollerId] = &workerInfo{
			workerID:    req.WorkerId,
			pollerID:    req.PollerId,
			taskChan:    taskChan,
			labels:      req.Labels,
			connectedAt: time.Now(),

			connectionConsumers: h.workerConnectionConsumers(ctx, req.ConnectionConsumers, req.ConnectionTokens),
			namespaces:          req.Namespaces && h.servesNamespaces(),
		}
		h.mu.Unlock()

		select {
		case task := <-taskChan:
			h.mu.Lock()
			delete(h.waitingPollers, req.PollerId)
			h.mu.Unlock()
			if task != nil {
				task.WorkerId = req.WorkerId
				task.AgentRun = true
				task.McpGateway = true
			}
			return &coordinatorv1.PollResponse{Task: task, Namespaces: h.servesNamespaces()}, nil
		case <-ctx.Done():
			h.mu.Lock()
			delete(h.waitingPollers, req.PollerId)
			h.mu.Unlock()
			return nil, ctx.Err()
		}
	}

	cert := h.callerCertificate(ctx)
	consumers := h.workerConnectionConsumers(ctx, req.ConnectionConsumers, req.ConnectionTokens)
	pollWait := h.dispatchPollInitialWait
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		observedGeneration, _ := h.dispatchWakeSnapshot()
		if cert != nil {
			// A revocation during the long poll ends it.
			removal, removed := h.removals.get(cert.Subject.CommonName)
			if removal.State == persis.WorkerCertificateRevoked {
				return nil, status.Error(codes.Unauthenticated, removedWorkerMessage)
			}
			// A removing worker gets no new task, so it waits as when none
			// is pending.
			if removed {
				if _, err := h.waitForDispatchPollRetry(ctx, req.PollerId, observedGeneration, h.dispatchPollMaxWait); err != nil {
					return nil, err
				}
				continue
			}
		}
		if _, closed := h.admission.Closed(); closed {
			if _, err := h.waitForDispatchPollRetry(ctx, req.PollerId, observedGeneration, h.dispatchPollMaxWait); err != nil {
				return nil, err
			}
			continue
		}
		claimed, err := h.dispatchTaskStore.ClaimNext(ctx, dispatch.DispatchTaskClaim{
			WorkerID:     req.WorkerId,
			PollerID:     req.PollerId,
			Labels:       req.Labels,
			Owner:        h.owner,
			ClaimTimeout: h.staleLeaseThreshold,

			ConnectionConsumers: consumers,
			Namespaces:          req.Namespaces && h.servesNamespaces(),
		})
		if err != nil {
			return nil, status.Error(codes.Internal, "failed to claim task: "+err.Error())
		}
		if claimed != nil && claimed.Task != nil && cert != nil {
			// A removal that this coordinator applied while it claimed the
			// task takes the task back before the worker sees it.
			if removal, removed := h.removals.get(cert.Subject.CommonName); removed {
				if err := h.dispatchTaskStore.ReleaseClaim(context.WithoutCancel(ctx), claimed.ClaimToken); err != nil && !errors.Is(err, dispatch.ErrDispatchTaskNotFound) {
					logger.Warn(ctx, "Failed to return a removing worker's task to the queue", tag.WorkerID(req.WorkerId), tag.Error(err))
				}
				if removal.State == persis.WorkerCertificateRevoked {
					return nil, status.Error(codes.Unauthenticated, removedWorkerMessage)
				}
				continue
			}
		}
		if claimed != nil && claimed.Task != nil {
			// Admission that closed during the claim takes the task back.
			if _, closed := h.admission.Closed(); closed {
				if err := h.dispatchTaskStore.ReleaseClaim(context.WithoutCancel(ctx), claimed.ClaimToken); err != nil && !errors.Is(err, dispatch.ErrDispatchTaskNotFound) {
					logger.Warn(ctx, "Failed to return a task to the queue after admission closed", tag.WorkerID(req.WorkerId), tag.Error(err))
				}
				continue
			}
			claimed.Task.WorkerID = req.WorkerId
			task, err := convert.DispatchTaskToProto(claimed.Task)
			if err != nil {
				releaseCtx := context.WithoutCancel(ctx)
				if releaseErr := h.dispatchTaskStore.ReleaseClaim(releaseCtx, claimed.ClaimToken); releaseErr != nil && !errors.Is(releaseErr, dispatch.ErrDispatchTaskNotFound) {
					return nil, status.Error(codes.Internal, fmt.Sprintf("failed to encode claimed task: %v; failed to release task claim: %v", err, releaseErr))
				}
				return nil, status.Error(codes.Internal, "failed to encode claimed task: "+err.Error())
			}
			task.AgentRun = true
			task.McpGateway = true
			return &coordinatorv1.PollResponse{Task: task, Namespaces: h.servesNamespaces()}, nil
		}

		woke, err := h.waitForDispatchPollRetry(ctx, req.PollerId, observedGeneration, pollWait)
		if err != nil {
			return nil, err
		}
		if woke {
			pollWait = h.dispatchPollInitialWait
			continue
		}
		pollWait = nextDispatchPollWait(pollWait, h.dispatchPollMaxWait)
	}
}

// Dispatch tries to send a task to a waiting poller
// It fails if no pollers are available or no workers match the selector
func (h *Handler) Dispatch(ctx context.Context, req *coordinatorv1.DispatchRequest) (*coordinatorv1.DispatchResponse, error) {
	ctx = h.eventContext(ctx)
	if req.Task == nil {
		return nil, status.Error(codes.InvalidArgument, "task is required")
	}
	ctx, err := h.inNamespaceOf(ctx, req.Task.GetNamespace())
	if err != nil {
		return nil, err
	}
	// The worker, which knows no namespace by name, gives the name to its
	// sandboxes of the run.
	req.Task.NamespaceName = h.stores(ctx).Name
	admissionToken := strings.TrimSpace(req.AdmissionReservationToken)

	// Validate task.Definition is provided - required for distributed execution
	if req.Task.Definition == "" {
		return nil, status.Error(codes.InvalidArgument, "task.Definition is required for distributed execution")
	}
	if req.Task.AttemptId != "" && !dispatchAttemptIDPattern.MatchString(req.Task.AttemptId) {
		return nil, status.Error(codes.InvalidArgument, "invalid task.AttemptId")
	}
	if req.Task.PreviousStatus != nil {
		if _, err := convert.ProtoToDAGRunStatus(req.Task.PreviousStatus); err != nil {
			return nil, status.Error(codes.InvalidArgument, "invalid previous status of the task: "+err.Error())
		}
	}
	if err := h.ensureWorkspaceBundle(ctx, req.Task); err != nil {
		return nil, err
	}

	logger.Info(ctx, "Handler Dispatch called",
		tag.RunID(req.Task.DagRunId),
		tag.Target(req.Task.Target),
		slog.String("operation", req.Task.Operation.String()),
	)

	if h.dispatchTaskStore == nil {
		if admissionToken != "" {
			return nil, status.Error(codes.FailedPrecondition, "admission reservation requires dispatch task storage")
		}
		// Without the shared queue a handoff leaves no record to recognize a
		// repeat by, so each call prepares an attempt of its own.
		req.Task.AttemptId = ""
		needs := loadTaskNeeds(ctx, req.Task)
		needs.apply(req.Task)
		if err := h.ensureWaitingWorkerAvailability(ctx, req.Task.WorkerSelector, req.Task.TargetWorkerId, needs); err != nil {
			return nil, status.Error(dispatchErrorCode(err), err.Error())
		}
		if err := h.prepareTaskFiles(ctx, req.Task); err != nil {
			return nil, err
		}

		var prepared *preparedDispatchAttempt
		if h.stores(ctx).DAGRunRepository != nil {
			var err error
			prepared, err = h.prepareAttemptForDispatch(ctx, req.Task)
			if err != nil {
				return nil, status.Error(prepareAttemptErrorCode(err), "failed to prepare attempt: "+err.Error())
			}
		} else {
			h.ensureTaskAttemptMetadata(req.Task)
		}
		if prepared != nil {
			h.dropWaitingBundle(ctx, req.Task)
			if err := withChatStepMessages(ctx, prepared.attempt, req.Task); err != nil {
				h.markPreparedAttemptDispatchFailed(ctx, req.Task, prepared, err)
				return nil, status.Error(codes.Internal, err.Error())
			}
		}

		if err := h.dispatchToWaitingPoller(ctx, req.Task); err != nil {
			h.markPreparedAttemptDispatchFailed(ctx, req.Task, prepared, err)
			return nil, status.Error(dispatchErrorCode(err), err.Error())
		}
		return &coordinatorv1.DispatchResponse{}, nil
	}
	if h.stores(ctx).DAGRunRepository == nil {
		return nil, status.Error(codes.FailedPrecondition, "distributed dispatch requires DAG run storage")
	}
	if admissionToken != "" && h.dispatchAdmissionStore == nil {
		return nil, status.Error(codes.FailedPrecondition, "dispatch admission store is not configured")
	}

	admission := h.admissionLocks.lock(h.runKey(ctx, req.Task.DagRunId))
	defer h.admissionLocks.unlock(h.runKey(ctx, req.Task.DagRunId), admission)

	healthyWorkers, err := h.listHealthyWorkers(ctx)
	if err != nil {
		return nil, status.Error(codes.Internal, "failed to list workers: "+err.Error())
	}
	needs := sync.OnceValue(func() taskNeeds { return loadTaskNeeds(ctx, req.Task) })
	shortfall := workerShortfall(healthyWorkers, req.Task, needs)
	// A repeat of an admitted dispatch needs no worker now, so a shortfall
	// does not refuse it.
	if shortfall != nil && (req.Task.BoundNode != "" || !h.holdsDispatch(req.Task)) {
		admitted, err := h.admittedRepeat(ctx, req.Task, false)
		if err != nil {
			return nil, status.Error(prepareAttemptErrorCode(err), "failed to prepare attempt: "+err.Error())
		}
		if admitted {
			return &coordinatorv1.DispatchResponse{}, nil
		}
	}
	// A run bound to a worker node fails at once while its worker is offline,
	// in removal, or too old for the run's connections, rather than waiting
	// for it (RFC 013 §Matching).
	// The removal state comes first and is read from the store, since this
	// coordinator's copy may not hold another coordinator's removal yet. A
	// repeat of a dispatch admitted before the removal still goes through,
	// also one admitted on another coordinator, so the repeat is looked up
	// in the store too: the refusal ends the run.
	if req.Task.BoundNode != "" {
		removing, readErr := h.workerInRemoval(ctx, req.Task.TargetWorkerId)
		if removing || readErr != nil {
			admitted, err := h.admittedRepeat(ctx, req.Task, true)
			if err != nil {
				return nil, status.Error(prepareAttemptErrorCode(err), "failed to prepare attempt: "+err.Error())
			}
			if admitted {
				return &coordinatorv1.DispatchResponse{}, nil
			}
			if readErr != nil {
				return nil, status.Error(codes.Unavailable, "failed to read the worker's removal state; try again")
			}
			return nil, status.Errorf(codes.FailedPrecondition, "worker node %q is being removed", req.Task.BoundNode)
		}
	}
	if shortfall != nil && req.Task.BoundNode != "" {
		if errors.Is(shortfall, errNoConnectionWorkers) || errors.Is(shortfall, errNoIdentityWorkers) || errors.Is(shortfall, errNoAgentRunWorkers) ||
			errors.Is(shortfall, errNoChatWorkers) || errors.Is(shortfall, errNoSandboxWorkers) || errors.Is(shortfall, errNoHoldWorkers) ||
			errors.Is(shortfall, errNoLiveRetryWorkers) || errors.Is(shortfall, errNoNamespaceWorkers) {
			return nil, status.Errorf(codes.FailedPrecondition, "worker node %q: %v", req.Task.BoundNode, shortfall)
		}
		return nil, status.Errorf(codes.FailedPrecondition, "worker node %q is offline", req.Task.BoundNode)
	}
	if shortfall != nil && !h.holdsDispatch(req.Task) {
		return nil, status.Error(dispatchErrorCode(shortfall), shortfall.Error())
	}
	needs().apply(req.Task)
	if err := h.prepareTaskFiles(ctx, req.Task); err != nil {
		h.releaseAdmissionToken(ctx, admissionToken)
		return nil, err
	}

	prepared, err := h.prepareAttemptForDispatch(ctx, req.Task)
	if err != nil {
		h.releaseAdmissionToken(ctx, admissionToken)
		return nil, status.Error(prepareAttemptErrorCode(err), "failed to prepare attempt: "+err.Error())
	}
	if prepared != nil && prepared.admitted {
		logger.Info(ctx, "Dispatch repeats an admitted attempt",
			tag.RunID(req.Task.DagRunId),
			tag.AttemptKey(req.Task.AttemptKey),
		)
		return &coordinatorv1.DispatchResponse{}, nil
	}
	// A repeat, which returned above, must not remove what the run it repeats
	// has kept since.
	h.dropWaitingBundle(ctx, req.Task)
	starter, err := h.startDispatch(ctx, req.Task, prepared)
	if err != nil {
		h.markPreparedAttemptDispatchFailed(ctx, req.Task, prepared, err)
		h.releaseAdmissionToken(ctx, admissionToken)
		return nil, status.Error(prepareAttemptErrorCode(err), err.Error())
	}
	if prepared != nil {
		err = withChatStepMessages(ctx, prepared.attempt, req.Task)
	}
	if err != nil {
		h.markPreparedAttemptDispatchFailed(ctx, req.Task, prepared, err)
		h.releaseAdmissionToken(ctx, admissionToken)
		return nil, status.Error(codes.Internal, err.Error())
	}
	dispatchTask, err := convert.ProtoToDispatchTask(req.Task)
	if err != nil {
		h.markPreparedAttemptDispatchFailed(ctx, req.Task, prepared, err)
		h.releaseAdmissionToken(ctx, admissionToken)
		return nil, status.Error(codes.Internal, "failed to encode task: "+err.Error())
	}
	dispatchTask.Starter = starter
	if shortfall != nil {
		// The run is queued before the task is stored, so a worker that
		// registers in between cannot have its first status overwritten.
		dispatchTask.HoldUntil = time.Now().Add(h.workerWaitTimeout).UTC()
		if err := h.markPreparedAttemptHeld(ctx, req.Task, prepared, shortfall); err != nil {
			h.markPreparedAttemptDispatchFailed(ctx, req.Task, prepared, err)
			h.releaseAdmissionToken(ctx, admissionToken)
			return nil, status.Error(codes.Internal, "failed to queue task for a worker: "+err.Error())
		}
	}
	if err := h.enqueueOrBindDispatchTask(ctx, admissionToken, dispatchTask); err != nil {
		h.markPreparedAttemptDispatchFailed(ctx, req.Task, prepared, err)
		h.releaseAdmissionToken(ctx, admissionToken)
		return nil, status.Error(dispatchBindErrorCode(err), "failed to enqueue task: "+err.Error())
	}
	h.notifyDispatchAvailable()
	return &coordinatorv1.DispatchResponse{}, nil
}

func (h *Handler) ensureWorkspaceBundle(ctx context.Context, task *coordinatorv1.Task) error {
	digest := task.WorkspaceBundleDigest
	if digest == "" {
		return nil
	}
	if !workspacebundle.ValidDigest(digest) {
		return status.Error(codes.InvalidArgument, "invalid workspace bundle digest")
	}
	if h.workspaceBundleStore == nil {
		return status.Error(codes.FailedPrecondition, "workspace bundle storage is not configured")
	}
	exists, err := h.workspaceBundleStore.Touch(ctx, digest)
	if err != nil {
		return status.Error(workspaceBundleTouchErrorCode(err), "failed to verify workspace bundle: "+err.Error())
	}
	if !exists {
		return status.Error(codes.NotFound, "workspace bundle is missing or corrupt")
	}
	return nil
}

func workspaceBundleTouchErrorCode(err error) codes.Code {
	switch {
	case errors.Is(err, context.Canceled):
		return codes.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return codes.DeadlineExceeded
	case errors.Is(err, dirlock.ErrLockConflict),
		errors.Is(err, dirlock.ErrNotLocked),
		errors.Is(err, dirlock.ErrLockNotHeld):
		return codes.Unavailable
	default:
		return codes.Internal
	}
}

// prepareTaskFiles gives task the bundle with the files that its run uses.
func (h *Handler) prepareTaskFiles(ctx context.Context, task *coordinatorv1.Task) error {
	if err := h.prepareDispatchTaskWorkspace(ctx, task); err != nil {
		return err
	}
	return h.restoreWaitingBundle(ctx, task)
}

func (h *Handler) prepareDispatchTaskWorkspace(ctx context.Context, task *coordinatorv1.Task) error {
	if task == nil || task.WorkspaceBundleDigest != "" || strings.TrimSpace(task.Definition) == "" {
		return nil
	}

	candidate, err := loadDispatchWorkspaceDAG(ctx, task, []byte(task.Definition), "")
	if err != nil {
		return status.Error(codes.InvalidArgument, "invalid dispatch DAG definition for workspace preparation: "+err.Error())
	}
	if !runtimeexec.HasDAGFileDependencies(candidate) {
		return nil
	}
	if h.stores(ctx).DAGRepository == nil {
		return status.Errorf(codes.FailedPrecondition, "DAG repository is not configured for dependency-bearing task %q", task.Target)
	}
	if h.workspaceBundleStore == nil || strings.TrimSpace(h.workspaceBundleDir) == "" {
		return status.Error(codes.FailedPrecondition, "workspace bundle store is not configured")
	}

	authoritative, err := h.stores(ctx).DAGRepository.GetDetails(ctx, task.Target, persis.DAGLoadOptions{})
	if err != nil {
		code := codes.Internal
		if errors.Is(err, persis.ErrDAGNotFound) {
			code = codes.FailedPrecondition
		}
		return status.Error(code, fmt.Sprintf("failed to load authoritative DAG %q: %v", task.Target, err))
	}
	if !bytes.Equal(authoritative.YamlData, []byte(task.Definition)) {
		return status.Errorf(codes.FailedPrecondition, "named DAG %q changed after remote resolution; reload the DAG and retry dispatch", task.Target)
	}
	authoritativeSource := strings.TrimSpace(authoritative.SourceFile)
	if authoritativeSource == "" {
		return status.Errorf(codes.FailedPrecondition, "authoritative DAG %q does not have a source file for dependency resolution", task.Target)
	}

	dag, err := loadDispatchWorkspaceDAG(ctx, task, authoritative.YamlData, authoritativeSource)
	if err != nil {
		return status.Error(codes.FailedPrecondition, "failed to rebuild authoritative DAG for workspace preparation: "+err.Error())
	}
	desc, archivePath, err := runtimeexec.PrepareDAGWorkspaceFile(ctx, dag, h.workspaceBundleDir)
	if err != nil {
		return status.Error(codes.FailedPrecondition, "failed to prepare authoritative DAG workspace: "+err.Error())
	}
	if desc == nil {
		return nil
	}
	defer func() { _ = fileutil.Remove(archivePath) }()

	archive, err := os.Open(archivePath) //nolint:gosec // archivePath is created by PrepareDAGWorkspaceFile.
	if err != nil {
		return status.Error(codes.Internal, "failed to open prepared DAG workspace: "+err.Error())
	}
	putErr := h.workspaceBundleStore.PutReader(ctx, *desc, archive)
	closeErr := archive.Close()
	if putErr != nil {
		return status.Error(codes.Internal, "failed to store prepared DAG workspace: "+putErr.Error())
	}
	if closeErr != nil {
		return status.Error(codes.Internal, "failed to close prepared DAG workspace: "+closeErr.Error())
	}

	task.WorkspaceBundleDigest = desc.Digest
	task.WorkspaceBundleSize = desc.Size
	task.WorkspaceBundleDagPath = desc.DAGPath
	task.WorkspaceBundleOriginalRef = desc.OriginalRef
	task.WorkspaceBundleResolvedRef = desc.ResolvedRef
	return nil
}

func loadDispatchWorkspaceDAG(ctx context.Context, task *coordinatorv1.Task, definition []byte, sourceFile string) (*ir.DAG, error) {
	loadOpts, err := taskDefinitionLoadOptionsWithParams(task)
	if err != nil {
		return nil, err
	}
	if sourceFile != "" {
		return spec.LoadYAMLAt(ctx, definition, sourceFile, append(loadOpts, spec.WithSourceFile(sourceFile))...)
	}
	return spec.LoadYAML(ctx, definition, loadOpts...)
}

// taskDefinitionLoadOptions returns the options to parse the definition of a
// task. Its relative paths start at the directory of its source file, as for the
// process that dispatched it. The steps take the skills that the task carries,
// so the coordinator reads no skills directory and records the skills the run
// received.
func taskDefinitionLoadOptions(task *coordinatorv1.Task) []spec.LoadOption {
	loadOpts := []spec.LoadOption{
		spec.WithName(task.Target),
		spec.WithSourceFile(task.SourceFile),
		spec.WithSkills(convert.SkillsFromTask(task)),
	}
	if task.BaseConfig != "" {
		loadOpts = append(loadOpts, spec.WithBaseConfigContent([]byte(task.BaseConfig)))
	}
	return loadOpts
}

// taskDefinitionLoadOptionsWithParams returns the task's load options with
// its admitted queue and its run's params: the task's own, else on a retry
// those of the run it retries.
func taskDefinitionLoadOptionsWithParams(task *coordinatorv1.Task) ([]spec.LoadOption, error) {
	loadOpts := append(taskDefinitionLoadOptions(task), spec.WithQueue(task.QueueName))
	if task.Params != "" {
		return append(loadOpts, spec.WithParams(task.Params)), nil
	}
	if task.Operation == coordinatorv1.Operation_OPERATION_RETRY && task.PreviousStatus != nil {
		previousStatus, err := convert.ProtoToDAGRunStatus(task.PreviousStatus)
		if err != nil {
			return nil, fmt.Errorf("decode previous task status: %w", err)
		}
		if len(previousStatus.ParamsList) > 0 {
			loadOpts = append(loadOpts, spec.WithParams(spec.QuoteRuntimeParams(previousStatus.ParamsList, nil)))
		}
	}
	return loadOpts, nil
}

func dispatchBindErrorCode(err error) codes.Code {
	if errors.Is(err, dispatch.ErrDispatchAdmissionNotFound) ||
		errors.Is(err, dispatch.ErrDispatchAdmissionConflict) {
		return codes.FailedPrecondition
	}
	return codes.Internal
}

func (h *Handler) enqueueOrBindDispatchTask(ctx context.Context, admissionToken string, task *dispatch.DispatchTask) error {
	if admissionToken == "" {
		return h.dispatchTaskStore.Enqueue(ctx, task)
	}
	return h.dispatchAdmissionStore.BindAdmission(ctx, dispatch.DispatchAdmissionBindRequest{
		ReservationToken: admissionToken,
		Task:             task,
	})
}

func (h *Handler) releaseAdmissionToken(ctx context.Context, token string) {
	if token == "" || h.dispatchAdmissionStore == nil {
		return
	}
	err := h.dispatchAdmissionStore.ReleaseAdmissionToken(context.WithoutCancel(ctx), token)
	if err == nil ||
		errors.Is(err, dispatch.ErrDispatchAdmissionConflict) ||
		errors.Is(err, dispatch.ErrDispatchAdmissionNotFound) {
		return
	}
	logger.Warn(ctx, "Failed to release dispatch admission reservation",
		tag.Error(err),
	)
}

func (h *Handler) finalizeAdmissionForStatus(ctx context.Context, status *ir.DAGRunStatus, attemptID string) {
	if h.dispatchAdmissionStore == nil || status == nil ||
		(status.Status != ir.Waiting && !status.Status.IsTerminal()) {
		return
	}
	attemptKey := dispatch.AttemptKeyForStatus(status, attemptID)
	if attemptKey == "" {
		return
	}
	if err := h.dispatchAdmissionStore.FinalizeAdmissionAttempt(context.WithoutCancel(ctx), attemptKey); err != nil {
		logger.Warn(ctx, "Failed to finalize dispatch admission",
			tag.AttemptKey(attemptKey),
			tag.Error(err),
		)
	}
}

func (h *Handler) finalizeAdmissionForAttempt(ctx context.Context, attempt dagrun.Attempt) {
	if h.dispatchAdmissionStore == nil || attempt == nil {
		return
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		logger.Warn(ctx, "Failed to read status for dispatch admission finalization",
			tag.Error(err),
		)
		return
	}
	h.finalizeAdmissionForStatus(ctx, status, attempt.ID())
}

func queueDispatchStatusForTask(task *coordinatorv1.Task) (*ir.DAGRunStatus, error) {
	if task == nil || task.Operation != coordinatorv1.Operation_OPERATION_RETRY || task.PreviousStatus == nil {
		return nil, nil
	}

	status, err := convert.ProtoToDAGRunStatus(task.PreviousStatus)
	if err != nil {
		return nil, fmt.Errorf("failed to decode previous task status: %w", err)
	}
	if status.Status != ir.Queued {
		return nil, nil
	}
	return status, nil
}

func staleQueueDispatchError(reason string) error {
	return &queue.StaleQueueDispatchError{Reason: reason}
}

// createAttemptForTask creates a DAGRun attempt for a root-level task.
// This is called when the coordinator receives a dispatch for a root-level DAG run
// (not a sub-DAG), so it has a place to store status updates from the worker.
func (h *Handler) createAttemptForTask(ctx context.Context, task *coordinatorv1.Task) (*preparedDispatchAttempt, error) {
	if h.stores(ctx).DAGRunRepository == nil {
		return nil, nil
	}

	loadOpts, err := taskDefinitionLoadOptionsWithParams(task)
	if err != nil {
		return nil, err
	}
	dag, err := spec.LoadYAML(ctx, []byte(task.Definition), loadOpts...)
	if err != nil {
		return nil, fmt.Errorf("failed to parse DAG definition: %w", err)
	}
	applyTaskWorkerSelector(dag, task)
	// An unlabeled legacy child still needs its parent's provenance; named workspaces are already known.
	if task.BaseConfigWorkspace != nil || (dag.BaseConfigWorkspace != nil && *dag.BaseConfigWorkspace == "") {
		dag.BaseConfigWorkspace = task.BaseConfigWorkspace
	}
	labels := labelsForInitialStatus(task, dag)
	task.Labels = strings.Join(labels, ",")

	ref := ir.DAGRunRef{Name: dag.Name, ID: task.DagRunId}
	queueDispatchStatus, err := queueDispatchStatusForTask(task)
	if err != nil {
		return nil, err
	}

	// Check if dag-run already exists (e.g., queued via enqueue command)
	existingAttempt, findErr := h.stores(ctx).DAGRunRepository.FindAttempt(ctx, ref)
	if queueDispatchStatus != nil {
		if queueDispatchStatus.AttemptID == "" {
			return nil, staleQueueDispatchError("queued attempt ID is missing")
		}
		if findErr != nil {
			if errors.Is(findErr, dagrun.ErrDAGRunIDNotFound) || errors.Is(findErr, dagrun.ErrNoStatusData) || errors.Is(findErr, dagrun.ErrCorruptedStatusData) {
				return nil, staleQueueDispatchError("dag-run is no longer queued")
			}
			return nil, findErr
		}
	}
	if findErr != nil && !errors.Is(findErr, dagrun.ErrDAGRunIDNotFound) {
		return nil, fmt.Errorf("failed to find existing attempt: %w", findErr)
	}

	var existingStatus *ir.DAGRunStatus
	if findErr == nil {
		var readErr error
		existingStatus, readErr = existingAttempt.ReadStatus(ctx)
		if readErr != nil {
			if queueDispatchStatus != nil {
				if errors.Is(readErr, dagrun.ErrNoStatusData) || errors.Is(readErr, dagrun.ErrCorruptedStatusData) {
					return nil, staleQueueDispatchError("dag-run is no longer queued")
				}
				return nil, readErr
			}
			return nil, fmt.Errorf("failed to read existing attempt: %w", readErr)
		}
	}
	if queueDispatchStatus != nil {
		if existingAttempt.ID() != queueDispatchStatus.AttemptID {
			return nil, staleQueueDispatchError("queued attempt was superseded")
		}
		if existingStatus == nil || existingStatus.Status != ir.Queued {
			statusLabel := "unknown"
			if existingStatus != nil {
				statusLabel = existingStatus.Status.String()
			}
			return nil, staleQueueDispatchError("latest attempt is " + statusLabel)
		}
	}
	// A fresh start has no queue identity; an existing run keeps the queue it
	// was enqueued into, which may be an override absent from the YAML.
	if task.QueueName == "" {
		task.QueueName = dag.ProcGroup()
		if existingStatus != nil && existingStatus.ProcGroup != "" {
			task.QueueName = existingStatus.ProcGroup
		}
	}
	if findErr == nil && task.AttemptId != "" && existingAttempt.ID() == task.AttemptId {
		task.AttemptKey = generateRootAttemptKey(task)
		return h.repeatedDispatchAttempt(ctx, task, existingAttempt, existingStatus, dag)
	}
	if existingStatus != nil && existingStatus.Status == ir.Queued {
		task.AttemptId = existingAttempt.ID()
		task.AttemptKey = generateRootAttemptKey(task)
		// The scheduler's queue dispatch binds its admission in the shared
		// store, so only another caller pays for the shared-record check.
		admitted, err := h.dispatchOutstanding(ctx, task.AttemptKey, queueDispatchStatus == nil)
		if err != nil {
			return nil, err
		}
		if admitted {
			return &preparedDispatchAttempt{attempt: existingAttempt, admitted: true}, nil
		}

		if err := existingAttempt.Open(ctx); err != nil {
			return nil, fmt.Errorf("failed to open existing attempt: %w", err)
		}

		h.cacheOpenAttempt(ctx, task.DagRunId, existingAttempt)

		logger.Info(ctx, "Reusing existing queued attempt for dispatched task",
			tag.RunID(task.DagRunId),
			tag.Target(task.Target),
			tag.AttemptID(task.AttemptId),
			tag.AttemptKey(task.AttemptKey),
		)
		return &preparedDispatchAttempt{attempt: existingAttempt, holdsIdentity: holdsIdentity(dag)}, nil
	}

	// Create new attempt (either first attempt or retry)
	isRetry := task.Operation == coordinatorv1.Operation_OPERATION_RETRY || findErr == nil
	opts := persis.DAGRunCreateAttemptOptions{Retry: isRetry, AttemptID: task.AttemptId, UniqueAttemptID: true}
	if err := h.recordOrigin(ctx, task, dag, existingAttempt); err != nil {
		return nil, err
	}

	attempt, err := h.stores(ctx).DAGRunRepository.CreateAttempt(ctx, dag, time.Now(), task.DagRunId, opts)
	if errors.Is(err, dagrun.ErrAttemptIDExists) {
		// Another coordinator may have admitted the same dispatch meanwhile.
		latest, findErr := h.stores(ctx).DAGRunRepository.FindAttempt(ctx, ref)
		if findErr != nil {
			return nil, fmt.Errorf("failed to find existing attempt: %w", findErr)
		}
		if latest.ID() != task.AttemptId {
			return nil, fmt.Errorf("%w: attempt %s", errDispatchSuperseded, task.AttemptId)
		}
		latestStatus, readErr := latest.ReadStatus(ctx)
		if readErr != nil {
			return nil, fmt.Errorf("failed to read existing attempt: %w", readErr)
		}
		task.AttemptKey = generateRootAttemptKey(task)
		return h.repeatedDispatchAttempt(ctx, task, latest, latestStatus, dag)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create attempt: %w", err)
	}

	task.AttemptId = attempt.ID()
	task.AttemptKey = generateRootAttemptKey(task)

	if err := attempt.Open(ctx); err != nil {
		return nil, fmt.Errorf("failed to open attempt: %w", err)
	}

	if writeErr := h.writeInitialStatus(ctx, attempt, task, dag, ir.DAGRunRef{}, labels); writeErr != nil {
		closeErr := attempt.Close(context.WithoutCancel(ctx))
		return nil, errors.Join(fmt.Errorf("failed to write initial status: %w", writeErr), closeErr)
	}

	h.cacheOpenAttempt(ctx, task.DagRunId, attempt)

	logger.Info(ctx, "Created DAGRun attempt for dispatched task",
		tag.RunID(task.DagRunId),
		tag.Target(task.Target),
		tag.AttemptID(task.AttemptId),
		tag.AttemptKey(task.AttemptKey),
	)

	return &preparedDispatchAttempt{attempt: attempt, newlyCreated: true, holdsIdentity: holdsIdentity(dag)}, nil
}

// cacheOpenAttempt keeps attempt open for the run's status writes and closes
// the handle it replaces, so an attempt a newer one replaced, or another
// handle to the same attempt, does not stay open.
func (h *Handler) cacheOpenAttempt(ctx context.Context, dagRunID string, attempt dagrun.Attempt) {
	h.attemptsMu.Lock()
	key := h.runKey(ctx, dagRunID)
	previous, ok := h.openAttempts[key]
	h.openAttempts[key] = attempt
	h.attemptsMu.Unlock()
	if !ok || previous == attempt {
		return
	}
	if err := previous.Close(context.WithoutCancel(ctx)); err != nil {
		logger.Warn(ctx, "Failed to close a replaced cached attempt",
			tag.RunID(dagRunID),
			tag.AttemptID(previous.ID()),
			tag.Error(err),
		)
	}
}

// generateRootAttemptKey creates an AttemptKey for root-level tasks (self-referential hierarchy).
func generateRootAttemptKey(task *coordinatorv1.Task) string {
	return ir.GenerateAttemptKey(task.Target, task.DagRunId, task.Target, task.DagRunId, task.AttemptId)
}

func (h *Handler) ensureTaskAttemptMetadata(task *coordinatorv1.Task) {
	if task == nil {
		return
	}
	if task.AttemptId == "" {
		task.AttemptId = uuid.NewString()
	}
	if task.AttemptKey != "" {
		return
	}

	isRootRun := task.ParentDagRunId == "" &&
		(task.RootDagRunId == "" || task.RootDagRunId == task.DagRunId)
	if isRootRun {
		task.AttemptKey = generateRootAttemptKey(task)
		return
	}

	task.AttemptKey = ir.GenerateAttemptKey(
		task.RootDagRunName,
		task.RootDagRunId,
		task.Target,
		task.DagRunId,
		task.AttemptId,
	)
}

// createSubAttemptForTask creates a sub-DAG attempt under the root DAG run.
// This is called when the coordinator receives a dispatch for a sub-DAG
// (dispatched from a parent DAG), so it has a place to store status updates from the worker.
func (h *Handler) createSubAttemptForTask(ctx context.Context, task *coordinatorv1.Task) (*preparedDispatchAttempt, error) {
	if h.stores(ctx).DAGRunRepository == nil {
		return nil, nil
	}

	rootRef := ir.DAGRunRef{Name: task.RootDagRunName, ID: task.RootDagRunId}

	loadOpts, err := taskDefinitionLoadOptionsWithParams(task)
	if err != nil {
		return nil, err
	}
	dag, err := spec.LoadYAML(ctx, []byte(task.Definition), loadOpts...)
	// The child of a command step with nodes runs that step alone.
	if err == nil && task.NodeStep != "" {
		dag, err = dag.NodeStepChild(task.NodeStep)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to parse DAG definition: %w", err)
	}
	if err := h.recordOrigin(ctx, task, dag, nil); err != nil {
		return nil, err
	}
	applyTaskWorkerSelector(dag, task)
	if task.BaseConfigWorkspace != nil || (dag.BaseConfigWorkspace != nil && *dag.BaseConfigWorkspace == "") {
		dag.BaseConfigWorkspace = task.BaseConfigWorkspace
	}
	labels := labelsForInitialStatus(task, dag)
	task.Labels = strings.Join(labels, ",")

	attempt, err := h.stores(ctx).DAGRunRepository.CreateAttempt(ctx, dag, time.Now(), task.DagRunId, persis.DAGRunCreateAttemptOptions{
		RootDAGRun:      rootRef,
		AttemptID:       task.AttemptId,
		UniqueAttemptID: true,
	})
	if errors.Is(err, dagrun.ErrAttemptIDExists) {
		return h.repeatedSubDispatchAttempt(ctx, task, rootRef, dag)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create sub-attempt: %w", err)
	}

	task.AttemptId = attempt.ID()
	task.AttemptKey = ir.GenerateAttemptKey(
		task.RootDagRunName, task.RootDagRunId,
		task.Target, task.DagRunId, attempt.ID(),
	)

	if err := attempt.Open(ctx); err != nil {
		return nil, fmt.Errorf("failed to open sub-attempt: %w", err)
	}

	if writeErr := h.writeInitialStatus(ctx, attempt, task, dag, rootRef, labels); writeErr != nil {
		closeErr := attempt.Close(context.WithoutCancel(ctx))
		return nil, errors.Join(fmt.Errorf("failed to write initial status: %w", writeErr), closeErr)
	}

	h.cacheOpenAttempt(ctx, task.DagRunId, attempt)

	logger.Info(ctx, "Created sub-DAG attempt for distributed execution",
		tag.RunID(task.DagRunId),
		tag.DAG(task.Target),
		slog.String("root-dag-run-id", task.RootDagRunId),
		tag.AttemptKey(task.AttemptKey),
	)

	return &preparedDispatchAttempt{attempt: attempt, newlyCreated: true, holdsIdentity: holdsIdentity(dag)}, nil
}

// repeatedDispatchAttempt resolves a dispatch that names an attempt an
// earlier call created: a retry after the reply to that call was lost. The
// repeat is admitted when the earlier call reached the queue or a worker,
// refused when its definition differs or the earlier call was rolled back,
// and otherwise finishes the admission the earlier call left undone.
func (h *Handler) repeatedDispatchAttempt(
	ctx context.Context,
	task *coordinatorv1.Task,
	attempt dagrun.Attempt,
	runStatus *ir.DAGRunStatus,
	dag *ir.DAG,
) (*preparedDispatchAttempt, error) {
	admitted, runStatus, err := h.repeatAdmitted(ctx, task, attempt, runStatus, dag)
	if err != nil {
		return nil, err
	}
	if admitted {
		return &preparedDispatchAttempt{attempt: attempt, admitted: true}, nil
	}
	if rolledBack(runStatus) {
		reset, err := h.resetRolledBackAttempt(ctx, task, attempt, dag)
		if err != nil {
			return nil, err
		}
		if !reset {
			// The attempt moved on after the decision, so another admission took it.
			return &preparedDispatchAttempt{attempt: attempt, admitted: true}, nil
		}
	}

	h.attemptsMu.RLock()
	cached, ok := h.openAttempts[h.runKey(ctx, task.DagRunId)]
	h.attemptsMu.RUnlock()
	if ok && cached.ID() == attempt.ID() {
		attempt = cached
	} else {
		if err := attempt.Open(ctx); err != nil {
			return nil, fmt.Errorf("failed to open attempt %s: %w", task.AttemptId, err)
		}
		h.cacheOpenAttempt(ctx, task.DagRunId, attempt)
	}
	logger.Info(ctx, "Finishing the admission of a repeated dispatch",
		tag.RunID(task.DagRunId),
		tag.AttemptKey(task.AttemptKey),
	)
	return &preparedDispatchAttempt{attempt: attempt, newlyCreated: true, holdsIdentity: holdsIdentity(dag)}, nil
}

// repeatedSubDispatchAttempt resolves a sub-DAG dispatch whose attempt ID an
// attempt of the child run already holds.
func (h *Handler) repeatedSubDispatchAttempt(
	ctx context.Context,
	task *coordinatorv1.Task,
	rootRef ir.DAGRunRef,
	dag *ir.DAG,
) (*preparedDispatchAttempt, error) {
	existing, err := h.stores(ctx).DAGRunRepository.FindSubAttempt(ctx, rootRef, task.DagRunId)
	if err != nil {
		return nil, fmt.Errorf("failed to find existing sub-attempt: %w", err)
	}
	if existing.ID() != task.AttemptId {
		return nil, fmt.Errorf("%w: attempt %s", errDispatchSuperseded, task.AttemptId)
	}
	existingStatus, err := existing.ReadStatus(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to read existing sub-attempt: %w", err)
	}
	task.AttemptKey = ir.GenerateAttemptKey(
		task.RootDagRunName, task.RootDagRunId,
		task.Target, task.DagRunId, task.AttemptId,
	)
	return h.repeatedDispatchAttempt(ctx, task, existing, existingStatus, dag)
}

// rolledBack reports whether the coordinator failed the attempt when it
// could not hand its dispatch to the queue.
func rolledBack(runStatus *ir.DAGRunStatus) bool {
	return runStatus.Status == ir.Failed && strings.HasPrefix(runStatus.Error, handoffFailedPrefix)
}

// errRollbackMoved stops a reset of an attempt that is no longer rolled back.
var errRollbackMoved = errors.New("attempt is no longer rolled back")

// resetRolledBackAttempt returns a rolled-back attempt to NotStarted, so its
// dispatch can be admitted again. It reports false, changing nothing, when
// the attempt is no longer rolled back, and fails as superseded when it is
// no longer the run's latest.
func (h *Handler) resetRolledBackAttempt(ctx context.Context, task *coordinatorv1.Task, attempt dagrun.Attempt, dag *ir.DAG) (bool, error) {
	var root ir.DAGRunRef
	if task.ParentDagRunId != "" {
		root = ir.DAGRunRef{Name: task.RootDagRunName, ID: task.RootDagRunId}
	}
	retried, err := retriedStatus(task)
	if err != nil {
		return false, err
	}
	latest, swapped, err := h.stores(ctx).DAGRunRepository.CompareAndSwapLatestAttemptStatus(
		ctx,
		ir.DAGRunRef{Name: dag.Name, ID: task.DagRunId},
		attempt.ID(),
		ir.Failed,
		func(runStatus *ir.DAGRunStatus) error {
			if !rolledBack(runStatus) {
				return errRollbackMoved
			}
			runStatus.Status = ir.NotStarted
			runStatus.Error = ""
			runStatus.FinishedAt = ""
			runStatus.AutoRetryLimit = ir.InitialStatus(dag).AutoRetryLimit
			carryRetriedSteps(runStatus, task, dag, retried)
			return nil
		},
		persis.DAGRunCompareAndSwapOptions{RootDAGRun: root},
	)
	if errors.Is(err, errRollbackMoved) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to reset attempt %s: %w", attempt.ID(), err)
	}
	if !swapped && latest != nil && latest.AttemptID != attempt.ID() {
		return false, fmt.Errorf("%w: attempt %s", errDispatchSuperseded, task.AttemptId)
	}
	return swapped, nil
}

// repeatAdmitted reports whether the earlier dispatch of the attempt that
// task repeats reached the queue or a worker, and returns the status it
// decided on. It fails when the repeat's definition differs.
func (h *Handler) repeatAdmitted(
	ctx context.Context,
	task *coordinatorv1.Task,
	attempt dagrun.Attempt,
	runStatus *ir.DAGRunStatus,
	dag *ir.DAG,
) (bool, *ir.DAGRunStatus, error) {
	stored, err := attempt.ReadDAG(ctx)
	if err != nil {
		return false, nil, fmt.Errorf("failed to read the DAG of attempt %s: %w", task.AttemptId, err)
	}
	if stored == nil || !bytes.Equal(stored.YamlData, dag.YamlData) {
		return false, nil, fmt.Errorf("%w: attempt %s holds a different definition", errDispatchConflict, task.AttemptId)
	}
	if runStatus == nil {
		return false, nil, fmt.Errorf("attempt %s has no status", task.AttemptId)
	}
	if awaitsAdmission(runStatus) {
		outstanding, err := h.dispatchOutstanding(ctx, task.AttemptKey, true)
		if err != nil || outstanding {
			return outstanding, runStatus, err
		}
		// Another coordinator writes the run's status, or a newer attempt,
		// before it drops the task, so a read after the lookup shows a run
		// that moved on.
		latest, err := h.latestAttempt(ctx, task, dag.Name)
		if err != nil {
			return false, nil, err
		}
		if latest.ID() != attempt.ID() {
			return false, nil, fmt.Errorf("%w: attempt %s", errDispatchSuperseded, task.AttemptId)
		}
		if runStatus, err = latest.ReadStatusUncached(ctx); err != nil {
			return false, nil, fmt.Errorf("failed to read attempt %s: %w", task.AttemptId, err)
		}
	}
	return !awaitsAdmission(runStatus), runStatus, nil
}

// latestAttempt returns the newest attempt of the run that task dispatches.
func (h *Handler) latestAttempt(ctx context.Context, task *coordinatorv1.Task, dagName string) (dagrun.Attempt, error) {
	var attempt dagrun.Attempt
	var err error
	if task.ParentDagRunId != "" {
		rootRef := ir.DAGRunRef{Name: task.RootDagRunName, ID: task.RootDagRunId}
		attempt, err = h.stores(ctx).DAGRunRepository.FindSubAttempt(ctx, rootRef, task.DagRunId)
	} else {
		attempt, err = h.stores(ctx).DAGRunRepository.FindAttempt(ctx, ir.DAGRunRef{Name: dagName, ID: task.DagRunId})
	}
	if err != nil {
		return nil, fmt.Errorf("failed to find existing attempt: %w", err)
	}
	return attempt, nil
}

// awaitsAdmission reports whether no worker has taken the attempt and the
// coordinator has not failed it for any reason but a rolled-back handoff.
func awaitsAdmission(runStatus *ir.DAGRunStatus) bool {
	return runStatus.Status == ir.NotStarted || runStatus.Status == ir.Queued || rolledBack(runStatus)
}

// admittedRepeat reports whether task repeats a dispatch that was admitted,
// without preparing an attempt when it does not.
func (h *Handler) admittedRepeat(ctx context.Context, task *coordinatorv1.Task, fresh bool) (bool, error) {
	queued, err := queueDispatchStatusForTask(task)
	if err != nil {
		return false, err
	}
	if task.AttemptId == "" && queued == nil {
		return false, nil
	}
	if queued != nil && task.ParentDagRunId == "" {
		// The scheduler re-dispatches a queued run on every scan while no
		// worker can take it. Its admission is bound in the shared store, so
		// the cached index rules a repeat out before the run is looked up.
		attemptKey := ir.GenerateAttemptKey(task.Target, task.DagRunId, task.Target, task.DagRunId, queued.AttemptID)
		outstanding, err := h.dispatchOutstanding(ctx, attemptKey, fresh)
		if err != nil || !outstanding {
			return false, err
		}
	}
	held := h.runLocks.lock(h.runKey(ctx, task.DagRunId))
	defer h.runLocks.unlock(h.runKey(ctx, task.DagRunId), held)

	dag, err := spec.LoadYAML(ctx, []byte(task.Definition), append(taskDefinitionLoadOptions(task), spec.WithoutEval(), spec.WithQueue(task.QueueName))...)
	if err != nil {
		return false, fmt.Errorf("failed to parse DAG definition: %w", err)
	}
	probe := &coordinatorv1.Task{
		AttemptId:        task.AttemptId,
		DagRunId:         task.DagRunId,
		RootDagRunName:   task.RootDagRunName,
		RootDagRunId:     task.RootDagRunId,
		ParentDagRunName: task.ParentDagRunName,
		ParentDagRunId:   task.ParentDagRunId,
	}
	var attempt dagrun.Attempt
	switch {
	case task.ParentDagRunId != "":
		if task.NodeStep != "" {
			if dag, err = dag.NodeStepChild(task.NodeStep); err != nil {
				return false, fmt.Errorf("failed to parse DAG definition: %w", err)
			}
		}
		rootRef := ir.DAGRunRef{Name: task.RootDagRunName, ID: task.RootDagRunId}
		attempt, err = h.stores(ctx).DAGRunRepository.FindSubAttempt(ctx, rootRef, task.DagRunId)
		probe.AttemptKey = ir.GenerateAttemptKey(rootRef.Name, rootRef.ID, task.Target, task.DagRunId, task.AttemptId)
	case task.RootDagRunId == "" || task.RootDagRunId == task.DagRunId:
		// A queue dispatch runs the queued attempt, not the ID the client named.
		if queued != nil {
			probe.AttemptId = queued.AttemptID
		}
		attempt, err = h.stores(ctx).DAGRunRepository.FindAttempt(ctx, ir.DAGRunRef{Name: dag.Name, ID: task.DagRunId})
		probe.AttemptKey = ir.GenerateAttemptKey(task.Target, task.DagRunId, task.Target, task.DagRunId, probe.AttemptId)
	default:
		return false, nil
	}
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to find existing attempt: %w", err)
	}
	if probe.AttemptId == "" || attempt.ID() != probe.AttemptId {
		return false, nil
	}
	runStatus, err := attempt.ReadStatus(ctx)
	if err != nil {
		return false, fmt.Errorf("failed to read existing attempt: %w", err)
	}
	if queued != nil && task.ParentDagRunId == "" {
		// The queued attempt keeps the definition it was queued with, and its
		// task was found outstanding above.
		return runStatus != nil && runStatus.Status == ir.Queued, nil
	}
	admitted, _, err := h.repeatAdmitted(ctx, probe, attempt, runStatus, dag)
	return admitted, err
}

// dispatchOutstanding reports whether the attempt's task waits in the queue,
// is claimed, or runs under a lease. A fresh check also sees tasks that
// other coordinators queued since this one last read the shared records.
func (h *Handler) dispatchOutstanding(ctx context.Context, attemptKey string, fresh bool) (bool, error) {
	if h.dispatchTaskStore == nil {
		return false, nil
	}
	var outstanding bool
	var err error
	if fresh {
		outstanding, err = h.dispatchTaskStore.HasOutstandingAttemptUncached(ctx, attemptKey)
	} else {
		outstanding, err = h.dispatchTaskStore.HasOutstandingAttempt(ctx, attemptKey, 0)
	}
	if err != nil || outstanding || h.dagRunLeaseStore == nil {
		return outstanding, err
	}
	if _, err := h.dagRunLeaseStore.Get(ctx, attemptKey); err != nil {
		if errors.Is(err, dispatch.ErrDAGRunLeaseNotFound) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// writeInitialStatus writes an initial NotStarted status to the attempt.
// This ensures the status file is not empty when read before the worker reports its first status.
// An attempt that ends before an agent runs it keeps this status, so it holds what a retry of the
// run needs: the params of dag, which is loaded with those of the run, its retry policy, and what
// the run that the task retries recorded.
func (h *Handler) writeInitialStatus(ctx context.Context, attempt dagrun.Attempt, task *coordinatorv1.Task, dag *ir.DAG, root ir.DAGRunRef, labels []string) error {
	retried, err := retriedStatus(task)
	if err != nil {
		return err
	}
	triggerType := ir.ParseTriggerType(task.TriggerType)
	if task.Operation == coordinatorv1.Operation_OPERATION_RETRY {
		triggerType = queue.ExecutionTriggerType(retried)
	}
	initial := ir.InitialStatus(dag)
	initialStatus := ir.DAGRunStatus{
		Name:             dag.Name,
		DAGRunID:         task.DagRunId,
		AttemptID:        attempt.ID(),
		AttemptKey:       task.AttemptKey,
		Status:           ir.NotStarted,
		StartedAt:        stringutil.FormatTime(time.Now().UTC()),
		Root:             root,
		Labels:           labels,
		TriggerActor:     task.TriggerActor,
		TriggerType:      triggerType,
		ScheduleTime:     task.ScheduleTime,
		IntervalStart:    task.IntervalStart,
		NextScheduledAt:  task.NextScheduledAt,
		ScheduleTimezone: task.ScheduleTimezone,
		ProfileName:      task.ProfileName,
		Params:           initial.Params,
		ParamsList:       initial.ParamsList,
		// A run enqueued into another queue than its DAG's keeps that queue.
		ProcGroup: cmp.Or(task.QueueName, initial.ProcGroup),

		AutoRetryLimit:       initial.AutoRetryLimit,
		AutoRetryInterval:    initial.AutoRetryInterval,
		AutoRetryBackoff:     initial.AutoRetryBackoff,
		AutoRetryMaxInterval: initial.AutoRetryMaxInterval,
		// Every step's model usage is recorded from the start.
		ModelUsageRecorded: true,
		DAGOutputs:         initial.DAGOutputs,
	}
	if task.ParentDagRunId != "" {
		initialStatus.Parent = ir.NewDAGRunRef(task.ParentDagRunName, task.ParentDagRunId)
	}
	ir.WithRetriedRun(retried)(&initialStatus)
	carryRetriedSteps(&initialStatus, task, dag, retried)
	initialStatus.DefinitionID = cmp.Or(task.DefinitionId, retried.DefinitionID)
	initialStatus.ParallelItem = cmp.Or(task.ParallelItem, retried.ParallelItem)
	// Only a run bound to a worker node names its node in the task.
	initialStatus.BoundWorker = cmp.Or(task.BoundNode, retried.BoundWorker)
	if len(task.TargetNodes) > 0 {
		initialStatus.TargetNodes = task.TargetNodes
	}
	return attempt.Write(ctx, initialStatus)
}

// carryRetriedSteps gives runStatus, the status of an attempt that no agent runs
// yet, the steps of retried, the status of the run that task retries. The steps
// that a step retry runs again are reset, as its agent resets them, so a run
// that never gets there still owes them. A call that a resume goes on with keeps
// waiting until an agent takes it.
func carryRetriedSteps(runStatus *ir.DAGRunStatus, task *coordinatorv1.Task, dag *ir.DAG, retried *ir.DAGRunStatus) {
	ir.WithRetriedSteps(retried)(runStatus)
	// With a broken path or without a plan, the retry fails in its agent.
	retryPath, err := dagrun.ParseRetryPath(task.RetryPath)
	if task.Step == "" || err != nil || retryPath.ContinuesRuns() {
		return
	}
	if plan, err := stepRetryPlan(task, retryPath, dag, retried); err == nil {
		transform.WithNodes(plan.NodeData())(runStatus)
	}
}

// stepRetryPlan returns the plan with which the agent of task retries a step of
// retried, a run of dag. retryPath is the parsed path of task.
func stepRetryPlan(task *coordinatorv1.Task, retryPath dagrun.RetryPath, dag *ir.DAG, retried *ir.DAGRunStatus) (*runtime.Plan, error) {
	nodes, err := transform.RetryNodes(dag, retried.Nodes)
	if err != nil {
		return nil, err
	}
	return runtime.CreateStepRetryPlanWithOptions(dag, nodes, task.Step, runtime.StepRetryPlanOptions{
		// In a retry of a child run's step, the steps after it are the child's.
		IncludeDownstream: task.IncludeDownstream && len(retryPath.Hops) == 0,
		IncludeBlocked:    task.LiveRetry,
	})
}

// endedBeforeAgent reports whether report tells that a worker could not start
// an attempt. An agent's report of a failure always has a creation time, also
// without a step or for a run that lacks one, since StatusBuilder.Create sets
// it. A worker's own report has none.
func endedBeforeAgent(report *ir.DAGRunStatus) bool {
	return report.Status == ir.Failed && len(report.Nodes) == 0 && report.CreatedAt == 0
}

// failedStart returns stored, the status that an attempt was handed out with,
// ended as report tells. The worker built report from its task, which lacks
// most of what the run recorded, so only what the worker knows is taken from it.
func failedStart(stored, report *ir.DAGRunStatus, workerID string) *ir.DAGRunStatus {
	finishedAt, err := stringutil.ParseTime(report.FinishedAt)
	if err != nil || finishedAt.IsZero() {
		finishedAt = time.Now()
	}
	ended := *stored
	failUnfinishedRun(&ended, report.Error, finishedAt)
	ended.Root = report.Root
	ended.WorkerID = workerID
	ended.ClaimKey = report.ClaimKey
	ended.LeaseAt = report.LeaseAt
	ended.Log = report.Log
	ended.ProfileName = report.ProfileName
	if len(report.ParamsList) > 0 {
		ended.Params, ended.ParamsList = report.Params, report.ParamsList
	}
	return &ended
}

// reportedByWorker reports whether a worker reported runStatus. The steps of
// an attempt that none did are those of the run that it retries.
func reportedByWorker(runStatus *ir.DAGRunStatus) bool {
	return runStatus.Status != ir.NotStarted && runStatus.Status != ir.Queued
}

// retriedStatus returns the status of the run that task retries, which is
// empty when task starts a run.
func retriedStatus(task *coordinatorv1.Task) (*ir.DAGRunStatus, error) {
	if task.Operation != coordinatorv1.Operation_OPERATION_RETRY || task.PreviousStatus == nil {
		return &ir.DAGRunStatus{}, nil
	}
	previous, err := convert.ProtoToDAGRunStatus(task.PreviousStatus)
	if err != nil {
		return nil, fmt.Errorf("decode previous task status: %w", err)
	}
	return previous, nil
}

// applyTaskWorkerSelector records the selector the task was dispatched with in
// the attempt's DAG snapshot, so a retry, a reschedule, or a queued re-dispatch
// routes the way the run was routed, not the way its YAML would. No worker
// matches a selector that the caller left unresolved, so the run is not recorded.
func applyTaskWorkerSelector(dag *ir.DAG, task *coordinatorv1.Task) {
	if len(task.WorkerSelector) == 0 {
		return
	}
	for key, value := range task.WorkerSelector {
		dag.Unplaced = dag.Unplaced || strings.Contains(key+value, "${")
	}
	dag.WorkerSelector = maps.Clone(task.WorkerSelector)
	dag.ForceLocal = false
}

func labelsForInitialStatus(task *coordinatorv1.Task, dag *ir.DAG) []string {
	if task != nil {
		labels := splitTaskLabels(task.Labels)
		if len(labels) > 0 {
			return labels
		}
	}
	if dag == nil {
		return nil
	}
	return dag.Labels.Strings()
}

func splitTaskLabels(raw string) []string {
	parts := strings.Split(raw, ",")
	labels := make([]string, 0, len(parts))
	for _, part := range parts {
		if label := strings.TrimSpace(part); label != "" {
			labels = append(labels, label)
		}
	}
	return labels
}

func (h *Handler) prepareAttemptForDispatch(ctx context.Context, task *coordinatorv1.Task) (*preparedDispatchAttempt, error) {
	if task == nil {
		return nil, fmt.Errorf("task is required")
	}
	if h.stores(ctx).DAGRunRepository == nil {
		h.ensureTaskAttemptMetadata(task)
		return nil, nil
	}

	held := h.runLocks.lock(h.runKey(ctx, task.DagRunId))
	defer h.runLocks.unlock(h.runKey(ctx, task.DagRunId), held)

	if isRootTask(task) {
		return h.createAttemptForTask(ctx, task)
	}
	if task.ParentDagRunId != "" {
		return h.createSubAttemptForTask(ctx, task)
	}

	h.ensureTaskAttemptMetadata(task)
	return nil, nil
}

func (h *Handler) ensureWaitingWorkerAvailability(ctx context.Context, selector map[string]string, targetWorkerID string, needs taskNeeds) error {
	h.mu.Lock()
	for _, worker := range h.waitingPollers {
		if targetWorkerID != "" && worker.workerID != targetWorkerID {
			continue
		}
		if !ir.MatchWorkerSelector(worker.labels, selector) {
			continue
		}
		if !needs.metByPoller(worker) {
			continue
		}
		h.mu.Unlock()
		return nil
	}
	h.mu.Unlock()
	return h.waitingWorkerUnavailable(ctx, selector, targetWorkerID, needs)
}

// Waiting pollers describe immediate capacity, not worker presence. Consult
// fresh heartbeats before diagnosing a selector or target mismatch.
func (h *Handler) waitingWorkerUnavailable(ctx context.Context, selector map[string]string, targetWorkerID string, needs taskNeeds) error {
	if len(selector) == 0 && targetWorkerID == "" && len(needs.connectionConsumers) == 0 {
		return errNoAvailableWorkers
	}
	healthyWorkers, err := h.listHealthyWorkers(ctx)
	if err != nil {
		return fmt.Errorf("failed to list workers: %w", err)
	}
	if !anyWorkerMatches(healthyWorkers, selector, targetWorkerID, taskNeeds{}) {
		if len(selector) == 0 && targetWorkerID == "" {
			return errNoAvailableWorkers
		}
		return errNoMatchingWorkers
	}
	if !anyWorkerMatches(healthyWorkers, selector, targetWorkerID, needs) {
		return connectionShortfall(healthyWorkers, selector, targetWorkerID, needs.connectionConsumers)
	}
	return errNoAvailableWorkers
}

func (h *Handler) dispatchToWaitingPoller(ctx context.Context, task *coordinatorv1.Task) error {
	h.mu.Lock()

	needs := taskNeeds{connectionConsumers: task.ConnectionConsumers}
	matched := false
	for pollerID, worker := range h.waitingPollers {
		if task.TargetWorkerId != "" && worker.workerID != task.TargetWorkerId {
			continue
		}
		if !ir.MatchWorkerSelector(worker.labels, task.WorkerSelector) {
			continue
		}
		if !needs.metByPoller(worker) {
			continue
		}
		if !worker.namespaces && convert.ProtoToNamespaceScope(task.GetNamespace()) != (dispatch.NamespaceScope{}) {
			continue
		}
		matched = true
		select {
		case worker.taskChan <- task:
			delete(h.waitingPollers, pollerID)
			h.mu.Unlock()
			return nil
		default:
			delete(h.waitingPollers, pollerID)
		}
	}
	h.mu.Unlock()
	if matched {
		return errNoAvailableWorkers
	}
	return h.waitingWorkerUnavailable(ctx, task.WorkerSelector, task.TargetWorkerId, needs)
}

func dispatchErrorCode(err error) codes.Code {
	var staleErr *queue.StaleQueueDispatchError
	switch {
	case errors.Is(err, errNoMatchingWorkers):
		return codes.FailedPrecondition
	case errors.As(err, &staleErr):
		return codes.FailedPrecondition
	case errors.Is(err, errNoAvailableWorkers):
		return codes.Unavailable
	default:
		return codes.Internal
	}
}

func prepareAttemptErrorCode(err error) codes.Code {
	if _, ok := errors.AsType[*queue.StaleQueueDispatchError](err); ok {
		return codes.FailedPrecondition
	}
	if errors.Is(err, errDispatchConflict) || errors.Is(err, errDispatchSuperseded) ||
		errors.Is(err, errUntracedIdentity) || errors.Is(err, errCalledFileInvalid) {
		return codes.FailedPrecondition
	}
	return codes.Internal
}

func (h *Handler) markPreparedAttemptDispatchFailed(ctx context.Context, task *coordinatorv1.Task, prepared *preparedDispatchAttempt, dispatchErr error) {
	if prepared == nil || prepared.attempt == nil {
		return
	}
	dagRunID := task.GetDagRunId()
	held := h.runLocks.lock(h.runKey(ctx, dagRunID))
	defer h.runLocks.unlock(h.runKey(ctx, dagRunID), held)
	defer h.releasePreparedDispatchAttempt(context.WithoutCancel(ctx), dagRunID, prepared.attempt)

	if !prepared.newlyCreated {
		return
	}

	storeCtx := context.WithoutCancel(ctx)
	runStatus, err := prepared.attempt.ReadStatusUncached(storeCtx)
	if err != nil {
		logger.Warn(ctx, "Failed to read prepared attempt after dispatch handoff failure",
			tag.RunID(task.DagRunId),
			tag.Error(err),
		)
		return
	}
	if runStatus == nil {
		return
	}
	if runStatus.Status != ir.NotStarted && runStatus.Status != ir.Queued {
		return
	}
	// A repeat on another coordinator may have queued the same attempt
	// meanwhile; failing it then would fail a run that is admitted.
	outstanding, err := h.dispatchOutstanding(storeCtx, task.AttemptKey, true)
	if err != nil {
		logger.Warn(ctx, "Failed to check for another admission before failing the attempt",
			tag.RunID(task.DagRunId),
			tag.Error(err),
		)
	}
	if outstanding {
		return
	}

	failUnfinishedRun(runStatus, fmt.Sprintf("%s: %v", handoffFailedPrefix, dispatchErr), time.Now())
	withdrawAutoRetry(runStatus)
	if err := prepared.attempt.Write(storeCtx, *runStatus); err != nil {
		logger.Warn(ctx, "Failed to mark prepared attempt as failed after dispatch handoff failure",
			tag.RunID(task.DagRunId),
			tag.Error(err),
		)
		return
	}

	logger.Warn(ctx, "Marked prepared distributed attempt as FAILED after dispatch handoff failure",
		tag.RunID(task.DagRunId),
		tag.AttemptKey(task.AttemptKey),
		tag.Error(dispatchErr),
	)
}

// workerShortfall reports why no healthy worker can take the task now:
// errNoAvailableWorkers when there is none at all, errNoMatchingWorkers when
// none carries the task's selector or target, the error of connectionShortfall
// when none of those runs every connection consumer that needs reports the task
// uses, errNoNamespaceWorkers when none of those runs another namespace's task
// and the task is one, nil when one can take it. needs is called only once the
// first two pass, so a dispatch they refuse loads no definition.
func workerShortfall(healthyWorkers []dispatch.WorkerHeartbeatRecord, task *coordinatorv1.Task, needs func() taskNeeds) error {
	if len(healthyWorkers) == 0 {
		return errNoAvailableWorkers
	}
	if !anyWorkerMatches(healthyWorkers, task.WorkerSelector, task.TargetWorkerId, taskNeeds{}) {
		return errNoMatchingWorkers
	}
	connections := needs()
	if !anyWorkerMatches(healthyWorkers, task.WorkerSelector, task.TargetWorkerId, connections) {
		return connectionShortfall(healthyWorkers, task.WorkerSelector, task.TargetWorkerId, connections.connectionConsumers)
	}
	if convert.ProtoToNamespaceScope(task.GetNamespace()) != (dispatch.NamespaceScope{}) {
		return namespaceWorkerShortfall(healthyWorkers, task, connections)
	}
	return nil
}

// connectionShortfall tells why no worker of workers that carries selector
// and targetWorkerID runs each of consumers, as the scheduler's queue does.
func connectionShortfall(workers []dispatch.WorkerHeartbeatRecord, selector map[string]string, targetWorkerID string, consumers []string) error {
	need := queue.WorkerNeed{Selector: selector, WorkerID: targetWorkerID, Consumers: consumers}
	// The caller chose the workers, so none is too old here.
	switch need.Shortfall(workers, time.Now(), math.MaxInt64) { //nolint:exhaustive // The other reasons are ruled out by the caller.
	case queue.NoIdentityWorker:
		return errNoIdentityWorkers
	case queue.NoAgentRunWorker:
		return errNoAgentRunWorkers
	case queue.NoChatWorker:
		return errNoChatWorkers
	case queue.NoSandboxWorker:
		return errNoSandboxWorkers
	case queue.NoHoldWorker:
		return errNoHoldWorkers
	case queue.NoLiveRetryWorker:
		return errNoLiveRetryWorkers
	}
	return errNoConnectionWorkers
}

// holdsDispatch reports whether a task with no healthy matching worker is
// kept for one to register rather than refused. The scheduler's re-dispatch
// of a queued run is always refused: the queue already holds that run and
// reads the refusal to keep it queued. The process that resumes a root gets
// the refusal too, and restores the runs it admitted. A sub DAG-run that
// resumes goes on from a queued status as well, but its caller only follows
// it, so it is kept.
func (h *Handler) holdsDispatch(task *coordinatorv1.Task) bool {
	if h.workerWaitTimeout <= 0 {
		return false
	}
	queued, err := queueDispatchStatusForTask(task)
	return err == nil && (queued == nil || task.ParentDagRunId != "")
}

// markPreparedAttemptHeld records that the run is waiting for a worker: the
// attempt becomes Queued with the conditions the scheduler's queue writes for
// the same situation, so the run reads the same however it was dispatched.
func (h *Handler) markPreparedAttemptHeld(ctx context.Context, task *coordinatorv1.Task, prepared *preparedDispatchAttempt, shortfall error) error {
	if prepared == nil || prepared.attempt == nil {
		return nil
	}
	dagRunID := task.GetDagRunId()
	held := h.runLocks.lock(h.runKey(ctx, dagRunID))
	defer h.runLocks.unlock(h.runKey(ctx, dagRunID), held)

	runStatus, err := prepared.attempt.ReadStatusUncached(ctx)
	if err != nil {
		return fmt.Errorf("read prepared attempt: %w", err)
	}
	if runStatus == nil {
		return nil
	}
	now := time.Now()
	switch runStatus.Status { //nolint:exhaustive // only a run that has not started can wait for a worker
	case ir.NotStarted:
		runStatus.Status = ir.Queued
		runStatus.QueuedAt = stringutil.FormatTime(now)
	case ir.Queued:
	default:
		return nil
	}
	conditions := queue.RefusedShortfall(shortfall).Conditions(task.WorkerSelector, now)
	runStatus.Conditions = ir.MergeDAGRunConditions(runStatus.Conditions, conditions...)
	if err := prepared.attempt.Write(ctx, *runStatus); err != nil {
		return fmt.Errorf("write queued status: %w", err)
	}
	logger.Info(ctx, "Holding dispatched task until a matching worker registers",
		tag.RunID(dagRunID),
		tag.AttemptKey(task.AttemptKey),
		slog.Any("worker-selector", task.WorkerSelector),
		slog.Duration("wait", h.workerWaitTimeout),
	)
	return nil
}

// expireHeldDispatches fails the runs of held tasks whose wait has passed.
// It runs with the zombie detector, so the failure follows the deadline by
// at most one detection interval.
func (h *Handler) expireHeldDispatches(ctx context.Context, now time.Time) {
	if h.dispatchTaskStore == nil || h.stores(ctx).DAGRunRepository == nil {
		return
	}
	expired, err := h.dispatchTaskStore.ListExpiredHeld(ctx, now)
	if err != nil {
		logger.Warn(ctx, "Failed to list held dispatches past their wait", tag.Error(err))
		return
	}
	workers := h.healthyWorkersOnce(ctx)
	for _, task := range expired {
		h.failHeldDispatch(ctx, task, workers, now)
	}
}

// failHeldDispatch fails the run of one held task that no worker claimed in
// time, then drops the task. A sub DAG-run that resumed waits again instead
// (see waitAgain). A run that is no longer waiting, was claimed after
// all, or no longer exists only loses the stale task. A run that cannot be read
// keeps its task, so the next pass tries again instead of leaving the run
// queued with nothing behind it.
func (h *Handler) failHeldDispatch(ctx context.Context, task *dispatch.DispatchTask, workers healthyWorkers, now time.Time) {
	if task == nil {
		return
	}
	ctx, err := h.inNamespace(ctx, task.Namespace)
	if err != nil {
		logger.Warn(ctx, "Failed to open the namespace of a held dispatch past its wait",
			tag.RunID(task.DAGRunID), tag.Error(err))
		return
	}
	held := h.runLocks.lock(h.runKey(ctx, task.DAGRunID))
	defer h.runLocks.unlock(h.runKey(ctx, task.DAGRunID), held)

	storeCtx := context.WithoutCancel(ctx)
	rootRef := ir.DAGRunRef{Name: task.RootDAGRunName, ID: task.RootDAGRunID}
	attempt, runStatus, err := h.resolveLatestAttempt(storeCtx, task.Target, task.DAGRunID, rootRef)
	switch {
	case errors.Is(err, dagrun.ErrDAGRunIDNotFound), errors.Is(err, dagrun.ErrNoStatusData):
		// Nothing is left to fail; only the task remains.
	case err != nil:
		logger.Warn(ctx, "Failed to read the run of a held dispatch past its wait",
			tag.RunID(task.DAGRunID), tag.Error(err))
		return
	case runStatus != nil && (runStatus.Status == ir.Queued || runStatus.Status == ir.NotStarted) && runStatus.WorkerID == "" &&
		(task.AttemptID == "" || runStatus.AttemptID == task.AttemptID):
		reason := task.ExpiredReason
		if reason == "" {
			reason = h.heldDispatchError(task, workers)
		}
		ended, watchErr := h.waitAgain(storeCtx, task, rootRef, runStatus, now)
		if watchErr != nil {
			logger.Warn(ctx, "Failed to watch a resume that no worker took",
				tag.RunID(task.DAGRunID), tag.Error(watchErr))
			return
		}
		if ended == nil {
			// runStatus may be the cached status other readers share.
			failed := *runStatus
			ended = &failed
			failUnfinishedRun(ended, reason, now)
			// The queue dispatches a run by its queued status.
			if task.PreviousStatus == nil || task.PreviousStatus.Status != ir.Queued {
				withdrawAutoRetry(ended)
			}
		}
		if writeErr := h.writeHeldAttemptStatus(storeCtx, task.DAGRunID, attempt, *ended); writeErr != nil {
			logger.Warn(ctx, "Failed to end the run of a held dispatch past its wait",
				tag.RunID(task.DAGRunID), tag.Error(writeErr))
			return
		}
		h.finalizeAdmissionForStatus(storeCtx, ended, attempt.ID())
		logger.Warn(ctx, "No worker took a held dispatch within its wait",
			tag.RunID(task.DAGRunID),
			tag.AttemptKey(task.AttemptKey),
			tag.Status(ended.Status.String()),
			slog.Any("worker-selector", task.WorkerSelector),
			slog.Duration("wait", h.workerWaitTimeout),
		)
	}
	if err := h.dispatchTaskStore.DeletePending(storeCtx, task.AttemptKey); err != nil {
		logger.Warn(ctx, "Failed to drop a held dispatch past its wait",
			tag.RunID(task.DAGRunID), tag.AttemptKey(task.AttemptKey), tag.Error(err))
	}
}

// waitAgain returns the status with which the sub DAG-run of task waits as
// before, or nil when it did not wait, or only one worker may continue it. Its
// callers then wait with it, the person's action stays stored, and the watch
// that waitAgain places on the run acted on lets a scheduler resume them later.
func (h *Handler) waitAgain(
	ctx context.Context, task *dispatch.DispatchTask, root ir.DAGRunRef, held *ir.DAGRunStatus, now time.Time,
) (*ir.DAGRunStatus, error) {
	checkpoint := task.PreviousStatus
	if !task.ResumesSubRun() {
		return nil, nil
	}
	watches := h.stores(ctx).DAGRunRepository.ResumeWatches()
	acted, err := h.actedRun(ctx, task, root, held)
	if watches == nil || acted == nil || err != nil {
		return nil, err
	}
	// The action took a step out of waiting. A step that does not wait tells
	// the scheduler that the resume is still owed.
	step := slices.IndexFunc(acted.Nodes, func(node *ir.Node) bool { return node != nil && !node.Status.IsWaiting() })
	if step < 0 {
		return nil, nil
	}
	if _, err := watches.Add(ctx, dagrun.ResumeWatch{
		DAGRun: acted.DAGRun(), Root: root, AttemptID: acted.AttemptID, Step: acted.Nodes[step].Step.Name,
		// Only the watch of a decision resumes the callers of a rejected run.
		WhenReady: acted.Status == ir.Rejected, Due: now.UTC(),
	}); err != nil {
		return nil, err
	}
	waiting := *checkpoint
	waiting.Status, waiting.Resume, waiting.QueuedAt = ir.Waiting, false, ""
	waiting.AttemptID, waiting.AttemptKey = held.AttemptID, held.AttemptKey
	waiting.FinishedAt = stringutil.FormatTime(now)
	waiting.Conditions = held.Conditions
	// The steps of the task also carry the messages, which no status holds.
	waiting.Nodes, waiting.PendingStepRetries = held.Nodes, held.PendingStepRetries
	return &waiting, nil
}

// actedRun returns the status of the run whose action task continues: held, the
// run of task itself, or the last one on the path that task retries. It returns
// nil when that one no longer waits for its resume, as after a stop.
func (h *Handler) actedRun(ctx context.Context, task *dispatch.DispatchTask, root ir.DAGRunRef, held *ir.DAGRunStatus) (*ir.DAGRunStatus, error) {
	path, err := dagrun.ParseRetryPath(task.RetryPath)
	if err != nil || len(path.Hops) == 0 {
		return held, err
	}
	attempt, err := h.stores(ctx).DAGRunRepository.FindSubAttempt(ctx, root, path.Hops[len(path.Hops)-1].RunID)
	var status *ir.DAGRunStatus
	if err == nil {
		status, err = attempt.ReadStatusUncached(ctx)
	}
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the run acted on: %w", err)
	}
	switch status.Status { //nolint:exhaustive // A run in any other status continued or ended.
	case ir.Queued, ir.Waiting, ir.Rejected:
		return status, nil
	default:
		return nil, nil
	}
}

// dropOrphanedDispatches removes the pending tasks that have waited a lease
// period for runs that no longer await them, such as a run dequeued before any
// worker claimed it. A task whose run still waits keeps its place however long
// the matching workers stay busy.
func (h *Handler) dropOrphanedDispatches(ctx context.Context, now time.Time) {
	if h.dispatchTaskStore == nil || h.stores(ctx).DAGRunRepository == nil {
		return
	}
	tasks, err := h.dispatchTaskStore.ListStalePending(ctx, now.Add(-h.staleLeaseThreshold))
	if err != nil {
		logger.Warn(ctx, "Failed to list long-pending dispatches", tag.Error(err))
		return
	}
	storeCtx := context.WithoutCancel(ctx)
	for _, task := range tasks {
		if !h.dispatchOrphaned(storeCtx, task) {
			continue
		}
		if err := h.dispatchTaskStore.DeletePending(storeCtx, task.AttemptKey); err != nil {
			logger.Warn(ctx, "Failed to drop a pending dispatch whose run moved on",
				tag.RunID(task.DAGRunID), tag.AttemptKey(task.AttemptKey), tag.Error(err))
			continue
		}
		logger.Info(ctx, "Dropped a pending dispatch whose run moved on",
			tag.RunID(task.DAGRunID), tag.AttemptKey(task.AttemptKey))
	}
}

// dispatchOrphaned reports whether the run of a pending task is gone or no
// longer waits for the attempt the task starts. A run that cannot be read
// keeps its task, so the next pass checks it again.
func (h *Handler) dispatchOrphaned(ctx context.Context, task *dispatch.DispatchTask) bool {
	ctx, err := h.inNamespace(ctx, task.Namespace)
	if err != nil {
		logger.Warn(ctx, "Failed to open the namespace of a long-pending dispatch",
			tag.RunID(task.DAGRunID), tag.Error(err))
		return false
	}
	rootRef := ir.DAGRunRef{Name: task.RootDAGRunName, ID: task.RootDAGRunID}
	_, runStatus, err := h.resolveLatestAttempt(ctx, task.Target, task.DAGRunID, rootRef)
	switch {
	case errors.Is(err, dagrun.ErrDAGRunIDNotFound), errors.Is(err, dagrun.ErrNoStatusData):
		return true
	case err != nil:
		logger.Warn(ctx, "Failed to read the run of a long-pending dispatch",
			tag.RunID(task.DAGRunID), tag.Error(err))
		return false
	}
	if task.AttemptID != "" && runStatus.AttemptID != task.AttemptID {
		return true
	}
	return runStatus.Status != ir.Queued && runStatus.Status != ir.NotStarted
}

// claimedAttemptMovedOn reports whether the run of a claimed task no longer
// waits for it: the run has a newer attempt, finished the claimed one, has a
// stop request, or, for a task held for a worker, is gone, as a dequeue
// removes a run that no worker took. A run with a stop request that no
// worker started is cancelled here, as a cancel through the coordinator
// ends it, since no claim of it remains. A run that cannot be read for
// another reason does not count as moved on.
func (h *Handler) claimedAttemptMovedOn(ctx context.Context, task *coordinatorv1.Task, held bool) bool {
	ctx, err := h.inNamespaceOf(ctx, task.GetNamespace())
	if err != nil {
		return false
	}
	rootRef := ir.DAGRunRef{Name: task.RootDagRunName, ID: task.RootDagRunId}
	attempt, runStatus, err := h.resolveLatestAttempt(ctx, task.Target, task.DagRunId, rootRef)
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData) {
		// The coordinator wrote the attempt of a held root or child run when
		// it took the dispatch, so only a removal can have taken it away.
		return held && h.stores(ctx).DAGRunRepository != nil && (isRootTask(task) || task.ParentDagRunId != "")
	}
	if err != nil || runStatus == nil {
		return false
	}
	if task.AttemptId != "" && attempt.ID() != task.AttemptId {
		return true
	}
	if runStatus.Status.IsTerminal() {
		return true
	}
	if aborting, err := attempt.IsAborting(ctx); err != nil || !aborting {
		return false
	}
	// A cancel that fails leaves the claim, so the worker starts the run
	// and its first heartbeat stops it, rather than the run staying queued
	// with no task.
	return h.cancelAttempt(ctx, attempt).Accepted
}

// isRootTask reports whether task starts or retries a root run.
func isRootTask(task *coordinatorv1.Task) bool {
	return task.ParentDagRunId == "" && (task.RootDagRunId == "" || task.RootDagRunId == task.DagRunId)
}

// writeHeldAttemptStatus writes through the attempt handle kept open since the
// dispatch when there is one, so no two handles write the same run; otherwise
// it opens the attempt for the one write.
func (h *Handler) writeHeldAttemptStatus(ctx context.Context, dagRunID string, attempt dagrun.Attempt, runStatus ir.DAGRunStatus) error {
	h.attemptsMu.Lock()
	cached, ok := h.openAttempts[h.runKey(ctx, dagRunID)]
	if ok && cached.ID() == attempt.ID() {
		delete(h.openAttempts, h.runKey(ctx, dagRunID))
	} else {
		cached = nil
	}
	h.attemptsMu.Unlock()
	if cached != nil {
		defer func() { _ = cached.Close(ctx) }()
		return cached.Write(ctx, runStatus)
	}
	if err := attempt.Open(ctx); err != nil {
		return fmt.Errorf("open attempt: %w", err)
	}
	defer func() { _ = attempt.Close(ctx) }()
	return attempt.Write(ctx, runStatus)
}

// heldDispatchError is the run error for a held dispatch no worker took. It
// says what the matching workers lack, as the conditions of the waiting run
// did. While none matches, it says that one must support the DAG's identity or
// connections, if the DAG has any. It names no worker, since the run's readers
// need not see the worker list.
func (h *Handler) heldDispatchError(task *dispatch.DispatchTask, workers healthyWorkers) string {
	var shortfall error
	if task.Namespace != (dispatch.NamespaceScope{}) || len(task.ConnectionConsumers) > 0 {
		if records, err := workers(); err == nil {
			shortfall = pendingShortfall(records, task)
		}
	}
	reason := heldDispatchFailure(task, h.workerWaitTimeout)
	// What a worker without any consumer lacks is what the DAG needs of one.
	needed := connectionShortfall([]dispatch.WorkerHeartbeatRecord{{LastHeartbeatAt: time.Now().UnixMilli()}}, nil, "", task.ConnectionConsumers)
	switch {
	case errors.Is(shortfall, errNoAgentRunWorkers), errors.Is(shortfall, errNoChatWorkers), errors.Is(shortfall, errNoSandboxWorkers),
		errors.Is(shortfall, errNoHoldWorkers), errors.Is(shortfall, errNoLiveRetryWorkers):
		return shortfall.Error()
	case errors.Is(shortfall, errNoNamespaceWorkers):
		return reason + "; the run needs a worker that supports namespaces, and the matching workers do not: upgrade them"
	case errors.Is(shortfall, errNoIdentityWorkers), errors.Is(needed, errNoIdentityWorkers):
		return reason + "; the DAG uses an identity, so the matching workers must support it: upgrade older ones"
	case task.NeedsConnectionTokens:
		return reason + "; the DAG declares connections, so the matching workers must support them: upgrade older ones"
	}
	return reason
}

// pendingShortfall tells why none of workers can take a pending task, or
// returns nil when one can.
func pendingShortfall(workers []dispatch.WorkerHeartbeatRecord, task *dispatch.DispatchTask) error {
	current := &coordinatorv1.Task{WorkerSelector: task.WorkerSelector, TargetWorkerId: task.TargetWorkerID, Namespace: convert.NamespaceScopeToProto(task.Namespace)}
	return workerShortfall(workers, current, func() taskNeeds {
		return taskNeeds{connectionConsumers: task.ConnectionConsumers}
	})
}

// heldDispatchFailure tells which worker a held dispatch waited for, and how
// long.
func heldDispatchFailure(task *dispatch.DispatchTask, wait time.Duration) string {
	var reason string
	switch {
	case len(task.WorkerSelector) > 0:
		reason = fmt.Sprintf("no worker matched the selector %s within %s", ir.FormatWorkerSelector(task.WorkerSelector), wait)
	case task.TargetWorkerID != "":
		reason = fmt.Sprintf("worker %s did not register within %s", task.TargetWorkerID, wait)
	default:
		reason = fmt.Sprintf("no worker became available within %s", wait)
	}
	return reason
}

func (h *Handler) releasePreparedDispatchAttempt(ctx context.Context, dagRunID string, attempt dagrun.Attempt) {
	if attempt == nil {
		return
	}

	h.attemptsMu.Lock()
	if cachedAttempt, ok := h.openAttempts[h.runKey(ctx, dagRunID)]; ok && cachedAttempt.ID() == attempt.ID() {
		delete(h.openAttempts, h.runKey(ctx, dagRunID))
	}
	h.attemptsMu.Unlock()

	if err := attempt.Close(ctx); err != nil {
		logger.Warn(ctx, "Failed to close prepared attempt after dispatch handoff failure",
			tag.RunID(dagRunID),
			tag.AttemptID(attempt.ID()),
			tag.Error(err),
		)
	}
}

// GetWorkers returns the list of currently connected workers. A call with a
// worker certificate lists only the workers that use that certificate.
func (h *Handler) GetWorkers(ctx context.Context, _ *coordinatorv1.GetWorkersRequest) (*coordinatorv1.GetWorkersResponse, error) {
	caller := h.callerCertificateID(ctx)
	listed := func(certificateID string) bool { return caller == "" || certificateID == caller }
	if h.workerHeartbeatStore == nil {
		h.mu.Lock()
		defer h.mu.Unlock()

		workers := make([]*coordinatorv1.WorkerInfo, 0, len(h.heartbeats))
		now := time.Now()
		for _, hb := range h.heartbeats {
			if !listed(hb.certificateID) {
				continue
			}
			workerInfo := &coordinatorv1.WorkerInfo{
				WorkerId:        hb.workerID,
				Labels:          hb.labels,
				LastHeartbeatAt: hb.lastHeartbeatAt.Unix(),
				HealthStatus:    calculateHealthStatus(now.Sub(hb.lastHeartbeatAt)),
				Version:         hb.version,
				Connection:      convert.WorkerConnectionToProto(hb.connection.kind),
				PlaintextReason: hb.connection.plaintextReason,
				Environment:     hb.environment,

				DefaultNamespaceOnly: h.servesNamespaces() && !hb.namespaces,
				SharesScreen:         hb.sharesScreen,
				SandboxHost:          hb.sandboxHost,
			}
			if !h.addCertificate(workerInfo, hb.certificateID, hb.inviteID) {
				continue
			}
			if hb.stats != nil {
				workerInfo.TotalPollers = hb.stats.TotalPollers
				workerInfo.BusyPollers = hb.stats.BusyPollers
				workerInfo.RunningTasks = hb.stats.RunningTasks
			}
			workers = append(workers, workerInfo)
		}
		return &coordinatorv1.GetWorkersResponse{Workers: workers, Namespaces: h.servesNamespaces()}, nil
	}

	records, err := h.workerHeartbeatStore.List(context.Background())
	if err != nil {
		return nil, status.Error(codes.Internal, "failed to list workers: "+err.Error())
	}

	workers := make([]*coordinatorv1.WorkerInfo, 0, len(records))
	now := time.Now()

	for _, hb := range records {
		if !listed(hb.CertificateID) {
			continue
		}
		workerInfo := &coordinatorv1.WorkerInfo{
			WorkerId:        hb.WorkerID,
			Labels:          hb.Labels,
			LastHeartbeatAt: hb.LastHeartbeatTime().Unix(),
			HealthStatus:    calculateHealthStatus(now.Sub(hb.LastHeartbeatTime())),
			Version:         hb.Version,
			Connection:      convert.WorkerConnectionToProto(hb.Connection),
			PlaintextReason: hb.PlaintextReason,
			Environment:     convert.HostEnvironmentToProto(hb.Environment),

			DefaultNamespaceOnly: h.servesNamespaces() && !hb.Namespaces,
			SharesScreen:         hb.SharesScreen,
			SandboxHost:          convert.SandboxHostToProto(hb.SandboxHost),
		}
		if !h.addCertificate(workerInfo, hb.CertificateID, hb.InviteID) {
			continue
		}

		if hb.Stats != nil {
			workerInfo.TotalPollers = hb.Stats.TotalPollers
			workerInfo.BusyPollers = hb.Stats.BusyPollers
			workerInfo.RunningTasks = convert.WorkerStatsToProto(hb.Stats).RunningTasks
		}

		workers = append(workers, workerInfo)
	}

	return &coordinatorv1.GetWorkersResponse{Workers: workers, Namespaces: h.servesNamespaces()}, nil
}

// addCertificate sets, on the listed worker, the certificate certID it
// connects with, the invite inviteID that the certificate names, and
// whether the certificate is removing, from the copy of the removals. It
// reports false for a revoked certificate: its heartbeat row stays until
// stale cleanup, but its worker is removed, so the list leaves it out. One
// read of the copy decides both, so a listed worker never misses removing
// while its certificate is revoked.
func (h *Handler) addCertificate(worker *coordinatorv1.WorkerInfo, certID, inviteID string) bool {
	if certID == "" {
		return true
	}
	removal, ok := h.removals.get(certID)
	if ok && removal.State == persis.WorkerCertificateRevoked {
		return false
	}
	worker.CertificateId = certID
	worker.InviteId = inviteID
	worker.Removing = ok && removal.State == persis.WorkerCertificateRemoving
	return true
}

// GetH2CCallers lists the hosts, other than workers, that called the
// coordinator over h2c in the last 10 minutes.
func (h *Handler) GetH2CCallers(_ context.Context, _ *coordinatorv1.GetH2CCallersRequest) (*coordinatorv1.GetH2CCallersResponse, error) {
	if h.h2cCallers == nil {
		return &coordinatorv1.GetH2CCallersResponse{}, nil
	}
	return &coordinatorv1.GetH2CCallersResponse{Callers: h.h2cCallers.list()}, nil
}

// calculateHealthStatus determines worker health based on time since last heartbeat.
func calculateHealthStatus(sinceLastHeartbeat time.Duration) coordinatorv1.WorkerHealthStatus {
	const (
		healthyThreshold = 5 * time.Second
		warningThreshold = 15 * time.Second
	)

	switch {
	case sinceLastHeartbeat < healthyThreshold:
		return coordinatorv1.WorkerHealthStatus_WORKER_HEALTH_STATUS_HEALTHY
	case sinceLastHeartbeat < warningThreshold:
		return coordinatorv1.WorkerHealthStatus_WORKER_HEALTH_STATUS_WARNING
	default:
		return coordinatorv1.WorkerHealthStatus_WORKER_HEALTH_STATUS_UNHEALTHY
	}
}

// Heartbeat receives periodic status updates from workers.
func (h *Handler) Heartbeat(ctx context.Context, req *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
	if req.WorkerId == "" {
		return nil, status.Error(codes.InvalidArgument, "worker_id is required")
	}
	if req.Namespaces && !h.servesNamespaces() {
		// The worker takes nothing from a coordinator without namespaces, so
		// it is not recorded as available here.
		return &coordinatorv1.HeartbeatResponse{}, nil
	}
	receivedAt := h.clock().UTC()
	cert := h.callerCertificate(ctx)
	connection := callerConnection(ctx, cert)
	info := &heartbeatInfo{
		workerID:        req.WorkerId,
		labels:          req.Labels,
		stats:           req.Stats,
		lastHeartbeatAt: receivedAt,
		version:         req.Version,

		connectionConsumers: h.workerConnectionConsumers(ctx, req.ConnectionConsumers, req.ConnectionTokens),
		connection:          connection,
		environment:         req.Environment,
		namespaces:          req.Namespaces,
		sharesScreen:        req.SharesScreen,
		sandboxHost:         req.SandboxHost,

		host: req.Host,
	}
	var pass *certificatePass
	h.mu.Lock()
	// A worker is logged as getting only default-namespace tasks when it is
	// first heard from, or stops saying it has namespaces.
	prev := h.heartbeats[req.WorkerId]
	newlyDefaultOnly := !req.Namespaces && (prev == nil || prev.namespaces)
	if cert != nil {
		info.certificateID = cert.Subject.CommonName
		info.inviteID = certificateInviteID(cert)
		if prev != nil && prev.certificateID == info.certificateID && prev.host == req.Host &&
			prev.certificatePass != nil && receivedAt.Before(prev.certificatePass.recheckAt) {
			info.certificatePass = prev.certificatePass
		} else {
			pass = &certificatePass{recheckAt: receivedAt.Add(certificateHeartbeatPass)}
			info.certificatePass = pass
		}
	}
	h.heartbeats[req.WorkerId] = info
	h.mu.Unlock()

	if h.workerHeartbeatStore != nil {
		if err := h.workerHeartbeatStore.Upsert(ctx, dispatch.WorkerHeartbeatRecord{
			WorkerID:        req.WorkerId,
			Labels:          req.Labels,
			Stats:           convert.ProtoToWorkerStats(req.Stats),
			LastHeartbeatAt: receivedAt.UnixMilli(),
			Host:            req.Host,
			Machine:         convert.ProtoToMachineSample(req.Machine),
			Version:         req.Version,

			ConnectionTokens:    len(info.connectionConsumers) > 0,
			ConnectionConsumers: info.connectionConsumers,
			Connection:          connection.kind,
			PlaintextReason:     connection.plaintextReason,
			Environment:         convert.ProtoToHostEnvironment(req.Environment),
			CertificateID:       info.certificateID,
			InviteID:            info.inviteID,
			Namespaces:          req.Namespaces,
			SharesScreen:        req.SharesScreen,
			SandboxHost:         convert.ProtoToSandboxHost(req.SandboxHost),
		}); err != nil {
			if pass != nil {
				// The pass this heartbeat reserved did not happen, so the
				// next heartbeat that shares it makes it.
				h.mu.Lock()
				pass.recheckAt = time.Time{}
				h.mu.Unlock()
			}
			return nil, status.Error(codes.Internal, "failed to persist worker heartbeat: "+err.Error())
		}
	}
	if cert != nil {
		h.observeCertificateHeartbeat(ctx, cert, req, receivedAt, pass)
	}
	h.workerNodes.observe(ctx, req.WorkerId, req.Host, req.Labels, receivedAt)
	if newlyDefaultOnly {
		h.logDefaultOnlyWorker(ctx, req.WorkerId, req.Version)
	}
	if h.dagRunLeaseStore == nil {
		h.refreshLeasesFromHeartbeat(ctx, req.WorkerId, req.Stats, receivedAt)
	}

	cancelledRuns := h.getCancelledRunsForWorker(ctx, req.WorkerId, req.Stats)

	return &coordinatorv1.HeartbeatResponse{
		CancelledRuns: cancelledRuns,
		Namespaces:    h.servesNamespaces(),
		ScreenWatch:   h.screenWatch(req),
		SandboxCalls:  h.sandboxTickets(req),
	}, nil
}

// AckTaskClaim confirms that a worker accepted a claimed task and creates the
// initial active lease for that distributed attempt.
func (h *Handler) AckTaskClaim(ctx context.Context, req *coordinatorv1.AckTaskClaimRequest) (*coordinatorv1.AckTaskClaimResponse, error) {
	if req.ClaimToken == "" {
		return nil, status.Error(codes.InvalidArgument, "claim_token is required")
	}
	if h.dispatchTaskStore == nil {
		return nil, status.Error(codes.FailedPrecondition, "dispatch task store is not configured")
	}
	if h.dagRunLeaseStore == nil {
		return nil, status.Error(codes.FailedPrecondition, "dag-run lease store is not configured")
	}
	if resp, err := h.refuseRemovingAcceptance(ctx, req.WorkerId, req.ClaimToken); resp != nil || err != nil {
		return resp, err
	}

	claimed, err := h.dispatchTaskStore.GetClaim(ctx, req.ClaimToken)
	if err != nil {
		if errors.Is(err, dispatch.ErrDispatchTaskNotFound) {
			return h.ackMissingClaim(ctx, req.AttemptKey, req.WorkerId, req.ClaimToken)
		}
		return nil, status.Error(codes.Internal, "failed to load claim: "+err.Error())
	}
	if claimed.WorkerID != "" && req.WorkerId != "" && claimed.WorkerID != req.WorkerId {
		return &coordinatorv1.AckTaskClaimResponse{Accepted: false, Error: "claim belongs to a different worker"}, nil
	}
	if claimed.Task == nil {
		return &coordinatorv1.AckTaskClaimResponse{Accepted: false, Error: "claim has no task payload"}, nil
	}
	claimOwner := claimed.Owner
	if claimOwner == (dispatch.CoordinatorEndpoint{}) {
		claimOwner = claimed.Task.Owner
	}
	workerID := req.WorkerId
	if workerID == "" {
		workerID = claimed.WorkerID
	}
	if workerID == "" {
		return &coordinatorv1.AckTaskClaimResponse{Accepted: false, Error: "worker_id is required"}, nil
	}

	if claimOwner != (dispatch.CoordinatorEndpoint{}) {
		claimed.Task.Owner = claimOwner
	}
	task, err := convert.DispatchTaskToProto(claimed.Task)
	if err != nil {
		return nil, status.Error(codes.Internal, "failed to encode claimed task: "+err.Error())
	}
	if req.AttemptKey != "" && req.AttemptKey != task.AttemptKey {
		return &coordinatorv1.AckTaskClaimResponse{Accepted: false, Error: "claim belongs to a different attempt"}, nil
	}
	// A duplicate task of an attempt that finished or was replaced must not
	// start it again under that attempt's lease.
	if h.claimedAttemptMovedOn(ctx, task, !claimed.Task.HoldUntil.IsZero()) {
		if err := h.dispatchTaskStore.DeleteClaim(ctx, req.ClaimToken); err != nil {
			return nil, status.Error(codes.Internal, "failed to drop task claim: "+err.Error())
		}
		return &coordinatorv1.AckTaskClaimResponse{Accepted: false, Error: "attempt already finished or superseded"}, nil
	}
	var certificateID string
	if cert := h.callerCertificate(ctx); cert != nil {
		certificateID = cert.Subject.CommonName
	}
	// The mark keeps the claim's expiry from returning the task to the
	// queue while this call writes the lease.
	if err := h.dispatchTaskStore.MarkClaimLeasing(ctx, req.ClaimToken); err != nil {
		if errors.Is(err, dispatch.ErrDispatchTaskNotFound) {
			// An overlapping acknowledgement of the claim may have
			// finished since the claim was read.
			return h.ackMissingClaim(ctx, task.AttemptKey, workerID, req.ClaimToken)
		}
		return nil, status.Error(codes.Internal, "failed to mark task claim: "+err.Error())
	}
	if err := h.attemptOwnership().recordTaskClaim(ctx, task, workerID, certificateID, claimed.Task.Starter); err != nil {
		if errors.Is(err, dispatch.ErrDAGRunLeaseConflict) {
			return &coordinatorv1.AckTaskClaimResponse{Accepted: false, Error: "attempt claim conflicts with the active lease"}, nil
		}
		return nil, status.Error(codes.Internal, "failed to create run lease: "+err.Error())
	}
	if err := h.settleAcceptedRun(ctx, task); err != nil {
		// The lease is the stale-lease check's to end now, so the claim
		// goes and its expiry never queues the attempt again.
		if status.Code(err) != codes.Unavailable {
			h.dropClaim(ctx, req.ClaimToken)
		}
		return nil, err
	}
	// A refusal of the same claim on another call may have dropped the
	// claim already; the lease this call wrote stands.
	if err := h.dispatchTaskStore.DeleteClaim(ctx, req.ClaimToken); err != nil && !errors.Is(err, dispatch.ErrDispatchTaskNotFound) {
		return nil, status.Error(codes.Internal, "failed to finalize task claim: "+err.Error())
	}

	return &coordinatorv1.AckTaskClaimResponse{Accepted: true}, nil
}

// ackMissingClaim answers an acknowledgement of the claim claimToken that
// is gone: accepted when the lease of attemptKey records that claim for
// workerID, as after an acknowledgement that finished first, unless the
// call's certificate was revoked meanwhile, as an acknowledgement that then
// refused the claim found.
func (h *Handler) ackMissingClaim(ctx context.Context, attemptKey, workerID, claimToken string) (*coordinatorv1.AckTaskClaimResponse, error) {
	if attemptKey != "" && workerID != "" {
		lease, err := h.dagRunLeaseStore.Get(ctx, attemptKey)
		if err == nil && lease.MatchesClaim(attemptKey, workerID) && lease.ClaimToken == claimToken {
			if cert := h.callerCertificate(ctx); cert != nil {
				record, err := h.workerCertificates.Get(ctx, cert.Subject.CommonName)
				switch {
				case err == nil && record.State == persis.WorkerCertificateRevoked:
					h.removals.apply(removalOf(record))
					return nil, status.Error(codes.Unauthenticated, removedWorkerMessage)
				case err != nil && !errors.Is(err, persis.ErrWorkerCertificateNotFound):
					// The worker retries an unavailable acceptance.
					return nil, status.Error(codes.Unavailable, "failed to read the worker's certificate; try again")
				}
			}
			return &coordinatorv1.AckTaskClaimResponse{Accepted: true}, nil
		}
		if err != nil && !errors.Is(err, dispatch.ErrDAGRunLeaseNotFound) {
			return nil, status.Error(codes.Internal, "failed to load acknowledged claim: "+err.Error())
		}
	}
	return &coordinatorv1.AckTaskClaimResponse{Accepted: false, Error: "claim not found or expired"}, nil
}

// ClaimAgentSessionCleanup reserves deferred provider cleanup for its owning worker.
func (h *Handler) ClaimAgentSessionCleanup(
	ctx context.Context,
	req *coordinatorv1.ClaimAgentSessionCleanupRequest,
) (*coordinatorv1.ClaimAgentSessionCleanupResponse, error) {
	if req.WorkerId == "" {
		return nil, status.Error(codes.InvalidArgument, "worker_id is required")
	}
	resp, err := h.claimAgentSessionCleanup(ctx, req.WorkerId)
	if h.namespaces == nil || (err == nil && resp.GetFound()) {
		return resp, err
	}
	if err != nil {
		logger.Warn(ctx, "Failed to claim an agent session cleanup of the default namespace", tag.Error(err))
	}
	// Each namespace queues the cleanups of its own removed runs. A call
	// checks the default namespace and one other, in turn for each worker, so
	// an idle claim reads at most two queues and each worker checks every
	// namespace within as many claims as there are namespaces.
	scopes := h.namespaces.Namespaces()
	if len(scopes) == 0 {
		return &coordinatorv1.ClaimAgentSessionCleanupResponse{}, nil
	}
	scope := scopes[h.cleanupCursors.next(req.WorkerId, time.Now())%uint64(len(scopes))]
	scoped, err := h.inNamespace(ctx, scope)
	if err == nil {
		if resp, err = h.claimAgentSessionCleanup(scoped, req.WorkerId); err == nil {
			return resp, nil
		}
	}
	logger.Warn(ctx, "Skipping the agent session cleanups of a namespace",
		slog.String("namespace", scope.ID), tag.Error(err))
	return &coordinatorv1.ClaimAgentSessionCleanupResponse{}, nil
}

// claimAgentSessionCleanup reserves a cleanup that the namespace ctx
// addresses queued for workerID.
func (h *Handler) claimAgentSessionCleanup(
	ctx context.Context,
	workerID string,
) (*coordinatorv1.ClaimAgentSessionCleanupResponse, error) {
	req := &coordinatorv1.ClaimAgentSessionCleanupRequest{WorkerId: workerID}
	if h.stores(ctx).AgentSessionCleanupQueue == nil || h.stores(ctx).DAGRunRepository == nil {
		return nil, status.Error(codes.Unimplemented, "agent session cleanup is not configured")
	}
	job, err := h.stores(ctx).AgentSessionCleanupQueue.Claim(ctx, req.WorkerId, time.Minute)
	if errors.Is(err, persis.ErrNotFound) {
		return &coordinatorv1.ClaimAgentSessionCleanupResponse{}, nil
	}
	if err != nil {
		return nil, status.Error(codes.Internal, "failed to claim agent session cleanup: "+err.Error())
	}
	_, findErr := h.stores(ctx).DAGRunRepository.FindAttempt(ctx, job.Root)
	if findErr == nil {
		if err := h.stores(ctx).AgentSessionCleanupQueue.Release(ctx, req.WorkerId, job.ID, job.ClaimToken, "DAG run still exists"); err != nil {
			return nil, status.Error(codes.Internal, "failed to release agent session cleanup: "+err.Error())
		}
		return &coordinatorv1.ClaimAgentSessionCleanupResponse{}, nil
	}
	if !errors.Is(findErr, dagrun.ErrDAGRunIDNotFound) {
		_ = h.stores(ctx).AgentSessionCleanupQueue.Release(ctx, req.WorkerId, job.ID, job.ClaimToken, findErr.Error())
		return nil, status.Error(codes.Internal, "failed to verify removed DAG run: "+findErr.Error())
	}
	return &coordinatorv1.ClaimAgentSessionCleanupResponse{
		Found:                true,
		JobId:                job.ID,
		ClaimToken:           job.ClaimToken,
		Provider:             job.Resource.Provider,
		SessionId:            job.Resource.SessionID,
		Directory:            job.Resource.Directory,
		OwnerCoordinatorId:   h.owner.ID,
		OwnerCoordinatorHost: h.owner.Host,
		OwnerCoordinatorPort: int32(h.owner.Port), //nolint:gosec // Configured network ports fit in int32.
		Namespace:            convert.NamespaceScopeToProto(scopeOf(ctx)),
	}, nil
}

// CompleteAgentSessionCleanup completes or releases a provider cleanup claim.
func (h *Handler) CompleteAgentSessionCleanup(
	ctx context.Context,
	req *coordinatorv1.CompleteAgentSessionCleanupRequest,
) (*coordinatorv1.CompleteAgentSessionCleanupResponse, error) {
	if req.WorkerId == "" || req.JobId == "" || req.ClaimToken == "" {
		return nil, status.Error(codes.InvalidArgument, "worker_id, job_id, and claim_token are required")
	}
	ctx, err := h.inNamespaceOf(ctx, req.GetNamespace())
	if err != nil {
		return nil, err
	}
	if h.stores(ctx).AgentSessionCleanupQueue == nil {
		return nil, status.Error(codes.Unimplemented, "agent session cleanup is not configured")
	}
	if req.Error == "" {
		err = h.stores(ctx).AgentSessionCleanupQueue.Complete(ctx, req.WorkerId, req.JobId, req.ClaimToken)
	} else {
		err = h.stores(ctx).AgentSessionCleanupQueue.Release(ctx, req.WorkerId, req.JobId, req.ClaimToken, req.Error)
	}
	if err != nil {
		return nil, status.Error(codes.Internal, "failed to update agent session cleanup: "+err.Error())
	}
	return &coordinatorv1.CompleteAgentSessionCleanupResponse{}, nil
}

// RunHeartbeat refreshes leases for tasks owned by this coordinator and returns
// cancellation directives and commands for those exact tasks.
func (h *Handler) RunHeartbeat(ctx context.Context, req *coordinatorv1.RunHeartbeatRequest) (*coordinatorv1.RunHeartbeatResponse, error) {
	if req.WorkerId == "" {
		return nil, status.Error(codes.InvalidArgument, "worker_id is required")
	}
	if h.dagRunLeaseStore == nil {
		return nil, status.Error(codes.FailedPrecondition, "dag-run lease store is not configured")
	}
	cancelledRuns := make([]*coordinatorv1.CancelledRun, 0)
	var commands []*coordinatorv1.RunCommand
	observedAt := time.Now().UTC()
	for _, task := range req.RunningTasks {
		if task == nil || task.AttemptKey == "" {
			continue
		}
		taskCtx, err := h.runningTaskContext(ctx, task)
		if err != nil {
			logger.Warn(ctx, "Skipping run heartbeat for a namespace this coordinator cannot open",
				tag.AttemptKey(task.AttemptKey), tag.Error(err))
			continue
		}
		leased, reason, err := h.refreshRunningTaskLease(taskCtx, req.WorkerId, task, observedAt)
		if err != nil {
			return nil, err
		}
		if reason != "" {
			cancelledRuns = h.appendCancelledRun(ctx, cancelledRuns, req.WorkerId, task, reason)
		}
		// A lease may be missing for a while before the worker must cancel, and
		// until it is found nothing tells that the run is that of the worker.
		if leased {
			commands = append(commands, h.runCommands(taskCtx, task, req.CommandOps)...)
		}
	}

	cancelledRuns = appendCancelledRuns(cancelledRuns, h.getCancelledRunsForWorker(ctx, req.WorkerId, &coordinatorv1.WorkerStats{
		RunningTasks: req.RunningTasks,
	}))
	return &coordinatorv1.RunHeartbeatResponse{CancelledRuns: cancelledRuns, Commands: commands}, nil
}

// refreshRunningTaskLease refreshes the lease of a task that workerID runs.
// It returns whether workerID holds that lease, and why the worker must cancel
// the task, or "" when the task may keep running.
func (h *Handler) refreshRunningTaskLease(
	ctx context.Context,
	workerID string,
	task *coordinatorv1.RunningTask,
	observedAt time.Time,
) (leased bool, cancelReason string, err error) {
	identity, err := runningTaskIdentity(workerID, task)
	if err != nil {
		return false, cancelReasonIncompleteTask, nil
	}
	lease, err := h.dagRunLeaseStore.Get(ctx, identity.claimKey)
	if isLeaseMissing(err) {
		return false, h.cancelIfStillMissing(ctx, &h.missingLeases, task, cancelReasonLeaseMissing), nil
	}
	if err != nil {
		return false, "", status.Error(codes.Internal, "failed to load distributed run lease: "+err.Error())
	}
	if err := h.validateAttemptLease(ctx, lease, identity); err != nil {
		if status.Code(err) == codes.FailedPrecondition {
			return false, cancelReasonLeaseMismatch, nil
		}
		if status.Code(err) == codes.PermissionDenied {
			// None of the task's calls can reach its run, so the worker stops it.
			return false, cancelReasonOtherNamespace, nil
		}
		return false, "", err
	}
	if err := h.refreshRunLeaseAndRepair(ctx, workerID, task, observedAt); err != nil {
		if isLeaseMissing(err) {
			return false, h.cancelIfStillMissing(ctx, &h.missingLeases, task, cancelReasonLeaseMissing), nil
		}
		return false, "", status.Error(codes.Internal, "failed to refresh run lease: "+err.Error())
	}
	h.missingLeases.clear(task.AttemptKey)
	return true, "", nil
}

func isLeaseMissing(err error) bool {
	return errors.Is(err, dispatch.ErrDAGRunLeaseNotFound) || errors.Is(err, persis.ErrCorrupt)
}

// refreshRunLeaseAndRepair records a run heartbeat and undoes a stale-run
// failure that was recorded while the lease was still fresh. It holds the run
// lock that the zombie detector holds while it fails a run and deletes its
// lease, so a heartbeat sees either the leased run or the failed run, never
// the failed run still leased.
func (h *Handler) refreshRunLeaseAndRepair(
	ctx context.Context,
	workerID string,
	task *coordinatorv1.RunningTask,
	observedAt time.Time,
) error {
	held := h.runLocks.lock(h.runKey(ctx, task.DagRunId))
	defer h.runLocks.unlock(h.runKey(ctx, task.DagRunId), held)

	leaseWasFresh, err := h.refreshRunLease(ctx, task, observedAt)
	if err != nil {
		return err
	}
	// A lease that expired before this heartbeat justifies a stale-run
	// failure, so the failure stands and the worker is told to stop.
	if leaseWasFresh {
		h.repairStaleLeaseFailureFromRunHeartbeat(ctx, workerID, task, observedAt)
	}
	return nil
}

// refreshRunLease records a run heartbeat on the lease and reports whether
// the lease was still fresh when the heartbeat arrived. An expired lease of a
// run that has already ended stays expired, so a later heartbeat cannot
// treat it as fresh.
func (h *Handler) refreshRunLease(ctx context.Context, task *coordinatorv1.RunningTask, observedAt time.Time) (bool, error) {
	lease, err := h.dagRunLeaseStore.Get(ctx, task.AttemptKey)
	if err != nil {
		return false, err
	}
	fresh := lease != nil && lease.IsFresh(observedAt, h.staleLeaseThreshold)
	if !fresh {
		_, runStatus, err := h.resolveLatestAttemptForRunningTask(ctx, task)
		if err == nil && runStatus != nil && runStatus.Status.IsTerminal() {
			return false, nil
		}
	}
	if lease != nil && observedAt.Before(lease.LastHeartbeatTime().Add(h.leaseRefreshWriteInterval())) {
		return fresh, nil
	}
	return fresh, h.dagRunLeaseStore.Touch(ctx, task.AttemptKey, observedAt)
}

func (h *Handler) repairStaleLeaseFailureFromRunHeartbeat(
	ctx context.Context,
	workerID string,
	task *coordinatorv1.RunningTask,
	observedAt time.Time,
) {
	if h.stores(ctx).DAGRunRepository == nil || h.dagRunLeaseStore == nil || task == nil || task.AttemptKey == "" {
		return
	}

	repairCtx, cancelRepair := context.WithTimeout(context.WithoutCancel(ctx), runHeartbeatRepairTimeout)
	defer cancelRepair()

	lease, err := h.dagRunLeaseStore.Get(repairCtx, task.AttemptKey)
	if err != nil {
		if !errors.Is(err, dispatch.ErrDAGRunLeaseNotFound) {
			logger.Warn(ctx, "Failed to read distributed lease after run heartbeat",
				tag.AttemptKey(task.AttemptKey),
				tag.Error(err),
			)
		}
		return
	}
	if lease == nil || lease.AttemptID == "" || lease.WorkerID != workerID {
		return
	}

	reason := dispatch.DistributedLeaseExpiredReason(workerID)
	_, currentStatus, err := h.resolveLatestAttempt(repairCtx, lease.DAGRun.Name, lease.DAGRun.ID, lease.Root)
	if err != nil {
		if !errors.Is(err, dagrun.ErrDAGRunIDNotFound) && !errors.Is(err, dagrun.ErrNoStatusData) {
			logger.Warn(ctx, "Failed to read distributed run before stale failure repair",
				tag.RunID(lease.DAGRun.ID),
				tag.AttemptKey(task.AttemptKey),
				tag.Error(err),
			)
		}
		return
	}
	if !h.canRepairStaleLeaseFailureFromRunHeartbeat(workerID, task, lease, currentStatus, reason, observedAt) {
		return
	}

	repairedStatus, swapped, err := h.stores(ctx).DAGRunRepository.CompareAndSwapLatestAttemptStatus(
		repairCtx,
		lease.DAGRun,
		lease.AttemptID,
		ir.Failed,
		func(status *ir.DAGRunStatus) error {
			if !h.canRepairStaleLeaseFailureFromRunHeartbeat(workerID, task, lease, status, reason, observedAt) {
				return errRunHeartbeatRepairSkipped
			}
			restoreStaleLeaseFailure(status, lease, workerID, reason)
			return nil
		}, persis.DAGRunCompareAndSwapOptions{RootDAGRun: lease.Root, ExpectedAttemptKey: lease.AttemptKey},
	)
	if err != nil {
		if errors.Is(err, errRunHeartbeatRepairSkipped) {
			return
		}
		logger.Warn(ctx, "Failed to repair stale distributed run failure after heartbeat",
			tag.RunID(lease.DAGRun.ID),
			tag.AttemptKey(task.AttemptKey),
			tag.Error(err),
		)
		return
	}
	if !swapped {
		return
	}

	h.attemptOwnership().upsertActiveFromStatus(repairCtx, repairedStatus, workerID, lease.AttemptID)
	logger.Info(ctx, "Repaired stale distributed run failure from fresh heartbeat",
		tag.DAG(lease.DAGRun.Name),
		tag.RunID(lease.DAGRun.ID),
		tag.AttemptKey(task.AttemptKey),
	)
}

func (h *Handler) canRepairStaleLeaseFailureFromRunHeartbeat(
	workerID string,
	task *coordinatorv1.RunningTask,
	lease *dispatch.DAGRunLease,
	status *ir.DAGRunStatus,
	reason string,
	observedAt time.Time,
) bool {
	if workerID == "" || task == nil || lease == nil || status == nil {
		return false
	}
	if status.Status != ir.Failed || status.Error != reason {
		return false
	}
	if task.AttemptKey == "" || lease.AttemptKey != task.AttemptKey {
		return false
	}
	if task.DagRunId != "" && lease.DAGRun.ID != "" && task.DagRunId != lease.DAGRun.ID {
		return false
	}
	if task.DagName != "" && lease.DAGRun.Name != "" && task.DagName != lease.DAGRun.Name {
		return false
	}
	if lease.WorkerID != "" && lease.WorkerID != workerID {
		return false
	}
	return dispatch.LeaseMatchesStatus(lease, status, lease.AttemptID, observedAt, h.staleLeaseThreshold)
}

func restoreStaleLeaseFailure(status *ir.DAGRunStatus, lease *dispatch.DAGRunLease, workerID, reason string) {
	status.Status = ir.Running
	status.Error = ""
	status.FinishedAt = ""
	status.WorkerID = workerID
	status.AttemptID = lease.AttemptID
	status.AttemptKey = lease.AttemptKey
	unfinished := make(map[string]bool, len(status.Nodes))
	resume := func(node *ir.Node, status ir.NodeStatus, finishedAt string) {
		node.Status, node.FinishedAt, node.Error, node.Unsettled = status, finishedAt, "", false
		unfinished[node.Step.Name] = true
	}
	for _, node := range status.Nodes {
		switch {
		case node == nil:
		case node.Status == ir.NodeAborted && node.Hold != nil && node.Error == "":
			resume(node, ir.NodeOnHold, "-")
		case node.Status != ir.NodeFailed || node.Error != reason:
		case node.StartedAt != "" && node.StartedAt != "-":
			resume(node, ir.NodeRunning, "")
		default:
			node.StartedAt = "-"
			resume(node, ir.NodeNotStarted, "-")
		}
	}
	// The run itself aborted the steps after its own failures, and these stay so.
	for resumed := true; resumed; {
		resumed = false
		for _, node := range status.Nodes {
			if node == nil || node.Status != ir.NodeAborted ||
				node.Error != runtime.ErrUpstreamFailed.Error() && node.Error != runtime.ErrUpstreamAborted.Error() ||
				!slices.ContainsFunc(node.Step.AllDepends(), func(name string) bool { return unfinished[name] }) {
				continue
			}
			node.StartedAt = "-"
			resume(node, ir.NodeNotStarted, "-")
			resumed = true
		}
	}
}

func (h *Handler) listHealthyWorkers(ctx context.Context) ([]dispatch.WorkerHeartbeatRecord, error) {
	var records []dispatch.WorkerHeartbeatRecord
	if h.workerHeartbeatStore == nil {
		h.mu.Lock()
		for _, hb := range h.heartbeats {
			records = append(records, dispatch.WorkerHeartbeatRecord{
				WorkerID:        hb.workerID,
				Labels:          hb.labels,
				LastHeartbeatAt: hb.lastHeartbeatAt.UnixMilli(),

				ConnectionConsumers: hb.connectionConsumers,
				Namespaces:          hb.namespaces,
			})
		}
		h.mu.Unlock()
	} else {
		var err error
		records, err = h.workerHeartbeatStore.List(ctx)
		if err != nil {
			return nil, err
		}
	}

	now := h.clock().UTC()
	healthy := make([]dispatch.WorkerHeartbeatRecord, 0, len(records))
	for _, record := range records {
		if !dispatch.WorkerHeartbeatFresh(record, now, h.staleHeartbeatThreshold) {
			continue
		}
		// A worker in removal takes no new task, so it cannot take a
		// dispatch either.
		if removal, ok := h.removals.get(record.CertificateID); ok && !removal.State.TakesTasks() {
			continue
		}
		healthy = append(healthy, withLegacyConsumers(record))
	}
	return healthy, nil
}

func (h *Handler) refreshLeasesFromHeartbeat(ctx context.Context, workerID string, stats *coordinatorv1.WorkerStats, observedAt time.Time) {
	if h.stores(ctx).DAGRunRepository == nil || stats == nil || len(stats.RunningTasks) == 0 {
		return
	}
	for _, task := range stats.RunningTasks {
		h.refreshLeaseForRunningTask(ctx, workerID, task, observedAt)
	}
}

func (h *Handler) refreshLeaseForRunningTask(ctx context.Context, workerID string, task *coordinatorv1.RunningTask, observedAt time.Time) {
	if task == nil {
		return
	}

	held := h.runLocks.lock(h.runKey(ctx, task.DagRunId))
	defer h.runLocks.unlock(h.runKey(ctx, task.DagRunId), held)

	attempt, err := h.openRunningAttemptLocked(ctx, task)
	if err != nil {
		logger.Warn(ctx, "Failed to resolve running task for lease refresh",
			tag.RunID(task.DagRunId),
			tag.WorkerID(workerID),
			tag.Error(err),
		)
		return
	}

	runStatus, err := attempt.ReadStatus(ctx)
	if err != nil {
		logger.Warn(ctx, "Failed to read status for heartbeat lease refresh",
			tag.RunID(task.DagRunId),
			tag.WorkerID(workerID),
			tag.Error(err),
		)
		return
	}

	if runStatus.Status != ir.Running || runStatus.WorkerID == "" {
		return
	}
	if runStatus.WorkerID != workerID {
		return
	}
	if task.AttemptKey != "" && runStatus.AttemptKey != task.AttemptKey {
		return
	}
	if h.shouldThrottleLeaseRefresh(runStatus, observedAt) {
		return
	}

	// Every heartbeat reads the status, so the read stays cached and the
	// change goes to a copy.
	refreshed := *runStatus
	refreshed.LeaseAt = observedAt.UnixMilli()
	if err := attempt.Write(ctx, refreshed); err != nil {
		logger.Warn(ctx, "Failed to persist heartbeat lease refresh",
			tag.RunID(task.DagRunId),
			tag.WorkerID(workerID),
			tag.Error(err),
		)
	}
}

func (h *Handler) openRunningAttemptLocked(ctx context.Context, task *coordinatorv1.RunningTask) (dagrun.Attempt, error) {
	if task == nil {
		return nil, fmt.Errorf("running task is nil")
	}

	isSubDAG := task.RootDagRunId != "" && task.RootDagRunId != task.DagRunId
	if isSubDAG {
		if task.RootDagRunName == "" {
			return nil, fmt.Errorf("missing root dag run name for sub-dag %s", task.DagRunId)
		}
		return h.getOrOpenSubLocked(ctx, ir.DAGRunRef{
			Name: task.RootDagRunName,
			ID:   task.RootDagRunId,
		}, task.DagRunId)
	}

	return h.getOrOpenRootLocked(ctx, task.DagName, task.DagRunId)
}

func (h *Handler) shouldThrottleLeaseRefresh(status *ir.DAGRunStatus, observedAt time.Time) bool {
	if status == nil || status.LeaseAt == 0 {
		return false
	}

	lastLease := time.UnixMilli(status.LeaseAt)
	if lastLease.After(observedAt) {
		return false
	}
	return observedAt.Sub(lastLease) < h.leaseRefreshWriteInterval()
}

func (h *Handler) leaseRefreshWriteInterval() time.Duration {
	interval := defaultLeaseRefreshWriteInterval
	if h.staleLeaseThreshold > 0 {
		halfThreshold := h.staleLeaseThreshold / 2
		if halfThreshold > 0 && halfThreshold < interval {
			interval = halfThreshold
		}
	}
	if interval < time.Second {
		return time.Second
	}
	return interval
}

// anyWorkerMatches reports whether a worker matches selector and
// targetWorkerID, and meets needs.
func anyWorkerMatches(workers []dispatch.WorkerHeartbeatRecord, selector map[string]string, targetWorkerID string, needs taskNeeds) bool {
	for _, worker := range workers {
		if !needs.metByRecord(worker) {
			continue
		}
		if dispatch.WorkerHeartbeatMatches(worker, selector, targetWorkerID) {
			return true
		}
	}
	return false
}

func (h *Handler) collectAndRemoveStaleHeartbeats() []*heartbeatInfo {
	h.mu.Lock()
	defer h.mu.Unlock()

	staleThreshold := time.Now().Add(-h.staleHeartbeatThreshold)
	var stale []*heartbeatInfo
	for workerID, info := range h.heartbeats {
		if info.lastHeartbeatAt.Before(staleThreshold) {
			stale = append(stale, info)
			delete(h.heartbeats, workerID)
		}
	}
	return stale
}

func appendCancelledRuns(dst []*coordinatorv1.CancelledRun, src []*coordinatorv1.CancelledRun) []*coordinatorv1.CancelledRun {
	for _, cancelled := range src {
		if cancelled == nil || cancelled.AttemptKey == "" {
			continue
		}
		dst = appendCancelledRunIfMissing(dst, cancelled.AttemptKey)
	}
	return dst
}

func appendCancelledRunIfMissing(cancelledRuns []*coordinatorv1.CancelledRun, attemptKey string) []*coordinatorv1.CancelledRun {
	if attemptKey == "" {
		return cancelledRuns
	}
	for _, cancelled := range cancelledRuns {
		if cancelled != nil && cancelled.AttemptKey == attemptKey {
			return cancelledRuns
		}
	}
	return append(cancelledRuns, &coordinatorv1.CancelledRun{AttemptKey: attemptKey})
}

// getCancelledRunsForWorker returns the running tasks of workerID that the
// worker must cancel.
func (h *Handler) getCancelledRunsForWorker(ctx context.Context, workerID string, stats *coordinatorv1.WorkerStats) []*coordinatorv1.CancelledRun {
	if h.stores(ctx).DAGRunRepository == nil || stats == nil || len(stats.RunningTasks) == 0 {
		return nil
	}

	var cancelledRuns []*coordinatorv1.CancelledRun
	for _, task := range stats.RunningTasks {
		if reason := h.runCancelReason(ctx, task); reason != "" {
			cancelledRuns = h.appendCancelledRun(ctx, cancelledRuns, workerID, task, reason)
		}
	}
	// A removal with stop asks through the lease, which the request was
	// recorded on, so the request reaches the worker whatever else it can
	// read.
	if cert := h.callerCertificate(ctx); cert != nil {
		for _, task := range h.stoppedRuns(ctx, cert.Subject.CommonName, stats.RunningTasks) {
			cancelledRuns = h.appendCancelledRun(ctx, cancelledRuns, workerID, task, cancelReasonWorkerStopped)
		}
	}
	return cancelledRuns
}

// runCancelReason returns why the worker must cancel task according to the
// persisted run, or "" when the task may keep running.
func (h *Handler) runCancelReason(ctx context.Context, task *coordinatorv1.RunningTask) string {
	if task == nil || task.AttemptKey == "" {
		return ""
	}
	ctx, err := h.runningTaskContext(ctx, task)
	if err != nil {
		logger.Warn(ctx, "Failed to open the namespace of a running task while checking cancellation",
			tag.AttemptKey(task.AttemptKey), tag.Error(err))
		return ""
	}

	attempt, runStatus, err := h.resolveLatestAttemptForRunningTask(ctx, task)
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData) {
		return h.cancelIfStillMissing(ctx, &h.missingRuns, task, cancelReasonRunMissing)
	}
	if err != nil {
		logger.Warn(ctx, "Failed to resolve latest attempt while checking cancellation",
			tag.RunID(task.DagRunId),
			tag.AttemptKey(task.AttemptKey),
			tag.Error(err),
		)
		return ""
	}
	if runStatus.AttemptKey != "" && runStatus.AttemptKey != task.AttemptKey {
		// A stalled read that misses the status file of the newest attempt
		// returns an older attempt, so the mismatch waits like missing data.
		return h.cancelIfStillMissing(ctx, &h.missingRuns, task, cancelReasonOtherAttempt)
	}
	h.missingRuns.clear(task.AttemptKey)
	if isCancellableTerminalRunStatus(runStatus.Status) {
		return cancelReasonFailed
	}

	aborting, err := attempt.IsAborting(ctx)
	if err != nil {
		logger.Warn(ctx, "Failed to check abort state while checking cancellation",
			tag.RunID(task.DagRunId),
			tag.AttemptKey(task.AttemptKey),
			tag.Error(err),
		)
		return ""
	}
	if aborting {
		return cancelReasonRequested
	}
	return ""
}

// ReportStatus receives status updates from workers and persists them.
func (h *Handler) ReportStatus(ctx context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
	ctx, err := h.inNamespaceOf(h.eventContext(ctx), req.GetNamespace())
	if err != nil {
		return nil, err
	}

	if h.stores(ctx).DAGRunRepository == nil {
		return nil, status.Error(codes.FailedPrecondition, "status reporting not configured: DAG run storage not available")
	}
	if req.Status == nil {
		return nil, status.Error(codes.InvalidArgument, "status is required")
	}

	// Convert proto to execution.DAGRunStatus
	dagRunStatus, convErr := convert.ProtoToDAGRunStatus(req.Status)
	if convErr != nil {
		return nil, status.Error(codes.InvalidArgument, "failed to convert status: "+convErr.Error())
	}
	if len(dagRunStatus.Labels) == 0 {
		dagRunStatus.Labels = splitTaskLabels(req.Labels)
	}
	chatSteps := takeChatStepMessages(dagRunStatus)
	var activeLease *dispatch.DAGRunLease
	leaseMissing := false
	if h.dagRunLeaseStore != nil {
		var validationErr error
		activeLease, leaseMissing, validationErr = h.validateStatusLease(ctx, req.WorkerId, dagRunStatus)
		if validationErr != nil {
			if status.Code(validationErr) == codes.FailedPrecondition {
				return &coordinatorv1.ReportStatusResponse{Accepted: false, Error: status.Convert(validationErr).Message()}, nil
			}
			return nil, validationErr
		}
	}

	if h.dagRunLeaseStore == nil {
		dagRunStatus.LeaseAt = time.Now().UnixMilli()
	}

	// Acquire per-run mutex to serialize with markRunFailed
	held := h.runLocks.lock(h.runKey(ctx, dagRunStatus.DAGRunID))
	defer h.runLocks.unlock(h.runKey(ctx, dagRunStatus.DAGRunID), held)
	// A worker that gave up on this report may have sent a newer status since,
	// with the answer to a command.
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}

	latestAttempt, latestStatus, err := h.resolveLatestAttempt(ctx, dagRunStatus.Name, dagRunStatus.DAGRunID, dagRunStatus.Root)
	if err != nil {
		if errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
			profileErr := h.reconcileStatusProfile(ctx, activeLease, nil, dagRunStatus)
			if errors.Is(profileErr, errProfileMismatch) {
				logRejectedRemoteStatusUpdate(ctx, req.WorkerId, dagRunStatus, nil, remoteAttemptRejectedSuperseded)
				return &coordinatorv1.ReportStatusResponse{Accepted: false, Error: remoteAttemptRejectedSuperseded}, nil
			}
			if profileErr != nil {
				return nil, status.Error(codes.Internal, "failed to reconcile runtime profile: "+profileErr.Error())
			}
		}
		bootstrappedAttempt, bootstrapped, bootstrapErr := h.bootstrapMissingSubAttempt(ctx, req.WorkerId, req.SourceFile, dagRunStatus, err)
		if bootstrapErr != nil {
			return nil, status.Error(codes.Internal, "failed to bootstrap sub-attempt: "+bootstrapErr.Error())
		}
		if bootstrapped {
			return h.saveFirstStatus(ctx, req.WorkerId, activeLease, bootstrappedAttempt, nil, dagRunStatus, chatSteps)
		}
		if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData) {
			logRejectedRemoteStatusUpdate(ctx, req.WorkerId, dagRunStatus, nil, remoteAttemptRejectedLeaseInactive)
			return &coordinatorv1.ReportStatusResponse{
				Accepted: false,
				Error:    remoteAttemptRejectedLeaseInactive,
			}, nil
		}
		return nil, status.Error(codes.Internal, "failed to resolve latest attempt: "+err.Error())
	}

	ownership := h.attemptOwnership()
	if leaseMissing && latestStatus.Status != ir.NotStarted && !latestStatus.Status.IsTerminal() {
		logRejectedRemoteStatusUpdate(ctx, req.WorkerId, dagRunStatus, latestStatus, remoteAttemptRejectedLeaseInactive)
		return &coordinatorv1.ReportStatusResponse{Accepted: false, Error: remoteAttemptRejectedLeaseInactive}, nil
	}
	// A run that ended has no lease left, so its status names the
	// certificate that accepted it.
	if leaseMissing && latestStatus.Status.IsTerminal() && !h.callerIs(ctx, latestStatus.CertificateID) {
		logRejectedRemoteStatusUpdate(ctx, req.WorkerId, dagRunStatus, latestStatus, remoteAttemptRejectedSuperseded)
		return &coordinatorv1.ReportStatusResponse{Accepted: false, Error: remoteAttemptRejectedSuperseded}, nil
	}
	profileErr := h.reconcileStatusProfile(ctx, activeLease, latestStatus, dagRunStatus)
	if errors.Is(profileErr, errProfileMismatch) {
		logRejectedRemoteStatusUpdate(ctx, req.WorkerId, dagRunStatus, latestStatus, remoteAttemptRejectedSuperseded)
		return &coordinatorv1.ReportStatusResponse{Accepted: false, Error: remoteAttemptRejectedSuperseded}, nil
	}
	if profileErr != nil {
		return nil, status.Error(codes.Internal, "failed to reconcile runtime profile: "+profileErr.Error())
	}
	accepted, rejectReason := ownership.statusDecision(ctx, latestStatus, dagRunStatus, statusDecisionOptions{
		CancellationRequested: h.sameAttemptCancellationRequested(ctx, latestAttempt, latestStatus, dagRunStatus),
		ClaimKey:              dagRunStatus.EffectiveClaimKey(),
		ContinuesSubRuns:      req.GetContinuesSubRuns(),
		RetriesAttemptID:      req.GetRetriesAttemptId(),
	})
	if !accepted {
		logRejectedRemoteStatusUpdate(ctx, req.WorkerId, dagRunStatus, latestStatus, rejectReason)
		return &coordinatorv1.ReportStatusResponse{
			Accepted: false,
			Error:    rejectReason,
		}, nil
	}
	if !sameAttemptStatus(latestStatus, dagRunStatus) {
		retry, err := h.createSubAttempt(ctx, req.WorkerId, req.SourceFile, dagRunStatus, persis.DAGRunCreateAttemptOptions{
			Retry: true, AttemptID: dagRunStatus.AttemptID,
		})
		if err != nil {
			return nil, status.Error(codes.Internal, "failed to start sub-attempt: "+err.Error())
		}
		return h.saveFirstStatus(ctx, req.WorkerId, activeLease, retry, latestStatus, dagRunStatus, chatSteps)
	}
	h.transformLogPaths(ctx, dagRunStatus)
	if endedBeforeAgent(dagRunStatus) {
		dagRunStatus = failedStart(latestStatus, dagRunStatus, req.WorkerId)
	}
	if err := h.transformArtifactPaths(ctx, latestAttempt, latestStatus, dagRunStatus); err != nil {
		return nil, status.Error(codes.Internal, "failed to resolve artifact path: "+err.Error())
	}
	h.keepLegacyLogPaths(ctx, latestStatus, dagRunStatus)
	if len(latestStatus.Labels) > 0 {
		dagRunStatus.Labels = append([]string(nil), latestStatus.Labels...)
	}
	// A worker that predates these does not report them.
	if latestStatus.RetryDisabled {
		dagRunStatus.RetryDisabled = true
	}
	if dagRunStatus.A2AContextID == "" {
		dagRunStatus.A2AContextID = latestStatus.A2AContextID
	}
	// The authenticated context key belongs to admission, not the worker report.
	dagRunStatus.A2AContextKey = latestStatus.A2AContextKey
	if dagRunStatus.TriggerSubject == nil {
		dagRunStatus.TriggerSubject = latestStatus.TriggerSubject
	}
	if dagRunStatus.DAGOutputs == nil {
		dagRunStatus.DAGOutputs = latestStatus.DAGOutputs
	}
	// A worker started without a queued status does not know when the
	// coordinator queued the run while it waited for a worker.
	if dagRunStatus.QueuedAt == "" {
		dagRunStatus.QueuedAt = latestStatus.QueuedAt
	}
	// A worker that predates node lists reports neither, and both must
	// outlive its report so a retry stays narrowed.
	if len(dagRunStatus.TargetNodes) == 0 && len(latestStatus.TargetNodes) > 0 {
		dagRunStatus.TargetNodes = append([]string(nil), latestStatus.TargetNodes...)
	}
	if dagRunStatus.NodeList == nil && latestStatus.NodeList != nil {
		record := *latestStatus.NodeList
		dagRunStatus.NodeList = &record
	}
	// So must the worker node a run was started bound to, which keeps its
	// retries on that worker.
	if dagRunStatus.BoundWorker == "" {
		dagRunStatus.BoundWorker = latestStatus.BoundWorker
	}
	// The coordinator, not the worker, records the certificate that
	// accepted the run, which its lease names while it lasts.
	dagRunStatus.CertificateID = latestStatus.CertificateID
	if activeLease != nil && activeLease.CertificateID != "" {
		dagRunStatus.CertificateID = activeLease.CertificateID
	}

	var answered []dagrun.Command
	if dagRunStatus.Status == ir.Waiting || dagRunStatus.Status.IsTerminal() {
		unlock, _ := persis.LockRun(ctx, latestAttempt)
		defer unlock()
		var open []dagrun.Command
		// What cannot be read does not keep the run from ending.
		open, answered, _ = loggedCommands(ctx, latestAttempt, dagRunStatus.Answers)
		if len(open) > 0 && req.GetAnswersCommands() {
			commands, err := convert.CommandsToProto(dagRunStatus.AttemptKey, open)
			if err != nil {
				return nil, status.Error(codes.Internal, "failed to pass on the commands of the run: "+err.Error())
			}
			return &coordinatorv1.ReportStatusResponse{Accepted: false, Error: commandsUnanswered, Commands: commands}, nil
		}
		// An older worker answers none of them, and their senders may have given up.
		dagrun.AnswerCommands(dagRunStatus, open, time.Now())
		answered = append(answered, open...)
	}
	if dagRunStatus.Status == ir.Waiting {
		h.watchChangedChildren(ctx, dagRunStatus, answered)
	}

	h.keepWaitingBundle(ctx, dagRunStatus, activeLease)
	attempt := latestAttempt
	if dagRunStatus.Status == ir.Waiting {
		h.closeCachedAttemptForRun(ctx, context.WithoutCancel(ctx), dagRunStatus.DAGRunID, latestAttempt.ID())
		persisted, swapped, err := h.stores(ctx).DAGRunRepository.CompareAndSwapLatestAttemptStatus(
			ctx,
			dagRunStatus.DAGRun(),
			// A sub DAG-run in the process of its caller on a worker reports
			// an attempt ID of its own, which the stored status holds.
			latestStatus.AttemptID,
			latestStatus.Status,
			func(current *ir.DAGRunStatus) error {
				if !preservesCompletedManualActions(current, dagRunStatus) {
					return errManualActionCheckpointChange
				}
				// The swap holds the run, so a superseded report cannot
				// write the messages after this one.
				if err := writeChatStepMessages(ctx, latestAttempt, chatSteps); err != nil {
					return err
				}
				*current = *dagRunStatus
				return nil
			}, persis.DAGRunCompareAndSwapOptions{RootDAGRun: dagRunStatus.Root, ExpectedAttemptKey: dagRunStatus.AttemptKey},
		)
		if errors.Is(err, errManualActionCheckpointChange) {
			logRejectedRemoteStatusUpdate(ctx, req.WorkerId, dagRunStatus, latestStatus, remoteAttemptRejectedManualAction)
			return &coordinatorv1.ReportStatusResponse{
				Accepted: false,
				Error:    remoteAttemptRejectedManualAction,
			}, nil
		}
		if err != nil {
			return nil, status.Error(codes.Internal, "failed to write waiting status: "+err.Error())
		}
		if !swapped {
			logRejectedRemoteStatusUpdate(ctx, req.WorkerId, dagRunStatus, persisted, remoteAttemptRejectedSuperseded)
			return &coordinatorv1.ReportStatusResponse{
				Accepted: false,
				Error:    remoteAttemptRejectedSuperseded,
			}, nil
		}
		dagRunStatus = persisted
	} else {
		attempt, err = h.replaceOpenAttempt(ctx, dagRunStatus.DAGRunID, latestAttempt, latestStatus.AttemptID)
		if err != nil {
			return nil, status.Error(codes.Internal, "failed to get/open latest attempt: "+err.Error())
		}
		recordRunOutputs(ctx, attempt, dagRunStatus)
		if err := writeChatStepMessages(ctx, attempt, chatSteps); err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		}
		if err := attempt.Write(ctx, *dagRunStatus); err != nil {
			h.closeCachedAttemptForRun(ctx, context.WithoutCancel(ctx), dagRunStatus.DAGRunID, attempt.ID())
			return nil, status.Error(codes.Internal, "failed to write status: "+err.Error())
		}
	}

	removeCommands(ctx, latestAttempt, answered)
	if dagRunStatus.Status == ir.Waiting || dagRunStatus.Status.IsTerminal() {
		h.commandBells.forget(dagRunStatus.AttemptKey)
	}

	// Persist chat messages for each node.
	h.persistChatMessages(ctx, attempt, dagRunStatus)

	h.syncReportedStatus(ctx, ownership, req.WorkerId, dagRunStatus, attempt.ID())
	h.closeCachedInactiveAttempt(ctx, dagRunStatus, attempt)

	return savedStatusResponse(dagRunStatus), nil
}

func savedStatusResponse(saved *ir.DAGRunStatus) *coordinatorv1.ReportStatusResponse {
	return &coordinatorv1.ReportStatusResponse{Accepted: true, SavedAttemptId: saved.AttemptID, StoresRetries: true}
}

// saveFirstStatus saves the first status that a worker reports of attempt, a new
// attempt of a sub DAG-run in the process of its caller. retried is the status
// of the attempt that it follows, whose artifact directory it shares, and nil
// for the first attempt.
func (h *Handler) saveFirstStatus(
	ctx context.Context,
	workerID string,
	lease *dispatch.DAGRunLease,
	attempt dagrun.Attempt,
	retried, runStatus *ir.DAGRunStatus,
	chatSteps map[string][]ir.LLMMessage,
) (*coordinatorv1.ReportStatusResponse, error) {
	if lease != nil {
		runStatus.CertificateID = lease.CertificateID
	}
	h.transformLogPaths(ctx, runStatus)
	h.keepLegacyLogPaths(ctx, nil, runStatus)
	if err := h.transformArtifactPaths(ctx, attempt, retried, runStatus); err != nil {
		return nil, status.Error(codes.Internal, "failed to resolve artifact path: "+err.Error())
	}
	recordRunOutputs(ctx, attempt, runStatus)
	if err := writeChatStepMessages(ctx, attempt, chatSteps); err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	if err := attempt.Write(ctx, *runStatus); err != nil {
		h.closeCachedAttemptForRun(ctx, context.WithoutCancel(ctx), runStatus.DAGRunID, attempt.ID())
		return nil, status.Error(codes.Internal, "failed to write status: "+err.Error())
	}

	h.persistChatMessages(ctx, attempt, runStatus)

	h.syncReportedStatus(ctx, h.attemptOwnership(), workerID, runStatus, attempt.ID())
	h.closeCachedInactiveAttempt(ctx, runStatus, attempt)

	return savedStatusResponse(runStatus), nil
}

// Once the status is persisted, finish tracking even if the worker disconnects.
// Removing the lease wakes the scheduler, so the admission slot must be free first.
func (h *Handler) syncReportedStatus(
	ctx context.Context, ownership *attemptOwnership, workerID string, status *ir.DAGRunStatus, attemptID string,
) {
	h.finalizeAdmissionForStatus(ctx, status, attemptID)
	ownership.syncFromStatus(context.WithoutCancel(ctx), workerID, status, attemptID)
}

// sameTimestamp reports whether two recorded times are the same instant. A
// writer from before timestamps carried milliseconds drops the fraction, so a
// value without one matches any time in the same second.
func sameTimestamp(a, b string) bool {
	if a == b {
		return true
	}
	ta, errA := stringutil.ParseTime(a)
	tb, errB := stringutil.ParseTime(b)
	if errA != nil || errB != nil || ta.IsZero() || tb.IsZero() {
		return false
	}
	if !strings.Contains(a, ".") || !strings.Contains(b, ".") {
		return ta.Truncate(time.Second).Equal(tb.Truncate(time.Second))
	}
	return ta.Equal(tb)
}

func preservesCompletedManualActions(current, incoming *ir.DAGRunStatus) bool {
	if current == nil || incoming == nil {
		return false
	}
	// The steps of an attempt that has not started are those of the run that it
	// retries, whose actions the retry may drop.
	if current.Status == ir.NotStarted {
		return true
	}
	incomingNodes := make(map[string]*ir.Node, len(incoming.Nodes))
	for _, node := range incoming.Nodes {
		if node != nil {
			incomingNodes[manualActionNodeKey(node.Step)] = node
		}
	}
	for _, node := range current.Nodes {
		if node == nil {
			continue
		}
		completedHumanTask := node.Step.HumanTask != nil && len(node.HumanTaskInput) > 0
		completedApproval := node.Step.Approval != nil && node.ApprovedAt != ""
		pushedBack := node.ApprovalIteration > 0
		if !completedHumanTask && !completedApproval && !pushedBack {
			continue
		}
		next := incomingNodes[manualActionNodeKey(node.Step)]
		if next == nil {
			return false
		}
		if (completedHumanTask || completedApproval) &&
			(next.Status != node.Status || !sameTimestamp(next.FinishedAt, node.FinishedAt)) {
			return false
		}
		if completedHumanTask &&
			(next.Step.HumanTask == nil ||
				!bytes.Equal(next.HumanTaskInput, node.HumanTaskInput) ||
				next.HumanTaskCompletedBy != node.HumanTaskCompletedBy ||
				next.HumanTaskCompletedByID != node.HumanTaskCompletedByID ||
				!equalOptionalString(next.StepOutputsValue, node.StepOutputsValue)) {
			return false
		}
		if completedApproval &&
			(next.Step.Approval == nil ||
				next.ApprovedAt != node.ApprovedAt ||
				next.ApprovedBy != node.ApprovedBy ||
				next.ApprovedByID != node.ApprovedByID ||
				!maps.Equal(next.ApprovalInputs, node.ApprovalInputs)) {
			return false
		}
		if pushedBack &&
			(next.ApprovalIteration != node.ApprovalIteration ||
				!maps.Equal(next.PushBackInputs, node.PushBackInputs) ||
				!reflect.DeepEqual(next.PushBackHistory, node.PushBackHistory) ||
				next.PushBackPreviousStdout != node.PushBackPreviousStdout) {
			return false
		}
	}
	return true
}

func manualActionNodeKey(step ir.Step) string {
	if step.ID != "" {
		return "id:" + step.ID
	}
	return "name:" + step.Name
}

func equalOptionalString(left, right *string) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}

func (h *Handler) closeCachedInactiveAttempt(
	ctx context.Context,
	status *ir.DAGRunStatus,
	attempt dagrun.Attempt,
) {
	if status == nil || attempt == nil {
		return
	}
	if status.Status.IsTerminal() {
		h.mcpAttempts.end(status.AttemptKey)
	}
	if status.Status != ir.Waiting && !status.Status.IsTerminal() {
		return
	}
	h.closeCachedAttemptForRun(ctx, context.WithoutCancel(ctx), status.DAGRunID, attempt.ID())
}

func (h *Handler) bootstrapMissingSubAttempt(
	ctx context.Context,
	workerID string,
	sourceFile string,
	runStatus *ir.DAGRunStatus,
	resolveErr error,
) (dagrun.Attempt, bool, error) {
	// A sub DAG-run whose first report failed before its status was written
	// holds an attempt with no status; a later report adds a new attempt.
	statusless := errors.Is(resolveErr, dagrun.ErrNoStatusData)
	if !errors.Is(resolveErr, dagrun.ErrDAGRunIDNotFound) && !statusless || runStatus == nil {
		return nil, false, nil
	}

	rootRef := runStatus.Root
	if rootRef.ID == "" || rootRef.Name == "" || rootRef.ID == runStatus.DAGRunID {
		return nil, false, nil
	}
	if runStatus.Name == "" || runStatus.DAGRunID == "" {
		return nil, false, nil
	}

	reportingWorkerID, ok := remoteWorkerIDForBootstrap(runStatus, workerID)
	if !ok {
		return nil, false, nil
	}

	rootAttempt, err := h.stores(ctx).DAGRunRepository.FindAttempt(ctx, rootRef)
	if err != nil {
		if errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("find root attempt: %w", err)
	}
	rootStatus, err := rootAttempt.ReadStatus(ctx)
	if err != nil {
		if errors.Is(err, dagrun.ErrNoStatusData) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("read root status: %w", err)
	}
	if rootStatus == nil || rootStatus.Status.IsTerminal() {
		return nil, false, nil
	}

	attempt, err := h.createSubAttempt(ctx, reportingWorkerID, sourceFile, runStatus, persis.DAGRunCreateAttemptOptions{Retry: statusless})
	if err != nil {
		return nil, false, err
	}
	return attempt, true, nil
}

// createSubAttempt creates and opens the attempt of a sub DAG-run in the process
// of its caller that runStatus reports, and completes the identity in runStatus.
func (h *Handler) createSubAttempt(
	ctx context.Context,
	workerID string,
	sourceFile string,
	runStatus *ir.DAGRunStatus,
	opts persis.DAGRunCreateAttemptOptions,
) (dagrun.Attempt, error) {
	rootRef := runStatus.Root
	opts.RootDAGRun = rootRef
	dag := &ir.DAG{Name: runStatus.Name, SourceFile: sourceFile}
	attempt, err := h.stores(ctx).DAGRunRepository.CreateAttempt(ctx, dag, time.Now(), runStatus.DAGRunID, opts)
	if err != nil {
		return nil, fmt.Errorf("create sub-attempt: %w", err)
	}
	if err := attempt.Open(ctx); err != nil {
		return nil, fmt.Errorf("open sub-attempt: %w", err)
	}

	attemptID := runStatus.AttemptID
	if attemptID == "" {
		attemptID = attempt.ID()
		runStatus.AttemptID = attemptID
	}
	runStatus.AttemptKey = ir.GenerateAttemptKey(
		rootRef.Name,
		rootRef.ID,
		runStatus.Name,
		runStatus.DAGRunID,
		attemptID,
	)
	if runStatus.WorkerID == "" {
		runStatus.WorkerID = workerID
	}

	h.cacheOpenAttempt(ctx, runStatus.DAGRunID, attempt)

	return attempt, nil
}

func remoteWorkerIDForBootstrap(runStatus *ir.DAGRunStatus, fallbackWorkerID string) (string, bool) {
	if runStatus == nil {
		return "", false
	}
	if runStatus.WorkerID != "" {
		if !dispatch.IsRemoteWorkerID(runStatus.WorkerID) {
			return "", false
		}
		if fallbackWorkerID != "" && fallbackWorkerID != runStatus.WorkerID {
			return "", false
		}
		return runStatus.WorkerID, true
	}
	if !dispatch.IsRemoteWorkerID(fallbackWorkerID) {
		return "", false
	}
	return fallbackWorkerID, true
}

func (h *Handler) sameAttemptCancellationRequested(
	ctx context.Context,
	attempt dagrun.Attempt,
	latest *ir.DAGRunStatus,
	incoming *ir.DAGRunStatus,
) bool {
	if attempt == nil || latest == nil || incoming == nil {
		return false
	}
	if latest.Status != ir.Failed || incoming.Status != ir.Aborted || !sameAttemptStatus(latest, incoming) {
		return false
	}
	aborting, err := attempt.IsAborting(ctx)
	if err != nil {
		logger.Warn(ctx, "Failed to check abort state while validating remote terminal status",
			tag.RunID(incoming.DAGRunID),
			tag.AttemptKey(incoming.AttemptKey),
			tag.Error(err),
		)
		return false
	}
	return aborting
}

// transformLogPaths rewrites worker-local log paths to coordinator paths, as
// this version names them. A step that did not run in the attempt keeps the log
// of the attempt that ran it. keepLegacyLogPaths then corrects the paths of a
// run in flight across an upgrade.
func (h *Handler) transformLogPaths(ctx context.Context, status *ir.DAGRunStatus) {
	logDir := h.stores(ctx).LogDir
	if logDir == "" {
		return
	}
	dagName, dagRunID, attemptID := logAttempt(status)
	stdout := StreamTypeToExtension(coordinatorv1.LogStreamType_LOG_STREAM_TYPE_STDOUT)
	stderr := StreamTypeToExtension(coordinatorv1.LogStreamType_LOG_STREAM_TYPE_STDERR)
	status.Log = attemptLogFile(logDir, dagName, dagRunID, attemptID, schedulerLogFile)
	attemptDir := filepath.Dir(status.Log)
	logNodes(status, func(node *ir.Node, name string) {
		if file := stepLogFile(name, stdout); !earlierLog(node.Stdout, attemptDir, file) {
			node.Stdout = filepath.Join(attemptDir, file)
		}
		if file := stepLogFile(name, stderr); !earlierLog(node.Stderr, attemptDir, file) {
			node.Stderr = filepath.Join(attemptDir, file)
		}
	})
}

// earlierLog reports whether path is the coordinator's file named file of
// another attempt of the run, or of its root run, than that of attemptDir.
func earlierLog(path, attemptDir, file string) bool {
	dir := filepath.Dir(path)
	return dir != attemptDir && path == filepath.Join(filepath.Dir(attemptDir), filepath.Base(dir), file)
}

// keepLegacyLogPaths points the log paths of a run in flight across an
// upgrade back at the files a released version named, which the log handler
// goes on writing (see attemptLogPath). Only a path that latest, the status
// stored before, does not hold already is checked, so a run this version
// started reaches the file system on its first report only. A nil latest
// checks every path.
func (h *Handler) keepLegacyLogPaths(ctx context.Context, latest, status *ir.DAGRunStatus) {
	logDir := h.stores(ctx).LogDir
	if logDir == "" {
		return
	}
	stored := map[string]*ir.Node{}
	if latest != nil {
		logNodes(latest, func(node *ir.Node, name string) { stored[name] = node })
	}
	dagName, dagRunID, attemptID := logAttempt(status)
	attemptDir := filepath.Dir(attemptLogFile(logDir, dagName, dagRunID, attemptID, schedulerLogFile))
	names := logStepNames(status)
	steps := func() []string { return names }
	stdout := StreamTypeToExtension(coordinatorv1.LogStreamType_LOG_STREAM_TYPE_STDOUT)
	stderr := StreamTypeToExtension(coordinatorv1.LogStreamType_LOG_STREAM_TYPE_STDERR)
	logNodes(status, func(node *ir.Node, name string) {
		prev := stored[name]
		if filepath.Dir(node.Stdout) == attemptDir && (prev == nil || prev.Stdout != node.Stdout) {
			node.Stdout = stepLogPath(logDir, dagName, dagRunID, attemptID, name, stdout, steps)
		}
		if filepath.Dir(node.Stderr) == attemptDir && (prev == nil || prev.Stderr != node.Stderr) {
			node.Stderr = stepLogPath(logDir, dagName, dagRunID, attemptID, name, stderr, steps)
		}
	})
	if latest == nil || latest.Log != status.Log {
		status.Log = schedulerLogPath(logDir, dagName, dagRunID, attemptID)
	}
}

// logAttempt returns the DAG, run, and attempt that name the coordinator
// directory of a run's logs. A sub-DAG run keeps its logs under its root run.
func logAttempt(status *ir.DAGRunStatus) (dagName, dagRunID, attemptID string) {
	dagName, dagRunID, attemptID = status.Name, status.DAGRunID, status.AttemptID
	if status.Root.ID != "" && status.Root.ID != dagRunID {
		dagName, dagRunID = status.Root.Name, status.Root.ID
	}
	// Use dagRunID as attemptID if not set (matches log_handler.go logic)
	if attemptID == "" {
		attemptID = status.DAGRunID
	}
	return dagName, dagRunID, attemptID
}

// logNodes calls fn with each node of a run and the name the coordinator
// keeps its logs under.
func logNodes(status *ir.DAGRunStatus, fn func(node *ir.Node, name string)) {
	visit := func(node *ir.Node, fallbackName string) {
		if node == nil {
			return
		}
		// Use step name, or fallback for handler nodes with empty names
		name := node.Step.Name
		if name == "" {
			name = fallbackName
		}
		fn(node, name)
	}
	for _, node := range status.Nodes {
		visit(node, "step")
	}
	visit(status.OnInit, "on_init")
	visit(status.OnExit, "on_exit")
	visit(status.OnSuccess, "on_success")
	visit(status.OnFailure, "on_failure")
	visit(status.OnAbort, "on_abort")
	visit(status.OnWait, "on_wait")
}

// logStepNames returns the names the coordinator keeps the logs of a run's
// steps under.
func logStepNames(status *ir.DAGRunStatus) []string {
	var names []string
	logNodes(status, func(_ *ir.Node, name string) { names = append(names, name) })
	return names
}

// runLogStepNames returns the names the coordinator keeps the logs of the
// steps of a chunk's run under, or none when the run cannot be read.
func (h *Handler) runLogStepNames(ctx context.Context, chunk *coordinatorv1.LogChunk) []string {
	root := ir.DAGRunRef{Name: chunk.RootDagRunName, ID: chunk.RootDagRunId}
	_, runStatus, err := h.resolveLatestAttempt(ctx, chunk.DagName, chunk.DagRunId, root)
	if err != nil || runStatus == nil {
		return nil
	}
	return logStepNames(runStatus)
}

// transformArtifactPaths rewrites worker-local artifact directories to coordinator paths.
func (h *Handler) transformArtifactPaths(
	ctx context.Context,
	attempt dagrun.Attempt,
	latestStatus *ir.DAGRunStatus,
	incoming *ir.DAGRunStatus,
) error {
	if incoming == nil {
		return nil
	}
	if latestStatus != nil && latestStatus.ArchiveDir != "" {
		incoming.ArchiveDir = latestStatus.ArchiveDir
	} else {
		if incoming.ArchiveDir == "" {
			return nil
		}
		if attempt == nil {
			return fmt.Errorf("dag run attempt is required to resolve artifact path")
		}

		dag, err := attempt.ReadDAG(ctx)
		if err != nil {
			return fmt.Errorf("read DAG for artifact path: %w", err)
		}
		if dag == nil {
			return fmt.Errorf("read DAG for artifact path: DAG is nil")
		}

		overrideDir := ""
		if dag.Artifacts != nil {
			overrideDir = dag.Artifacts.Dir
		}

		// The worker directory is throwaway staging, so a fresh coordinator
		// path is assigned rather than mirroring the reported name.
		artifactDir, err := artifactpath.NewRunDir(ctx, h.stores(ctx).ArtifactDir, overrideDir, dag.Name, incoming.DAGRunID, artifactRunTime(incoming))
		if err != nil {
			return fmt.Errorf("resolve artifact directory: %w", err)
		}
		incoming.ArchiveDir = artifactDir
	}
	if incoming.ArchiveDir == "" {
		return nil
	}
	if err := os.MkdirAll(incoming.ArchiveDir, 0o750); err != nil {
		return fmt.Errorf("create artifact directory: %w", err)
	}
	return nil
}

// artifactRunTime reports the time that places a run in the artifact date
// tree, falling back to now when the reported start time is unusable.
func artifactRunTime(status *ir.DAGRunStatus) time.Time {
	if startedAt, err := stringutil.ParseTime(status.StartedAt); err == nil && !startedAt.IsZero() {
		return startedAt
	}
	return time.Now()
}

// persistChatMessages writes chat messages from status to the attempt.
// Errors are logged but don't fail the status update since messages are auxiliary data.
func (h *Handler) persistChatMessages(ctx context.Context, attempt dagrun.Attempt, status *ir.DAGRunStatus) {
	// Helper to persist messages for a single node
	persistNode := func(node *ir.Node, fallbackName string) {
		if node == nil || len(node.ChatMessages) == 0 {
			return
		}
		// Use step name, or fallback for handler nodes with empty names
		stepName := node.Step.Name
		if stepName == "" {
			stepName = fallbackName
		}
		if err := attempt.WriteStepMessages(ctx, stepName, node.ChatMessages); err != nil {
			logger.Warn(ctx, "Failed to persist chat messages",
				tag.Step(stepName),
				tag.Error(err),
			)
		}
	}

	// Persist messages for regular nodes
	for _, node := range status.Nodes {
		persistNode(node, "step")
	}

	// Persist messages for handler nodes with explicit fallback names
	persistNode(status.OnInit, "on_init")
	persistNode(status.OnExit, "on_exit")
	persistNode(status.OnSuccess, "on_success")
	persistNode(status.OnFailure, "on_failure")
	persistNode(status.OnAbort, "on_abort")
	persistNode(status.OnWait, "on_wait")
}

// takeChatStepMessages removes from status the messages of each step that
// talks with a person, a chat or ask_user step, and returns them by step.
// A worker sends them once a turn changed them; the run's messages store
// keeps them, and a status record leaves them out, as on the server's host.
func takeChatStepMessages(status *ir.DAGRunStatus) map[string][]ir.LLMMessage {
	var taken map[string][]ir.LLMMessage
	for _, node := range status.Nodes {
		if node == nil || !node.Step.TalksWithPerson() || len(node.ChatMessages) == 0 {
			continue
		}
		if taken == nil {
			taken = make(map[string][]ir.LLMMessage)
		}
		taken[node.Step.Name] = node.ChatMessages
		node.ChatMessages = nil
	}
	return taken
}

// writeChatStepMessages writes the messages of the chat steps in chatSteps
// to the run's messages store. A report is accepted only once they are
// written, as a turn on the server's host ends only once its messages are
// saved.
func writeChatStepMessages(ctx context.Context, attempt dagrun.Attempt, chatSteps map[string][]ir.LLMMessage) error {
	for stepName, messages := range chatSteps {
		if err := attempt.WriteStepMessages(ctx, stepName, messages); err != nil {
			return fmt.Errorf("failed to write the messages of chat step %q: %w", stepName, err)
		}
	}
	return nil
}

// withChatStepMessages puts the messages of the run's chat and ask_user steps
// in the status of the run that task retries.
func withChatStepMessages(ctx context.Context, attempt dagrun.Attempt, task *coordinatorv1.Task) error {
	if attempt == nil || task.Operation != coordinatorv1.Operation_OPERATION_RETRY || task.PreviousStatus == nil ||
		!slices.Contains(task.ConnectionConsumers, spec.ConnectionConsumerChat) {
		return nil
	}
	previous, err := convert.ProtoToDAGRunStatus(task.PreviousStatus)
	if err != nil {
		return err
	}
	if err := readChatStepMessages(ctx, attempt, previous); err != nil {
		return err
	}
	task.PreviousStatus, err = convert.DAGRunStatusToProto(previous)
	return err
}

// readChatStepMessages puts in runStatus the messages of each of its chat and
// ask_user steps from the run's messages store, which attempt reads. A worker
// keeps no messages between turns, and a status record leaves them out, so
// the next turn gets them this way.
func readChatStepMessages(ctx context.Context, attempt dagrun.Attempt, runStatus *ir.DAGRunStatus) error {
	for _, node := range runStatus.Nodes {
		if node == nil || !node.Step.TalksWithPerson() {
			continue
		}
		var err error
		if node.ChatMessages, err = attempt.ReadStepMessages(ctx, node.Step.Name); err != nil {
			return fmt.Errorf("read the messages of chat step %q: %w", node.Step.Name, err)
		}
	}
	return nil
}

func (h *Handler) getOrOpenRootLocked(ctx context.Context, dagName, dagRunID string) (dagrun.Attempt, error) {
	ref := ir.DAGRunRef{Name: dagName, ID: dagRunID}
	return h.getOrOpenLocked(ctx, dagRunID, func() (dagrun.Attempt, error) {
		return h.stores(ctx).DAGRunRepository.FindAttempt(ctx, ref)
	})
}

func (h *Handler) resolveLatestAttempt(
	ctx context.Context,
	dagName, dagRunID string,
	rootRef ir.DAGRunRef,
) (dagrun.Attempt, *ir.DAGRunStatus, error) {
	if h.stores(ctx).DAGRunRepository == nil {
		return nil, nil, dagrun.ErrDAGRunIDNotFound
	}

	var (
		attempt dagrun.Attempt
		err     error
	)
	if rootRef.ID != "" && rootRef.ID != dagRunID {
		if rootRef.Name == "" {
			return nil, nil, fmt.Errorf("missing root dag run name for sub-dag %s", dagRunID)
		}
		attempt, err = h.stores(ctx).DAGRunRepository.FindSubAttempt(ctx, rootRef, dagRunID)
	} else {
		attempt, err = h.stores(ctx).DAGRunRepository.FindAttempt(ctx, ir.DAGRunRef{Name: dagName, ID: dagRunID})
	}
	if err != nil {
		return nil, nil, err
	}

	runStatus, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, nil, err
	}
	return attempt, runStatus, nil
}

func (h *Handler) resolveLatestAttemptForRunningTask(ctx context.Context, task *coordinatorv1.RunningTask) (dagrun.Attempt, *ir.DAGRunStatus, error) {
	rootRef := ir.DAGRunRef{Name: task.RootDagRunName, ID: task.RootDagRunId}
	return h.resolveLatestAttempt(ctx, task.DagName, task.DagRunId, rootRef)
}

func (h *Handler) replaceOpenAttempt(
	ctx context.Context,
	cacheKey string,
	latestAttempt dagrun.Attempt,
	expectedAttemptID string,
) (dagrun.Attempt, error) {
	h.attemptsMu.Lock()
	cachedAttempt, ok := h.openAttempts[h.runKey(ctx, cacheKey)]
	if ok && cachedAttempt.ID() == expectedAttemptID {
		h.attemptsMu.Unlock()
		return cachedAttempt, nil
	}
	if ok {
		delete(h.openAttempts, h.runKey(ctx, cacheKey))
	}
	h.attemptsMu.Unlock()

	if ok {
		if err := cachedAttempt.Close(ctx); err != nil {
			logger.Warn(ctx, "Failed to close stale cached attempt",
				tag.RunID(cacheKey),
				tag.AttemptID(cachedAttempt.ID()),
				tag.Error(err),
			)
		}
	}

	if err := latestAttempt.Open(ctx); err != nil {
		return nil, err
	}

	h.attemptsMu.Lock()
	defer h.attemptsMu.Unlock()
	h.openAttempts[h.runKey(ctx, cacheKey)] = latestAttempt
	return latestAttempt, nil
}

// getOrOpenSubAttempt retrieves an open sub-attempt from cache or opens a new one.
// This is used for sub-DAG status reporting in distributed execution.
func (h *Handler) getOrOpenSubAttempt(ctx context.Context, rootRef ir.DAGRunRef, subDAGRunID string) (dagrun.Attempt, error) {
	held := h.runLocks.lock(h.runKey(ctx, subDAGRunID))
	defer h.runLocks.unlock(h.runKey(ctx, subDAGRunID), held)

	return h.getOrOpenSubLocked(ctx, rootRef, subDAGRunID)
}

func (h *Handler) getOrOpenSubLocked(ctx context.Context, rootRef ir.DAGRunRef, subDAGRunID string) (dagrun.Attempt, error) {
	return h.getOrOpenLocked(ctx, subDAGRunID, func() (dagrun.Attempt, error) {
		return h.stores(ctx).DAGRunRepository.FindSubAttempt(ctx, rootRef, subDAGRunID)
	})
}

// getOrOpenLocked retrieves or opens an attempt while its run lock is held.
func (h *Handler) getOrOpenLocked(ctx context.Context, cacheKey string, finder func() (dagrun.Attempt, error)) (dagrun.Attempt, error) {
	h.attemptsMu.RLock()
	if attempt, ok := h.openAttempts[h.runKey(ctx, cacheKey)]; ok {
		h.attemptsMu.RUnlock()
		return attempt, nil
	}
	h.attemptsMu.RUnlock()

	attempt, err := finder()
	if err != nil {
		return nil, err
	}

	if err := attempt.Open(ctx); err != nil {
		return nil, err
	}

	h.attemptsMu.Lock()
	defer h.attemptsMu.Unlock()
	h.openAttempts[h.runKey(ctx, cacheKey)] = attempt
	return attempt, nil
}

// StreamLogs receives log streams from workers and writes them to local filesystem.
func (h *Handler) StreamLogs(stream coordinatorv1.CoordinatorService_StreamLogsServer) error {
	if h.namespaces == nil && h.defaults.LogDir == "" {
		return status.Error(codes.FailedPrecondition, "log streaming not configured: logDir is empty")
	}
	scoped, err := h.scopeLogStream(stream)
	if scoped == nil || err != nil {
		return err
	}
	logDir := h.stores(scoped.ctx).LogDir
	if logDir == "" {
		return status.Error(codes.FailedPrecondition, "log streaming not configured: logDir is empty")
	}

	// Delegate to the log handler
	logHandler := newLogHandler(logDir)
	logHandler.stepNames = func(chunk *coordinatorv1.LogChunk) []string { return h.runLogStepNames(scoped.ctx, chunk) }
	if h.dagRunLeaseStore != nil {
		logHandler.attemptValidator = h.validateAttempt
	}
	defer logHandler.Close(scoped.ctx) // Ensure file handles are closed on stream end or error
	return logHandler.handleStream(scoped)
}

// StreamArtifacts receives artifact streams from workers and writes them to local filesystem.
func (h *Handler) StreamArtifacts(stream coordinatorv1.CoordinatorService_StreamArtifactsServer) error {
	if h.namespaces == nil {
		if h.defaults.ArtifactDir == "" {
			return status.Error(codes.FailedPrecondition, "artifact streaming not configured: artifactDir is empty")
		}
		if h.defaults.DAGRunRepository == nil {
			return status.Error(codes.FailedPrecondition, "artifact streaming not configured: dagRunRepository is empty")
		}
	}
	scoped, err := h.scopeArtifactStream(stream)
	if scoped == nil || err != nil {
		return err
	}
	stores := h.stores(scoped.ctx)
	if stores.ArtifactDir == "" {
		return status.Error(codes.FailedPrecondition, "artifact streaming not configured: artifactDir is empty")
	}
	if stores.DAGRunRepository == nil {
		return status.Error(codes.FailedPrecondition, "artifact streaming not configured: dagRunRepository is empty")
	}

	artifactHandler := newArtifactHandler(stores.DAGRunRepository)
	if h.dagRunLeaseStore != nil {
		artifactHandler.attemptValidator = h.validateAttempt
	}
	return artifactHandler.handleStream(scoped)
}

// GetDAGRunStatus retrieves the status of a DAG run.
// Parent DAGs use this to poll remote sub-DAG status through the coordinator.
func (h *Handler) GetDAGRunStatus(ctx context.Context, req *coordinatorv1.GetDAGRunStatusRequest) (*coordinatorv1.GetDAGRunStatusResponse, error) {
	ctx, err := h.inNamespaceOf(ctx, req.GetNamespace())
	if err != nil {
		return nil, err
	}
	// A call on the peer token that names no attempt reads any run, as the
	// scheduler's and the CLI's do; a worker's call follows the rule of its
	// other reads.
	switch {
	case req.GetWithChatMessages():
		err = h.authorizeChatMessages(ctx, req)
	case req.GetCaller() != nil || h.callerCertificate(ctx) != nil:
		err = h.authorizeCaller(ctx, req.GetCaller())
	}
	if err != nil {
		return nil, err
	}
	if h.stores(ctx).DAGRunRepository == nil {
		return nil, status.Error(codes.FailedPrecondition, "DAG run status query not configured: dagRunRepository is nil")
	}

	if req.DagName == "" || req.DagRunId == "" {
		return nil, status.Error(codes.InvalidArgument, "dag_name and dag_run_id are required")
	}

	var attempt dagrun.Attempt

	// Always read the latest attempt from disk rather than using the openAttempts
	// cache. Remote workers report status to the coordinator, and ReportStatus
	// writes to the coordinator-owned attempt before this status query reads it.
	if req.RootDagRunName != "" && req.RootDagRunId != "" {
		// Look up as a sub-DAG
		rootRef := ir.DAGRunRef{Name: req.RootDagRunName, ID: req.RootDagRunId}
		attempt, err = h.stores(ctx).DAGRunRepository.FindSubAttempt(ctx, rootRef, req.DagRunId)
	} else {
		// Look up as a top-level DAG run
		ref := ir.DAGRunRef{Name: req.DagName, ID: req.DagRunId}
		attempt, err = h.stores(ctx).DAGRunRepository.FindAttempt(ctx, ref)
	}

	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData) {
		return &coordinatorv1.GetDAGRunStatusResponse{
			Found: false,
		}, nil
	}
	if err != nil {
		return nil, status.Error(codes.Internal, "failed to find DAG run status: "+err.Error())
	}

	readStatus := attempt.ReadStatus
	if req.WithChatMessages {
		// The messages go into the steps, which readers of a cached status
		// share.
		readStatus = attempt.ReadStatusUncached
	}
	runStatus, err := readStatus(ctx)
	if err != nil {
		return nil, status.Error(codes.Internal, "failed to read DAG run status: "+err.Error())
	}
	if op := req.GetCommandOp(); op != "" {
		// The task that runs a child run in its process sends the heartbeats of both.
		support := h.commandBells.ring(runStatus.EffectiveClaimKey(), req.DagRunId, op)
		return &coordinatorv1.GetDAGRunStatusResponse{Found: true, CommandSupport: support}, nil
	}
	if req.WithChatMessages {
		if err := readChatStepMessages(ctx, attempt, runStatus); err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		}
	}

	protoStatus, convErr := convert.DAGRunStatusToProto(runStatus)
	if convErr != nil {
		return nil, status.Error(codes.Internal, "failed to convert DAG run status: "+convErr.Error())
	}

	return &coordinatorv1.GetDAGRunStatusResponse{
		Found:  true,
		Status: protoStatus,
	}, nil
}

// GetDAG retrieves the raw specification of a DAG by name.
// Workers use this to obtain DAG definitions that may not be available locally.
func (h *Handler) GetDAG(ctx context.Context, req *coordinatorv1.GetDAGRequest) (*coordinatorv1.GetDAGResponse, error) {
	ctx, err := h.inNamespaceOf(ctx, req.GetNamespace())
	if err != nil {
		return nil, err
	}
	if err := h.authorizeCaller(ctx, req.GetCaller()); err != nil {
		return nil, err
	}
	if h.stores(ctx).DAGRepository == nil {
		return nil, status.Error(codes.Unimplemented, "DAG store not configured: GetDAG is not available")
	}
	spec, err := h.stores(ctx).DAGRepository.GetSpec(ctx, req.Name)
	if err != nil {
		return &coordinatorv1.GetDAGResponse{Error: err.Error()}, nil
	}
	return &coordinatorv1.GetDAGResponse{Spec: spec}, nil
}

// StartZombieDetector starts a background goroutine that periodically checks for zombie runs.
// It detects workers that have stopped sending heartbeats and marks their running tasks as failed.
// The interval parameter controls how often the detector runs (recommended: 45 seconds).
// Call WaitZombieDetector after canceling the context to ensure clean shutdown.
// This method is safe to call multiple times; subsequent calls are no-ops.
func (h *Handler) StartZombieDetector(ctx context.Context, interval time.Duration) {
	h.zombieDetectorMu.Lock()
	defer h.zombieDetectorMu.Unlock()

	if h.zombieDetectorStarted {
		return // Already started
	}
	h.zombieDetectorStarted = true
	h.zombieDetectorDone = make(chan struct{})
	// A stale-run pass observes a missing run once per interval, so the
	// wait for it must outlast the gap between two passes.
	h.missingRuns.keepFor(2 * interval)

	go func() {
		defer close(h.zombieDetectorDone)
		if h.dagRunLeaseStore != nil && !h.awaitLeaseGrace(ctx, interval) {
			return
		}
		h.detectAndCleanupZombies(ctx)
		h.cleanupWorkspaceBundles(ctx, time.Now().UTC())

		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		bundleTicker := time.NewTicker(workspaceBundleCleanupInterval)
		defer bundleTicker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				h.detectAndCleanupZombies(ctx)
			case now := <-bundleTicker.C:
				h.cleanupWorkspaceBundles(ctx, now.UTC())
			}
		}
	}()
}

// awaitLeaseGrace waits one lease period before the first stale-run pass, so
// a replacement coordinator does not fail runs whose workers have not yet
// reported to it. Held dispatches carry their own deadline and keep expiring
// meanwhile. It reports false when ctx ends first.
func (h *Handler) awaitLeaseGrace(ctx context.Context, interval time.Duration) bool {
	grace := time.NewTimer(h.staleLeaseThreshold)
	defer grace.Stop()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return false
		case <-grace.C:
			return true
		case now := <-ticker.C:
			h.expireHeldDispatches(ctx, now.UTC())
		}
	}
}

// WaitZombieDetector waits for the zombie detector goroutine to finish.
// This should be called after the context passed to StartZombieDetector is canceled.
func (h *Handler) WaitZombieDetector() {
	h.zombieDetectorMu.Lock()
	done := h.zombieDetectorDone
	h.zombieDetectorMu.Unlock()

	if done != nil {
		<-done
	}
}

// detectAndCleanupZombies checks for stale workers and marks their tasks as failed.
func (h *Handler) detectAndCleanupZombies(ctx context.Context) {
	h.reconcileWorkerNodes(ctx)

	// Pass 1: clean up stale worker presence records used for discovery.
	if h.workerHeartbeatStore != nil {
		_, _ = h.workerHeartbeatStore.DeleteStale(ctx, time.Now().Add(-h.staleHeartbeatThreshold))
		// The local entries hold only this coordinator's view of each
		// worker, such as when its heartbeat passes to its certificate
		// record, so the stale ones go too.
		h.collectAndRemoveStaleHeartbeats()
	} else {
		for _, info := range h.collectAndRemoveStaleHeartbeats() {
			h.markWorkerTasksFailed(ctx, info)
		}
	}

	// Pass 2: lease-based detection — catches distributed runs whose workers
	// stopped reporting owner-bound run heartbeats, including after coordinator
	// restarts or owner coordinator loss.
	h.detectStaleLeases(ctx)

	// Pass 3: pending dispatches bound to a worker that is gone, and those
	// that resume a sub DAG-run with no worker left for it, become expired
	// holds, which the next step ends.
	h.expireGoneWorkerDispatches(ctx, time.Now().UTC())

	// Pass 4: held dispatches whose wait for a matching worker has passed.
	h.expireHeldDispatches(ctx, time.Now().UTC())

	// Pass 5: pending dispatches left behind by runs that moved on.
	h.dropOrphanedDispatches(ctx, time.Now().UTC())
}

func (h *Handler) cleanupWorkspaceBundles(ctx context.Context, now time.Time) {
	if h.workspaceBundleStore == nil {
		return
	}
	if _, err := h.workspaceBundleStore.CleanupReferenced(
		ctx,
		now.Add(-workspaceBundleTTL),
		h.bundleDigests,
	); err != nil {
		logger.Warn(ctx, "Failed to clean expired workspace bundles", tag.Error(err))
	}
}

func (h *Handler) bundleDigests(ctx context.Context) (map[string]struct{}, error) {
	digests := make(map[string]struct{})
	if h.dispatchTaskStore != nil {
		taskDigests, err := h.dispatchTaskStore.ListBundleDigests(ctx)
		if err != nil {
			return nil, fmt.Errorf("list dispatch bundle references: %w", err)
		}
		for _, digest := range taskDigests {
			if !workspacebundle.ValidDigest(digest) {
				return nil, fmt.Errorf("invalid dispatch bundle digest %q", digest)
			}
			digests[digest] = struct{}{}
		}
	}

	if h.dagRunLeaseStore != nil {
		leases, err := h.dagRunLeaseStore.ListAll(ctx)
		if err != nil {
			return nil, fmt.Errorf("list lease bundle references: %w", err)
		}
		for _, lease := range leases {
			digest := lease.WorkspaceBundleDigest
			if digest == "" {
				continue
			}
			if !workspacebundle.ValidDigest(digest) {
				return nil, fmt.Errorf("invalid lease bundle digest %q", digest)
			}
			digests[digest] = struct{}{}
		}
	}
	return digests, nil
}

// detectStaleLeases reconciles durable distributed-run leases and marks stale
// attempts as failed. When the active-run index is available, recovery is
// bounded by the number of active distributed attempts instead of historical
// DAG-run status files.
func (h *Handler) detectStaleLeases(ctx context.Context) {
	if h.stores(ctx).DAGRunRepository == nil {
		return
	}
	if h.dagRunLeaseStore == nil {
		activeStatuses := []ir.Status{ir.Running}
		statuses, err := h.stores(ctx).DAGRunRepository.ListStatuses(ctx, persis.DAGRunListOptions{Statuses: activeStatuses, Unbounded: true})
		if err != nil {
			logger.Error(ctx, "Failed to list active statuses for lease check", tag.Error(err))
			return
		}
		for _, st := range statuses {
			if st.WorkerID == "" || st.LeaseAt == 0 {
				continue
			}
			if !dagrun.IsLeaseActive(st, h.staleLeaseThreshold) {
				reason := fmt.Sprintf("lease expired: worker %s stopped reporting status", st.WorkerID)
				h.markRunFailed(ctx, st.Name, st.DAGRunID, reason)
			}
		}
		return
	}

	now := time.Now().UTC()
	h.reconcileLeases(ctx, now)

	if h.activeDistributedRunStore != nil {
		h.reconcileActiveRuns(ctx, now)
		return
	}

	h.reconcileRemoteStatuses(ctx, now)
}

func (h *Handler) reconcileLeases(ctx context.Context, now time.Time) {
	leases, err := h.dagRunLeaseStore.ListAll(ctx)
	if err != nil {
		logger.Error(ctx, "Failed to list active distributed leases", tag.Error(err))
		return
	}

	for _, lease := range leases {
		h.reconcileLease(ctx, lease, now)
	}
}

// dropTrackingIfStillMissing deletes the lease and active-run record of an
// attempt whose run cannot be read as that attempt, once that has lasted for
// the stale lease threshold. A read during a storage stall can miss the run,
// and a lease once deleted ends the attempt.
func (h *Handler) dropTrackingIfStillMissing(
	ctx context.Context,
	ownership *attemptOwnership,
	dagRun ir.DAGRunRef,
	attemptKey string,
	reason string,
	leaseMessage string,
	activeRunMessage string,
) {
	if !h.stillMissing(ctx, &h.missingRuns, dagRun, attemptKey, reason) {
		return
	}
	logger.Warn(ctx, "Dropping distributed lease of a run that stays missing",
		tag.DAG(dagRun.Name),
		tag.RunID(dagRun.ID),
		tag.AttemptKey(attemptKey),
		tag.Reason(reason),
	)
	ownership.deleteTracking(ctx, context.WithoutCancel(ctx), dagRun, attemptKey, leaseMessage, activeRunMessage)
}

func (h *Handler) reconcileLease(ctx context.Context, lease dispatch.DAGRunLease, now time.Time) {
	if lease.AttemptKey == "" {
		logger.Warn(ctx, "Skipping distributed lease reconciliation due to missing attempt key",
			tag.DAG(lease.DAGRun.Name),
			tag.RunID(lease.DAGRun.ID),
		)
		return
	}
	ctx, err := h.inNamespace(ctx, lease.Namespace)
	if err != nil {
		logger.Warn(ctx, "Skipping distributed lease reconciliation for a namespace this coordinator cannot open",
			tag.RunID(lease.DAGRun.ID), tag.AttemptKey(lease.AttemptKey), tag.Error(err))
		return
	}
	ownership := h.attemptOwnership()

	attempt, runStatus, err := h.resolveLatestAttempt(ctx, lease.DAGRun.Name, lease.DAGRun.ID, lease.Root)
	switch {
	case err == nil:
	case errors.Is(err, dagrun.ErrDAGRunIDNotFound),
		errors.Is(err, dagrun.ErrNoStatusData),
		errors.Is(err, dagrun.ErrCorruptedStatusData):
		h.dropTrackingIfStillMissing(ctx, ownership, lease.DAGRun, lease.AttemptKey, cancelReasonRunMissing,
			"Failed to delete distributed lease for missing leased run",
			"Failed to delete active distributed run for missing leased run",
		)
		return
	default:
		logger.Error(ctx, "Failed to resolve leased distributed run",
			tag.DAG(lease.DAGRun.Name),
			tag.RunID(lease.DAGRun.ID),
			tag.AttemptKey(lease.AttemptKey),
			tag.Error(err),
		)
		return
	}

	attemptID := lease.AttemptID
	if attemptID == "" && runStatus != nil {
		attemptID = runStatus.AttemptID
	}
	if attemptID == "" && attempt != nil {
		attemptID = attempt.ID()
	}

	if runStatus == nil {
		ownership.deleteTracking(ctx, context.WithoutCancel(ctx), lease.DAGRun, lease.AttemptKey,
			"Failed to delete distributed lease for empty leased status",
			"Failed to delete active distributed run for empty leased status",
		)
		return
	}

	workerID, ok := remoteWorkerID(runStatus, lease.WorkerID)
	if !ok || !dispatch.LeaseIdentityMatchesStatus(&lease, runStatus, attemptID) {
		h.dropTrackingIfStillMissing(ctx, ownership, lease.DAGRun, lease.AttemptKey, cancelReasonOtherAttempt,
			"Failed to delete superseded distributed lease",
			"Failed to delete superseded active distributed run",
		)
		return
	}
	h.missingRuns.clear(lease.AttemptKey)

	switch runStatus.Status {
	case ir.Running, ir.NotStarted, ir.Queued:
		if lease.MatchesClaim(runStatus.EffectiveClaimKey(), workerID) && lease.IsFresh(now, h.staleLeaseThreshold) {
			ownership.upsertActiveFromStatus(ctx, runStatus, workerID, attemptID)
			return
		}
	case ir.Failed, ir.Aborted, ir.Succeeded, ir.PartiallySucceeded, ir.Waiting, ir.Rejected:
		ownership.deleteTracking(ctx, context.WithoutCancel(ctx), lease.DAGRun, lease.AttemptKey,
			"Failed to delete inactive distributed lease",
			"Failed to delete inactive active distributed run",
		)
		return
	default:
		ownership.deleteTracking(ctx, context.WithoutCancel(ctx), lease.DAGRun, lease.AttemptKey,
			"Failed to delete unknown-state distributed lease",
			"Failed to delete unknown-state active distributed run",
		)
		return
	}

	if h.workerHeartbeatStore == nil {
		h.failLeasedRun(ctx, runStatus, attemptID, lease.AttemptKey, dispatch.DistributedLeaseExpiredReason(workerID))
		return
	}

	reconciledStatus, repaired, err := h.repairStaleRun(ctx, runStatus, attemptID, workerID, lease.AttemptKey)
	if err != nil {
		logger.Error(ctx, "Failed to confirm stale distributed run from lease reconciliation",
			tag.DAG(lease.DAGRun.Name),
			tag.RunID(lease.DAGRun.ID),
			tag.AttemptKey(lease.AttemptKey),
			tag.Error(err),
		)
		return
	}
	if repaired {
		logger.Warn(ctx, "Marked stale distributed run as FAILED",
			tag.DAG(lease.DAGRun.Name),
			tag.RunID(lease.DAGRun.ID),
			slog.String("reason", dispatch.DistributedLeaseExpiredReason(workerID)),
		)
		return
	}
	if reconciledStatus == nil {
		return
	}
	if reconciledStatus.AttemptID != attemptID || reconciledStatus.Status.IsTerminal() {
		ownership.deleteTracking(ctx, context.WithoutCancel(ctx), lease.DAGRun, lease.AttemptKey,
			"Failed to delete superseded distributed lease after reconciliation",
			"Failed to delete superseded active distributed run after reconciliation",
		)
		return
	}
	if reconciledWorkerID, ok := remoteWorkerID(reconciledStatus, workerID); ok {
		ownership.restoreConfirmedFromStatus(ctx, reconciledWorkerID, h.withAcceptingCertificate(ctx, reconciledWorkerID, reconciledStatus), attemptID)
	}
}

func (h *Handler) repairStaleRun(
	ctx context.Context,
	status *ir.DAGRunStatus,
	fallbackAttemptID string,
	fallbackWorkerID string,
	attemptKey string,
) (*ir.DAGRunStatus, bool, error) {
	repairCtx := context.WithoutCancel(ctx)
	if status != nil && status.DAGRunID != "" {
		held := h.runLocks.lock(h.runKey(ctx, status.DAGRunID))
		defer h.runLocks.unlock(h.runKey(ctx, status.DAGRunID), held)

		attemptID := status.AttemptID
		if attemptID == "" {
			attemptID = fallbackAttemptID
		}
		h.closeCachedAttemptForRun(ctx, repairCtx, status.DAGRunID, attemptID)
	}

	reconciledStatus, repaired, err := runtime.RepairStaleRemoteRun(repairCtx, runtime.StaleRunRepairConfig{
		DAGRunRepository:              h.stores(ctx).DAGRunRepository,
		DAGRunLeaseStore:              h.dagRunLeaseStore,
		WorkerHeartbeatStore:          h.workerHeartbeatStore,
		StaleLeaseThreshold:           h.staleLeaseThreshold,
		StaleWorkerHeartbeatThreshold: h.staleHeartbeatThreshold,
	}, status, fallbackAttemptID, fallbackWorkerID)
	if err == nil && repaired {
		// The lease goes in the same critical section as the failure, so a
		// run heartbeat never finds the failed run still leased.
		h.attemptOwnership().deleteTracking(ctx, repairCtx, status.DAGRun(), attemptKey,
			"Failed to delete stale distributed lease after confirmed failure",
			"Failed to delete active distributed run after confirmed failure",
		)
	}
	return reconciledStatus, repaired, err
}

// withAcceptingCertificate returns status naming the certificate that
// accepted its run. A status that records none takes the certificate of the
// heartbeat of workerID that confirmed the run.
func (h *Handler) withAcceptingCertificate(ctx context.Context, workerID string, status *ir.DAGRunStatus) *ir.DAGRunStatus {
	if status.CertificateID != "" || h.workerHeartbeatStore == nil {
		return status
	}
	record, err := h.workerHeartbeatStore.Get(ctx, workerID)
	if err != nil || record.CertificateID == "" {
		return status
	}
	confirmed := *status
	confirmed.CertificateID = record.CertificateID
	return &confirmed
}

func (h *Handler) reconcileRemoteStatuses(ctx context.Context, now time.Time) {
	ownership := h.attemptOwnership()
	statuses, err := h.stores(ctx).DAGRunRepository.ListStatuses(ctx, persis.DAGRunListOptions{Statuses: []ir.Status{ir.Running, ir.NotStarted}, Unbounded: true})
	if err != nil {
		logger.Error(ctx, "Failed to list distributed statuses for orphaned lease check", tag.Error(err))
		return
	}

	for _, status := range statuses {
		if status == nil || !dispatch.IsRemoteWorkerID(status.WorkerID) {
			continue
		}

		leaseState, ok := h.loadClaim(ctx, status)
		if !ok {
			continue
		}

		if leaseState.lease.MatchesClaim(status.EffectiveClaimKey(), status.WorkerID) &&
			leaseState.lease.IsFresh(now, h.staleLeaseThreshold) {
			continue
		}

		if h.workerHeartbeatStore == nil {
			h.failLeasedRun(ctx, status, leaseState.attemptID, leaseState.attemptKey, dispatch.DistributedLeaseExpiredReason(status.WorkerID))
			continue
		}

		reconciledStatus, repaired, err := h.repairStaleRun(ctx, status, leaseState.attemptID, status.WorkerID, leaseState.attemptKey)
		if err != nil {
			logger.Error(ctx, "Failed to confirm stale orphaned distributed run",
				tag.DAG(status.Name),
				tag.RunID(status.DAGRunID),
				tag.AttemptKey(leaseState.attemptKey),
				tag.Error(err),
			)
			continue
		}
		if repaired {
			continue
		}
		if reconciledStatus == nil {
			continue
		}
		if reconciledStatus.AttemptID != leaseState.attemptID || reconciledStatus.Status.IsTerminal() {
			ownership.deleteTracking(ctx, context.WithoutCancel(ctx), status.DAGRun(), leaseState.attemptKey,
				"Failed to delete superseded orphaned distributed lease after reconciliation",
				"Failed to delete superseded orphaned active distributed run after reconciliation",
			)
			continue
		}
		if reconciledWorkerID, ok := remoteWorkerID(reconciledStatus, status.WorkerID); ok {
			ownership.restoreConfirmedFromStatus(ctx, reconciledWorkerID, h.withAcceptingCertificate(ctx, reconciledWorkerID, reconciledStatus), leaseState.attemptID)
		}

	}
}

func (h *Handler) reconcileActiveRuns(ctx context.Context, now time.Time) {
	ownership := h.attemptOwnership()
	records, err := h.activeDistributedRunStore.ListAll(ctx)
	if err != nil {
		logger.Error(ctx, "Failed to list active distributed runs", tag.Error(err))
		return
	}

	for _, record := range records {
		if record.AttemptKey == "" {
			continue
		}
		ctx, err := h.inNamespace(ctx, record.Namespace)
		if err != nil {
			logger.Warn(ctx, "Skipping active distributed run of a namespace this coordinator cannot open",
				tag.RunID(record.DAGRun.ID), tag.AttemptKey(record.AttemptKey), tag.Error(err))
			continue
		}

		_, runStatus, err := h.resolveLatestAttempt(ctx, record.DAGRun.Name, record.DAGRun.ID, record.Root)
		switch {
		case err == nil:
		case errors.Is(err, dagrun.ErrDAGRunIDNotFound),
			errors.Is(err, dagrun.ErrNoStatusData),
			errors.Is(err, dagrun.ErrCorruptedStatusData):
			h.dropTrackingIfStillMissing(ctx, ownership, record.DAGRun, record.AttemptKey, cancelReasonRunMissing,
				"Failed to delete distributed lease for missing indexed run",
				"Failed to delete active distributed run for missing indexed run",
			)
			continue
		default:
			logger.Error(ctx, "Failed to resolve indexed distributed run",
				tag.DAG(record.DAGRun.Name),
				tag.RunID(record.DAGRun.ID),
				tag.AttemptKey(record.AttemptKey),
				tag.Error(err),
			)
			continue
		}

		workerID, ok := remoteWorkerID(runStatus, record.WorkerID)
		if !ok || !ownership.indexedRunMatchesStatus(record, runStatus) {
			h.dropTrackingIfStillMissing(ctx, ownership, record.DAGRun, record.AttemptKey, cancelReasonOtherAttempt,
				"Failed to delete superseded distributed lease from active index",
				"Failed to delete superseded active distributed run",
			)
			continue
		}
		h.missingRuns.clear(record.AttemptKey)

		claimKey := runStatus.EffectiveClaimKey()
		if claimKey == "" {
			claimKey = record.AttemptKey
		}
		lease, err := h.dagRunLeaseStore.Get(ctx, claimKey)
		switch {
		case err == nil:
		case errors.Is(err, dispatch.ErrDAGRunLeaseNotFound):
			lease = nil
		default:
			logger.Error(ctx, "Failed to read claim lease for indexed run",
				tag.AttemptKey(claimKey),
				tag.Error(err),
			)
			continue
		}

		if lease.MatchesClaim(claimKey, workerID) && lease.IsFresh(now, h.staleLeaseThreshold) {
			ownership.upsertActiveFromStatus(ctx, runStatus, workerID, record.AttemptID)
			continue
		}

		if h.workerHeartbeatStore == nil {
			h.failLeasedRun(ctx, runStatus, record.AttemptID, record.AttemptKey, dispatch.DistributedLeaseExpiredReason(workerID))
			continue
		}

		reconciledStatus, repaired, err := h.repairStaleRun(ctx, runStatus, record.AttemptID, workerID, record.AttemptKey)
		if err != nil {
			logger.Error(ctx, "Failed to confirm stale indexed distributed run",
				tag.DAG(record.DAGRun.Name),
				tag.RunID(record.DAGRun.ID),
				tag.AttemptKey(record.AttemptKey),
				tag.Error(err),
			)
			continue
		}
		if repaired {
			continue
		}
		if reconciledStatus == nil {
			continue
		}
		if reconciledStatus.AttemptID != record.AttemptID || reconciledStatus.Status.IsTerminal() {
			ownership.deleteTracking(ctx, context.WithoutCancel(ctx), record.DAGRun, record.AttemptKey,
				"Failed to delete superseded indexed distributed lease after reconciliation",
				"Failed to delete superseded indexed active distributed run after reconciliation",
			)
			continue
		}
		if reconciledWorkerID, ok := remoteWorkerID(reconciledStatus, workerID); ok {
			ownership.restoreConfirmedFromStatus(ctx, reconciledWorkerID, h.withAcceptingCertificate(ctx, reconciledWorkerID, reconciledStatus), record.AttemptID)
			continue
		}

	}
}

func (h *Handler) loadClaim(
	ctx context.Context,
	runStatus *ir.DAGRunStatus,
) (*runClaim, bool) {
	attemptID, err := h.resolveAttemptIDForStatus(ctx, runStatus)
	if err != nil {
		logger.Error(ctx, "Failed to resolve distributed attempt for lease check",
			tag.DAG(runStatus.Name),
			tag.RunID(runStatus.DAGRunID),
			tag.Error(err),
		)
		return nil, false
	}

	attemptKey := dispatch.AttemptKeyForStatus(runStatus, attemptID)
	if attemptKey == "" {
		logger.Warn(ctx, "Skipping distributed lease check due to missing attempt key",
			tag.DAG(runStatus.Name),
			tag.RunID(runStatus.DAGRunID),
			tag.AttemptID(attemptID),
		)
		return nil, false
	}

	claimKey := runStatus.EffectiveClaimKey()
	if claimKey == "" {
		claimKey = attemptKey
	}
	lease, err := h.dagRunLeaseStore.Get(ctx, claimKey)
	switch {
	case err == nil:
	case errors.Is(err, dispatch.ErrDAGRunLeaseNotFound):
		lease = nil
	default:
		logger.Error(ctx, "Failed to read claim lease",
			tag.AttemptKey(claimKey),
			tag.Error(err),
		)
		return nil, false
	}

	return &runClaim{
		attemptID:  attemptID,
		attemptKey: attemptKey,
		lease:      lease,
	}, true
}

func (h *Handler) failLeasedRun(
	ctx context.Context,
	status *ir.DAGRunStatus,
	attemptID string,
	attemptKey string,
	reason string,
) {
	if status == nil {
		return
	}
	h.failCurrentRemoteAttempt(
		ctx,
		status.DAGRun(),
		status.Root,
		attemptID,
		attemptKey,
		reason,
		status.Status,
	)
}

func (h *Handler) resolveAttemptIDForStatus(ctx context.Context, status *ir.DAGRunStatus) (string, error) {
	if status == nil {
		return "", nil
	}
	if status.AttemptID != "" {
		return status.AttemptID, nil
	}

	storeCtx := context.WithoutCancel(ctx)
	if !status.Root.Zero() {
		attempt, err := h.stores(ctx).DAGRunRepository.FindSubAttempt(storeCtx, status.Root, status.DAGRunID)
		if err != nil {
			return "", err
		}
		return attempt.ID(), nil
	}

	attempt, err := h.stores(ctx).DAGRunRepository.FindAttempt(storeCtx, status.DAGRun())
	if err != nil {
		return "", err
	}
	return attempt.ID(), nil
}

// withdrawAutoRetry keeps retry_policy from retrying a direct dispatch that no
// worker took. Its caller learns of the failure, and an automatic retry would
// wait in the queue without the limit that the dispatch has.
func withdrawAutoRetry(runStatus *ir.DAGRunStatus) {
	runStatus.AutoRetryLimit = 0
}

// failUnfinishedRun ends runStatus as failed for reason. Its unfinished steps end
// with it, as runtime.FailUnfinishedSteps tells, so a retry runs them again, and the
// others keep their results.
func failUnfinishedRun(runStatus *ir.DAGRunStatus, reason string, now time.Time) {
	finishedAt := stringutil.FormatTime(now)
	if runStatus.Status == ir.Queued {
		// The time is that of the execution before, or of the dispatch.
		runStatus.StartedAt = ""
	}
	runStatus.Status = ir.Failed
	runStatus.FinishedAt = finishedAt
	runStatus.Error = reason
	runStatus.Nodes = runtime.FailUnfinishedSteps(runStatus.Nodes, reason, finishedAt)
}

func (h *Handler) failCurrentRemoteAttempt(
	ctx context.Context,
	dagRun ir.DAGRunRef,
	root ir.DAGRunRef,
	attemptID string,
	attemptKey string,
	reason string,
	expectedStatuses ...ir.Status,
) {
	storeCtx := context.WithoutCancel(ctx)
	held := h.runLocks.lock(h.runKey(ctx, dagRun.ID))
	defer h.runLocks.unlock(h.runKey(ctx, dagRun.ID), held)

	if attemptID == "" {
		logger.Error(ctx, "Skipping distributed stale-run repair due to missing attempt ID",
			tag.DAG(dagRun.Name),
			tag.RunID(dagRun.ID),
		)
		return
	}

	h.closeCachedAttemptForRun(ctx, storeCtx, dagRun.ID, attemptID)

	mutate := func(status *ir.DAGRunStatus) error {
		failUnfinishedRun(status, reason, time.Now())
		return nil
	}

	var (
		status  *ir.DAGRunStatus
		swapped bool
		err     error
	)

	for _, expectedStatus := range expectedStatuses {
		status, swapped, err = h.stores(ctx).DAGRunRepository.CompareAndSwapLatestAttemptStatus(
			storeCtx,
			dagRun,
			attemptID,
			expectedStatus,
			mutate, persis.DAGRunCompareAndSwapOptions{RootDAGRun: root, ExpectedAttemptKey: attemptKey},
		)
		if err != nil {
			logger.Error(ctx, "Failed to fail stale distributed run",
				tag.RunID(dagRun.ID),
				slog.String("expected_status", expectedStatus.String()),
				tag.Error(err),
			)
			return
		}
		if swapped || status == nil || status.AttemptID != attemptID || status.Status == expectedStatus {
			break
		}
	}

	if status == nil {
		h.attemptOwnership().deleteTracking(ctx, storeCtx, dagRun, attemptKey,
			"Failed to delete orphaned distributed lease",
			"Failed to delete orphaned active distributed run",
		)
		return
	}
	if status.AttemptID != attemptID || status.Status.IsTerminal() {
		h.attemptOwnership().deleteTracking(ctx, storeCtx, dagRun, attemptKey,
			"Failed to delete superseded distributed lease",
			"Failed to delete superseded active distributed run",
		)
		return
	}
	if !swapped {
		return
	}

	if h.dispatchAdmissionStore != nil && attemptKey != "" {
		if err := h.dispatchAdmissionStore.FinalizeAdmissionAttempt(storeCtx, attemptKey); err != nil {
			logger.Warn(ctx, "Failed to finalize dispatch admission after stale-run failure",
				tag.AttemptKey(attemptKey),
				tag.Error(err),
			)
		}
	}
	h.attemptOwnership().deleteTracking(ctx, storeCtx, dagRun, attemptKey,
		"Failed to delete stale distributed lease after failure",
		"Failed to delete active distributed run after failure",
	)

	logger.Warn(ctx, "Marked stale distributed run as FAILED",
		tag.DAG(dagRun.Name),
		tag.RunID(dagRun.ID),
		slog.String("reason", reason),
	)
}

func (h *Handler) closeCachedAttemptForRun(ctx, closeCtx context.Context, dagRunID, attemptID string) {
	h.attemptsMu.Lock()
	cachedAttempt, ok := h.openAttempts[h.runKey(ctx, dagRunID)]
	if ok && attemptID != "" && cachedAttempt.ID() != attemptID {
		ok = false
	}
	if ok {
		delete(h.openAttempts, h.runKey(ctx, dagRunID))
	}
	h.attemptsMu.Unlock()

	if !ok {
		return
	}

	if err := cachedAttempt.Close(closeCtx); err != nil {
		logger.Warn(ctx, "Failed to close cached distributed attempt",
			tag.RunID(dagRunID),
			tag.AttemptID(cachedAttempt.ID()),
			tag.Error(err),
		)
	}
}

// markRunFailed is kept for compatibility with older tests and non-lease based
// cleanup paths. It marks the latest active attempt failed without requiring a
// lease record.
func (h *Handler) markRunFailed(ctx context.Context, dagName, dagRunID, reason string) {
	if h.stores(ctx).DAGRunRepository == nil {
		return
	}
	storeCtx := context.WithoutCancel(ctx)

	held := h.runLocks.lock(h.runKey(ctx, dagRunID))
	defer h.runLocks.unlock(h.runKey(ctx, dagRunID), held)

	var attempt dagrun.Attempt
	var needsOpen bool

	h.attemptsMu.RLock()
	cachedAttempt, ok := h.openAttempts[h.runKey(ctx, dagRunID)]
	h.attemptsMu.RUnlock()

	if ok {
		attempt = cachedAttempt
		needsOpen = false
	} else {
		ref := ir.DAGRunRef{Name: dagName, ID: dagRunID}
		foundAttempt, err := h.stores(ctx).DAGRunRepository.FindAttempt(storeCtx, ref)
		if err != nil {
			logger.Error(ctx, "Failed to find attempt for zombie cleanup",
				tag.DAG(dagName), tag.RunID(dagRunID), tag.Error(err))
			return
		}
		attempt = foundAttempt
		needsOpen = true
	}
	if !needsOpen {
		defer h.closeCachedAttemptForRun(ctx, storeCtx, dagRunID, attempt.ID())
	}

	dagRunStatus, err := attempt.ReadStatusUncached(storeCtx)
	if err != nil {
		logger.Error(ctx, "Failed to read status for zombie cleanup",
			tag.DAG(dagName), tag.RunID(dagRunID), tag.Error(err))
		return
	}

	if dagRunStatus.Status.IsTerminal() {
		return
	}

	failUnfinishedRun(dagRunStatus, reason, time.Now())

	if needsOpen {
		if err := attempt.Open(storeCtx); err != nil {
			logger.Error(ctx, "Failed to open attempt for zombie cleanup",
				tag.DAG(dagName), tag.RunID(dagRunID), tag.Error(err))
			return
		}
		defer func() {
			if err := attempt.Close(storeCtx); err != nil {
				logger.Warn(ctx, "Failed to close attempt in markRunFailed",
					tag.DAG(dagName), tag.RunID(dagRunID), tag.Error(err))
			}
		}()
	}

	storeCtx = h.eventContext(storeCtx)
	unlock, _ := persis.LockRun(storeCtx, attempt)
	defer unlock()
	if err := persis.ParkAttempt(storeCtx, attempt, dagRunStatus); err != nil {
		logger.Error(ctx, "Failed to write failed status for zombie cleanup",
			tag.DAG(dagName), tag.RunID(dagRunID), tag.Error(err))
		return
	}
	h.finalizeAdmissionForStatus(ctx, dagRunStatus, attempt.ID())

	logger.Warn(ctx, "Marked zombie run as FAILED",
		tag.DAG(dagName), tag.RunID(dagRunID), slog.String("reason", reason))
}

// markWorkerTasksFailed is kept for compatibility with tests that exercise the
// worker-heartbeat cleanup path directly.
func (h *Handler) markWorkerTasksFailed(ctx context.Context, info *heartbeatInfo) {
	if h.stores(ctx).DAGRunRepository == nil || info == nil || info.stats == nil {
		return
	}
	for _, task := range info.stats.RunningTasks {
		if task == nil {
			continue
		}
		h.markRunFailed(ctx, task.DagName, task.DagRunId, fmt.Sprintf("worker %s became unresponsive", info.workerID))
	}
}

// RequestCancel handles requests to cancel a DAG run.
// Parent workers use this for sub-DAG cancellation through the coordinator.
func (h *Handler) RequestCancel(ctx context.Context, req *coordinatorv1.RequestCancelRequest) (*coordinatorv1.RequestCancelResponse, error) {
	ctx, err := h.inNamespaceOf(ctx, req.GetNamespace())
	if err != nil {
		return nil, err
	}
	if h.stores(ctx).DAGRunRepository == nil {
		return nil, status.Error(codes.FailedPrecondition, "cancellation not available: DAG run storage not configured")
	}
	if req.DagName == "" {
		return nil, status.Error(codes.InvalidArgument, "dag_name is required")
	}
	if req.DagRunId == "" {
		return nil, status.Error(codes.InvalidArgument, "dag_run_id is required")
	}

	ctx = logger.WithValues(ctx,
		tag.DAG(req.DagName),
		tag.RunID(req.DagRunId),
	)
	attempt, err := h.findCancelAttempt(ctx, req)
	if err != nil {
		logger.Warn(ctx, "Failed to find DAG run for cancellation", tag.Error(err))
		return &coordinatorv1.RequestCancelResponse{
			Accepted: false,
			Error:    fmt.Sprintf("failed to find DAG run: %v", err),
		}, nil
	}
	return h.cancelAttempt(ctx, attempt), nil
}

// findCancelAttempt returns the latest attempt of the DAG run that req
// names, a root run or a sub-DAG run.
func (h *Handler) findCancelAttempt(ctx context.Context, req *coordinatorv1.RequestCancelRequest) (dagrun.Attempt, error) {
	var attempt dagrun.Attempt
	var err error

	isSubDAG := req.RootDagRunId != "" && req.RootDagRunId != req.DagRunId
	if isSubDAG {
		rootRef := ir.DAGRunRef{Name: req.RootDagRunName, ID: req.RootDagRunId}
		attempt, err = h.stores(ctx).DAGRunRepository.FindSubAttempt(ctx, rootRef, req.DagRunId)
		logger.Info(ctx, "Looking up sub-DAG attempt for cancellation",
			slog.String("root-dag-run-id", req.RootDagRunId),
		)
	} else {
		ref := ir.DAGRunRef{Name: req.DagName, ID: req.DagRunId}
		attempt, err = h.stores(ctx).DAGRunRepository.FindAttempt(ctx, ref)
		logger.Info(ctx, "Looking up DAG attempt for cancellation")
	}
	return attempt, err
}

// cancelAttempt sets the cancel request of attempt, and ends at once an
// attempt that no worker started.
func (h *Handler) cancelAttempt(ctx context.Context, attempt dagrun.Attempt) *coordinatorv1.RequestCancelResponse {
	// Set the abort flag
	if err := attempt.Abort(ctx); err != nil {
		logger.Warn(ctx, "Failed to abort DAG run", tag.Error(err))
		return &coordinatorv1.RequestCancelResponse{
			Accepted: false,
			Error:    fmt.Sprintf("failed to abort: %v", err),
		}
	}

	if err := finalizeNotStartedCancellation(ctx, attempt); err != nil {
		logger.Warn(ctx, "Failed to finalize pending cancelled DAG run", tag.Error(err))
		return &coordinatorv1.RequestCancelResponse{
			Accepted: false,
			Error:    fmt.Sprintf("failed to finalize cancellation: %v", err),
		}
	}
	h.finalizeAdmissionForAttempt(ctx, attempt)
	h.dropHeldDispatch(ctx, attempt)

	logger.Info(ctx, "DAG run cancellation requested successfully")
	return &coordinatorv1.RequestCancelResponse{Accepted: true}
}

// dropHeldDispatch removes the pending task of a cancelled run that was
// waiting for a worker, so a worker registering later does not run it, and
// closes the attempt held open for it since the dispatch.
func (h *Handler) dropHeldDispatch(ctx context.Context, attempt dagrun.Attempt) {
	if h.dispatchTaskStore == nil || attempt == nil {
		return
	}
	runStatus, err := attempt.ReadStatus(ctx)
	if err != nil || runStatus == nil || runStatus.Status != ir.Aborted {
		return
	}
	attemptKey := dispatch.AttemptKeyForStatus(runStatus, attempt.ID())
	if attemptKey == "" {
		return
	}
	if err := h.dispatchTaskStore.DeletePending(context.WithoutCancel(ctx), attemptKey); err != nil {
		logger.Warn(ctx, "Failed to drop the pending task of a cancelled run",
			tag.AttemptKey(attemptKey), tag.Error(err))
	}
	h.closeCachedAttemptForRun(ctx, context.WithoutCancel(ctx), runStatus.DAGRunID, attempt.ID())
}

// notStartedCancellationReason is the run error shown to users for a run
// canceled before any worker started it.
const notStartedCancellationReason = "canceled before the run started"

func finalizeNotStartedCancellation(ctx context.Context, attempt dagrun.Attempt) error {
	if attempt == nil {
		return nil
	}

	status, err := attempt.ReadStatusUncached(ctx)
	if err != nil {
		return fmt.Errorf("read attempt status: %w", err)
	}
	if status == nil {
		return nil
	}
	// A queued run that no worker has claimed is also one that never started;
	// a held dispatch waits in that state.
	if status.Status != ir.NotStarted && (status.Status != ir.Queued || status.WorkerID != "") {
		return nil
	}

	// A resumed run holds the steps that wait, such as the one that calls the
	// sub DAG-run it was to continue. They end as in the stop of a waiting
	// run, so that a retry runs them again.
	dagrun.AbortWaiting(status, stringutil.FormatTime(time.Now().UTC()))
	status.Error = notStartedCancellationReason
	status.WorkerID = ""
	status.PID = 0
	status.PIDStartedAt = 0
	status.LeaseAt = 0

	if err := attempt.Open(ctx); err != nil {
		return fmt.Errorf("open attempt for cancellation finalization: %w", err)
	}
	defer func() { _ = attempt.Close(ctx) }()

	if err := attempt.Write(ctx, *status); err != nil {
		return fmt.Errorf("write cancelled attempt status: %w", err)
	}

	return nil
}
