// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/procutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/sock"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/proc"
)

const staleLocalRunStartupGrace = 2 * time.Second

// A stop of a waiting run waits up to waitingStopSettleTimeout for the process
// that recorded the checkpoint to release the run.
const (
	waitingStopSettleTimeout = 5 * time.Second
	waitingStopPollInterval  = 50 * time.Millisecond
)

// ServiceRunStartTimeout is how long a run of a DAG that sets restart_policy may
// stay queued or not started before the scheduler checks whether anything will
// still start it.
const ServiceRunStartTimeout = 5 * time.Minute

// ErrServiceRunActive says a DAG that sets restart_policy has an active run, which
// a new run would run next to.
var ErrServiceRunActive = errors.New("a DAG with a restart_policy has one run at a time")

// ManagerOption configures a Manager.
type ManagerOption func(*Manager)

// WithManagerClock overrides the Manager clock.
func WithManagerClock(now func() time.Time) ManagerOption {
	return func(m *Manager) {
		if now != nil {
			m.nowFunc = now
		}
	}
}

// WithLatestStatusAllHistory makes latest-status lookups search all retained runs.
func WithLatestStatusAllHistory() ManagerOption {
	return func(m *Manager) {
		m.latestAttemptOptions.AllHistory = true
	}
}

// WithManagerNamespace binds the Manager to the runs of the named namespace: it
// reaches their control sockets, starts each child process with --namespace,
// and gives each run it executes the namespace's name.
func WithManagerNamespace(name string) ManagerOption {
	return func(m *Manager) {
		m.namespace = name
		m.subCmdBuilder = m.subCmdBuilder.ForNamespace(name)
	}
}

// WithManagerWikiDir sets the wiki directory of the Manager's namespace. Each
// run the Manager executes gives its steps their DAG's directory there as
// DAG_WIKI_DIR.
func WithManagerWikiDir(dir string) ManagerOption {
	return func(m *Manager) {
		m.wikiDir = dir
	}
}

// WithManagerLibrary binds the Manager to the runs of the library DAGs of
// its namespace, whose control sockets are apart from those of the namespace's
// own runs of the same names.
func WithManagerLibrary() ManagerOption {
	return func(m *Manager) {
		m.library = true
	}
}

// AllHistory returns a Manager whose latest-status lookups search all retained
// runs, whatever the latest_status_today setting says.
func (m Manager) AllHistory() Manager {
	m.latestAttemptOptions.AllHistory = true
	return m
}

// NewManager creates a new Manager instance.
// The Manager is used to interact with the DAG.
func NewManager(dagRunRepository *persis.DAGRunRepository, processes processRepository, cfg *config.Config, opts ...ManagerOption) Manager {
	m := Manager{
		dagRunRepository: dagRunRepository,
		procRepository:   processes,
		subCmdBuilder:    launcher.NewSubCmdBuilder(cfg),
		nowFunc:          time.Now,
		dataDir:          cfg.Paths.DataDir,
	}
	for _, opt := range opts {
		opt(&m)
	}
	return m
}

// Manager provides methods to interact with DAGs, including starting, stopping,
// restarting, and retrieving status information. It communicates with the DAG
// through a socket interface and manages dag-run data.
type Manager struct {
	dagRunRepository     *persis.DAGRunRepository // Repository for persisted run data
	procRepository       processRepository
	subCmdBuilder        *launcher.SubCmdBuilder // Command builder for constructing command specs
	nowFunc              func() time.Time
	latestAttemptOptions persis.DAGRunLatestAttemptOptions
	// namespace names the namespace whose runs the Manager handles. It is
	// empty while namespaces are off.
	namespace string
	// wikiDir is the wiki directory of the namespace, or empty when the runs
	// use the configured one.
	wikiDir string
	// library reports that the Manager handles the runs of the library DAGs
	// of its namespace.
	library bool
	// dataDir is the data directory of the install, which keeps the control
	// sockets of its runs apart from those of other installs on the host.
	dataDir string
}

// Namespace returns the name of the namespace whose runs the Manager handles,
// or "" when it is bound to none.
func (m Manager) Namespace() string {
	return m.namespace
}

// Library reports whether the Manager handles the runs of the library DAGs
// of its namespace.
func (m Manager) Library() bool {
	return m.library
}

// WikiDir returns the wiki directory of the namespace whose runs the Manager
// handles, or "" when its runs use the configured one.
func (m Manager) WikiDir() string {
	return m.wikiDir
}

// SocketAddr returns the address at which a run that the Manager handles
// listens for control requests.
func (m Manager) SocketAddr(dagRun ir.DAGRunRef) string {
	if m.library {
		// A namespace name holds no ".", so no namespace has this name.
		return proc.NamespaceDAGSocketAddr(m.dataDir, m.namespace+".library", dagRun)
	}
	return proc.NamespaceDAGSocketAddr(m.dataDir, m.namespace, dagRun)
}

type processRepository interface {
	ListAlive(ctx context.Context, groupName string) ([]ir.DAGRunRef, error)
	ListAllAlive(ctx context.Context) (map[string][]ir.DAGRunRef, error)
	IsRunAlive(ctx context.Context, groupName string, dagRun ir.DAGRunRef) (bool, error)
	IsAttemptAlive(ctx context.Context, groupName string, dagRun ir.DAGRunRef, attemptID string) (bool, error)
	FreshEntriesByDAGName(ctx context.Context, groupName, dagName string) ([]proc.ProcEntry, error)
}

// Stop stops running DAG-runs. When dagRunID is provided, it also cancels a
// failed DAG-run that is still pending DAG-level auto-retry and ends a waiting
// DAG-run as aborted.
func (m *Manager) Stop(ctx context.Context, dag *ir.DAG, dagRunID string) error {
	// Set DAG name in context for all logs in this function
	ctx = logger.WithValues(ctx, tag.DAG(dag.Name))
	logger.Info(ctx, "Stopping DAG")

	if dagRunID == "" {
		// If DAGRunID is not specified, stop all matching DAG runs
		aliveRuns, err := m.aliveRunsOf(ctx, dag)
		if err != nil {
			return fmt.Errorf("failed to list alive DAG runs: %w", err)
		}

		// If no runs are alive, nothing to stop
		if len(aliveRuns) == 0 {
			logger.Info(ctx, "No running DAG runs found")
			return nil
		}

		// Collect all matching DAG run IDs
		var matchingRunIDs []string
		runDAGs := make(map[string]*ir.DAG)
		for _, runRef := range aliveRuns {
			// Find the attempt for this run
			attempt, err := m.dagRunRepository.FindAttempt(ctx, runRef)
			if err != nil {
				logger.Warn(ctx, "Failed to find attempt for running DAG",
					slog.String("run-ref", runRef.String()),
					tag.Error(err),
				)
				continue
			}

			// Read the DAG to check if it matches
			runDAG, err := attempt.ReadDAG(ctx)
			if err != nil {
				logger.Warn(ctx, "Failed to read DAG for running attempt",
					slog.String("run-ref", runRef.String()),
					tag.Error(err),
				)
				continue
			}

			// Check if the DAG name matches
			if runDAG.Name == dag.Name {
				matchingRunIDs = append(matchingRunIDs, runRef.ID)
				runDAGs[runRef.ID] = runDAG
				logger.Info(ctx, "Found matching DAG run to stop",
					tag.RunID(runRef.ID),
				)
			}
		}

		// If no matching DAGs were found
		if len(matchingRunIDs) == 0 {
			logger.Info(ctx, "No matching DAG run found to stop")
			return nil
		}

		// Stop all matching DAG runs
		var stopErrors []error
		for _, runID := range matchingRunIDs {
			// The run's own DAG names the queue the run is in.
			if err := m.stopSingleDAGRun(ctx, runDAGs[runID], runID, "", true); err != nil {
				stopErrors = append(stopErrors, fmt.Errorf("failed to stop DAG run %s: %w", runID, err))
			}
		}

		// If any errors occurred, return them
		if len(stopErrors) > 0 {
			return fmt.Errorf("errors occurred while stopping DAG runs: %v", stopErrors)
		}

		return nil
	}

	// If dagRunID is specified, stop just that specific run
	return m.stopSingleDAGRun(ctx, dag, dagRunID, "", true)
}

// aliveRunsOf returns the alive runs that may be the DAG's: those in its
// queue, or in every queue when each run resolves its own.
func (m *Manager) aliveRunsOf(ctx context.Context, dag *ir.DAG) ([]ir.DAGRunRef, error) {
	if !dag.QueuePerRun() {
		return m.procRepository.ListAlive(ctx, dag.ProcGroup())
	}
	byGroup, err := m.procRepository.ListAllAlive(ctx)
	if err != nil {
		return nil, err
	}
	var refs []ir.DAGRunRef
	for _, group := range slices.Sorted(maps.Keys(byGroup)) {
		for _, ref := range byGroup[group] {
			if ref.Name == dag.Name {
				refs = append(refs, ref)
			}
		}
	}
	return refs, nil
}

// StopAttempt stops one attempt for restart. A fresh process can identify a
// new attempt before its first status is readable. Never redirect a named
// stop to another attempt.
func (m *Manager) StopAttempt(ctx context.Context, dag *ir.DAG, dagRunID, attemptID string) error {
	ctx = logger.WithValues(ctx, tag.DAG(dag.Name), tag.AttemptID(attemptID))
	logger.Info(ctx, "Stopping DAG")
	return m.stopSingleDAGRun(ctx, dag, dagRunID, attemptID, false)
}

// localStopTarget resolves the fresh process to the attempt it watches.
// FindAttempt can still point at the predecessor while a retry starts.
// Only a disagreement needs the list, which includes attempts without status.
func (m *Manager) localStopTarget(ctx context.Context, dag *ir.DAG, ref ir.DAGRunRef, saved dagrun.Attempt, named string) (dagrun.Attempt, error) {
	entries, err := m.procRepository.FreshEntriesByDAGName(ctx, dag.ProcGroup(), ref.Name)
	if err != nil {
		return nil, fmt.Errorf("find live attempt of %s: %w", ref, err)
	}
	var id string
	var legacy bool
	for _, entry := range entries {
		if entry.Meta.DAGRunID != ref.ID {
			continue
		}
		if id != "" && (legacy || entry.Legacy || id != entry.Meta.AttemptID) {
			return nil, fmt.Errorf("multiple live attempts of %s: %w", ref, dagrun.ErrNoStatusData)
		}
		id, legacy = entry.Meta.AttemptID, entry.Legacy
	}
	if id == "" {
		return nil, nil
	}
	if !legacy && saved != nil && saved.ID() == id {
		return saved, nil
	}
	attempts, err := m.dagRunRepository.ListAttempts(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("list attempts of %s: %w", ref, err)
	}
	// A legacy heartbeat names only the run. Never infer its owner across
	// an attempt without status, or from a terminal predecessor.
	if legacy {
		if saved != nil && len(attempts) > 0 && attempts[0].ID() == saved.ID() {
			status, err := saved.ReadStatus(ctx)
			if err != nil {
				return nil, err
			}
			if status.Status == ir.Running && !dispatch.IsRemoteWorkerID(status.WorkerID) &&
				(status.AttemptID == "" || status.AttemptID == saved.ID()) {
				return saved, nil
			}
		}
		return nil, fmt.Errorf("ambiguous legacy owner of %s: %w", ref, dagrun.ErrNoStatusData)
	}
	for i, attempt := range attempts {
		if attempt.ID() == id {
			if i != 0 && named != id {
				return nil, fmt.Errorf("live attempt %s of %s is no longer current: %w", id, ref, dagrun.ErrNoStatusData)
			}
			return attempt, nil
		}
	}
	return nil, fmt.Errorf("live attempt %s of %s is not listed: %w", id, ref, dagrun.ErrNoStatusData)
}

// StopLocalRetry reports whether a live local successor was found and
// requests its cancellation before the caller acts on the terminal status.
func (m *Manager) StopLocalRetry(ctx context.Context, dag *ir.DAG, saved *ir.DAGRunStatus, attempt dagrun.Attempt) (bool, error) {
	ref := saved.DAGRun()
	live, err := m.localStopTarget(ctx, dag, ref, attempt, "")
	if err != nil || live == nil || live.ID() == saved.AttemptID {
		return false, err
	}
	return true, m.requestStop(ctx, dag, ref, live, true, true)
}

// stopSingleDAGRun stops a single DAG run by its ID. For explicit run IDs, it
// can also cancel a failed root run that is waiting for DAG-level auto-retry.
// A non-empty attemptID limits it to that attempt.
func (m *Manager) stopSingleDAGRun(ctx context.Context, dag *ir.DAG, dagRunID, attemptID string, explicitStop bool) error {
	// Set run ID in context for all logs in this function
	ctx = logger.WithValues(ctx, tag.RunID(dagRunID))
	runRef := ir.NewDAGRunRef(dag.Name, dagRunID)
	run, findErr := m.dagRunRepository.FindAttempt(ctx, runRef)
	live, err := m.localStopTarget(ctx, dag, runRef, run, attemptID)
	if err != nil {
		return err
	}
	if live != nil {
		run = live
	} else if findErr != nil {
		return nil
	}
	if attemptID != "" && run.ID() != attemptID {
		return nil
	}

	if status, statusErr := run.ReadStatus(ctx); statusErr == nil {
		if dagrun.CanCancelFailedAutoRetryPendingRun(status) {
			if err := m.dagRunRepository.CancelFailedAutoRetryPendingRun(ctx, status); err != nil {
				return fmt.Errorf("failed to cancel pending auto-retry for dag-run %s: %w", dagRunID, err)
			}
			logger.Info(ctx, "Canceled pending auto-retry for failed DAG run")
			return nil
		}
		if status.Status == ir.Waiting {
			return m.abortWaitingRun(ctx, dag, run, status)
		}
	}
	return m.requestStop(ctx, dag, runRef, run, live != nil, explicitStop)
}

func (m *Manager) requestStop(ctx context.Context, dag *ir.DAG, ref ir.DAGRunRef, run dagrun.Attempt, alive, explicitStop bool) error {
	// A socket signal alone would let unless-stopped restart the run.
	if err := run.Abort(ctx); err != nil {
		// The agent already sees this marker. Signal only its exact
		// owner, never a legacy agent that ignores the /stop body.
		if explicitStop && alive && run.ID() != "" && errors.Is(err, dagrun.ErrStopSyncUnconfirmed) {
			client := sock.NewClient(m.SocketAddr(ref))
			if _, signalErr := client.RequestContext(ctx, "POST", "/stop-attempt", strings.NewReader(run.ID())); signalErr != nil {
				logger.Debug(ctx, "Attempt stop request failed", tag.Error(signalErr))
			}
		}
		return fmt.Errorf("failed to request cancel for dag-run %s: %w", ref.ID, err)
	}
	logger.Info(ctx, "Abort flag created for DAG run")
	if !alive {
		return nil
	}
	for _, addr := range m.stopSocketCandidates(ref, dag) {
		if !fileutil.FileExists(addr) {
			continue
		}
		client := sock.NewClient(addr)
		_, err := client.RequestContext(ctx, "POST", "/stop", strings.NewReader(run.ID()))
		if err == nil {
			logger.Info(ctx, "Successfully stopped DAG via socket")
			return nil
		}
		// A lost reply leaves the marker for this attempt. A refusal says
		// the socket now belongs to another attempt of the requested run.
		if explicitStop && errors.Is(err, sock.ErrRejected) {
			return fmt.Errorf("stop recorded for %s but the live attempt changed: %w", run.ID(), err)
		}
		logger.Debug(ctx, "Socket stop request failed", tag.Addr(addr), tag.Error(err))
	}
	return nil
}

// abortWaitingRun ends a waiting DAG-run once the process that recorded its
// checkpoint has released it, so that process's last status write cannot
// replace the stop.
func (m *Manager) abortWaitingRun(ctx context.Context, dag *ir.DAG, run dagrun.Attempt, status *ir.DAGRunStatus) error {
	status, err := m.settledWaitingStatus(ctx, dag, run, status)
	if err != nil {
		return err
	}
	if err := m.dagRunRepository.AbortWaitingRun(ctx, run, status, m.nowFunc()); err != nil {
		return err
	}
	logger.Info(ctx, "Stopped waiting DAG run")
	return nil
}

// settledWaitingStatus returns the latest status of a waiting run once the
// process that recorded the checkpoint has exited and its final status landed.
func (m *Manager) settledWaitingStatus(
	ctx context.Context, dag *ir.DAG, run dagrun.Attempt, status *ir.DAGRunStatus,
) (*ir.DAGRunStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, waitingStopSettleTimeout)
	defer cancel()
	ticker := time.NewTicker(waitingStopPollInterval)
	defer ticker.Stop()
	for {
		settled, err := m.waitingCheckpointSettled(ctx, dag, status)
		if err != nil {
			return nil, err
		}
		if settled {
			return status, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: dag-run %s is still recording its waiting checkpoint",
				dagrun.ErrWaitingAbortStateChanged, status.DAGRunID)
		case <-ticker.C:
		}
		if status, err = run.ReadStatus(ctx); err != nil {
			return nil, fmt.Errorf("reload status of dag-run %s: %w", run.ID(), err)
		}
	}
}

func (m *Manager) waitingCheckpointSettled(ctx context.Context, dag *ir.DAG, status *ir.DAGRunStatus) (bool, error) {
	if status.Status != ir.Waiting {
		return true, nil
	}
	if status.FinishedAt == "" {
		return false, nil
	}
	if dispatch.IsRemoteWorkerID(status.WorkerID) {
		return true, nil
	}
	procGroup := status.ProcGroup
	if procGroup == "" {
		procGroup = dag.ProcGroup()
	}
	alive, err := m.procRepository.IsAttemptAlive(ctx, procGroup, status.DAGRun(), status.AttemptID)
	if err != nil {
		return false, fmt.Errorf("check whether dag-run %s is still recording its waiting checkpoint: %w", status.DAGRunID, err)
	}
	return !alive, nil
}

// IsRunning checks if a dag-run is currently running. It prefers the live socket
// status and falls back to a fresh proc heartbeat plus persisted running status.
func (m *Manager) IsRunning(ctx context.Context, dag *ir.DAG, dagRunID string) bool {
	runRef := ir.NewDAGRunRef(dag.Name, dagRunID)
	// Only this install's address counts here: the addresses of earlier
	// versions name no data directory, so another install can listen there.
	// The proc store below finds a run of this install that such a version
	// started.
	st, _ := m.currentStatusAt(dagRunID, m.SocketAddr(runRef))
	if st != nil && st.DAGRunID == dagRunID && st.Status == ir.Running {
		return true
	}
	if m.procRepository == nil || m.dagRunRepository == nil {
		return false
	}

	if alive, err := m.procRepository.IsRunAlive(ctx, dag.ProcGroup(), runRef); err == nil && alive {
		st, err := m.getPersistedOrCurrentStatus(ctx, dag, dagRunID)
		if err != nil {
			return false
		}
		return st.DAGRunID == dagRunID && st.Status == ir.Running
	}

	return false
}

// GetCurrentStatus retrieves the current status of a dag-run by its run ID.
// If the run ID is empty, it resolves the latest run first.
// If the dag-run is running, it queries the socket for the current status.
// If the socket doesn't exist or times out, it falls back to stored status or creates an initial status.
func (m *Manager) GetCurrentStatus(ctx context.Context, dag *ir.DAG, dagRunID string) (*ir.DAGRunStatus, error) {
	if dagRunID == "" {
		status, err := m.GetLatestStatus(ctx, dag)
		if err != nil {
			return nil, err
		}
		return &status, nil
	}
	status, err := m.getPersistedOrCurrentStatus(ctx, dag, dagRunID)
	if err == nil {
		return status, nil
	}
	// With no attempt of this install, an address of an earlier version can
	// belong to another install, so only this install's address is read.
	currentStatus, currentErr := m.currentStatusAt(dagRunID, m.SocketAddr(ir.NewDAGRunRef(dag.Name, dagRunID)))
	if currentErr == nil {
		return currentStatus, nil
	}
	return nil, err
}

// GetSavedStatus retrieves the saved status of a dag-run by its ir.DAGRun reference.
// For stale local runs, it repairs the persisted status before returning it.
func (m *Manager) GetSavedStatus(ctx context.Context, dagRun ir.DAGRunRef) (*ir.DAGRunStatus, error) {
	attempt, err := m.dagRunRepository.FindAttempt(ctx, dagRun)
	if err != nil {
		return nil, fmt.Errorf("failed to find status by run reference: %w", err)
	}
	st, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to read status: %w", err)
	}

	if dagRun.ID == st.DAGRunID {
		st = m.ResolveRootStatus(ctx, attempt, st)
	}
	return st, nil
}

// ResolveRootStatus checks a saved root status for live progress or a stale
// local process without looking up the run's latest attempt again.
func (m *Manager) ResolveRootStatus(ctx context.Context, attempt dagrun.Attempt, st *ir.DAGRunStatus) *ir.DAGRunStatus {
	if st.Status != ir.Running || !isLocalWorkerID(st.WorkerID) {
		return st
	}
	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		logger.Error(ctx, "Failed to read DAG for stale status check", tag.Error(err))
	}
	return m.resolveRunningStatus(ctx, dag, attempt, st, true)
}

// getPersistedOrCurrentStatus retrieves the persisted status of a dag-run by its ID.
// If the stored status indicates the DAG is running, it attempts to get the current status.
// If current status retrieval fails and the local proc is dead, it repairs the stale run.
func (m *Manager) getPersistedOrCurrentStatus(ctx context.Context, dag *ir.DAG, dagRunID string) (
	*ir.DAGRunStatus, error,
) {
	dagRunRef := ir.NewDAGRunRef(dag.Name, dagRunID)
	attempt, err := m.dagRunRepository.FindAttempt(ctx, dagRunRef)
	if err != nil {
		return nil, fmt.Errorf("failed to find status by dag-run ID: %w", err)
	}
	st, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to read status: %w", err)
	}

	if st.Status == ir.Running {
		st = m.resolveRunningStatus(ctx, dag, attempt, st, true)
	}

	return st, nil
}

// FindSubDAGRunStatus retrieves the status of a sub dag-run by its ID.
// It repairs stale local child runs before returning their status.
func (m *Manager) FindSubDAGRunStatus(ctx context.Context, rootDAGRun ir.DAGRunRef, subRunID string) (*ir.DAGRunStatus, error) {
	if m == nil || m.dagRunRepository == nil {
		return nil, dagrun.ErrNoStatusData
	}

	attempt, err := m.dagRunRepository.FindSubAttempt(ctx, rootDAGRun, subRunID)
	if err != nil {
		return nil, fmt.Errorf("failed to find sub dag-run attempt: %w", err)
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to read status: %w", err)
	}
	if status == nil {
		return nil, dagrun.ErrNoStatusData
	}
	if status.Status != ir.Running || !isLocalWorkerID(status.WorkerID) {
		return status, nil
	}

	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		logger.Error(ctx, "Failed to read sub DAG for stale status check",
			tag.SubRunID(subRunID),
			tag.Error(err),
		)
		return status, nil
	}

	return m.resolveRunningStatus(ctx, dag, attempt, status, false), nil
}

// currentStatus retrieves the current status of a running DAG by querying its
// socket. The caller holds a stored Running status of this install, so an
// address of an earlier version reaches a run that such a version started.
func (m *Manager) currentStatus(_ context.Context, dagRun ir.DAGRunRef, dag *ir.DAG) (*ir.DAGRunStatus, error) {
	return m.currentStatusAt(dagRun.ID, m.dagSocketCandidates(dagRun, dag)...)
}

// currentStatusAt asks the first of addrs that answers for the status of a run.
func (m *Manager) currentStatusAt(dagRunID string, addrs ...string) (*ir.DAGRunStatus, error) {
	for _, addr := range addrs {
		if !fileutil.FileExists(addr) {
			continue
		}
		statusJSON, err := sock.NewClient(addr).Request("GET", "/status")
		if err != nil {
			if errors.Is(err, sock.ErrTransport) {
				continue
			}
			return nil, fmt.Errorf("failed to get current status: %w", err)
		}
		return ir.StatusFromJSON(statusJSON)
	}
	return nil, fmt.Errorf("socket file does not exist for dag-run ID %s", dagRunID)
}

// dagSocketCandidates returns the addresses at which a run can listen: its
// own, then those of earlier versions, which named no data directory.
func (m *Manager) dagSocketCandidates(dagRun ir.DAGRunRef, dag *ir.DAG) []string {
	addrs := []string{m.SocketAddr(dagRun)}
	// Earlier versions served the default namespace's own runs only.
	if m.library || m.namespace != "" && !strings.EqualFold(m.namespace, namespace.DefaultName) {
		return addrs
	}
	addrs = append(addrs, sock.LegacyAddr(dagRun.Name, dagRun.ID))
	if dag != nil && dag.Location != "" {
		if legacy := sock.LegacyAddr(dag.Location, dagRun.ID); !slices.Contains(addrs, legacy) {
			addrs = append(addrs, legacy)
		}
	}
	return addrs
}

// stopSocketCandidates returns the addresses that a stop request goes to. A
// run of this install whose own address exists listens there. An address of
// an earlier version is tried only without it, as another install can listen
// at that address.
func (m *Manager) stopSocketCandidates(dagRun ir.DAGRunRef, dag *ir.DAG) []string {
	if own := m.SocketAddr(dagRun); fileutil.FileExists(own) {
		return []string{own}
	}
	return m.dagSocketCandidates(dagRun, dag)
}

// LiveStepRetry addresses one failure of one local root attempt.
type LiveStepRetry struct {
	Run       ir.DAGRunRef
	AttemptID string
	StepName  string
	FailureID string
}

// The frontend authorizes exactly one request by publishing its digest
// under auth, not by sharing a signing secret with every store reader.
// The nonce travels only over the socket. Reading the directory cannot
// reproduce the request. As with auth/token_secret, writers are trusted.
type liveRetryGrant struct {
	Request LiveStepRetry
	Nonce   string
	Expires time.Time
}

func (m *Manager) liveRetryGrantPath(owner ir.DAGRunRef, token string) string {
	digest := sha256.Sum256([]byte(m.SocketAddr(owner) + "\x00" + token))
	return filepath.Join(m.dataDir, "auth", "live-retry", fmt.Sprintf("%x", digest))
}

// VerifyLiveRetry checks the frontend's short-lived grant for this owner.
// The graph consumes the authorized failure ID at most once.
func (m *Manager) VerifyLiveRetry(token string, owner ir.DAGRunRef) (LiveStepRetry, error) {
	var grant liveRetryGrant
	if m.dataDir == "" || json.Unmarshal([]byte(token), &grant) != nil || grant.Request.Run != owner ||
		grant.Nonce == "" || !m.nowFunc().Before(grant.Expires) {
		return LiveStepRetry{}, sock.ErrRejected
	}
	path := m.liveRetryGrantPath(owner, token)
	// Check on the receiving side too: a request can arrive before the
	// frontend has ever created the grant directory.
	dir := filepath.Dir(path)
	if fileutil.CheckOnlyOwnerWrites(filepath.Dir(dir)) != nil || fileutil.CheckPrivate(dir) != nil ||
		fileutil.CheckOnlyOwnerWrites(path) != nil {
		return LiveStepRetry{}, sock.ErrRejected
	}
	return grant.Request, nil
}

// RetryStepLive contacts only this install's owner. A lost reply may mean
// the retry was accepted, so never resend or fall back to a new attempt.
func (m *Manager) RetryStepLive(ctx context.Context, req LiveStepRetry) error {
	if m.dataDir == "" {
		return sock.ErrRejected
	}
	body, err := json.Marshal(liveRetryGrant{Request: req, Nonce: rand.Text(), Expires: m.nowFunc().Add(5 * time.Second)})
	if err != nil {
		return err
	}
	token := string(body)
	path := m.liveRetryGrantPath(req.Run, token)
	dir := filepath.Dir(path)
	auth := filepath.Dir(dir)
	if err := fileutil.CheckOnlyOwnerWrites(auth); errors.Is(err, os.ErrNotExist) {
		if err := fileutil.EnsurePrivateDir(ctx, auth); err != nil {
			return fmt.Errorf("%w: create auth directory: %w", sock.ErrRejected, err)
		}
	} else if err != nil {
		return fmt.Errorf("%w: unsafe auth directory: %w", sock.ErrRejected, err)
	}
	if err := fileutil.EnsurePrivateDir(ctx, dir); err != nil {
		return fmt.Errorf("%w: unsafe retry grant directory: %w", sock.ErrRejected, err)
	}
	// An empty directory publishes the digest exclusively in one operation.
	if err := os.Mkdir(path, 0700); err != nil {
		return fmt.Errorf("%w: publish retry grant: %w", sock.ErrRejected, err)
	}
	defer func() { _ = fileutil.Remove(path) }()
	client := sock.NewClient(m.SocketAddr(req.Run))
	_, err = client.RequestContext(ctx, "POST", "/retry-step-live", strings.NewReader(token))
	return err
}

func isLocalWorkerID(workerID string) bool {
	return workerID == "" || workerID == "local"
}

func (m *Manager) findAttemptForProcEntry(ctx context.Context, entry proc.ProcEntry) (dagrun.Attempt, error) {
	if entry.IsRoot() {
		return m.dagRunRepository.FindAttempt(ctx, entry.DAGRun())
	}
	return m.dagRunRepository.FindSubAttempt(ctx, entry.Meta.Root(), entry.Meta.DAGRunID)
}

func (m *Manager) resolveRunningStatus(
	ctx context.Context,
	dag *ir.DAG,
	attempt dagrun.Attempt,
	status *ir.DAGRunStatus,
	isRoot bool,
) *ir.DAGRunStatus {
	if status == nil || status.Status != ir.Running || !isLocalWorkerID(status.WorkerID) {
		return status
	}

	if isRoot {
		currentStatus, err := m.currentStatus(ctx, status.DAGRun(), dag)
		if err == nil {
			return currentStatus
		}
		logger.Debug(ctx, "Failed to get current status from socket", tag.Error(err))
	}

	repaired, repairErr := m.repairStaleLocalRunIfDead(ctx, attempt, dag, status)
	if repairErr != nil {
		logger.Error(ctx, "Failed to repair stale running status", tag.Error(repairErr))
		return status
	}
	return repaired
}

// GetLatestStatus retrieves the latest status of a DAG.
// If the DAG is running, it attempts to get the current status from the socket.
// If that fails and the local proc is dead, it repairs the stale run before returning it.
// An ephemeral run is never the latest, as it reaches no history.
// A latest run that cannot be read is reported as the initial status.
func (m *Manager) GetLatestStatus(ctx context.Context, dag *ir.DAG) (ir.DAGRunStatus, error) {
	status, err := m.ReadLatestStatus(ctx, dag)
	if err != nil {
		return ir.InitialStatus(dag), nil
	}
	return status, nil
}

// ReadLatestStatus is GetLatestStatus for a caller that must tell a DAG
// without a run from a latest run that cannot be read: it returns the initial
// status only for the first, and the read error for the second.
func (m *Manager) ReadLatestStatus(ctx context.Context, dag *ir.DAG) (ir.DAGRunStatus, error) {
	return m.readLatestStatus(ctx, dag, false, true)
}

// readLatestStatus is ReadLatestStatus. With backfill, a backfill run whose
// process is fresh stands for the DAG too, as no run it shows does.
func (m *Manager) readLatestStatus(ctx context.Context, dag *ir.DAG, backfill, repair bool) (ir.DAGRunStatus, error) {
	if m.dagRunRepository == nil {
		return ir.InitialStatus(dag), nil
	}

	if m.procRepository != nil {
		entries, err := m.procRepository.FreshEntriesByDAGName(ctx, dag.ProcGroup(), dag.Name)
		if err != nil {
			logger.Debug(ctx, "Failed to resolve freshest proc entry for latest status", tag.Error(err))
		}
		for _, entry := range entries {
			attempt, findErr := m.findAttemptForProcEntry(ctx, entry)
			if findErr != nil {
				break
			}
			st, readErr := attempt.ReadStatus(ctx)
			if readErr != nil || st.AttemptID != entry.Meta.AttemptID {
				break
			}
			if st.Ephemeral || (st.BackfillID != "" && !backfill) || st.Status.IsTerminal() {
				// An ephemeral run reaches no history, and a backfill run
				// stands for its DAG only when the DAG has no other run,
				// which the history tells. A run with a final status has a
				// process that only cleans up, and a later run may have been
				// queued meanwhile. The next fresh run may stand for the DAG.
				continue
			}
			if repair {
				st = m.resolveRunningStatus(ctx, dag, attempt, st, entry.IsRoot())
			}
			return *st, nil
		}
	}

	attempt, err := m.dagRunRepository.LatestAttempt(ctx, dag.Name, m.latestAttemptOptions)
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData) {
		return ir.InitialStatus(dag), nil
	}
	if err != nil {
		return ir.DAGRunStatus{}, fmt.Errorf("find the latest run of %s: %w", dag.Name, err)
	}
	st, err := attempt.ReadStatus(ctx)
	if err != nil {
		return ir.DAGRunStatus{}, fmt.Errorf("read the latest status of %s: %w", dag.Name, err)
	}

	if !repair || st.Status != ir.Running {
		return *st, nil
	}
	if isLocalWorkerID(st.WorkerID) {
		runDAG, err := attempt.ReadDAG(ctx)
		if err != nil {
			logger.Debug(ctx, "Failed to read DAG for current status lookup", tag.Error(err))
		} else {
			dag = runDAG
		}
	}
	return *m.resolveRunningStatus(ctx, dag, attempt, st, st.Parent.Zero()), nil
}

// CheckNewRun returns an error wrapping ir.ErrDAGDisabled when dag sets
// disabled: true, and ErrServiceRunActive when dag sets restart_policy and a
// run other than dagRunID is active. A latest run that cannot be read does not
// count, so that it cannot keep an operator from bringing the DAG back.
func (m *Manager) CheckNewRun(ctx context.Context, dag *ir.DAG, dagRunID string) error {
	return m.checkNewRun(ctx, dag, dagRunID, true)
}

// CheckNewRunReadOnly checks as CheckNewRun does, reading stored service-run
// status without repairing it. A run still recorded as running is considered
// active.
func (m *Manager) CheckNewRunReadOnly(ctx context.Context, dag *ir.DAG, dagRunID string) error {
	return m.checkNewRun(ctx, dag, dagRunID, false)
}

func (m *Manager) checkNewRun(ctx context.Context, dag *ir.DAG, dagRunID string, repair bool) error {
	if err := dag.DisabledError(); err != nil {
		return err
	}
	if !dag.RestartPolicy.Enabled() {
		return nil
	}
	allHistory := m.AllHistory()
	// A running backfill run is active too, though it is not the DAG's
	// latest run.
	status, err := allHistory.readLatestStatus(ctx, dag, true, repair)
	if err != nil {
		logger.Warn(ctx, "Failed to read the latest run of a service DAG", tag.DAG(dag.Name), tag.Error(err))
		return nil
	}
	if status.DAGRunID == "" || status.DAGRunID == dagRunID || !m.serviceRunActive(&status) {
		return nil
	}
	return fmt.Errorf("%w: run %s of DAG %s is %s", ErrServiceRunActive, status.DAGRunID, dag.Name, status.Status)
}

// serviceRunActive reports whether a run counts as active. A run that waits for a
// worker has not started; after ServiceRunStartTimeout it may be left behind by a
// crash, and the scheduler that would fail it may not be running.
func (m *Manager) serviceRunActive(status *ir.DAGRunStatus) bool {
	if status.Status == ir.NotStarted {
		return status.CreatedAt > 0 && m.nowFunc().Sub(time.UnixMilli(status.CreatedAt)) < ServiceRunStartTimeout
	}
	return status.Status.IsActive()
}

// repairStaleLocalRunIfDead repairs a persisted local Running status only when
// the run has no matching fresh proc heartbeat and its recorded local process
// is no longer alive. Distributed runs are excluded because local proc
// heartbeats are not authoritative for remote workers.
func (m *Manager) repairStaleLocalRunIfDead(
	ctx context.Context,
	attempt dagrun.Attempt,
	dag *ir.DAG,
	st *ir.DAGRunStatus,
) (*ir.DAGRunStatus, error) {
	if !isLocalWorkerID(st.WorkerID) {
		return st, nil
	}
	if shouldDelayStaleLocalRunRepair(st, m.currentTime()) {
		logger.Debug(ctx, "Skipping stale local run repair during startup grace window",
			tag.RunID(st.DAGRunID),
			slog.String("started-at", st.StartedAt),
			slog.Duration("grace", staleLocalRunStartupGrace),
		)
		return st, nil
	}
	if m.procRepository == nil {
		return st, nil
	}
	procGroup := st.ProcGroup
	if procGroup == "" && dag != nil {
		procGroup = dag.ProcGroup()
	}
	if procGroup == "" {
		return st, nil
	}

	alive, err := m.procRepository.IsAttemptAlive(ctx, procGroup, st.DAGRun(), st.AttemptID)
	if err != nil {
		return nil, fmt.Errorf("check alive: %w", err)
	}
	if alive {
		return st, nil
	}

	runAlive, err := m.procRepository.IsRunAlive(ctx, procGroup, st.DAGRun())
	if err != nil {
		return nil, fmt.Errorf("check run alive: %w", err)
	}
	if runAlive {
		logger.Debug(ctx, "Skipping stale local run repair because DAG run still has a fresh proc heartbeat",
			tag.RunID(st.DAGRunID),
			tag.AttemptID(st.AttemptID),
		)
		return st, nil
	}

	if st.PID > 0 && st.PIDStartedAt > 0 {
		matched, actualStartedAt, ok := procutil.MatchesStartTime(int(st.PID), st.PIDStartedAt)
		if matched {
			logger.Debug(ctx, "Skipping stale local run repair because local process identity is still alive despite stale proc heartbeat",
				tag.RunID(st.DAGRunID),
				tag.AttemptID(st.AttemptID),
				tag.PID(int(st.PID)),
			)
			return st, nil
		}
		if ok {
			logger.Debug(ctx, "Not skipping stale local run repair because PID start time does not match persisted run status",
				tag.RunID(st.DAGRunID),
				tag.AttemptID(st.AttemptID),
				tag.PID(int(st.PID)),
				slog.Int64("expected-pid-started-at", st.PIDStartedAt),
				slog.Int64("actual-pid-started-at", actualStartedAt),
			)
		}
	}

	repaired, _, err := RepairStaleLocalRun(ctx, attempt, dag)
	if err != nil {
		return nil, fmt.Errorf("repair stale local run: %w", err)
	}
	return repaired, nil
}

func shouldDelayStaleLocalRunRepair(st *ir.DAGRunStatus, now time.Time) bool {
	startedAt, ok := statusStartTime(st)
	if !ok {
		return false
	}
	age := now.Sub(startedAt)
	return age >= 0 && age < staleLocalRunStartupGrace
}

func statusStartTime(st *ir.DAGRunStatus) (time.Time, bool) {
	if startedAt, err := stringutil.ParseTime(st.StartedAt); err == nil && !startedAt.IsZero() {
		return startedAt, true
	}
	if st.CreatedAt > 0 {
		return time.UnixMilli(st.CreatedAt), true
	}
	return time.Time{}, false
}

func (m *Manager) currentTime() time.Time {
	if m.nowFunc == nil {
		return time.Now()
	}
	return m.nowFunc()
}

// UpdateStatus updates the status of a dag-run.
func (m *Manager) UpdateStatus(ctx context.Context, rootDAGRun ir.DAGRunRef, newStatus ir.DAGRunStatus) error {
	// Find the attempt for the status.
	var attempt dagrun.Attempt

	if rootDAGRun.ID == newStatus.DAGRunID {
		// If the dag-run ID matches the root dag-run ID, find the attempt by the root dag-run ID
		att, err := m.dagRunRepository.FindAttempt(ctx, rootDAGRun)
		if err != nil {
			return fmt.Errorf("failed to find the dag-run: %w", err)
		}
		attempt = att
	} else {
		// If the dag-run ID does not match the root dag-run ID,
		// find the attempt by the sub dag-run ID
		att, err := m.dagRunRepository.FindSubAttempt(ctx, rootDAGRun, newStatus.DAGRunID)
		if err != nil {
			return fmt.Errorf("failed to find sub dag-run: %w", err)
		}
		attempt = att
	}

	// Open, write, and close the run
	if err := attempt.Open(ctx); err != nil {
		return fmt.Errorf("failed to open dag-run data: %w", err)
	}

	// Ensure the run data is closed even if write fails
	defer func() {
		if closeErr := attempt.Close(ctx); closeErr != nil {
			logger.Errorf(ctx, "Failed to close dag-run data: %v", closeErr)
		}
	}()

	if err := attempt.Write(ctx, newStatus); err != nil {
		return fmt.Errorf("failed to write status: %w", err)
	}

	return nil
}
