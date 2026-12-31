// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/agentsession"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/executor/registry"
	"github.com/dagucloud/dagu/v3/internal/testutil"

	"github.com/dagucloud/dagu/v3/internal/cmn/artifactpath"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v3/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
	persistestutil "github.com/dagucloud/dagu/v3/internal/persis/testutil"
	"github.com/dagucloud/dagu/v3/internal/proto/convert"
	_ "github.com/dagucloud/dagu/v3/internal/runtime/builtin/chat"
	"github.com/dagucloud/dagu/v3/internal/runtime/workspacebundle"
	coordinatorv1 "github.com/dagucloud/dagu/v3/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func coordinatorTestTimeout(timeout time.Duration) time.Duration {
	if runtime.GOOS == "windows" {
		return timeout * 5
	}
	return timeout
}

type corruptLeaseStore struct {
	dispatch.DAGRunLeaseStore
	attemptKey string
}

func (s corruptLeaseStore) Get(ctx context.Context, attemptKey string) (*dispatch.DAGRunLease, error) {
	if attemptKey == s.attemptKey {
		return nil, persis.ErrCorrupt
	}
	return s.DAGRunLeaseStore.Get(ctx, attemptKey)
}

// hookedHeartbeatStore runs onGet before each worker heartbeat read.
type hookedHeartbeatStore struct {
	dispatch.WorkerHeartbeatStore
	onGet func()
}

func (s hookedHeartbeatStore) Get(ctx context.Context, workerID string) (*dispatch.WorkerHeartbeatRecord, error) {
	s.onGet()
	return s.WorkerHeartbeatStore.Get(ctx, workerID)
}

// hookedLeaseStore runs hooks around each lease delete.
type hookedLeaseStore struct {
	dispatch.DAGRunLeaseStore
	onDelete    func()
	afterDelete func()
}

func (s hookedLeaseStore) Delete(ctx context.Context, attemptKey string) error {
	if s.onDelete != nil {
		s.onDelete()
	}
	err := s.DAGRunLeaseStore.Delete(ctx, attemptKey)
	if err == nil && s.afterDelete != nil {
		s.afterDelete()
	}
	return err
}

// runLockWaiters reports how many callers hold or wait for the run's lock.
func runLockWaiters(h *Handler, dagRunID string) int {
	h.runLocks.mu.Lock()
	defer h.runLocks.mu.Unlock()
	if entry := h.runLocks.entries[dagRunID]; entry != nil {
		return entry.refs
	}
	return 0
}

func TestDispatchBindErrorCode(t *testing.T) {
	t.Parallel()

	assert.Equal(t, codes.FailedPrecondition, dispatchBindErrorCode(dispatch.ErrDispatchAdmissionNotFound))
	assert.Equal(t, codes.FailedPrecondition, dispatchBindErrorCode(dispatch.ErrDispatchAdmissionConflict))
	assert.Equal(t, codes.Internal, dispatchBindErrorCode(errors.New("disk full")))
}

func TestRunLockSet(t *testing.T) {
	t.Parallel()

	var locks runLockSet
	first := locks.lock("run-a")

	woken := make(chan *runLock, 1)
	go func() {
		woken <- locks.lock("run-a")
	}()
	waitForRunLockRefs(t, &locks, "run-a", 2)

	other := make(chan *runLock, 1)
	go func() {
		other <- locks.lock("run-b")
	}()
	select {
	case held := <-other:
		locks.unlock("run-b", held)
	case <-time.After(coordinatorTestTimeout(time.Second)):
		require.FailNow(t, "different run lock was blocked")
	}

	locks.unlock("run-a", first)
	var second *runLock
	select {
	case second = <-woken:
	case <-time.After(coordinatorTestTimeout(time.Second)):
		require.FailNow(t, "waiting run lock was not acquired")
	}

	third := make(chan *runLock, 1)
	go func() {
		third <- locks.lock("run-a")
	}()
	waitForRunLockRefs(t, &locks, "run-a", 2)
	select {
	case held := <-third:
		locks.unlock("run-a", held)
		require.FailNow(t, "same run lock was acquired concurrently")
	default:
	}

	locks.unlock("run-a", second)
	select {
	case held := <-third:
		locks.unlock("run-a", held)
	case <-time.After(coordinatorTestTimeout(time.Second)):
		require.FailNow(t, "second waiting run lock was not acquired")
	}
}

func waitForRunLockRefs(t *testing.T, locks *runLockSet, dagRunID string, want int) {
	t.Helper()

	require.Eventually(t, func() bool {
		locks.mu.Lock()
		defer locks.mu.Unlock()

		entry := locks.entries[dagRunID]
		return entry != nil && entry.refs == want
	}, coordinatorTestTimeout(time.Second), 10*time.Millisecond)
}

type mockDAGRunStore struct {
	testutil.DAGRunStoreStub
	repository          *persis.DAGRunRepository
	attempts            map[string]*mockAttempt
	subAttempts         map[string]*mockAttempt // key: rootID:subID
	findAttemptErr      error
	createAttemptErr    error
	createSubAttemptErr error
	attemptWriteErr     error
	listStatusesCalls   int
	compareAndSwapCalls int
	// beforeCompareAndSwap runs at the start of each compare-and-swap, so a
	// test can change the run between a caller's read and its swap.
	beforeCompareAndSwap func()
	mu                   sync.Mutex
}

func newMockDAGRunStore() *mockDAGRunStore {
	backend := &mockDAGRunStore{
		attempts:    make(map[string]*mockAttempt),
		subAttempts: make(map[string]*mockAttempt),
	}
	backend.repository = persis.NewDAGRunRepository(backend, nil, persis.DAGRunRepositoryOptions{
		ResumeWatches: store.NewResumeWatchStore(persistestutil.NewMemoryBackend().Collection("resume-watches")),
	})
	return backend
}

func TestHandlerAgentSessionCleanup(t *testing.T) {
	t.Parallel()

	backend := persistestutil.NewMemoryBackend()
	queue := agentsession.NewCleanupQueue(backend.Collection("cleanups"))
	root := ir.NewDAGRunRef("build", "run-removed")
	require.NoError(t, queue.EnqueueDAGRunRemoval(t.Context(), root, []ir.AgentSessionResource{{
		Provider: "opencode", SessionID: "session-1", Directory: "/workspace", OwnerWorkerID: "worker-a",
	}}))
	store := newMockDAGRunStore()
	handler := NewHandler(HandlerConfig{
		DAGRunRepository:         store.repository,
		AgentSessionCleanupQueue: queue,
		Owner:                    dispatch.CoordinatorEndpoint{ID: "coordinator-a", Host: "127.0.0.1", Port: 50055},
		Namespaces:               &recordingNamespaces{},
	})

	claimed, err := handler.ClaimAgentSessionCleanup(t.Context(), &coordinatorv1.ClaimAgentSessionCleanupRequest{WorkerId: "worker-a"})
	require.NoError(t, err)
	require.True(t, claimed.Found)
	assert.Equal(t, "session-1", claimed.SessionId)
	assert.Equal(t, "coordinator-a", claimed.OwnerCoordinatorId)

	_, err = handler.CompleteAgentSessionCleanup(t.Context(), &coordinatorv1.CompleteAgentSessionCleanupRequest{
		WorkerId: "worker-b", JobId: claimed.JobId, ClaimToken: claimed.ClaimToken,
	})
	require.Error(t, err)
	_, err = handler.CompleteAgentSessionCleanup(t.Context(), &coordinatorv1.CompleteAgentSessionCleanupRequest{
		WorkerId: "worker-a", JobId: claimed.JobId, ClaimToken: claimed.ClaimToken,
	})
	require.NoError(t, err)
	claimed, err = handler.ClaimAgentSessionCleanup(t.Context(), &coordinatorv1.ClaimAgentSessionCleanupRequest{WorkerId: "worker-a"})
	require.NoError(t, err)
	assert.False(t, claimed.Found)
}

func registerCommandExecutorCapsForCoordinatorTest() {
	caps := registry.ExecutorCapabilities{
		Command:          true,
		MultipleCommands: true,
		Script:           true,
		Shell:            true,
		Identity:         true,
	}
	registry.RegisterExecutorCapabilities("", caps)
	registry.RegisterExecutorCapabilities("shell", caps)
	registry.RegisterExecutorCapabilities("command", caps)
}

func (m *mockDAGRunStore) addSubAttempt(rootRef ir.DAGRunRef, subDAGRunID string, status *ir.DAGRunStatus) *mockAttempt {
	m.mu.Lock()
	defer m.mu.Unlock()
	attempt := &mockAttempt{
		status: status,
	}
	key := rootRef.ID + ":" + subDAGRunID
	m.subAttempts[key] = attempt
	return attempt
}

func (m *mockDAGRunStore) addAttempt(ref ir.DAGRunRef, status *ir.DAGRunStatus) *mockAttempt {
	m.mu.Lock()
	defer m.mu.Unlock()
	attempt := &mockAttempt{
		status: status,
	}
	m.attempts[ref.ID] = attempt
	return attempt
}

func (m *mockDAGRunStore) addAbortingAttempt(ref ir.DAGRunRef, status *ir.DAGRunStatus) *mockAttempt {
	m.mu.Lock()
	defer m.mu.Unlock()
	attempt := &mockAttempt{
		status:   status,
		aborting: true,
	}
	m.attempts[ref.ID] = attempt
	return attempt
}

func (m *mockDAGRunStore) FindAttempt(_ context.Context, dagRun ir.DAGRunRef) (dagrun.Attempt, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.findAttemptErr != nil {
		return nil, m.findAttemptErr
	}
	if attempt, ok := m.attempts[dagRun.ID]; ok {
		return attempt, nil
	}
	return nil, dagrun.ErrDAGRunIDNotFound
}

func (m *mockDAGRunStore) CreateAttempt(_ context.Context, req persis.DAGRunCreateAttemptRequest) (dagrun.Attempt, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !req.RootDAGRun.Zero() {
		if m.createSubAttemptErr != nil {
			return nil, m.createSubAttemptErr
		}
		key := req.RootDAGRun.ID + ":" + req.DAGRunID
		if err := uniqueMockAttemptID(req, m.subAttempts[key]); err != nil {
			return nil, err
		}
		attempt := &mockAttempt{
			dag:        req.DAG,
			status:     &ir.DAGRunStatus{Name: req.DAG.Name, DAGRunID: req.DAGRunID, AttemptID: req.AttemptID},
			writeError: m.attemptWriteErr,
		}
		m.subAttempts[key] = attempt
		return attempt, nil
	}
	if m.createAttemptErr != nil {
		return nil, m.createAttemptErr
	}
	if err := uniqueMockAttemptID(req, m.attempts[req.DAGRunID]); err != nil {
		return nil, err
	}
	attempt := &mockAttempt{
		dag:        req.DAG,
		status:     &ir.DAGRunStatus{Name: req.DAG.Name, DAGRunID: req.DAGRunID, AttemptID: req.AttemptID},
		writeError: m.attemptWriteErr,
	}
	m.attempts[req.DAGRunID] = attempt
	return attempt, nil
}

// uniqueMockAttemptID refuses a unique attempt ID that the run's latest
// attempt, the only one the mock keeps, already holds.
func uniqueMockAttemptID(req persis.DAGRunCreateAttemptRequest, latest *mockAttempt) error {
	if req.UniqueAttemptID && req.AttemptID != "" && latest != nil && latest.status != nil && latest.status.AttemptID == req.AttemptID {
		return dagrun.ErrAttemptIDExists
	}
	return nil
}

func (m *mockDAGRunStore) RecentStatuses(_ context.Context, _ string, _ int) ([]ir.DAGRunStatus, error) {
	return nil, nil
}
func (m *mockDAGRunStore) LatestAttempt(_ context.Context, _ persis.DAGRunLatestAttemptQuery) (dagrun.Attempt, error) {
	return nil, dagrun.ErrDAGRunIDNotFound
}
func (m *mockDAGRunStore) QueryStatuses(ctx context.Context, options persis.DAGRunStatusQuery) (persis.DAGRunStatusPage, error) {
	if err := ctx.Err(); err != nil {
		return persis.DAGRunStatusPage{}, err
	}

	statusFilter := make(map[ir.Status]struct{}, len(options.Statuses))
	for _, st := range options.Statuses {
		statusFilter[st] = struct{}{}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.listStatusesCalls++

	var statuses []*ir.DAGRunStatus
	appendStatus := func(status *ir.DAGRunStatus) {
		if status == nil {
			return
		}
		if len(statusFilter) > 0 {
			if _, ok := statusFilter[status.Status]; !ok {
				return
			}
		}
		if options.DAGRunID != "" && status.DAGRunID != options.DAGRunID {
			return
		}
		if options.ExactName != "" && status.Name != options.ExactName {
			return
		}
		if options.Name != "" && status.Name != options.Name {
			return
		}

		cloned := *status
		statuses = append(statuses, &cloned)
	}

	for _, attempt := range m.attempts {
		appendStatus(attempt.status)
	}
	for _, attempt := range m.subAttempts {
		appendStatus(attempt.status)
	}

	return persis.DAGRunStatusPage{Items: statuses}, nil
}

func (m *mockDAGRunStore) ListStatusesCallCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.listStatusesCalls
}

func (m *mockDAGRunStore) CompareAndSwapCallCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.compareAndSwapCalls
}

func (m *mockDAGRunStore) CompareAndSwapLatestAttemptStatus(
	ctx context.Context,
	req persis.DAGRunCompareAndSwapStatusRequest,
) (*ir.DAGRunStatus, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if m.beforeCompareAndSwap != nil {
		m.beforeCompareAndSwap()
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.compareAndSwapCalls++

	root := req.RootDAGRun
	isSubDAG := root.ID != "" && (root.ID != req.DAGRun.ID || root.Name != req.DAGRun.Name)

	var (
		attempt *mockAttempt
		ok      bool
	)
	if isSubDAG {
		key := root.ID + ":" + req.DAGRun.ID
		attempt, ok = m.subAttempts[key]
	} else {
		attempt, ok = m.attempts[req.DAGRun.ID]
	}
	if !ok || attempt.status == nil {
		return nil, false, nil
	}

	current := *attempt.status
	if req.ExpectedAttemptID != "" && current.AttemptID != req.ExpectedAttemptID {
		return &current, false, nil
	}
	if req.ExpectedAttemptKey != "" && current.AttemptKey != req.ExpectedAttemptKey {
		return &current, false, nil
	}
	if current.Status != req.ExpectedStatus {
		return &current, false, nil
	}
	if err := req.Mutate(&current); err != nil {
		return nil, false, err
	}
	attempt.status = &current
	attempt.written = true
	return &current, true, nil
}
func (m *mockDAGRunStore) FindSubAttempt(_ context.Context, rootRef ir.DAGRunRef, subDAGRunID string) (dagrun.Attempt, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := rootRef.ID + ":" + subDAGRunID
	if attempt, ok := m.subAttempts[key]; ok {
		return attempt, nil
	}
	return nil, dagrun.ErrDAGRunIDNotFound
}
func (m *mockDAGRunStore) RemoveOldDAGRuns(_ context.Context, _ persis.DAGRunRetentionRequest) ([]ir.DAGRunRef, error) {
	return nil, nil
}
func (m *mockDAGRunStore) RemoveExpiredDAGRuns(_ context.Context, _ persis.DAGRunExpiryRequest) (persis.DAGRunExpiryResult, error) {
	return persis.DAGRunExpiryResult{}, nil
}
func (m *mockDAGRunStore) RemoveDAGRun(_ context.Context, _ persis.DAGRunRemoveRequest) error {
	return nil
}

// mockAttempt is a test implementation of execution.Attempt
type mockAttempt struct {
	dag                    *ir.DAG
	status                 *ir.DAGRunStatus
	opened                 bool
	closed                 bool
	written                bool
	aborting               bool
	openError              error
	readStatusError        error
	writeError             error
	writeStarted           chan struct{}
	releaseWrite           chan struct{}
	stepMessages           map[string][]ir.LLMMessage // stepName -> messages
	writeStepMessagesError error                      // injected error for WriteStepMessages
	requireOpenForRead     bool
	isOpen                 bool
	// sharedReads makes ReadStatus hand every caller the stored status
	// itself, as the file store's cache does.
	sharedReads bool
	// outputs holds the outputs written last, and statusAtOutputs the
	// status the attempt held when they were written.
	outputs         *ir.DAGRunOutputs
	statusAtOutputs ir.Status
	mu              sync.Mutex
}

func (m *mockAttempt) ID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.status != nil && m.status.AttemptID != "" {
		return m.status.AttemptID
	}
	return "test-attempt"
}
func (m *mockAttempt) Open(_ context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.openError != nil {
		return m.openError
	}
	m.opened = true
	m.isOpen = true
	return nil
}
func (m *mockAttempt) Write(_ context.Context, s ir.DAGRunStatus) error {
	m.mu.Lock()
	writeStarted := m.writeStarted
	releaseWrite := m.releaseWrite
	if writeStarted != nil {
		m.writeStarted = nil
	}
	m.mu.Unlock()

	if writeStarted != nil {
		close(writeStarted)
		if releaseWrite != nil {
			<-releaseWrite
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.writeError != nil {
		return m.writeError
	}
	m.status = &s
	m.written = true
	return nil
}
func (m *mockAttempt) Close(_ context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	m.isOpen = false
	return nil
}
func (m *mockAttempt) ReadStatus(_ context.Context) (*ir.DAGRunStatus, error) {
	return m.readStatus(m.sharedReads)
}
func (m *mockAttempt) ReadStatusUncached(_ context.Context) (*ir.DAGRunStatus, error) {
	status, err := m.readStatus(false)
	if err != nil {
		return nil, err
	}
	// The file store parses the status anew, so nothing is shared with the
	// stored status, its nodes included.
	data, err := json.Marshal(status)
	if err != nil {
		return nil, err
	}
	var parsed ir.DAGRunStatus
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, err
	}
	return &parsed, nil
}
func (m *mockAttempt) readStatus(shared bool) (*ir.DAGRunStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.requireOpenForRead && !m.isOpen {
		return nil, errors.New("attempt is closed")
	}
	if m.readStatusError != nil {
		return nil, m.readStatusError
	}
	if m.status == nil {
		return nil, dagrun.ErrNoStatusData
	}
	if shared {
		return m.status, nil
	}
	cloned := *m.status
	return &cloned, nil
}
func (m *mockAttempt) ReadDAG(_ context.Context) (*ir.DAG, error) { return m.dag, nil }
func (m *mockAttempt) SetDAG(dag *ir.DAG) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dag = dag
}
func (m *mockAttempt) Abort(_ context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.aborting = true
	return nil
}
func (m *mockAttempt) IsAborting(_ context.Context) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.aborting, nil
}
func (m *mockAttempt) Hide(_ context.Context) error { return nil }
func (m *mockAttempt) Hidden() bool                 { return false }
func (m *mockAttempt) WriteOutputs(_ context.Context, outputs *ir.DAGRunOutputs) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.outputs = outputs
	if m.status != nil {
		m.statusAtOutputs = m.status.Status
	}
	return nil
}
func (m *mockAttempt) ReadOutputs(_ context.Context) (*ir.DAGRunOutputs, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.outputs, nil
}
func (m *mockAttempt) WriteStepMessages(_ context.Context, stepName string, messages []ir.LLMMessage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.writeStepMessagesError != nil {
		return m.writeStepMessagesError
	}
	if m.stepMessages == nil {
		m.stepMessages = make(map[string][]ir.LLMMessage)
	}
	m.stepMessages[stepName] = messages
	return nil
}
func (m *mockAttempt) ReadStepMessages(_ context.Context, stepName string) ([]ir.LLMMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stepMessages == nil {
		return nil, nil
	}
	return m.stepMessages[stepName], nil
}

// GetStepMessages returns the messages written for a step (for test assertions)
func (m *mockAttempt) GetStepMessages(stepName string) []ir.LLMMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stepMessages == nil {
		return nil
	}
	return m.stepMessages[stepName]
}

var artifactTestStart = time.Date(2026, 4, 12, 0, 0, 0, 0, time.UTC)

func TestTransformArtifactPathsCreatesDirectory(t *testing.T) {
	t.Parallel()

	baseDir := t.TempDir()
	handler := &Handler{defaults: NamespaceStores{ArtifactDir: baseDir}}
	attempt := &mockAttempt{
		dag: &ir.DAG{
			Name: "test-dag",
			Artifacts: &ir.ArtifactsConfig{
				Enabled: true,
			},
		},
	}
	incoming := &ir.DAGRunStatus{
		DAGRunID:   "run-123",
		StartedAt:  stringutil.FormatTime(artifactTestStart),
		ArchiveDir: "/tmp/worker/staging",
	}

	err := handler.transformArtifactPaths(context.Background(), attempt, nil, incoming)
	require.NoError(t, err)
	expected, err := artifactpath.NewRunDir(context.Background(), baseDir, "", "test-dag", "run-123", artifactTestStart)
	require.NoError(t, err)
	assert.Equal(t, expected, incoming.ArchiveDir)

	info, statErr := os.Stat(incoming.ArchiveDir)
	require.NoError(t, statErr)
	assert.True(t, info.IsDir())
}

func TestTransformArtifactPathsSanitizesDAGName(t *testing.T) {
	t.Parallel()

	baseDir := t.TempDir()
	handler := &Handler{defaults: NamespaceStores{ArtifactDir: baseDir}}
	attempt := &mockAttempt{
		dag: &ir.DAG{
			Name: "../weird/..-dag--name",
			Artifacts: &ir.ArtifactsConfig{
				Enabled: true,
			},
		},
	}
	incoming := &ir.DAGRunStatus{
		DAGRunID:   "run-123",
		StartedAt:  stringutil.FormatTime(artifactTestStart),
		ArchiveDir: "/tmp/worker/staging",
	}

	err := handler.transformArtifactPaths(context.Background(), attempt, nil, incoming)
	require.NoError(t, err)

	expected, expectedErr := artifactpath.NewRunDir(
		context.Background(), baseDir, "", attempt.dag.Name, "run-123", artifactTestStart)
	require.NoError(t, expectedErr)
	assert.Equal(t, expected, incoming.ArchiveDir)

	info, statErr := os.Stat(incoming.ArchiveDir)
	require.NoError(t, statErr)
	assert.True(t, info.IsDir())
}

func TestTransformArtifactPathsPreservesLatestArchiveDir(t *testing.T) {
	t.Parallel()

	baseDir := t.TempDir()
	existingArchiveDir := filepath.Join(baseDir, "test-dag", "dag-run_20260412_000000Z_run-123")
	handler := &Handler{defaults: NamespaceStores{ArtifactDir: baseDir}}
	incoming := &ir.DAGRunStatus{DAGRunID: "run-123"}
	latestStatus := &ir.DAGRunStatus{ArchiveDir: existingArchiveDir}

	err := handler.transformArtifactPaths(context.Background(), nil, latestStatus, incoming)
	require.NoError(t, err)
	assert.Equal(t, existingArchiveDir, incoming.ArchiveDir)

	info, statErr := os.Stat(existingArchiveDir)
	require.NoError(t, statErr)
	assert.True(t, info.IsDir())
}

func TestTransformArtifactPathsRejectsEmptyExpandedBaseDir(t *testing.T) {
	t.Setenv("EMPTY_ARTIFACT_DIR", "")

	handler := &Handler{defaults: NamespaceStores{ArtifactDir: t.TempDir()}}
	attempt := &mockAttempt{
		dag: &ir.DAG{
			Name: "test-dag",
			Artifacts: &ir.ArtifactsConfig{
				Enabled: true,
				Dir:     "${EMPTY_ARTIFACT_DIR}",
			},
		},
	}
	incoming := &ir.DAGRunStatus{
		DAGRunID:   "run-123",
		StartedAt:  stringutil.FormatTime(artifactTestStart),
		ArchiveDir: "/tmp/worker/staging",
	}

	err := handler.transformArtifactPaths(context.Background(), attempt, nil, incoming)
	require.ErrorContains(t, err, "artifact directory is empty after expansion")
}

func TestTransformArtifactPathsUsesDAGSpecificDirWithoutGlobalArtifactDir(t *testing.T) {
	t.Parallel()

	baseDir := t.TempDir()
	handler := &Handler{}
	attempt := &mockAttempt{
		dag: &ir.DAG{
			Name: "test-dag",
			Artifacts: &ir.ArtifactsConfig{
				Enabled: true,
				Dir:     baseDir,
			},
		},
	}
	incoming := &ir.DAGRunStatus{
		DAGRunID:   "run-123",
		StartedAt:  stringutil.FormatTime(artifactTestStart),
		ArchiveDir: "/tmp/worker/staging",
	}

	err := handler.transformArtifactPaths(context.Background(), attempt, nil, incoming)
	require.NoError(t, err)
	expected, err := artifactpath.NewRunDir(context.Background(), baseDir, "", "test-dag", "run-123", artifactTestStart)
	require.NoError(t, err)
	assert.Equal(t, expected, incoming.ArchiveDir)
}

func TestCreateAttemptForTaskCarriesDAGLabels(t *testing.T) {
	t.Parallel()

	registerCommandExecutorCapsForCoordinatorTest()

	h := NewHandler(HandlerConfig{DAGRunRepository: newMockDAGRunStore().repository})
	task := &coordinatorv1.Task{
		DagRunId:   "run-123",
		Target:     "daily",
		SourceFile: "/dags/daily-file.yaml",
		Definition: "name: daily\nlabels: [workspace=ops, team=platform]\nsteps:\n  - name: step1\n    run: echo hello",
	}
	prepared, err := h.createAttemptForTask(context.Background(), task)
	require.NoError(t, err)
	require.NotNil(t, prepared)

	assert.Equal(t, "workspace=ops,team=platform", task.Labels)
	status, err := prepared.attempt.ReadStatus(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"workspace=ops", "team=platform"}, status.Labels)
}

// A task dispatched with its own selector is persisted with it, so a retry or
// a queued re-dispatch of the attempt routes the way the run was routed.
func TestCreateAttemptForTaskAppliesWorkerSelector(t *testing.T) {
	t.Parallel()

	registerCommandExecutorCapsForCoordinatorTest()

	definition := "name: routed\nworker_selector: local\nsteps:\n  - name: step1\n    run: echo hello"

	t.Run("RootRun", func(t *testing.T) {
		h := NewHandler(HandlerConfig{DAGRunRepository: newMockDAGRunStore().repository})
		task := &coordinatorv1.Task{
			DagRunId:       "run-routed",
			Target:         "routed",
			Definition:     definition,
			WorkerSelector: map[string]string{"zone": "b"},
		}
		prepared, err := h.createAttemptForTask(context.Background(), task)
		require.NoError(t, err)
		require.NotNil(t, prepared)

		dag, err := prepared.attempt.ReadDAG(context.Background())
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"zone": "b"}, dag.WorkerSelector)
		assert.False(t, dag.ForceLocal)
	})

	// No worker matches a selector that still has a reference.
	t.Run("Unresolved", func(t *testing.T) {
		h := NewHandler(HandlerConfig{DAGRunRepository: newMockDAGRunStore().repository})
		_, err := h.createAttemptForTask(context.Background(), &coordinatorv1.Task{
			DagRunId:       "run-unresolved",
			Target:         "routed",
			Definition:     definition,
			WorkerSelector: map[string]string{"zone": "${params.zone}"},
		})
		require.ErrorIs(t, err, ir.ErrDAGUnplaced)
	})

	t.Run("SubRun", func(t *testing.T) {
		h := NewHandler(HandlerConfig{DAGRunRepository: newMockDAGRunStore().repository})
		task := &coordinatorv1.Task{
			RootDagRunName:   "parent",
			RootDagRunId:     "run-parent",
			ParentDagRunName: "parent",
			ParentDagRunId:   "run-parent",
			DagRunId:         "run-child",
			Target:           "routed",
			Definition:       definition,
			WorkerSelector:   map[string]string{"zone": "b"},
		}
		prepared, err := h.createSubAttemptForTask(context.Background(), task)
		require.NoError(t, err)
		require.NotNil(t, prepared)

		dag, err := prepared.attempt.ReadDAG(context.Background())
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"zone": "b"}, dag.WorkerSelector)
		assert.False(t, dag.ForceLocal)
	})

	t.Run("NoSelectorKeepsTheDefinition", func(t *testing.T) {
		h := NewHandler(HandlerConfig{DAGRunRepository: newMockDAGRunStore().repository})
		task := &coordinatorv1.Task{DagRunId: "run-plain", Target: "routed", Definition: definition}
		prepared, err := h.createAttemptForTask(context.Background(), task)
		require.NoError(t, err)

		dag, err := prepared.attempt.ReadDAG(context.Background())
		require.NoError(t, err)
		assert.Empty(t, dag.WorkerSelector)
		assert.True(t, dag.ForceLocal)
	})
}

// The child of a command step with nodes is recorded as the step alone, in a
// node: required DAG, as the worker runs it.
func TestCreateSubAttemptForTaskNarrowsToNodeStep(t *testing.T) {
	t.Parallel()

	registerCommandExecutorCapsForCoordinatorTest()

	h := NewHandler(HandlerConfig{DAGRunRepository: newMockDAGRunStore().repository})
	task := &coordinatorv1.Task{
		RootDagRunName:   "rollout",
		RootDagRunId:     "run-parent",
		ParentDagRunName: "rollout",
		ParentDagRunId:   "run-parent",
		DagRunId:         "run-child",
		Target:           "rollout",
		Definition:       "name: rollout\nsteps:\n  - name: prepare\n    run: echo prepare\n  - name: deploy\n    run: echo deploy\n    nodes: web\n",
		TargetWorkerId:   "tokyo-gw",
		BoundNode:        "tokyo-gw",
		NodeStep:         "deploy",
	}
	prepared, err := h.createSubAttemptForTask(context.Background(), task)
	require.NoError(t, err)

	dag, err := prepared.attempt.ReadDAG(context.Background())
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)
	assert.Equal(t, "deploy", dag.Steps[0].Name)
	assert.Nil(t, dag.Steps[0].Nodes)
	assert.True(t, dag.NodeRequired)
}

// The coordinator records a dispatched run with the skills that its task
// carries and reads no skills directory. A task that lists a skill it does
// not carry, as one from a dispatcher that sends no skills, is refused.
func TestCreateAttemptForTaskKeepsTheSkillsOfTheTask(t *testing.T) {
	t.Parallel()

	const definition = "name: ask\nsteps:\n  - id: ask\n    action: chat.completion\n    with:\n      provider: local\n      model: m\n      prompt: hi\n      skills: [tone]\n"
	skills := []ir.SkillEntry{{Name: "tone", Description: "Voice", Hash: "h1"}}
	tasks := map[string]*dispatch.DispatchTask{
		"Root": {DAGRunID: "run-root", Target: "ask", Definition: definition},
		"Sub": {
			RootDAGRunName: "parent", RootDAGRunID: "run-parent",
			ParentDAGRunName: "parent", ParentDAGRunID: "run-parent",
			DAGRunID: "run-child", Target: "ask", Definition: definition,
		},
	}
	for name, task := range tasks {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			create := func(skills []ir.SkillEntry) (*preparedDispatchAttempt, error) {
				h := NewHandler(HandlerConfig{DAGRunRepository: newMockDAGRunStore().repository})
				withSkills := *task
				withSkills.Skills = skills
				protoTask, err := convert.DispatchTaskToProto(&withSkills)
				require.NoError(t, err)
				if task.ParentDAGRunID != "" {
					return h.createSubAttemptForTask(context.Background(), protoTask)
				}
				return h.createAttemptForTask(context.Background(), protoTask)
			}

			prepared, err := create(skills)
			require.NoError(t, err)
			dag, err := prepared.attempt.ReadDAG(context.Background())
			require.NoError(t, err)
			assert.Equal(t, skills, dag.Steps[0].LLM.Skills)

			_, err = create(nil)
			require.Error(t, err)
			assert.Contains(t, err.Error(), `skill "tone" is not among the skills that the run received`)
		})
	}
}

// Fresh starts have no previous status from which to copy the queue identity.
// A run that is already queued keeps its queue, which may be an enqueue-time
// override absent from the YAML.
func TestDispatchQueueIdentity(t *testing.T) {
	t.Parallel()

	registerCommandExecutorCapsForCoordinatorTest()

	for _, tt := range []struct {
		name       string
		definition string
		baseConfig string
		queueName  string
		queued     string
		wantQueue  string
	}{
		{name: "Global", definition: "queue: normal\n", wantQueue: "normal"},
		{name: "Inherited", baseConfig: "queue: normal\n", wantQueue: "normal"},
		{name: "Pinned", definition: "queue: normal\n", queueName: "original", wantQueue: "original"},
		{name: "Queued", definition: "queue: normal\n", queued: "high", wantQueue: "high"},
		{name: "Local", wantQueue: "test-dag"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			baseDir := t.TempDir()
			dispatchStore := newTestDispatchTaskStore(baseDir)
			leaseStore := newTestDAGRunLeaseStore(baseDir)
			heartbeatStore := newTestWorkerHeartbeatStore(baseDir)
			require.NoError(t, heartbeatStore.Upsert(ctx, dispatch.WorkerHeartbeatRecord{
				WorkerID: "worker-1", LastHeartbeatAt: time.Now().UnixMilli(),
			}))
			runs := newMockDAGRunStore()
			h := NewHandler(HandlerConfig{
				DAGRunRepository:     runs.repository,
				DispatchTaskStore:    dispatchStore,
				DAGRunLeaseStore:     leaseStore,
				WorkerHeartbeatStore: heartbeatStore,
			})
			t.Cleanup(func() { h.Close(context.Background()) })

			for i := range 2 {
				runID := fmt.Sprintf("run-%d", i)
				if tt.queued != "" {
					runs.addAttempt(ir.DAGRunRef{Name: "test-dag", ID: runID}, &ir.DAGRunStatus{
						Name: "test-dag", DAGRunID: runID, AttemptID: "queued-" + runID,
						Status: ir.Queued, ProcGroup: tt.queued,
					}).SetDAG(&ir.DAG{Name: "test-dag", Queue: "normal"})
				}
				task := &coordinatorv1.Task{
					Operation:  coordinatorv1.Operation_OPERATION_START,
					DagRunId:   runID,
					Target:     "test-dag",
					Definition: tt.definition + "steps:\n  - name: wait\n    run: sleep 2\n",
					BaseConfig: tt.baseConfig,
					QueueName:  tt.queueName,
				}
				_, err := h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: task})
				require.NoError(t, err)

				attempt := runs.attempts[task.DagRunId]
				require.NotNil(t, attempt)
				// The worker reports the queue parsed from the YAML.
				dag, err := attempt.ReadDAG(ctx)
				require.NoError(t, err)
				initial, err := attempt.ReadStatus(ctx)
				require.NoError(t, err)

				polled, err := h.Poll(ctx, &coordinatorv1.PollRequest{
					WorkerId: "worker-1", PollerId: "poller-1",
				})
				require.NoError(t, err)
				require.NotNil(t, polled.Task)
				assert.Equal(t, tt.wantQueue, polled.Task.QueueName)
				ack, err := h.AckTaskClaim(ctx, &coordinatorv1.AckTaskClaimRequest{
					WorkerId: "worker-1", ClaimToken: polled.Task.ClaimToken,
					AttemptKey: polled.Task.AttemptKey,
				})
				require.NoError(t, err)
				require.True(t, ack.Accepted)
				lease, err := leaseStore.Get(ctx, task.AttemptKey)
				require.NoError(t, err)
				assert.Equal(t, tt.wantQueue, lease.QueueName)

				// A later worker status must keep the queue assigned at claim time.
				running := *initial
				running.Status = ir.Running
				running.AttemptID = task.AttemptId
				running.AttemptKey = task.AttemptKey
				running.WorkerID = "worker-1"
				running.ProcGroup = dag.ProcGroup()
				protoStatus, err := convert.DAGRunStatusToProto(&running)
				require.NoError(t, err)
				report, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
					Status: protoStatus, WorkerId: "worker-1",
				})
				require.NoError(t, err)
				require.True(t, report.Accepted, report.Error)
				lease, err = leaseStore.Get(ctx, task.AttemptKey)
				require.NoError(t, err)
				assert.Equal(t, tt.wantQueue, lease.QueueName)
			}

			leases, err := leaseStore.ListByQueue(ctx, tt.wantQueue)
			require.NoError(t, err)
			assert.Len(t, leases, 2)
		})
	}
}

func TestCreateAttemptForTaskReturnsStorageErrors(t *testing.T) {
	t.Parallel()

	registerCommandExecutorCapsForCoordinatorTest()

	newTask := func(runID string) *coordinatorv1.Task {
		return &coordinatorv1.Task{
			DagRunId:   runID,
			Target:     "daily",
			Definition: "name: daily\nsteps:\n  - name: step1\n    run: echo hello",
		}
	}

	t.Run("FindAttempt", func(t *testing.T) {
		storeErr := errors.New("storage unavailable")
		store := newMockDAGRunStore()
		store.findAttemptErr = storeErr

		_, err := NewHandler(HandlerConfig{DAGRunRepository: store.repository}).createAttemptForTask(context.Background(), newTask("run-find"))
		require.ErrorIs(t, err, storeErr)
	})

	t.Run("ReadStatus", func(t *testing.T) {
		storeErr := errors.New("status read failed")
		store := newMockDAGRunStore()
		attempt := store.addAttempt(ir.DAGRunRef{Name: "daily", ID: "run-read"}, &ir.DAGRunStatus{Status: ir.Running})
		attempt.readStatusError = storeErr

		_, err := NewHandler(HandlerConfig{DAGRunRepository: store.repository}).createAttemptForTask(context.Background(), newTask("run-read"))
		require.ErrorIs(t, err, storeErr)
	})
}

func TestAttemptInitializationClosesAfterWriteFailure(t *testing.T) {
	t.Parallel()

	registerCommandExecutorCapsForCoordinatorTest()

	t.Run("RootAttempt", func(t *testing.T) {
		writeErr := errors.New("status write failed")
		store := newMockDAGRunStore()
		store.attemptWriteErr = writeErr
		task := &coordinatorv1.Task{
			DagRunId:   "run-root",
			Target:     "daily",
			Definition: "name: daily\nsteps:\n  - name: step1\n    run: echo hello",
		}

		_, err := NewHandler(HandlerConfig{DAGRunRepository: store.repository}).createAttemptForTask(context.Background(), task)
		require.ErrorIs(t, err, writeErr)
		assert.True(t, store.attempts[task.DagRunId].WasClosed())
	})

	t.Run("SubAttempt", func(t *testing.T) {
		writeErr := errors.New("status write failed")
		store := newMockDAGRunStore()
		store.attemptWriteErr = writeErr
		task := &coordinatorv1.Task{
			DagRunId:       "run-child",
			Target:         "child",
			Definition:     "name: child\nsteps:\n  - name: step1\n    run: echo hello",
			RootDagRunName: "daily",
			RootDagRunId:   "run-root",
		}

		_, err := NewHandler(HandlerConfig{DAGRunRepository: store.repository}).createSubAttemptForTask(context.Background(), task)
		require.ErrorIs(t, err, writeErr)
		assert.True(t, store.subAttempts[task.RootDagRunId+":"+task.DagRunId].WasClosed())
	})
}

// Thread-safe getters for test assertions
func (m *mockAttempt) WasOpened() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.opened
}

func (m *mockAttempt) WasWritten() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.written
}

func (m *mockAttempt) WasClosed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed
}

// Worker presence survives while all pollers are busy or between Poll requests.
func TestDispatchWorkerAvailability(t *testing.T) {
	t.Parallel()

	for _, shared := range []bool{false, true} {
		for _, tt := range []struct {
			name     string
			selector map[string]string
			target   string
			worker   string
			age      time.Duration
			want     error
		}{
			{name: "BusySelector", selector: map[string]string{"type": "gpu"}, worker: "worker-1", want: errNoAvailableWorkers},
			{name: "BusyTarget", target: "worker-1", worker: "worker-1", want: errNoAvailableWorkers},
			{name: "BusySelectorAndTarget", selector: map[string]string{"type": "gpu"}, target: "worker-1", worker: "worker-1", want: errNoAvailableWorkers},
			{name: "WrongSelector", selector: map[string]string{"type": "cpu"}, worker: "worker-1", want: errNoMatchingWorkers},
			{name: "WrongTarget", target: "worker-2", worker: "worker-1", want: errNoMatchingWorkers},
			{name: "TargetWithWrongSelector", selector: map[string]string{"type": "cpu"}, target: "worker-1", worker: "worker-1", want: errNoMatchingWorkers},
			{name: "NoWorker", selector: map[string]string{"type": "gpu"}, want: errNoMatchingWorkers},
			{name: "MissingTarget", target: "worker-1", want: errNoMatchingWorkers},
			{name: "StaleWorker", selector: map[string]string{"type": "gpu"}, worker: "worker-1", age: 2 * time.Hour, want: errNoMatchingWorkers},
			{name: "ConfiguredFreshness", selector: map[string]string{"type": "gpu"}, worker: "worker-1", age: 30 * time.Minute, want: errNoAvailableWorkers},
		} {
			t.Run(fmt.Sprintf("%s/Shared=%t", tt.name, shared), func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				h := NewHandler(HandlerConfig{StaleHeartbeatThreshold: time.Hour})
				if shared {
					h.workerHeartbeatStore = newTestWorkerHeartbeatStore(t.TempDir())
				}
				if tt.worker != "" {
					record := dispatch.WorkerHeartbeatRecord{
						WorkerID:        tt.worker,
						Labels:          map[string]string{"type": "gpu"},
						Stats:           &dispatch.WorkerStats{TotalPollers: 1, BusyPollers: 1},
						LastHeartbeatAt: time.Now().Add(-tt.age).UnixMilli(),
					}
					if shared {
						require.NoError(t, h.workerHeartbeatStore.Upsert(ctx, record))
					} else {
						h.heartbeats[tt.worker] = &heartbeatInfo{
							workerID: tt.worker, labels: record.Labels,
							stats:           &coordinatorv1.WorkerStats{TotalPollers: 1, BusyPollers: 1},
							lastHeartbeatAt: time.UnixMilli(record.LastHeartbeatAt),
						}
					}
				}
				task := &coordinatorv1.Task{
					DagRunId: "waiting-run", Target: "test-dag",
					Definition:     "steps:\n  - name: test\n    command: echo hello\n",
					WorkerSelector: tt.selector, TargetWorkerId: tt.target,
				}
				_, err := h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: task})
				require.Equal(t, dispatchErrorCode(tt.want), status.Code(err))
				require.Equal(t, tt.want.Error(), status.Convert(err).Message())
				// The final handoff must use the same classification if the
				// last matching poller disappears after the availability check.
				require.ErrorIs(t, h.dispatchToWaitingPoller(ctx, task), tt.want)
			})
		}
	}
}

func TestDispatchPollerCapacity(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	h := NewHandler(HandlerConfig{})
	_, err := h.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{
		WorkerId: "gpu-worker", Labels: map[string]string{"type": "gpu"},
	})
	require.NoError(t, err)
	task := &coordinatorv1.Task{WorkerSelector: map[string]string{"type": "gpu"}, TargetWorkerId: "gpu-worker"}
	other := make(chan *coordinatorv1.Task, 1)
	h.waitingPollers["cpu-poller"] = &workerInfo{
		workerID: "cpu-worker", labels: map[string]string{"type": "cpu"}, taskChan: other,
	}
	require.ErrorIs(t, h.dispatchToWaitingPoller(ctx, task), errNoAvailableWorkers)
	require.Empty(t, other, "a busy match must not send the task to an unrelated worker")

	busy := make(chan *coordinatorv1.Task, 1)
	busy <- &coordinatorv1.Task{}
	h.waitingPollers["gpu-poller"] = &workerInfo{
		workerID: "gpu-worker", labels: map[string]string{"type": "gpu"}, taskChan: busy,
	}
	require.NoError(t, h.ensureWaitingWorkerAvailability(ctx, task.WorkerSelector, task.TargetWorkerId, taskNeeds{}))
	require.ErrorIs(t, h.dispatchToWaitingPoller(ctx, task), errNoAvailableWorkers)
	require.Empty(t, other)
}

type unavailableHeartbeatStore struct {
	dispatch.WorkerHeartbeatStore
}

func (unavailableHeartbeatStore) List(context.Context) ([]dispatch.WorkerHeartbeatRecord, error) {
	return nil, errors.New("heartbeat store unavailable")
}

func TestDispatchWorkerRegistryFailure(t *testing.T) {
	t.Parallel()

	h := NewHandler(HandlerConfig{WorkerHeartbeatStore: unavailableHeartbeatStore{}})
	task := &coordinatorv1.Task{
		DagRunId: "waiting-run", Definition: "steps:\n  - command: echo hello\n",
		WorkerSelector: map[string]string{"type": "gpu"},
	}
	_, err := h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: task})
	require.Equal(t, codes.Internal, status.Code(err))
	require.Contains(t, status.Convert(err).Message(), "failed to list workers")
	err = h.dispatchToWaitingPoller(t.Context(), task)
	require.Equal(t, codes.Internal, dispatchErrorCode(err))
}

func TestDispatchMissingSelectedWorker(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		target string
		stale  bool
	}{
		{name: "Selector"},
		{name: "Target", target: "worker-1"},
		{name: "ExpiredSelector", stale: true},
		{name: "ExpiredTarget", target: "worker-1", stale: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			h := NewHandler(HandlerConfig{
				DAGRunRepository:     newMockDAGRunStore().repository,
				DispatchTaskStore:    newTestDispatchTaskStore(dir),
				WorkerHeartbeatStore: newTestWorkerHeartbeatStore(dir),
			})
			if tt.stale {
				require.NoError(t, h.workerHeartbeatStore.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
					WorkerID: "worker-1", Labels: map[string]string{"type": "gpu"},
					LastHeartbeatAt: time.Now().Add(-time.Hour).UnixMilli(),
				}))
			}
			_, err := h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: &coordinatorv1.Task{
				DagRunId: "waiting-run", Definition: "steps:\n  - command: echo hello\n",
				WorkerSelector: map[string]string{"type": "gpu"}, TargetWorkerId: tt.target,
			}})
			require.Equal(t, codes.Unavailable, status.Code(err))
			require.Equal(t, errNoAvailableWorkers.Error(), status.Convert(err).Message())
		})
	}
}

func TestHandler_Poll(t *testing.T) {
	t.Parallel()

	t.Run("PollWithoutPollerID", func(t *testing.T) {
		t.Parallel()
		h := NewHandler(HandlerConfig{})
		ctx := context.Background()

		_, err := h.Poll(ctx, &coordinatorv1.PollRequest{
			WorkerId: "worker1",
		})

		require.Error(t, err)
		st, ok := status.FromError(err)
		require.True(t, ok)
		require.Equal(t, codes.InvalidArgument, st.Code())
		require.Contains(t, st.Message(), "poller_id is required")
	})

	t.Run("PollAndDispatch", func(t *testing.T) {
		t.Parallel()

		h := NewHandler(HandlerConfig{})
		ctx := context.Background()

		// Start polling in a goroutine
		pollDone := make(chan *coordinatorv1.PollResponse)
		pollErr := make(chan error)
		go func() {
			resp, err := h.Poll(ctx, &coordinatorv1.PollRequest{
				WorkerId: "worker1",
				PollerId: "poller1",
			})
			if err != nil {
				pollErr <- err
			} else {
				pollDone <- resp
			}
		}()

		// Wait for poller to register
		require.Eventually(t, func() bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return len(h.waitingPollers) == 1
		}, time.Second, 10*time.Millisecond)

		// Dispatch a task
		task := &coordinatorv1.Task{
			RootDagRunName:   "test-dag",
			RootDagRunId:     "run-123",
			ParentDagRunName: "",
			ParentDagRunId:   "",
			DagRunId:         "run-123",
			Definition:       "name: test-dag\nsteps:\n  - name: step1\n    run: echo hello",
		}

		_, err := h.Dispatch(ctx, &coordinatorv1.DispatchRequest{
			Task: task,
		})
		require.NoError(t, err)

		// Check that the poller received the task
		select {
		case resp := <-pollDone:
			require.NotNil(t, resp)
			require.NotNil(t, resp.Task)
			require.Equal(t, "test-dag", resp.Task.RootDagRunName)
			require.Equal(t, "run-123", resp.Task.RootDagRunId)
		case err := <-pollErr:
			t.Fatalf("Poll failed: %v", err)
		case <-time.After(1 * time.Second):
			t.Fatal("Poll timed out")
		}
	})

	t.Run("DispatchWithNoWaitingPollers", func(t *testing.T) {
		t.Parallel()

		h := NewHandler(HandlerConfig{})
		ctx := context.Background()

		task := &coordinatorv1.Task{
			RootDagRunName: "test-dag",
			RootDagRunId:   "run-123",
			DagRunId:       "run-123",
			Definition:     "name: test-dag\nsteps:\n  - name: step1\n    run: echo hello",
		}

		_, err := h.Dispatch(ctx, &coordinatorv1.DispatchRequest{
			Task: task,
		})

		require.Error(t, err)
		st, ok := status.FromError(err)
		require.True(t, ok)
		require.Equal(t, codes.Unavailable, st.Code())
		require.Contains(t, st.Message(), "no available workers")
	})

	t.Run("WriteInitialStatusPreservesScheduleTime", func(t *testing.T) {
		t.Parallel()

		h := NewHandler(HandlerConfig{})
		attempt := &mockAttempt{}

		err := h.writeInitialStatus(
			context.Background(),
			attempt,
			&coordinatorv1.Task{
				DagRunId:         "run-123",
				AttemptKey:       "attempt-key",
				TriggerActor:     "alice",
				TriggerType:      "manual",
				ScheduleTime:     "2026-03-13T10:00:00Z",
				IntervalStart:    "2026-03-13T09:00:00Z",
				NextScheduledAt:  "2026-03-13T11:00:00Z",
				ScheduleTimezone: "Asia/Tokyo",
			},
			&ir.DAG{Name: "test-dag"},
			ir.DAGRunRef{},
			nil,
		)
		require.NoError(t, err)

		status, err := attempt.ReadStatus(context.Background())
		require.NoError(t, err)
		require.Equal(t, "2026-03-13T10:00:00Z", status.ScheduleTime)
		require.Equal(t, "2026-03-13T09:00:00Z", status.IntervalStart)
		require.Equal(t, "2026-03-13T11:00:00Z", status.NextScheduledAt)
		require.Equal(t, "Asia/Tokyo", status.ScheduleTimezone)
		require.Equal(t, "alice", status.TriggerActor)
		require.Equal(t, ir.TriggerTypeManual, status.TriggerType)
	})

	// The scheduler retries a lost attempt by its status alone, and leaves
	// that of a child run to its parent.
	t.Run("WriteInitialStatusRecordsRetryPolicy", func(t *testing.T) {
		t.Parallel()

		attempt := &mockAttempt{}
		dag := &ir.DAG{Name: "test-dag", Queue: "batch", RetryPolicy: &ir.DAGRetryPolicy{Limit: 3, Interval: time.Minute, Backoff: 2, MaxInterval: time.Hour}}
		require.NoError(t, NewHandler(HandlerConfig{}).writeInitialStatus(context.Background(), attempt, &coordinatorv1.Task{
			DagRunId: "run-123", ParentDagRunName: "parent-dag", ParentDagRunId: "run-1", ParallelItem: "a",
		}, dag, ir.NewDAGRunRef("parent-dag", "run-1"), nil))

		status, err := attempt.ReadStatus(context.Background())
		require.NoError(t, err)
		require.Equal(t, "batch", status.ProcGroup)
		require.Equal(t, 3, status.AutoRetryLimit)
		require.Equal(t, time.Minute, status.AutoRetryInterval)
		require.Equal(t, 2.0, status.AutoRetryBackoff)
		require.Equal(t, time.Hour, status.AutoRetryMaxInterval)
		require.NotZero(t, status.CreatedAt)
		require.Equal(t, ir.NewDAGRunRef("parent-dag", "run-1"), status.Parent)
		require.Equal(t, "a", status.ParallelItem)
		require.Empty(t, status.Nodes)
	})

	// A retry keeps the steps of the run with the message that a chat step
	// answers, the list of a narrowed run with the record of what its steps
	// with nodes did, and what else its attempts share, so an attempt lost
	// before its agent starts does not reset them.
	t.Run("WriteInitialStatusKeepsRetriedRun", func(t *testing.T) {
		t.Parallel()

		record := &ir.NodeListRecord{Skipped: true, Ran: true}
		steps := []*ir.Node{
			{Step: ir.Step{Name: "build"}, Status: ir.NodeSucceeded},
			{Step: ir.Step{Name: "plan", Chat: true}, Chat: &ir.NodeChat{Message: &ir.ChatMessage{Content: "Ship it."}}},
			{Step: ir.Step{Name: "deploy", RetryPolicy: ir.RetryPolicy{Limit: 3}}, Status: ir.NodeRetrying},
		}
		previous, err := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			TargetNodes: []string{"web01"}, NodeList: record, Nodes: steps,
			CreatedAt: 1, ScheduleTime: "2026-03-13T10:00:00Z", AutoRetryCount: 2, RetryDisabled: true, WorkingDir: "/srv",
		})
		require.NoError(t, err)
		h := NewHandler(HandlerConfig{})
		attempt := &mockAttempt{}
		require.NoError(t, h.writeInitialStatus(context.Background(), attempt, &coordinatorv1.Task{
			DagRunId:       "run-123",
			Operation:      coordinatorv1.Operation_OPERATION_RETRY,
			TargetNodes:    []string{"web01"},
			PreviousStatus: previous,
			QueueName:      "enqueued-into",
		}, &ir.DAG{Name: "test-dag"}, ir.DAGRunRef{}, nil))

		status, err := attempt.ReadStatus(context.Background())
		require.NoError(t, err)
		require.Equal(t, []string{"web01"}, status.TargetNodes)
		require.Equal(t, record, status.NodeList)
		require.Len(t, status.Nodes, 3)
		require.Equal(t, ir.NodeSucceeded, status.Nodes[0].Status)
		require.Equal(t, "Ship it.", status.Nodes[1].Chat.Message.Content)
		require.Equal(t, int64(1), status.CreatedAt)
		require.Equal(t, "2026-03-13T10:00:00Z", status.ScheduleTime)
		require.Equal(t, 2, status.AutoRetryCount)
		require.True(t, status.RetryDisabled)
		require.Equal(t, "/srv", status.WorkingDir)
		require.Equal(t, ir.TriggerTypeRetry, status.TriggerType)
		require.Equal(t, "enqueued-into", status.ProcGroup)
		// The caller of the run would otherwise retry the step once more
		// while this attempt waits for a worker.
		wire, err := convert.DAGRunStatusToProto(status)
		require.NoError(t, err)
		reported, err := convert.ProtoToDAGRunStatus(wire)
		require.NoError(t, err)
		require.Empty(t, ir.PendingStepRetriesFromStatus(reported))
	})

	// The first status holds the steps as the agent of a step retry starts with
	// them, in a run that succeeded or failed. The steps after a step that calls a
	// DAG are not those after the step that is retried in the called run.
	t.Run("WriteInitialStatusResetsStepsToRetry", func(t *testing.T) {
		t.Parallel()

		build, deploy := ir.Step{Name: "build"}, ir.Step{Name: "deploy", Depends: []string{"build"}}
		notify, lint := ir.Step{Name: "notify", Depends: []string{"deploy"}}, ir.Step{Name: "lint"}
		previous, err := convert.DAGRunStatusToProto(&ir.DAGRunStatus{Nodes: []*ir.Node{
			{Step: build, Status: ir.NodeSucceeded, Stdout: "/logs/build.out"},
			{Step: deploy, Status: ir.NodeSucceeded, Stdout: "/logs/deploy.out"},
			{Step: notify, Status: ir.NodeSucceeded},
			{Step: lint, Status: ir.NodeFailed, Error: "exit status 1"},
		}})
		require.NoError(t, err)
		childStep := dagrun.RetryPath{Hops: []dagrun.RetryHop{{Step: "deploy", RunID: "child"}}, Step: "ship"}.Encode()

		for name, tc := range map[string]struct {
			downstream bool
			retryPath  string
			wantNotify ir.NodeStatus
		}{
			"Step":       {wantNotify: ir.NodeSucceeded},
			"Downstream": {downstream: true, wantNotify: ir.NodeNotStarted},
			"ChildStep":  {downstream: true, retryPath: childStep, wantNotify: ir.NodeSucceeded},
		} {
			t.Run(name, func(t *testing.T) {
				attempt := &mockAttempt{}
				require.NoError(t, NewHandler(HandlerConfig{}).writeInitialStatus(context.Background(), attempt, &coordinatorv1.Task{
					DagRunId: "run-123", Operation: coordinatorv1.Operation_OPERATION_RETRY, PreviousStatus: previous,
					Step: "deploy", IncludeDownstream: tc.downstream, RetryPath: tc.retryPath,
				}, &ir.DAG{Name: "test-dag", Steps: []ir.Step{build, deploy, notify, lint}}, ir.DAGRunRef{}, nil))

				status, err := attempt.ReadStatus(context.Background())
				require.NoError(t, err)
				require.Len(t, status.Nodes, 4)
				require.Equal(t, ir.NodeSucceeded, status.Nodes[0].Status)
				require.Equal(t, "/logs/build.out", status.Nodes[0].Stdout)
				require.Equal(t, ir.NodeNotStarted, status.Nodes[1].Status)
				require.Empty(t, status.Nodes[1].Stdout)
				require.Equal(t, tc.wantNotify, status.Nodes[2].Status)
				require.Equal(t, ir.NodeFailed, status.Nodes[3].Status)
				require.Equal(t, "exit status 1", status.Nodes[3].Error)
			})
		}
	})

	t.Run("WriteInitialStatusRecordsModelUsage", func(t *testing.T) {
		t.Parallel()

		h := NewHandler(HandlerConfig{})
		attempt := &mockAttempt{}
		require.NoError(t, h.writeInitialStatus(context.Background(), attempt, &coordinatorv1.Task{DagRunId: "run-123"}, &ir.DAG{Name: "test-dag"}, ir.DAGRunRef{}, nil))

		status, err := attempt.ReadStatus(context.Background())
		require.NoError(t, err)
		require.True(t, status.ModelUsageRecorded, "a dispatched run that has not started yet has used no model")
	})

	t.Run("DispatchFailsWhenAttemptPreparationFails", func(t *testing.T) {
		t.Parallel()
		registerCommandExecutorCapsForCoordinatorTest()

		baseDir := filepath.Join(t.TempDir(), "distributed")
		dispatchStore := newTestDispatchTaskStore(baseDir)
		heartbeatStore := newTestWorkerHeartbeatStore(baseDir)
		require.NoError(t, heartbeatStore.Upsert(context.Background(), dispatch.WorkerHeartbeatRecord{
			WorkerID:        "worker-1",
			LastHeartbeatAt: time.Now().UTC().UnixMilli(),
		}))

		store := newMockDAGRunStore()
		store.createAttemptErr = errors.New("prepare failed")
		h := NewHandler(HandlerConfig{
			DAGRunRepository:     store.repository,
			DispatchTaskStore:    dispatchStore,
			WorkerHeartbeatStore: heartbeatStore,
		})

		_, err := h.Dispatch(context.Background(), &coordinatorv1.DispatchRequest{
			Task: &coordinatorv1.Task{
				DagRunId:   "run-123",
				Target:     "test-dag",
				Definition: "name: test-dag\nsteps:\n  - name: step1\n    run: echo hello",
				QueueName:  "test-queue",
			},
		})
		require.Error(t, err)

		st, ok := status.FromError(err)
		require.True(t, ok)
		require.Equal(t, codes.Internal, st.Code())
		require.Contains(t, st.Message(), "failed to prepare attempt")

		count, countErr := dispatchStore.CountOutstandingByQueue(context.Background(), dispatch.NamespaceScope{}, "test-queue", time.Second)
		require.NoError(t, countErr)
		assert.Zero(t, count)
	})

	t.Run("DispatchBindsAdmissionReservationIdempotently", func(t *testing.T) {
		t.Parallel()
		registerCommandExecutorCapsForCoordinatorTest()

		ctx := context.Background()
		baseDir := filepath.Join(t.TempDir(), "distributed")
		dispatchStore, leaseStore, activeStore := newTestDispatchAdmissionTaskStore(baseDir)
		heartbeatStore := newTestWorkerHeartbeatStore(baseDir)
		require.NoError(t, heartbeatStore.Upsert(ctx, dispatch.WorkerHeartbeatRecord{
			WorkerID:        "worker-1",
			LastHeartbeatAt: time.Now().UTC().UnixMilli(),
		}))

		dagRunRepository := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{
			DAGRunRepository:          dagRunRepository.repository,
			DispatchTaskStore:         dispatchStore,
			WorkerHeartbeatStore:      heartbeatStore,
			DAGRunLeaseStore:          leaseStore,
			ActiveDistributedRunStore: activeStore,
		})

		runRef := ir.NewDAGRunRef("test-dag", "run-123")
		attemptID := "test-attempt"
		attemptKey := ir.GenerateAttemptKey(runRef.Name, runRef.ID, runRef.Name, runRef.ID, attemptID)
		decision, err := dispatchStore.ReserveAdmission(ctx, dispatch.DispatchAdmissionRequest{
			QueueName:      "test-queue",
			MaxConcurrency: 1,
			AttemptKey:     attemptKey,
			AttemptID:      attemptID,
			DAGRun:         runRef,
			StaleThreshold: time.Minute,
		})
		require.NoError(t, err)
		require.True(t, decision.Reserved)

		req := &coordinatorv1.DispatchRequest{
			AdmissionReservationToken: decision.ReservationToken,
			Task: &coordinatorv1.Task{
				Operation:  coordinatorv1.Operation_OPERATION_RETRY,
				DagRunId:   runRef.ID,
				Target:     runRef.Name,
				Definition: "name: test-dag\nsteps:\n  - name: step1\n    run: echo hello",
				QueueName:  "test-queue",
			},
		}
		_, err = h.Dispatch(ctx, req)
		require.NoError(t, err)

		claimed, err := dispatchStore.ClaimNext(ctx, dispatch.DispatchTaskClaim{
			WorkerID:     "worker-1",
			PollerID:     "poller-1",
			ClaimTimeout: time.Minute,
		})
		require.NoError(t, err)
		require.NotNil(t, claimed)

		_, err = h.Dispatch(ctx, req)
		require.NoError(t, err)
		require.NoError(t, dispatchStore.DeleteClaim(ctx, claimed.ClaimToken))

		claimedAgain, err := dispatchStore.ClaimNext(ctx, dispatch.DispatchTaskClaim{
			WorkerID:     "worker-1",
			PollerID:     "poller-2",
			ClaimTimeout: time.Minute,
		})
		require.NoError(t, err)
		assert.Nil(t, claimedAgain)
	})

	t.Run("DispatchMarksNewAttemptFailedWhenEnqueueFails", func(t *testing.T) {
		t.Parallel()
		registerCommandExecutorCapsForCoordinatorTest()

		heartbeatStore := newTestWorkerHeartbeatStore(filepath.Join(t.TempDir(), "distributed"))
		require.NoError(t, heartbeatStore.Upsert(context.Background(), dispatch.WorkerHeartbeatRecord{
			WorkerID:        "worker-1",
			LastHeartbeatAt: time.Now().UTC().UnixMilli(),
		}))

		repository := testutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
		h := NewHandler(HandlerConfig{
			DAGRunRepository:     repository,
			DispatchTaskStore:    &failingDispatchTaskStore{enqueueErr: errors.New("disk full")},
			WorkerHeartbeatStore: heartbeatStore,
		})

		_, err := h.Dispatch(context.Background(), &coordinatorv1.DispatchRequest{
			Task: &coordinatorv1.Task{
				DagRunId:   "run-123",
				Target:     "test-dag",
				Definition: "name: test-dag\nsteps:\n  - name: step1\n    run: echo hello",
				QueueName:  "test-queue",
			},
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to enqueue task")

		attempt, findErr := repository.FindAttempt(context.Background(), ir.DAGRunRef{Name: "test-dag", ID: "run-123"})
		require.NoError(t, findErr)
		runStatus, readErr := attempt.ReadStatus(context.Background())
		require.NoError(t, readErr)
		require.Equal(t, ir.Failed, runStatus.Status)
		require.Contains(t, runStatus.Error, "failed to hand off distributed task")

		h.attemptsMu.RLock()
		require.Empty(t, h.openAttempts)
		h.attemptsMu.RUnlock()
	})

	t.Run("DispatchLeavesReusedQueuedAttemptQueuedWhenEnqueueFails", func(t *testing.T) {
		t.Parallel()
		registerCommandExecutorCapsForCoordinatorTest()

		heartbeatStore := newTestWorkerHeartbeatStore(filepath.Join(t.TempDir(), "distributed"))
		require.NoError(t, heartbeatStore.Upsert(context.Background(), dispatch.WorkerHeartbeatRecord{
			WorkerID:        "worker-1",
			LastHeartbeatAt: time.Now().UTC().UnixMilli(),
		}))

		store := newMockDAGRunStore()
		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:      "test-dag",
			DAGRunID:  "run-123",
			AttemptID: "attempt-existing",
			Status:    ir.Queued,
		})

		h := NewHandler(HandlerConfig{
			DAGRunRepository:     store.repository,
			DispatchTaskStore:    &failingDispatchTaskStore{enqueueErr: errors.New("disk full")},
			WorkerHeartbeatStore: heartbeatStore,
		})

		_, err := h.Dispatch(context.Background(), &coordinatorv1.DispatchRequest{
			Task: &coordinatorv1.Task{
				DagRunId:   "run-123",
				Target:     "test-dag",
				Definition: "name: test-dag\nsteps:\n  - name: step1\n    run: echo hello",
				QueueName:  "test-queue",
			},
		})
		require.Error(t, err)

		runStatus, readErr := attempt.ReadStatus(context.Background())
		require.NoError(t, readErr)
		require.Equal(t, ir.Queued, runStatus.Status)
		assert.Equal(t, "attempt-existing", runStatus.AttemptID)
		assert.True(t, attempt.WasClosed())

		h.attemptsMu.RLock()
		require.Empty(t, h.openAttempts)
		h.attemptsMu.RUnlock()
	})

	t.Run("PollContextCancellation", func(t *testing.T) {
		t.Parallel()

		h := NewHandler(HandlerConfig{})
		ctx, cancel := context.WithCancel(context.Background())

		// Start polling
		pollDone := make(chan error)
		go func() {
			_, err := h.Poll(ctx, &coordinatorv1.PollRequest{
				WorkerId: "worker1",
				PollerId: "poller1",
			})
			pollDone <- err
		}()

		// Wait for poller to register
		require.Eventually(t, func() bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return len(h.waitingPollers) == 1
		}, time.Second, 10*time.Millisecond)

		// Cancel the context
		cancel()

		// Check that Poll returns with context error
		select {
		case err := <-pollDone:
			require.Error(t, err)
			require.Equal(t, context.Canceled, err)
		case <-time.After(1 * time.Second):
			t.Fatal("Poll did not return after context cancellation")
		}
	})
}

func TestHandler_DispatchRejectsStaleQueueDispatchRetry(t *testing.T) {
	t.Parallel()

	registerCommandExecutorCapsForCoordinatorTest()

	baseDir := filepath.Join(t.TempDir(), "distributed")
	dispatchStore := newTestDispatchTaskStore(baseDir)
	heartbeatStore := newTestWorkerHeartbeatStore(baseDir)
	require.NoError(t, heartbeatStore.Upsert(context.Background(), dispatch.WorkerHeartbeatRecord{
		WorkerID:        "worker-1",
		LastHeartbeatAt: time.Now().UTC().UnixMilli(),
	}))

	store := newMockDAGRunStore()
	ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
	store.addAttempt(ref, &ir.DAGRunStatus{
		Name:      "test-dag",
		DAGRunID:  "run-123",
		AttemptID: "attempt-current",
		Status:    ir.Aborted,
	})

	previousStatus, err := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
		Name:      "test-dag",
		DAGRunID:  "run-123",
		AttemptID: "attempt-queued",
		Status:    ir.Queued,
	})
	require.NoError(t, err)

	h := NewHandler(HandlerConfig{
		DAGRunRepository:     store.repository,
		DispatchTaskStore:    dispatchStore,
		WorkerHeartbeatStore: heartbeatStore,
	})

	_, err = h.Dispatch(context.Background(), &coordinatorv1.DispatchRequest{
		Task: &coordinatorv1.Task{
			Operation:      coordinatorv1.Operation_OPERATION_RETRY,
			DagRunId:       "run-123",
			Target:         "test-dag",
			Definition:     "name: test-dag\nsteps:\n  - name: step1\n    run: echo hello",
			QueueName:      "test-queue",
			PreviousStatus: previousStatus,
		},
	})
	require.Error(t, err)

	st, ok := status.FromError(err)
	require.True(t, ok)
	require.Equal(t, codes.FailedPrecondition, st.Code())
	require.Contains(t, st.Message(), "stale queue dispatch")

	count, countErr := dispatchStore.CountOutstandingByQueue(context.Background(), dispatch.NamespaceScope{}, "test-queue", time.Second)
	require.NoError(t, countErr)
	assert.Zero(t, count)

	require.Len(t, store.attempts, 1)
	attempt, findErr := store.FindAttempt(context.Background(), ref)
	require.NoError(t, findErr)
	runStatus, readErr := attempt.ReadStatus(context.Background())
	require.NoError(t, readErr)
	require.Equal(t, "attempt-current", runStatus.AttemptID)
	require.Equal(t, ir.Aborted, runStatus.Status)
}

func TestHandlerDispatchPreparesAuthoritativeDAGWorkspace(t *testing.T) {
	t.Parallel()

	registerCommandExecutorCapsForCoordinatorTest()

	ctx := context.Background()
	dagDir := t.TempDir()
	definition := []byte("name: remote-child\nqueue: normal\nsteps:\n  - name: consume\n    run: cat input.txt\n    dependencies: input.txt\n")
	require.NoError(t, os.WriteFile(filepath.Join(dagDir, "remote-child.yaml"), definition, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dagDir, "input.txt"), []byte("coordinator-owned"), 0o600))

	distributedDir := filepath.Join(t.TempDir(), "distributed")
	dispatchStore := newTestDispatchTaskStore(distributedDir)
	heartbeatStore := newTestWorkerHeartbeatStore(distributedDir)
	require.NoError(t, heartbeatStore.Upsert(ctx, dispatch.WorkerHeartbeatRecord{
		WorkerID:        "worker-1",
		LastHeartbeatAt: time.Now().UTC().UnixMilli(),
	}))
	dagRunStore := newMockDAGRunStore()
	bundleDir := filepath.Join(t.TempDir(), "workspace-bundles")
	h := NewHandler(HandlerConfig{
		DAGRunRepository:     dagRunStore.repository,
		DAGRepository:        testutil.NewFileDAGRepository(dagDir),
		DispatchTaskStore:    dispatchStore,
		WorkerHeartbeatStore: heartbeatStore,
		WorkspaceBundleDir:   bundleDir,
	})
	t.Cleanup(func() { h.Close(context.Background()) })

	_, err := h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: &coordinatorv1.Task{
		Operation:      coordinatorv1.Operation_OPERATION_START,
		RootDagRunName: "remote-child",
		RootDagRunId:   "run-remote-child",
		DagRunId:       "run-remote-child",
		Target:         "remote-child",
		Definition:     string(definition),
	}})
	require.NoError(t, err)

	claimed, err := dispatchStore.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID:     "worker-1",
		PollerID:     "poller-1",
		ClaimTimeout: time.Minute,
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	require.NotNil(t, claimed.Task)
	require.NotEmpty(t, claimed.Task.WorkspaceBundleDigest)
	assert.Equal(t, "normal", claimed.Task.QueueName)
	assert.Empty(t, claimed.Task.SourceFile)

	archive, err := h.workspaceBundleStore.Get(ctx, claimed.Task.WorkspaceBundleDigest)
	require.NoError(t, err)
	desc := workspacebundle.Descriptor{
		Digest:      claimed.Task.WorkspaceBundleDigest,
		Size:        claimed.Task.WorkspaceBundleSize,
		DAGPath:     claimed.Task.WorkspaceBundleDAGPath,
		OriginalRef: claimed.Task.WorkspaceBundleOriginalRef,
		ResolvedRef: claimed.Task.WorkspaceBundleResolvedRef,
	}
	dest := filepath.Join(t.TempDir(), "workspace")
	require.NoError(t, workspacebundle.Extract(archive, dest, desc, workspacebundle.DefaultLimits()))
	assert.FileExists(t, filepath.Join(dest, "input.txt"))
	actualDAG, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(desc.DAGPath)))
	require.NoError(t, err)
	assert.Equal(t, definition, actualDAG)
	entries, err := os.ReadDir(filepath.Join(bundleDir, "staging"))
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestHandlerDispatchRejectsChangedNamedDAGBeforeAttemptCreation(t *testing.T) {
	t.Parallel()

	registerCommandExecutorCapsForCoordinatorTest()

	ctx := context.Background()
	dagDir := t.TempDir()
	authoritative := []byte("name: remote-child\nsteps:\n  - name: consume\n    run: cat input.txt\n    dependencies: input.txt\n")
	stale := []byte("name: remote-child\nsteps:\n  - name: consume\n    run: cat stale.txt\n    dependencies: stale.txt\n")
	require.NoError(t, os.WriteFile(filepath.Join(dagDir, "remote-child.yaml"), authoritative, 0o600))

	distributedDir := filepath.Join(t.TempDir(), "distributed")
	dispatchStore := newTestDispatchTaskStore(distributedDir)
	heartbeatStore := newTestWorkerHeartbeatStore(distributedDir)
	require.NoError(t, heartbeatStore.Upsert(ctx, dispatch.WorkerHeartbeatRecord{
		WorkerID:        "worker-1",
		LastHeartbeatAt: time.Now().UTC().UnixMilli(),
	}))
	dagRunStore := newMockDAGRunStore()
	h := NewHandler(HandlerConfig{
		DAGRunRepository:     dagRunStore.repository,
		DAGRepository:        testutil.NewFileDAGRepository(dagDir),
		DispatchTaskStore:    dispatchStore,
		WorkerHeartbeatStore: heartbeatStore,
		WorkspaceBundleDir:   filepath.Join(t.TempDir(), "workspace-bundles"),
	})

	_, err := h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: &coordinatorv1.Task{
		DagRunId:   "run-stale-child",
		Target:     "remote-child",
		Definition: string(stale),
		QueueName:  "default",
	}})
	require.Error(t, err)
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	require.ErrorContains(t, err, "changed after remote resolution")
	assert.Empty(t, dagRunStore.attempts)
	count, countErr := dispatchStore.CountOutstandingByQueue(ctx, dispatch.NamespaceScope{}, "default", time.Minute)
	require.NoError(t, countErr)
	assert.Zero(t, count)
}

func TestPrepareDispatchTaskWorkspaceUsesRuntimeParams(t *testing.T) {
	t.Parallel()

	registerCommandExecutorCapsForCoordinatorTest()

	for _, tc := range []struct {
		name      string
		configure func(*testing.T, *coordinatorv1.Task, string)
	}{
		{
			name: "ExplicitParams",
			configure: func(_ *testing.T, task *coordinatorv1.Task, workDir string) {
				task.Params = "WORKSPACE=" + workDir
			},
		},
		{
			name: "RetryPreviousStatusParams",
			configure: func(t *testing.T, task *coordinatorv1.Task, workDir string) {
				task.Operation = coordinatorv1.Operation_OPERATION_RETRY
				previousStatus, err := convert.DAGRunStatusToProto(&ir.DAGRunStatus{ParamsList: []string{"WORKSPACE=" + workDir}})
				require.NoError(t, err)
				task.PreviousStatus = previousStatus
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			dagDir := t.TempDir()
			workDir := t.TempDir()
			definition := []byte(fmt.Sprintf("name: remote-child\nparams:\n  WORKSPACE: %q\nworking_dir: ${params.WORKSPACE}\nsteps:\n  - name: consume\n    run: cat input.txt\n    dependencies: input.txt\n", dagDir))
			require.NoError(t, os.WriteFile(filepath.Join(dagDir, "remote-child.yaml"), definition, 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(workDir, "input.txt"), []byte(tc.name), 0o600))

			h := NewHandler(HandlerConfig{
				DAGRepository:      testutil.NewFileDAGRepository(dagDir),
				WorkspaceBundleDir: filepath.Join(t.TempDir(), "workspace-bundles"),
			})
			task := &coordinatorv1.Task{Target: "remote-child", Definition: string(definition)}
			tc.configure(t, task, workDir)

			require.NoError(t, h.prepareDispatchTaskWorkspace(ctx, task))
			require.NotEmpty(t, task.WorkspaceBundleDigest)
			archive, err := h.workspaceBundleStore.Get(ctx, task.WorkspaceBundleDigest)
			require.NoError(t, err)
			dest := filepath.Join(t.TempDir(), "workspace")
			require.NoError(t, workspacebundle.Extract(archive, dest, workspacebundle.Descriptor{
				Digest:  task.WorkspaceBundleDigest,
				Size:    task.WorkspaceBundleSize,
				DAGPath: task.WorkspaceBundleDagPath,
			}, workspacebundle.DefaultLimits()))
			actual, err := os.ReadFile(filepath.Join(dest, "input.txt"))
			require.NoError(t, err)
			assert.Equal(t, tc.name, string(actual))
		})
	}
}

// A relative path of a dispatched definition, such as that of its params
// schema, starts at the directory of the DAG file, as it does on the host that
// dispatches it. A schema that the coordinator cannot read refuses the
// dispatch, since the queue may need its defaults and types.
func TestHandlerDispatchResolvesPathsBySourceFile(t *testing.T) {
	t.Parallel()

	registerCommandExecutorCapsForCoordinatorTest()

	dagsDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dagsDir, "params.json"), []byte(`{
  "type": "object",
  "properties": {
    "lane": {"type": "string", "default": "slow"},
    "on": {"type": "boolean"},
    "count": {"type": "integer"}
  }
}`), 0o600))
	const params = "params:\n  schema: ./params.json\n  values:\n    on: false\n    count: 1\n"

	for name, tc := range map[string]struct {
		sourceDir, definition, params string
		sub                           bool
		wantQueue, wantWorkingDir     string
		wantErr                       string
	}{
		"Default":     {sourceDir: dagsDir, definition: params + "queue: q-$lane\n", wantQueue: "q-slow"},
		"DefaultEnv":  {sourceDir: dagsDir, definition: params + "env: {LANE: $lane}\nqueue: q-$LANE\n", wantQueue: "q-slow"},
		"Boolean":     {sourceDir: dagsDir, definition: params + "queue: q-${params.on}\n", params: "on=TRUE", wantQueue: "q-true"},
		"Integer":     {sourceDir: dagsDir, definition: params + "queue: q-${params.count}\n", params: "count=05", wantQueue: "q-5"},
		"SubRun":      {sourceDir: dagsDir, definition: params + "queue: q-$lane\n", sub: true, wantQueue: "q-slow"},
		"WorkingDir":  {sourceDir: dagsDir, definition: "working_dir: ./data\n", wantWorkingDir: filepath.Join(dagsDir, "data")},
		"MissingFile": {sourceDir: t.TempDir(), definition: params + "queue: q-$lane\n", wantErr: "schema file not found"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			heartbeats := newTestWorkerHeartbeatStore(dir)
			require.NoError(t, heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{WorkerID: "worker-1", LastHeartbeatAt: time.Now().UTC().UnixMilli()}))
			runs := newMockDAGRunStore()
			h := NewHandler(HandlerConfig{
				DAGRunRepository:     runs.repository,
				DispatchTaskStore:    newTestDispatchTaskStore(dir),
				WorkerHeartbeatStore: heartbeats,
			})
			task := &coordinatorv1.Task{
				DagRunId:   "run-1",
				Target:     "deploy",
				SourceFile: filepath.Join(tc.sourceDir, "deploy.yaml"),
				Definition: tc.definition + "steps:\n  - run: echo hello\n",
				Params:     tc.params,
			}
			if tc.sub {
				task.RootDagRunName, task.RootDagRunId = "parent", "run-0"
				task.ParentDagRunName, task.ParentDagRunId = "parent", "run-0"
			}

			_, err := h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: task})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				assert.Empty(t, runs.attempts)
				return
			}
			require.NoError(t, err)
			var attempt dagrun.Attempt
			if tc.sub {
				attempt, err = runs.repository.FindSubAttempt(t.Context(), ir.DAGRunRef{Name: "parent", ID: "run-0"}, "run-1")
			} else {
				attempt, err = runs.repository.FindAttempt(t.Context(), ir.DAGRunRef{Name: "deploy", ID: "run-1"})
			}
			require.NoError(t, err)
			dag, err := attempt.ReadDAG(t.Context())
			require.NoError(t, err)
			assert.Equal(t, tc.wantQueue, dag.Queue)
			if tc.wantWorkingDir != "" {
				assert.Equal(t, tc.wantWorkingDir, dag.WorkingDir)
			}
		})
	}
}

// The files of a named DAG are those next to the coordinator's own DAG file,
// also when the task names another source file.
func TestPrepareDispatchTaskWorkspaceUsesOwnSourceFile(t *testing.T) {
	t.Parallel()

	registerCommandExecutorCapsForCoordinatorTest()

	dagDir := t.TempDir()
	definition := "name: remote-child\nworking_dir: ./files\nsteps:\n  - run: cat input.txt\n    dependencies: input.txt\n"
	require.NoError(t, os.Mkdir(filepath.Join(dagDir, "files"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dagDir, "files", "input.txt"), []byte("own"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dagDir, "remote-child.yaml"), []byte(definition), 0o600))
	h := NewHandler(HandlerConfig{
		DAGRepository:      testutil.NewFileDAGRepository(dagDir),
		WorkspaceBundleDir: filepath.Join(t.TempDir(), "workspace-bundles"),
	})

	task := &coordinatorv1.Task{Target: "remote-child", Definition: definition, SourceFile: filepath.Join(t.TempDir(), "remote-child.yaml")}
	require.NoError(t, h.prepareDispatchTaskWorkspace(t.Context(), task))
	assert.NotEmpty(t, task.WorkspaceBundleDigest)
}

type failingDispatchTaskStore struct {
	enqueueErr     error
	outstandingErr error
}

func (s *failingDispatchTaskStore) Enqueue(context.Context, *dispatch.DispatchTask) error {
	return s.enqueueErr
}

func (s *failingDispatchTaskStore) ClaimNext(context.Context, dispatch.DispatchTaskClaim) (*dispatch.ClaimedDispatchTask, error) {
	return nil, nil
}

func (s *failingDispatchTaskStore) GetClaim(context.Context, string) (*dispatch.ClaimedDispatchTask, error) {
	return nil, dispatch.ErrDispatchTaskNotFound
}

func (s *failingDispatchTaskStore) ReleaseClaim(context.Context, string) error {
	return nil
}

func (s *failingDispatchTaskStore) DeleteClaim(context.Context, string) error {
	return nil
}

func (s *failingDispatchTaskStore) MarkClaimLeasing(context.Context, string) error {
	return nil
}

func (s *failingDispatchTaskStore) ListBundleDigests(context.Context) ([]string, error) {
	return nil, nil
}

func (s *failingDispatchTaskStore) CountOutstandingByQueue(context.Context, dispatch.NamespaceScope, string, time.Duration) (int, error) {
	return 0, nil
}

func (s *failingDispatchTaskStore) HasOutstandingAttempt(context.Context, string, time.Duration) (bool, error) {
	return false, nil
}

func (s *failingDispatchTaskStore) HasOutstandingAttemptUncached(context.Context, string) (bool, error) {
	return false, s.outstandingErr
}

func (*failingDispatchTaskStore) NamespaceTask(context.Context, string) (*dispatch.DispatchTask, error) {
	return nil, nil
}

func (*failingDispatchTaskStore) NotifyLeaseRelease() {}

func (s *failingDispatchTaskStore) ListExpiredHeld(context.Context, time.Time) ([]*dispatch.DispatchTask, error) {
	return nil, nil
}

func (s *failingDispatchTaskStore) ListStalePending(context.Context, time.Time) ([]*dispatch.DispatchTask, error) {
	return nil, nil
}

func (s *failingDispatchTaskStore) ListBoundPending(context.Context, time.Time) ([]*dispatch.DispatchTask, error) {
	return nil, nil
}

func (s *failingDispatchTaskStore) ExpirePending(context.Context, string, string, time.Time, time.Time) (bool, error) {
	return false, nil
}

func (s *failingDispatchTaskStore) DeletePending(context.Context, string) error {
	return nil
}

func TestHandler_Heartbeat(t *testing.T) {
	t.Parallel()

	t.Run("ValidHeartbeat", func(t *testing.T) {
		t.Parallel()
		h := NewHandler(HandlerConfig{})
		ctx := context.Background()

		req := &coordinatorv1.HeartbeatRequest{
			WorkerId: "worker1",
			Labels:   map[string]string{"type": "compute"},
			Stats: &coordinatorv1.WorkerStats{
				TotalPollers: 5,
				BusyPollers:  2,
				RunningTasks: []*coordinatorv1.RunningTask{
					{
						DagRunId:  "run-123",
						DagName:   "test.yaml",
						StartedAt: time.Now().Unix(),
					},
				},
			},
		}

		resp, err := h.Heartbeat(ctx, req)
		require.NoError(t, err)
		require.NotNil(t, resp)
	})

	t.Run("MissingWorkerID", func(t *testing.T) {
		t.Parallel()

		h := NewHandler(HandlerConfig{})
		ctx := context.Background()

		req := &coordinatorv1.HeartbeatRequest{
			Labels: map[string]string{"type": "compute"},
		}

		_, err := h.Heartbeat(ctx, req)
		require.Error(t, err)
		st, ok := status.FromError(err)
		require.True(t, ok)
		require.Equal(t, codes.InvalidArgument, st.Code())
	})

	t.Run("HeartbeatUpdatesWorkerInfo", func(t *testing.T) {
		t.Parallel()

		h := NewHandler(HandlerConfig{})
		ctx := context.Background()

		// Send heartbeat
		req := &coordinatorv1.HeartbeatRequest{
			WorkerId: "worker1",
			Labels:   map[string]string{"type": "compute", "region": "us-east"},
			Stats: &coordinatorv1.WorkerStats{
				TotalPollers: 10,
				BusyPollers:  3,
			},
			Version: "2.27.0",
		}

		_, err := h.Heartbeat(ctx, req)
		require.NoError(t, err)

		// Get workers should return the heartbeat data
		resp, err := h.GetWorkers(ctx, &coordinatorv1.GetWorkersRequest{})
		require.NoError(t, err)
		require.Len(t, resp.Workers, 1)

		worker := resp.Workers[0]
		require.Equal(t, "worker1", worker.WorkerId)
		require.Equal(t, map[string]string{"type": "compute", "region": "us-east"}, worker.Labels)
		require.Equal(t, int32(10), worker.TotalPollers)
		require.Equal(t, int32(3), worker.BusyPollers)
		require.Greater(t, worker.LastHeartbeatAt, int64(0))
		require.Equal(t, "2.27.0", worker.Version)
	})

	t.Run("HeartbeatStoresHostAndMachine", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		heartbeats := newTestWorkerHeartbeatStore(t.TempDir())
		h := NewHandler(HandlerConfig{WorkerHeartbeatStore: heartbeats})
		t.Cleanup(func() { h.Close(context.Background()) })

		cpu := 42.0
		_, err := h.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{
			WorkerId: "worker1",
			Host:     "gpu-1",
			Machine: &coordinatorv1.MachineSample{
				Cpus:       4,
				CpuPercent: &cpu,
				Memory:     &coordinatorv1.MachineUsage{UsedPercent: 60, UsedBytes: 6, TotalBytes: 10},
			},
			Version: "2.27.0",
		})
		require.NoError(t, err)

		record, err := heartbeats.Get(ctx, "worker1")
		require.NoError(t, err)
		assert.Equal(t, "gpu-1", record.Host)
		assert.Equal(t, "2.27.0", record.Version)
		workers, err := h.GetWorkers(ctx, &coordinatorv1.GetWorkersRequest{})
		require.NoError(t, err)
		require.Len(t, workers.Workers, 1)
		assert.Equal(t, "2.27.0", workers.Workers[0].Version)
		assert.Equal(t, &dispatch.MachineSample{
			CPUs:       4,
			CPUPercent: &cpu,
			Memory:     &dispatch.MachineUsage{UsedPercent: 60, UsedBytes: 6, TotalBytes: 10},
		}, record.Machine)
	})

	t.Run("HeartbeatRefreshesLeaseForRunningRootTask", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository, StaleLeaseThreshold: 10 * time.Second})
		ctx := context.Background()

		initialLease := time.Now().Add(-10 * time.Second).UnixMilli()
		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-123",
			AttemptID:  "attempt-1",
			AttemptKey: "root-attempt-key",
			Status:     ir.Running,
			WorkerID:   "worker1",
			LeaseAt:    initialLease,
		})

		_, err := h.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{
			WorkerId: "worker1",
			Stats: &coordinatorv1.WorkerStats{
				RunningTasks: []*coordinatorv1.RunningTask{
					{DagRunId: "run-123", DagName: "test-dag", AttemptKey: "root-attempt-key"},
				},
			},
		})
		require.NoError(t, err)

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.True(t, attempt.WasWritten())
		assert.Greater(t, status.LeaseAt, initialLease)
	})

	t.Run("HeartbeatKeepsAttemptOpenDuringRefresh", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository, StaleLeaseThreshold: 10 * time.Second})
		ctx := context.Background()

		ref := ir.NewDAGRunRef("test-dag", "run-123")
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       ref.Name,
			DAGRunID:   ref.ID,
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Running,
			WorkerID:   "worker-1",
			LeaseAt:    time.Now().Add(-time.Minute).UnixMilli(),
		})
		attempt.requireOpenForRead = true
		require.NoError(t, attempt.Open(ctx))
		h.openAttempts[ref.ID] = attempt

		held := h.runLocks.lock(ref.ID)
		done := make(chan struct{})
		go func() {
			h.refreshLeaseForRunningTask(ctx, "worker-1", &coordinatorv1.RunningTask{
				DagRunId:   ref.ID,
				DagName:    ref.Name,
				AttemptKey: "attempt-key-1",
			}, time.Now())
			close(done)
		}()
		waitForRunLockRefs(t, &h.runLocks, ref.ID, 2)

		h.closeCachedAttemptForRun(ctx, ctx, ref.ID, attempt.ID())
		h.runLocks.unlock(ref.ID, held)
		select {
		case <-done:
		case <-time.After(coordinatorTestTimeout(time.Second)):
			require.FailNow(t, "heartbeat lease refresh did not finish")
		}

		assert.True(t, attempt.WasWritten())
	})

	t.Run("HeartbeatRefreshesLeaseForRunningSubDAG", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository, StaleLeaseThreshold: 10 * time.Second})
		ctx := context.Background()

		initialLease := time.Now().Add(-10 * time.Second).UnixMilli()
		rootRef := ir.DAGRunRef{Name: "root-dag", ID: "root-123"}
		attempt := store.addSubAttempt(rootRef, "sub-456", &ir.DAGRunStatus{
			Name:       "sub-dag",
			DAGRunID:   "sub-456",
			AttemptID:  "attempt-2",
			AttemptKey: "sub-attempt-key",
			Status:     ir.Running,
			WorkerID:   "worker1",
			LeaseAt:    initialLease,
		})

		_, err := h.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{
			WorkerId: "worker1",
			Stats: &coordinatorv1.WorkerStats{
				RunningTasks: []*coordinatorv1.RunningTask{
					{
						DagRunId:       "sub-456",
						DagName:        "sub-dag",
						RootDagRunName: "root-dag",
						RootDagRunId:   "root-123",
						AttemptKey:     "sub-attempt-key",
					},
				},
			},
		})
		require.NoError(t, err)

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.True(t, attempt.WasWritten())
		assert.Greater(t, status.LeaseAt, initialLease)
	})

	t.Run("RunHeartbeatTouchesSharedLease", func(t *testing.T) {
		t.Parallel()

		leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		h := NewHandler(HandlerConfig{
			DAGRunLeaseStore: leaseStore,
			Owner:            dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
		})
		ctx := context.Background()

		initial := time.Now().Add(-10 * time.Second).UTC()
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      "attempt-key-1",
			DAGRun:          ir.NewDAGRunRef("test-dag", "run-123"),
			Root:            ir.NewDAGRunRef("test-dag", "run-123"),
			AttemptID:       "attempt-1",
			QueueName:       "test-dag",
			WorkerID:        "worker-1",
			Owner:           dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
			ClaimedAt:       initial.UnixMilli(),
			LastHeartbeatAt: initial.UnixMilli(),
		}))

		_, err := h.RunHeartbeat(ctx, &coordinatorv1.RunHeartbeatRequest{
			WorkerId:           "worker-1",
			OwnerCoordinatorId: "coord-a",
			RunningTasks: []*coordinatorv1.RunningTask{
				{AttemptKey: "attempt-key-1", DagRunId: "run-123", DagName: "test-dag"},
			},
		})
		require.NoError(t, err)

		lease, err := leaseStore.Get(ctx, "attempt-key-1")
		require.NoError(t, err)
		assert.Greater(t, lease.LastHeartbeatAt, initial.UnixMilli())
		assert.Equal(t, initial.UnixMilli(), lease.ClaimedAt)
	})

	t.Run("RunHeartbeatCoalescesFreshSharedLease", func(t *testing.T) {
		t.Parallel()

		leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		h := NewHandler(HandlerConfig{
			DAGRunLeaseStore: leaseStore,
			Owner:            dispatch.CoordinatorEndpoint{ID: "coord-a"},
		})
		ctx := context.Background()
		initial := time.Now().UTC()
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      "attempt-key-1",
			DAGRun:          ir.NewDAGRunRef("test-dag", "run-123"),
			AttemptID:       "attempt-1",
			WorkerID:        "worker-1",
			LastHeartbeatAt: initial.UnixMilli(),
		}))

		_, err := h.RunHeartbeat(ctx, &coordinatorv1.RunHeartbeatRequest{
			WorkerId:           "worker-1",
			OwnerCoordinatorId: "coord-a",
			RunningTasks: []*coordinatorv1.RunningTask{
				{AttemptKey: "attempt-key-1", DagRunId: "run-123", DagName: "test-dag"},
			},
		})
		require.NoError(t, err)

		lease, err := leaseStore.Get(ctx, "attempt-key-1")
		require.NoError(t, err)
		assert.Equal(t, initial.UnixMilli(), lease.LastHeartbeatAt)
	})

	// A corrupt lease cancels only its own task, and only once it stays
	// unreadable for the stale lease threshold.
	t.Run("RunHeartbeatIsolatesCorruptLease", func(t *testing.T) {
		t.Parallel()

		baseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		leaseStore := corruptLeaseStore{DAGRunLeaseStore: baseStore, attemptKey: "corrupt-key"}
		h := NewHandler(HandlerConfig{
			DAGRunLeaseStore:    leaseStore,
			StaleLeaseThreshold: time.Minute,
			Owner:               dispatch.CoordinatorEndpoint{ID: "coord-a"},
		})
		now := time.Now().UTC()
		h.clock = func() time.Time { return now }
		ctx := context.Background()
		initial := now.Add(-10 * time.Second)
		require.NoError(t, baseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      "valid-key",
			DAGRun:          ir.NewDAGRunRef("test-dag", "run-123"),
			AttemptID:       "attempt-1",
			WorkerID:        "worker-1",
			LastHeartbeatAt: initial.UnixMilli(),
		}))
		req := &coordinatorv1.RunHeartbeatRequest{
			WorkerId:           "worker-1",
			OwnerCoordinatorId: "coord-a",
			RunningTasks: []*coordinatorv1.RunningTask{
				{AttemptKey: "corrupt-key", DagRunId: "run-123", DagName: "test-dag"},
				{AttemptKey: "valid-key", DagRunId: "run-123", DagName: "test-dag"},
			},
		}

		resp, err := h.RunHeartbeat(ctx, req)
		require.NoError(t, err)
		assert.Empty(t, resp.CancelledRuns)

		lease, err := baseStore.Get(ctx, "valid-key")
		require.NoError(t, err)
		assert.Greater(t, lease.LastHeartbeatAt, initial.UnixMilli())

		now = now.Add(time.Minute)
		resp, err = h.RunHeartbeat(ctx, req)
		require.NoError(t, err)
		require.Len(t, resp.CancelledRuns, 1)
		assert.Equal(t, "corrupt-key", resp.CancelledRuns[0].AttemptKey)
	})

	t.Run("RunHeartbeatRepairsStaleLeaseFailureForOwnedAttempt", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		baseDir := filepath.Join(t.TempDir(), "distributed")
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		activeStore := newTestActiveDistributedRunStore(baseDir)
		h := NewHandler(HandlerConfig{
			DAGRunRepository:          store.repository,
			DAGRunLeaseStore:          leaseStore,
			ActiveDistributedRunStore: activeStore,
			Owner:                     dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
		})
		ctx := context.Background()

		ref := ir.NewDAGRunRef("test-dag", "run-123")
		reason := dispatch.DistributedLeaseExpiredReason("worker-1")
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-123",
			Root:       ref,
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Failed,
			WorkerID:   "worker-1",
			FinishedAt: "2026-04-20T00:00:01Z",
			Error:      reason,
			Nodes: []*ir.Node{
				{
					Step:       ir.Step{Name: "long-step"},
					StartedAt:  "2026-04-20T00:00:00Z",
					FinishedAt: "2026-04-20T00:00:01Z",
					Status:     ir.NodeFailed,
					Error:      reason,
				},
				{
					Step:       ir.Step{Name: "completed-step"},
					StartedAt:  "2026-04-20T00:00:00Z",
					FinishedAt: "2026-04-20T00:00:01Z",
					Status:     ir.NodeSucceeded,
				},
				{
					Step:   ir.Step{Name: "pending-step"},
					Status: ir.NodeFailed,
					Error:  reason,
				},
				{
					Step:   ir.Step{Name: "blocked-step", Depends: []string{"long-step"}},
					Status: ir.NodeAborted,
					Error:  "upstream failed",
				},
				{
					Step:   ir.Step{Name: "held-step"},
					Status: ir.NodeAborted,
					Hold:   &ir.StepHold{By: "alice"},
				},
				{
					Step:   ir.Step{Name: "failed-step"},
					Status: ir.NodeFailed,
					Error:  "exit status 1",
				},
				{
					Step:   ir.Step{Name: "aborted-step", Depends: []string{"failed-step"}},
					Status: ir.NodeAborted,
					Error:  "upstream failed",
				},
			},
		})

		initial := time.Now().Add(-time.Second).UTC()
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      "attempt-key-1",
			DAGRun:          ref,
			Root:            ref,
			AttemptID:       "attempt-1",
			QueueName:       "test-dag",
			WorkerID:        "worker-1",
			Owner:           dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
			ClaimedAt:       initial.UnixMilli(),
			LastHeartbeatAt: initial.UnixMilli(),
		}))

		resp, err := h.RunHeartbeat(ctx, &coordinatorv1.RunHeartbeatRequest{
			WorkerId:           "worker-1",
			OwnerCoordinatorId: "coord-a",
			RunningTasks: []*coordinatorv1.RunningTask{
				{AttemptKey: "attempt-key-1", DagRunId: "run-123", DagName: "test-dag"},
			},
		})
		require.NoError(t, err)
		require.Empty(t, resp.CancelledRuns)

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Running, status.Status)
		assert.Empty(t, status.Error)
		assert.Empty(t, status.FinishedAt)
		require.Len(t, status.Nodes, 7)
		assert.Equal(t, ir.NodeRunning, status.Nodes[0].Status)
		assert.Equal(t, "2026-04-20T00:00:00Z", status.Nodes[0].StartedAt)
		assert.Empty(t, status.Nodes[0].FinishedAt)
		assert.Empty(t, status.Nodes[0].Error)
		assert.Equal(t, ir.NodeSucceeded, status.Nodes[1].Status)
		assert.Equal(t, ir.NodeNotStarted, status.Nodes[2].Status)
		assert.Equal(t, "-", status.Nodes[2].StartedAt)
		assert.Equal(t, "-", status.Nodes[2].FinishedAt)
		assert.Empty(t, status.Nodes[2].Error)
		assert.Equal(t, ir.NodeNotStarted, status.Nodes[3].Status)
		assert.Empty(t, status.Nodes[3].Error)
		assert.Equal(t, ir.NodeOnHold, status.Nodes[4].Status)
		assert.Equal(t, ir.NodeFailed, status.Nodes[5].Status)
		assert.Equal(t, ir.NodeAborted, status.Nodes[6].Status, "the run itself aborted it")

		record, err := activeStore.Get(ctx, "attempt-key-1")
		require.NoError(t, err)
		assert.Equal(t, "attempt-1", record.AttemptID)
		assert.Equal(t, "worker-1", record.WorkerID)
		assert.Equal(t, ir.Running, record.Status)
	})

	// The default namespace holds a failed run of the same ID, as after a
	// migration, so only a repair in the lease's namespace revives the run the
	// worker still runs.
	t.Run("RunHeartbeatRepairsStaleLeaseFailureInNamespace", func(t *testing.T) {
		t.Parallel()

		defaults, weatherRuns := newMockDAGRunStore(), newMockDAGRunStore()
		weather := dispatch.NamespaceScope{ID: "weather-id"}
		leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		h := NewHandler(HandlerConfig{
			DAGRunRepository:    defaults.repository,
			DAGRunLeaseStore:    leaseStore,
			StaleLeaseThreshold: time.Minute,
			Namespaces:          stubNamespaces{scope: weather, stores: &NamespaceStores{DAGRunRepository: weatherRuns.repository}},
			Owner:               dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
		})
		ctx := context.Background()

		ref := ir.NewDAGRunRef("test-dag", "run-123")
		reason := dispatch.DistributedLeaseExpiredReason("worker-1")
		failed := func(runs *mockDAGRunStore) *mockAttempt {
			return runs.addAttempt(ref, &ir.DAGRunStatus{
				Name:       "test-dag",
				DAGRunID:   "run-123",
				Root:       ref,
				AttemptID:  "attempt-1",
				AttemptKey: "attempt-key-1",
				Status:     ir.Failed,
				WorkerID:   "worker-1",
				FinishedAt: "2026-04-20T00:00:01Z",
				Error:      reason,
			})
		}
		defaultAttempt, weatherAttempt := failed(defaults), failed(weatherRuns)

		fresh := time.Now().Add(-time.Second).UTC()
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      "attempt-key-1",
			DAGRun:          ref,
			Root:            ref,
			AttemptID:       "attempt-1",
			QueueName:       "test-dag",
			WorkerID:        "worker-1",
			Owner:           dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
			ClaimedAt:       fresh.UnixMilli(),
			LastHeartbeatAt: fresh.UnixMilli(),
			Namespace:       weather,
		}))

		resp, err := h.RunHeartbeat(ctx, &coordinatorv1.RunHeartbeatRequest{
			WorkerId:           "worker-1",
			OwnerCoordinatorId: "coord-a",
			RunningTasks: []*coordinatorv1.RunningTask{{
				AttemptKey: "attempt-key-1", DagRunId: "run-123", DagName: "test-dag",
				Namespace: convert.NamespaceScopeToProto(weather),
			}},
		})
		require.NoError(t, err)
		require.Empty(t, resp.CancelledRuns)

		status, err := weatherAttempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Running, status.Status)
		assert.Empty(t, status.Error)
		status, err = defaultAttempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Failed, status.Status)
		assert.Equal(t, reason, status.Error)
	})

	// The zombie detector fails a run whose lease expired, then deletes the
	// lease. A heartbeat from the stalled worker can land in between.
	t.Run("RunHeartbeatKeepsFailureOfExpiredLease", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		h := NewHandler(HandlerConfig{
			DAGRunRepository:    store.repository,
			DAGRunLeaseStore:    leaseStore,
			StaleLeaseThreshold: time.Minute,
			Owner:               dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
		})
		ctx := context.Background()

		ref := ir.NewDAGRunRef("test-dag", "run-123")
		reason := dispatch.DistributedLeaseExpiredReason("worker-1")
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-123",
			Root:       ref,
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Failed,
			WorkerID:   "worker-1",
			FinishedAt: "2026-04-20T00:00:01Z",
			Error:      reason,
		})

		expired := time.Now().Add(-2 * time.Minute).UTC()
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      "attempt-key-1",
			DAGRun:          ref,
			Root:            ref,
			AttemptID:       "attempt-1",
			QueueName:       "test-dag",
			WorkerID:        "worker-1",
			Owner:           dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
			ClaimedAt:       expired.UnixMilli(),
			LastHeartbeatAt: expired.UnixMilli(),
		}))

		// A repeated heartbeat, and a task listed twice, must not see the
		// expired lease as fresh.
		task := &coordinatorv1.RunningTask{AttemptKey: "attempt-key-1", DagRunId: "run-123", DagName: "test-dag"}
		for range 2 {
			resp, err := h.RunHeartbeat(ctx, &coordinatorv1.RunHeartbeatRequest{
				WorkerId:           "worker-1",
				OwnerCoordinatorId: "coord-a",
				RunningTasks:       []*coordinatorv1.RunningTask{task, task},
			})
			require.NoError(t, err)
			require.Len(t, resp.CancelledRuns, 1)
			assert.Equal(t, "attempt-key-1", resp.CancelledRuns[0].AttemptKey)
		}

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Failed, status.Status)
		assert.Equal(t, reason, status.Error)
	})

	// Two heartbeats land while the zombie detector fails a run: the first
	// after the detector reads the expired lease, the second before it
	// deletes the lease. Neither may leave the run running without a lease.
	t.Run("RunHeartbeatDuringStaleCleanup", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		baseDir := filepath.Join(t.TempDir(), "distributed")
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		ctx := context.Background()

		var h *Handler
		var heartbeats sync.WaitGroup
		var cancelled atomic.Int32
		// startHeartbeat sends a run heartbeat and waits until it finishes or
		// queues behind the run lock that the detector holds.
		startHeartbeat := func() {
			before := runLockWaiters(h, "run-123")
			done := make(chan struct{})
			heartbeats.Go(func() {
				defer close(done)
				resp, err := h.RunHeartbeat(ctx, &coordinatorv1.RunHeartbeatRequest{
					WorkerId:           "worker-1",
					OwnerCoordinatorId: "coord-a",
					RunningTasks: []*coordinatorv1.RunningTask{
						{AttemptKey: "attempt-key-1", DagRunId: "run-123", DagName: "test-dag"},
					},
				})
				if err == nil && len(resp.CancelledRuns) > 0 {
					cancelled.Add(1)
				}
			})
			require.Eventually(t, func() bool {
				select {
				case <-done:
					return true
				default:
					return runLockWaiters(h, "run-123") > before
				}
			}, coordinatorTestTimeout(5*time.Second), time.Millisecond)
		}
		var afterLeaseRead, beforeLeaseDelete sync.Once
		h = NewHandler(HandlerConfig{
			DAGRunRepository: store.repository,
			DAGRunLeaseStore: hookedLeaseStore{
				DAGRunLeaseStore: leaseStore,
				onDelete:         func() { beforeLeaseDelete.Do(startHeartbeat) },
			},
			WorkerHeartbeatStore: hookedHeartbeatStore{
				WorkerHeartbeatStore: newTestWorkerHeartbeatStore(baseDir),
				onGet:                func() { afterLeaseRead.Do(startHeartbeat) },
			},
			StaleLeaseThreshold: time.Minute,
			Owner:               dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
		})

		ref := ir.NewDAGRunRef("test-dag", "run-123")
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-123",
			Root:       ref,
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Running,
			WorkerID:   "worker-1",
		})
		expired := time.Now().Add(-2 * time.Minute).UTC()
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      "attempt-key-1",
			DAGRun:          ref,
			Root:            ref,
			AttemptID:       "attempt-1",
			QueueName:       "test-dag",
			WorkerID:        "worker-1",
			Owner:           dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
			ClaimedAt:       expired.UnixMilli(),
			LastHeartbeatAt: expired.UnixMilli(),
		}))

		h.reconcileLeases(ctx, time.Now().UTC())
		heartbeats.Wait()

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Failed, status.Status)
		assert.Equal(t, int32(2), cancelled.Load())
		_, err = leaseStore.Get(ctx, "attempt-key-1")
		assert.ErrorIs(t, err, dispatch.ErrDAGRunLeaseNotFound)
	})

	t.Run("RunHeartbeatStaleRepairSurvivesCallerCancellation", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		h := NewHandler(HandlerConfig{
			DAGRunRepository: store.repository,
			DAGRunLeaseStore: leaseStore,
			Owner:            dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
		})
		ctx := context.Background()

		ref := ir.NewDAGRunRef("test-dag", "run-123")
		reason := dispatch.DistributedLeaseExpiredReason("worker-1")
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-123",
			Root:       ref,
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Failed,
			WorkerID:   "worker-1",
			FinishedAt: "2026-04-20T00:00:01Z",
			Error:      reason,
		})

		observedAt := time.Now().UTC()
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      "attempt-key-1",
			DAGRun:          ref,
			Root:            ref,
			AttemptID:       "attempt-1",
			QueueName:       "test-dag",
			WorkerID:        "worker-1",
			Owner:           dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
			ClaimedAt:       observedAt.UnixMilli(),
			LastHeartbeatAt: observedAt.UnixMilli(),
		}))

		cancelledCtx, cancel := context.WithCancel(ctx)
		cancel()
		h.repairStaleLeaseFailureFromRunHeartbeat(cancelledCtx, "worker-1", &coordinatorv1.RunningTask{
			AttemptKey: "attempt-key-1",
			DagRunId:   "run-123",
			DagName:    "test-dag",
		}, observedAt)

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Running, status.Status)
		assert.Empty(t, status.Error)
		assert.Empty(t, status.FinishedAt)
	})

	t.Run("RunHeartbeatSkipsStaleRepairCASForActiveAttempt", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		h := NewHandler(HandlerConfig{
			DAGRunRepository: store.repository,
			DAGRunLeaseStore: leaseStore,
			Owner:            dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
		})
		ctx := context.Background()

		ref := ir.NewDAGRunRef("test-dag", "run-123")
		store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-123",
			Root:       ref,
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Running,
			WorkerID:   "worker-1",
		})

		initial := time.Now().Add(-time.Second).UTC()
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      "attempt-key-1",
			DAGRun:          ref,
			Root:            ref,
			AttemptID:       "attempt-1",
			QueueName:       "test-dag",
			WorkerID:        "worker-1",
			Owner:           dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
			ClaimedAt:       initial.UnixMilli(),
			LastHeartbeatAt: initial.UnixMilli(),
		}))

		resp, err := h.RunHeartbeat(ctx, &coordinatorv1.RunHeartbeatRequest{
			WorkerId:           "worker-1",
			OwnerCoordinatorId: "coord-a",
			RunningTasks: []*coordinatorv1.RunningTask{
				{AttemptKey: "attempt-key-1", DagRunId: "run-123", DagName: "test-dag"},
			},
		})
		require.NoError(t, err)
		require.Empty(t, resp.CancelledRuns)
		assert.Equal(t, 0, store.CompareAndSwapCallCount())
	})

	t.Run("RunHeartbeatDoesNotRepairUnrelatedFailure", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		h := NewHandler(HandlerConfig{
			DAGRunRepository: store.repository,
			DAGRunLeaseStore: leaseStore,
			Owner:            dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
		})
		ctx := context.Background()

		ref := ir.NewDAGRunRef("test-dag", "run-123")
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-123",
			Root:       ref,
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Failed,
			WorkerID:   "worker-1",
			Error:      "exit status 1",
			Nodes: []*ir.Node{
				{Status: ir.NodeFailed, Error: "exit status 1"},
			},
		})

		initial := time.Now().Add(-time.Second).UTC()
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      "attempt-key-1",
			DAGRun:          ref,
			Root:            ref,
			AttemptID:       "attempt-1",
			QueueName:       "test-dag",
			WorkerID:        "worker-1",
			Owner:           dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
			ClaimedAt:       initial.UnixMilli(),
			LastHeartbeatAt: initial.UnixMilli(),
		}))

		resp, err := h.RunHeartbeat(ctx, &coordinatorv1.RunHeartbeatRequest{
			WorkerId:           "worker-1",
			OwnerCoordinatorId: "coord-a",
			RunningTasks: []*coordinatorv1.RunningTask{
				{AttemptKey: "attempt-key-1", DagRunId: "run-123", DagName: "test-dag"},
			},
		})
		require.NoError(t, err)
		require.Len(t, resp.CancelledRuns, 1)
		assert.Equal(t, "attempt-key-1", resp.CancelledRuns[0].AttemptKey)

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Failed, status.Status)
		assert.Equal(t, "exit status 1", status.Error)
		assert.Equal(t, ir.NodeFailed, status.Nodes[0].Status)
		assert.Equal(t, "exit status 1", status.Nodes[0].Error)
		assert.False(t, attempt.WasWritten())
	})

	// A brief storage stall can report a lease as missing. The task is
	// cancelled only once its lease stays missing for the stale lease
	// threshold, counted from the latest stall.
	t.Run("RunHeartbeatCancelsTaskWhenLeaseStaysMissing", func(t *testing.T) {
		t.Parallel()

		leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		h := NewHandler(HandlerConfig{
			DAGRunLeaseStore:    leaseStore,
			StaleLeaseThreshold: time.Minute,
			Owner:               dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
		})
		now := time.Now().UTC()
		h.clock = func() time.Time { return now }
		ctx := context.Background()
		req := &coordinatorv1.RunHeartbeatRequest{
			WorkerId:           "worker-1",
			OwnerCoordinatorId: "coord-a",
			RunningTasks: []*coordinatorv1.RunningTask{
				{AttemptKey: "attempt-key-1", DagRunId: "run-123", DagName: "test-dag"},
			},
		}
		heartbeat := func() []*coordinatorv1.CancelledRun {
			t.Helper()
			resp, err := h.RunHeartbeat(ctx, req)
			require.NoError(t, err)
			return resp.CancelledRuns
		}

		assert.Empty(t, heartbeat())

		now = now.Add(30 * time.Second)
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      "attempt-key-1",
			DAGRun:          ir.NewDAGRunRef("test-dag", "run-123"),
			AttemptID:       "attempt-1",
			WorkerID:        "worker-1",
			LastHeartbeatAt: now.UnixMilli(),
		}))
		assert.Empty(t, heartbeat())

		now = now.Add(20 * time.Second)
		require.NoError(t, leaseStore.Delete(ctx, "attempt-key-1"))
		assert.Empty(t, heartbeat())

		now = now.Add(time.Minute - time.Millisecond)
		assert.Empty(t, heartbeat())

		now = now.Add(time.Millisecond)
		cancelled := heartbeat()
		require.Len(t, cancelled, 1)
		assert.Equal(t, "attempt-key-1", cancelled[0].AttemptKey)
	})

	t.Run("RunHeartbeatAcceptsAttemptFromDifferentCoordinatorEndpoint", func(t *testing.T) {
		t.Parallel()

		leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		initialHeartbeat := time.Now().UTC().Add(-time.Minute)
		require.NoError(t, leaseStore.Upsert(t.Context(), dispatch.DAGRunLease{
			AttemptKey:      "attempt-key-1",
			DAGRun:          ir.NewDAGRunRef("test-dag", "run-123"),
			Root:            ir.NewDAGRunRef("test-dag", "run-123"),
			AttemptID:       "attempt-1",
			WorkerID:        "worker-1",
			Owner:           dispatch.CoordinatorEndpoint{ID: "coord-b", Host: "coordinator-b", Port: 50055},
			LastHeartbeatAt: initialHeartbeat.UnixMilli(),
		}))
		h := NewHandler(HandlerConfig{
			DAGRunLeaseStore: leaseStore,
			Owner:            dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "coordinator-a", Port: 50055},
		})
		ctx := context.Background()

		resp, err := h.RunHeartbeat(ctx, &coordinatorv1.RunHeartbeatRequest{
			WorkerId:           "worker-1",
			OwnerCoordinatorId: "coord-b",
			RunningTasks: []*coordinatorv1.RunningTask{{
				AttemptKey: "attempt-key-1",
				DagRunId:   "run-123",
				DagName:    "test-dag",
			}},
		})
		require.NoError(t, err)
		require.NotNil(t, resp)
		assert.Empty(t, resp.CancelledRuns)

		lease, err := leaseStore.Get(t.Context(), "attempt-key-1")
		require.NoError(t, err)
		assert.Greater(t, lease.LastHeartbeatAt, initialHeartbeat.UnixMilli())
		assert.Equal(t, "coord-b", lease.Owner.ID)
	})

	t.Run("HeartbeatSkipsLeaseRefreshOnAttemptKeyMismatch", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository, StaleLeaseThreshold: 10 * time.Second})
		ctx := context.Background()

		initialLease := time.Now().Add(-10 * time.Second).UnixMilli()
		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-123",
			AttemptID:  "attempt-1",
			AttemptKey: "current-attempt-key",
			Status:     ir.Running,
			WorkerID:   "worker1",
			LeaseAt:    initialLease,
		})

		_, err := h.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{
			WorkerId: "worker1",
			Stats: &coordinatorv1.WorkerStats{
				RunningTasks: []*coordinatorv1.RunningTask{
					{DagRunId: "run-123", DagName: "test-dag", AttemptKey: "stale-attempt-key"},
				},
			},
		})
		require.NoError(t, err)

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, initialLease, status.LeaseAt)
		assert.False(t, attempt.WasWritten())
	})

	t.Run("HeartbeatSkipsLeaseRefreshOnWorkerMismatch", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository, StaleLeaseThreshold: 10 * time.Second})
		ctx := context.Background()

		initialLease := time.Now().Add(-10 * time.Second).UnixMilli()
		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:      "test-dag",
			DAGRunID:  "run-123",
			AttemptID: "attempt-1",
			Status:    ir.Running,
			WorkerID:  "worker-a",
			LeaseAt:   initialLease,
		})

		_, err := h.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{
			WorkerId: "worker-b",
			Stats: &coordinatorv1.WorkerStats{
				RunningTasks: []*coordinatorv1.RunningTask{
					{DagRunId: "run-123", DagName: "test-dag"},
				},
			},
		})
		require.NoError(t, err)

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, initialLease, status.LeaseAt)
		assert.False(t, attempt.WasWritten())
	})

	t.Run("StaleHeartbeatCleanup", func(t *testing.T) {
		t.Parallel()

		h := NewHandler(HandlerConfig{})
		ctx := context.Background()

		// Manually add a stale heartbeat
		h.mu.Lock()
		h.heartbeats["old-worker"] = &heartbeatInfo{
			workerID:        "old-worker",
			labels:          map[string]string{"type": "old"},
			lastHeartbeatAt: time.Now().Add(-40 * time.Second), // 40 seconds old
		}
		h.mu.Unlock()

		// Send a new heartbeat from different worker
		req := &coordinatorv1.HeartbeatRequest{
			WorkerId: "new-worker",
			Labels:   map[string]string{"type": "new"},
			Stats: &coordinatorv1.WorkerStats{
				TotalPollers: 5,
			},
		}

		_, err := h.Heartbeat(ctx, req)
		require.NoError(t, err)

		// Trigger zombie detection (this is now done periodically, not on heartbeat)
		h.detectAndCleanupZombies(ctx)

		// Old worker should be cleaned up
		resp, err := h.GetWorkers(ctx, &coordinatorv1.GetWorkersRequest{})
		require.NoError(t, err)
		require.Len(t, resp.Workers, 1)
		require.Equal(t, "new-worker", resp.Workers[0].WorkerId)
	})
}

func TestHandler_GetWorkers(t *testing.T) {
	t.Parallel()

	t.Run("NoWorkers", func(t *testing.T) {
		t.Parallel()
		h := NewHandler(HandlerConfig{})
		ctx := context.Background()

		resp, err := h.GetWorkers(ctx, &coordinatorv1.GetWorkersRequest{})
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Empty(t, resp.Workers)
	})

	t.Run("WorkersFromHeartbeats", func(t *testing.T) {
		t.Parallel()

		h := NewHandler(HandlerConfig{})
		ctx := context.Background()

		// Send heartbeats from multiple workers
		workers := []struct {
			id           string
			totalPollers int32
			busyPollers  int32
			labels       map[string]string
		}{
			{"worker1", 5, 2, map[string]string{"type": "compute"}},
			{"worker2", 10, 7, map[string]string{"type": "storage"}},
			{"worker3", 3, 0, map[string]string{"type": "network"}},
		}

		for _, w := range workers {
			_, err := h.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{
				WorkerId: w.id,
				Labels:   w.labels,
				Stats: &coordinatorv1.WorkerStats{
					TotalPollers: w.totalPollers,
					BusyPollers:  w.busyPollers,
				},
			})
			require.NoError(t, err)
		}

		// Get workers
		resp, err := h.GetWorkers(ctx, &coordinatorv1.GetWorkersRequest{})
		require.NoError(t, err)
		require.Len(t, resp.Workers, 3)

		// Verify worker data
		workerMap := make(map[string]*coordinatorv1.WorkerInfo)
		for _, w := range resp.Workers {
			workerMap[w.WorkerId] = w
		}

		for _, expected := range workers {
			actual, ok := workerMap[expected.id]
			require.True(t, ok, "Worker %s not found", expected.id)
			require.Equal(t, expected.labels, actual.Labels)
			require.Equal(t, expected.totalPollers, actual.TotalPollers)
			require.Equal(t, expected.busyPollers, actual.BusyPollers)
			require.Greater(t, actual.LastHeartbeatAt, int64(0))
		}
	})

	t.Run("RunningTasksInHeartbeat", func(t *testing.T) {
		t.Parallel()

		h := NewHandler(HandlerConfig{})
		ctx := context.Background()

		// Send heartbeat with running tasks
		runningTasks := []*coordinatorv1.RunningTask{
			{
				DagRunId:  "run-123",
				DagName:   "etl-pipeline.yaml",
				StartedAt: time.Now().Add(-5 * time.Minute).Unix(),
			},
			{
				DagRunId:  "run-124",
				DagName:   "backup-job.yaml",
				StartedAt: time.Now().Add(-1 * time.Minute).Unix(),
			},
		}

		_, err := h.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{
			WorkerId: "worker1",
			Labels:   map[string]string{"type": "compute"},
			Stats: &coordinatorv1.WorkerStats{
				TotalPollers: 5,
				BusyPollers:  2,
				RunningTasks: runningTasks,
			},
		})
		require.NoError(t, err)

		// Get workers and verify running tasks
		resp, err := h.GetWorkers(ctx, &coordinatorv1.GetWorkersRequest{})
		require.NoError(t, err)
		require.Len(t, resp.Workers, 1)

		worker := resp.Workers[0]
		require.Equal(t, int32(2), worker.BusyPollers)
		require.Len(t, worker.RunningTasks, 2)

		// Verify task details
		for i, task := range worker.RunningTasks {
			require.Equal(t, runningTasks[i].DagRunId, task.DagRunId)
			require.Equal(t, runningTasks[i].DagName, task.DagName)
			require.Equal(t, runningTasks[i].StartedAt, task.StartedAt)
		}
	})

}

func TestHandler_ZombieDetection(t *testing.T) {
	t.Parallel()

	t.Run("MarkRunFailedUpdatesStatus", func(t *testing.T) {
		t.Parallel()
		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		// Create a running DAG run
		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		initialStatus := &ir.DAGRunStatus{
			Name:     "test-dag",
			DAGRunID: "run-123",
			Status:   ir.Running,
			Nodes: []*ir.Node{
				{Status: ir.NodeRunning},
				{Status: ir.NodeSucceeded},
			},
		}
		attempt := store.addAttempt(ref, initialStatus)
		require.NoError(t, attempt.Open(ctx))
		h.openAttempts[ref.ID] = attempt

		// Mark the run as failed
		h.markRunFailed(ctx, "test-dag", "run-123", "worker crashed")

		// Verify the status was updated
		require.True(t, attempt.WasOpened())
		require.True(t, attempt.WasWritten())
		require.True(t, attempt.WasClosed())
		_, cached := h.openAttempts[ref.ID]
		assert.False(t, cached)

		// Check the status
		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.Failed, status.Status)
		require.Equal(t, "worker crashed", status.Error)
		require.NotEmpty(t, status.FinishedAt)

		// Check that running node was marked as failed
		require.Equal(t, ir.NodeFailed, status.Nodes[0].Status)
		require.Equal(t, "worker crashed", status.Nodes[0].Error)
		// Succeeded node should remain unchanged
		require.Equal(t, ir.NodeSucceeded, status.Nodes[1].Status)
	})

	t.Run("MarkRunFailedSkipsCompletedRuns", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		// Create an already completed DAG run
		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		initialStatus := &ir.DAGRunStatus{
			Name:     "test-dag",
			DAGRunID: "run-123",
			Status:   ir.Succeeded,
		}
		attempt := store.addAttempt(ref, initialStatus)

		// Try to mark the run as failed
		h.markRunFailed(ctx, "test-dag", "run-123", "worker crashed")

		// Verify no writes occurred (status should remain Succeeded)
		require.False(t, attempt.WasWritten())
		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, status.Status)
	})

	t.Run("MarkWorkerTasksFailedWithNoStore", func(t *testing.T) {
		t.Parallel()

		h := NewHandler(HandlerConfig{})
		ctx := context.Background()

		info := &heartbeatInfo{
			workerID: "worker1",
			stats: &coordinatorv1.WorkerStats{
				RunningTasks: []*coordinatorv1.RunningTask{
					{DagRunId: "run-123", DagName: "test-dag"},
				},
			},
		}

		// Should not panic, just skip
		h.markWorkerTasksFailed(ctx, info)
	})

	t.Run("MarkWorkerTasksFailedWithNoStats", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		info := &heartbeatInfo{
			workerID: "worker1",
			stats:    nil, // No stats
		}

		// Should not panic, just skip
		h.markWorkerTasksFailed(ctx, info)
	})

	t.Run("StaleHeartbeatMarksTasksAsFailed", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		// Create a running DAG run
		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		initialStatus := &ir.DAGRunStatus{
			Name:     "test-dag",
			DAGRunID: "run-123",
			Status:   ir.Running,
		}
		attempt := store.addAttempt(ref, initialStatus)

		// Add a stale heartbeat with running tasks
		h.mu.Lock()
		h.heartbeats["stale-worker"] = &heartbeatInfo{
			workerID:        "stale-worker",
			lastHeartbeatAt: time.Now().Add(-40 * time.Second), // 40 seconds old
			stats: &coordinatorv1.WorkerStats{
				RunningTasks: []*coordinatorv1.RunningTask{
					{DagRunId: "run-123", DagName: "test-dag"},
				},
			},
		}
		h.mu.Unlock()

		// Trigger zombie detection (this is now done periodically, not on heartbeat)
		h.detectAndCleanupZombies(ctx)

		// Verify the stale worker's task was marked as failed
		require.True(t, attempt.WasWritten())
		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.Failed, status.Status)
		require.Contains(t, status.Error, "stale-worker")
		require.Contains(t, status.Error, "unresponsive")
	})

	t.Run("DetectAndCleanupZombies", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		// Create two running DAG runs
		ref1 := ir.DAGRunRef{Name: "dag1", ID: "run-1"}
		status1 := &ir.DAGRunStatus{
			Name:     "dag1",
			DAGRunID: "run-1",
			Status:   ir.Running,
		}
		attempt1 := store.addAttempt(ref1, status1)

		ref2 := ir.DAGRunRef{Name: "dag2", ID: "run-2"}
		status2 := &ir.DAGRunStatus{
			Name:     "dag2",
			DAGRunID: "run-2",
			Status:   ir.Running,
		}
		attempt2 := store.addAttempt(ref2, status2)

		// Add a stale heartbeat with both running tasks
		h.mu.Lock()
		h.heartbeats["crashed-worker"] = &heartbeatInfo{
			workerID:        "crashed-worker",
			lastHeartbeatAt: time.Now().Add(-40 * time.Second),
			stats: &coordinatorv1.WorkerStats{
				RunningTasks: []*coordinatorv1.RunningTask{
					{DagRunId: "run-1", DagName: "dag1"},
					{DagRunId: "run-2", DagName: "dag2"},
				},
			},
		}
		h.mu.Unlock()

		// Run zombie detection
		h.detectAndCleanupZombies(ctx)

		// Verify both tasks were marked as failed
		require.True(t, attempt1.WasWritten())
		require.True(t, attempt2.WasWritten())

		s1, _ := attempt1.ReadStatus(ctx)
		s2, _ := attempt2.ReadStatus(ctx)
		require.Equal(t, ir.Failed, s1.Status)
		require.Equal(t, ir.Failed, s2.Status)

		// Verify the stale worker was removed
		h.mu.Lock()
		_, exists := h.heartbeats["crashed-worker"]
		h.mu.Unlock()
		require.False(t, exists)
	})

	t.Run("StartZombieDetectorRunsPeriodically", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})

		// Create a running DAG run
		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		status := &ir.DAGRunStatus{
			Name:     "test-dag",
			DAGRunID: "run-123",
			Status:   ir.Running,
		}
		attempt := store.addAttempt(ref, status)

		// Add a stale heartbeat
		h.mu.Lock()
		h.heartbeats["zombie-worker"] = &heartbeatInfo{
			workerID:        "zombie-worker",
			lastHeartbeatAt: time.Now().Add(-40 * time.Second),
			stats: &coordinatorv1.WorkerStats{
				RunningTasks: []*coordinatorv1.RunningTask{
					{DagRunId: "run-123", DagName: "test-dag"},
				},
			},
		}
		h.mu.Unlock()

		// Start zombie detector with short interval for testing
		ctx := t.Context()

		h.StartZombieDetector(ctx, 50*time.Millisecond)

		// Wait for detector to mark task as failed
		require.Eventually(t, func() bool {
			return attempt.WasWritten()
		}, time.Second, 10*time.Millisecond)

		// Verify the task was marked as failed
		s, _ := attempt.ReadStatus(ctx)
		require.Equal(t, ir.Failed, s.Status)
	})

	t.Run("StartZombieDetectorDefersSharedLeaseCleanup", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		threshold := coordinatorTestTimeout(300 * time.Millisecond)
		h := NewHandler(HandlerConfig{
			DAGRunRepository:    store.repository,
			DAGRunLeaseStore:    leaseStore,
			StaleLeaseThreshold: threshold,
			Owner: dispatch.CoordinatorEndpoint{
				ID: "coord-b", Host: "127.0.0.1", Port: 4321,
			},
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer func() {
			cancel()
			h.WaitZombieDetector()
		}()

		ref := ir.NewDAGRunRef("test-dag", "run-123")
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       ref.Name,
			DAGRunID:   ref.ID,
			Root:       ref,
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Running,
			WorkerID:   "worker-1",
		})
		staleAt := time.Now().Add(-threshold - time.Second).UTC()
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey: "attempt-key-1",
			DAGRun:     ref,
			Root:       ref,
			AttemptID:  "attempt-1",
			QueueName:  ref.Name,
			WorkerID:   "worker-1",
			Owner: dispatch.CoordinatorEndpoint{
				ID: "coord-a", Host: "127.0.0.1", Port: 1234,
			},
			ClaimedAt:       staleAt.UnixMilli(),
			LastHeartbeatAt: staleAt.UnixMilli(),
		}))

		h.StartZombieDetector(ctx, threshold/10)
		deadline := time.Now().Add(threshold / 2)
		for time.Now().Before(deadline) {
			require.False(t, attempt.WasWritten(), "stale shared lease was cleaned up before the threshold elapsed")
			lease, err := leaseStore.Get(ctx, "attempt-key-1")
			require.NoError(t, err)
			require.Equal(t, staleAt.UnixMilli(), lease.LastHeartbeatAt)
			time.Sleep(threshold / 20)
		}
	})

	t.Run("DetectStaleLeasesOnlyFailsRunningDistributedRuns", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{
			DAGRunRepository:        store.repository,
			StaleLeaseThreshold:     time.Second,
			StaleHeartbeatThreshold: time.Second,
		})
		ctx := context.Background()

		staleLease := time.Now().Add(-5 * time.Second).UnixMilli()
		runningAttempt := store.addAttempt(ir.DAGRunRef{Name: "running-dag", ID: "run-1"}, &ir.DAGRunStatus{
			Name:     "running-dag",
			DAGRunID: "run-1",
			Status:   ir.Running,
			WorkerID: "worker1",
			LeaseAt:  staleLease,
		})
		waitingAttempt := store.addAttempt(ir.DAGRunRef{Name: "waiting-dag", ID: "run-2"}, &ir.DAGRunStatus{
			Name:     "waiting-dag",
			DAGRunID: "run-2",
			Status:   ir.Waiting,
			WorkerID: "worker1",
			LeaseAt:  staleLease,
		})
		queuedAttempt := store.addAttempt(ir.DAGRunRef{Name: "queued-dag", ID: "run-3"}, &ir.DAGRunStatus{
			Name:     "queued-dag",
			DAGRunID: "run-3",
			Status:   ir.Queued,
			WorkerID: "worker1",
			LeaseAt:  staleLease,
		})

		h.detectStaleLeases(ctx)

		runningStatus, err := runningAttempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Failed, runningStatus.Status)

		waitingStatus, err := waitingAttempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Waiting, waitingStatus.Status)

		queuedStatus, err := queuedAttempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Queued, queuedStatus.Status)
	})

	t.Run("DetectStaleSharedLeaseFailsLatestMatchingAttemptAndDeletesLease", func(t *testing.T) {
		t.Parallel()

		testCases := []struct {
			name       string
			status     ir.Status
			nodeStatus ir.NodeStatus
			workerID   string
		}{
			{name: "Running", status: ir.Running, nodeStatus: ir.NodeRunning, workerID: "worker-1"},
			{name: "NotStarted", status: ir.NotStarted, nodeStatus: ir.NodeNotStarted, workerID: "worker-1"},
			{name: "NotStartedWithoutPersistedWorkerID", status: ir.NotStarted, nodeStatus: ir.NodeNotStarted},
			{name: "Queued", status: ir.Queued, nodeStatus: ir.NodeNotStarted, workerID: "worker-1"},
			{name: "QueuedWithoutPersistedWorkerID", status: ir.Queued, nodeStatus: ir.NodeNotStarted},
		}

		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				store := newMockDAGRunStore()
				leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
				h := NewHandler(HandlerConfig{
					DAGRunRepository:    store.repository,
					DAGRunLeaseStore:    leaseStore,
					StaleLeaseThreshold: time.Second,
				})
				ctx := context.Background()

				ref := ir.DAGRunRef{Name: "lease-dag", ID: "run-lease"}
				attempt := store.addAttempt(ref, &ir.DAGRunStatus{
					Name:       "lease-dag",
					DAGRunID:   "run-lease",
					AttemptID:  "attempt-1",
					AttemptKey: "lease-key-1",
					Status:     tc.status,
					WorkerID:   tc.workerID,
					Nodes: []*ir.Node{
						{Status: tc.nodeStatus},
					},
				})

				staleAt := time.Now().Add(-10 * time.Second).UTC()
				require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
					AttemptKey:      "lease-key-1",
					DAGRun:          ref,
					Root:            ref,
					AttemptID:       "attempt-1",
					QueueName:       "lease-dag",
					WorkerID:        "worker-1",
					LastHeartbeatAt: staleAt.UnixMilli(),
					ClaimedAt:       staleAt.UnixMilli(),
				}))

				h.detectStaleLeases(ctx)

				status, err := attempt.ReadStatus(ctx)
				require.NoError(t, err)
				assert.Equal(t, ir.Failed, status.Status)
				assert.Equal(t, dispatch.DistributedLeaseExpiredReason("worker-1"), status.Error)
				assert.Equal(t, ir.NodeFailed, status.Nodes[0].Status)
				assert.Equal(t, dispatch.DistributedLeaseExpiredReason("worker-1"), status.Nodes[0].Error)

				_, err = leaseStore.Get(ctx, "lease-key-1")
				assert.ErrorIs(t, err, dispatch.ErrDAGRunLeaseNotFound)
			})
		}
	})

	t.Run("DetectStaleLeasesFailsLeasedRunWithoutStatusScan", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		store := newMockDAGRunStore()
		baseDir := filepath.Join(t.TempDir(), "distributed")
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		activeStore := newTestActiveDistributedRunStore(baseDir)
		h := NewHandler(HandlerConfig{
			DAGRunRepository:          store.repository,
			DAGRunLeaseStore:          leaseStore,
			ActiveDistributedRunStore: activeStore,
			StaleLeaseThreshold:       time.Second,
		})

		ref := ir.DAGRunRef{Name: "lease-dag", ID: "run-lease"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "lease-dag",
			DAGRunID:   "run-lease",
			AttemptID:  "attempt-1",
			AttemptKey: "lease-key-1",
			Status:     ir.Running,
			WorkerID:   "worker-1",
			Nodes: []*ir.Node{
				{Status: ir.NodeRunning},
			},
		})

		staleAt := time.Now().Add(-10 * time.Second).UTC()
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      "lease-key-1",
			DAGRun:          ref,
			Root:            ref,
			AttemptID:       "attempt-1",
			QueueName:       "lease-dag",
			WorkerID:        "worker-1",
			LastHeartbeatAt: staleAt.UnixMilli(),
			ClaimedAt:       staleAt.UnixMilli(),
		}))

		h.detectStaleLeases(ctx)

		assert.Zero(t, store.ListStatusesCallCount())

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Failed, status.Status)
		assert.Equal(t, dispatch.DistributedLeaseExpiredReason("worker-1"), status.Error)
		assert.Equal(t, ir.NodeFailed, status.Nodes[0].Status)

		_, err = leaseStore.Get(ctx, "lease-key-1")
		assert.ErrorIs(t, err, dispatch.ErrDAGRunLeaseNotFound)
	})

	t.Run("DetectStaleLeasesClosesCachedAttemptBeforeFailure", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		store := newMockDAGRunStore()
		baseDir := filepath.Join(t.TempDir(), "distributed")
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		activeStore := newTestActiveDistributedRunStore(baseDir)
		h := NewHandler(HandlerConfig{
			DAGRunRepository:          store.repository,
			DAGRunLeaseStore:          leaseStore,
			ActiveDistributedRunStore: activeStore,
			StaleLeaseThreshold:       time.Second,
		})

		ref := ir.DAGRunRef{Name: "lease-dag", ID: "run-lease"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "lease-dag",
			DAGRunID:   "run-lease",
			AttemptID:  "attempt-1",
			AttemptKey: "lease-key-1",
			Status:     ir.Running,
			WorkerID:   "worker-1",
			Nodes: []*ir.Node{
				{Status: ir.NodeRunning},
			},
		})
		h.openAttempts[ref.ID] = attempt

		staleAt := time.Now().Add(-10 * time.Second).UTC()
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      "lease-key-1",
			DAGRun:          ref,
			Root:            ref,
			AttemptID:       "attempt-1",
			QueueName:       "lease-dag",
			WorkerID:        "worker-1",
			LastHeartbeatAt: staleAt.UnixMilli(),
			ClaimedAt:       staleAt.UnixMilli(),
		}))

		h.detectStaleLeases(ctx)

		require.True(t, attempt.WasClosed())
		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Failed, status.Status)

		h.attemptsMu.RLock()
		_, cached := h.openAttempts[ref.ID]
		h.attemptsMu.RUnlock()
		assert.False(t, cached)
	})

	t.Run("DetectStaleLeasesWaitsForInFlightStatusReport", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		store := newMockDAGRunStore()
		baseDir := filepath.Join(t.TempDir(), "distributed")
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		heartbeatStore := newTestWorkerHeartbeatStore(baseDir)
		h := NewHandler(HandlerConfig{
			DAGRunRepository:        store.repository,
			DAGRunLeaseStore:        leaseStore,
			WorkerHeartbeatStore:    heartbeatStore,
			StaleHeartbeatThreshold: time.Minute,
			StaleLeaseThreshold:     time.Second,
			Owner:                   dispatch.CoordinatorEndpoint{ID: "coord-a"},
		})

		ref := ir.DAGRunRef{Name: "lease-dag", ID: "run-lease"}
		writeStarted := make(chan struct{})
		releaseWrite := make(chan struct{})
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "lease-dag",
			DAGRunID:   "run-lease",
			AttemptID:  "attempt-1",
			AttemptKey: "lease-key-1",
			Status:     ir.Running,
			WorkerID:   "worker-1",
			Nodes: []*ir.Node{
				{Status: ir.NodeRunning},
			},
		})
		attempt.writeStarted = writeStarted
		attempt.releaseWrite = releaseWrite

		staleAt := time.Now().Add(-10 * time.Second).UTC()
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      "lease-key-1",
			DAGRun:          ref,
			Root:            ref,
			AttemptID:       "attempt-1",
			QueueName:       "lease-dag",
			WorkerID:        "worker-1",
			LastHeartbeatAt: staleAt.UnixMilli(),
			ClaimedAt:       staleAt.UnixMilli(),
		}))
		require.NoError(t, heartbeatStore.Upsert(ctx, dispatch.WorkerHeartbeatRecord{
			WorkerID:        "worker-1",
			LastHeartbeatAt: staleAt.UnixMilli(),
		}))

		protoStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:       ref.Name,
			DAGRunID:   ref.ID,
			AttemptID:  "attempt-1",
			AttemptKey: "lease-key-1",
			ProcGroup:  "lease-dag",
			Status:     ir.Running,
			WorkerID:   "worker-1",
		})
		require.NoError(t, convErr)

		reportDone := make(chan error, 1)
		go func() {
			resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
				Status:             protoStatus,
				WorkerId:           "worker-1",
				OwnerCoordinatorId: "coord-a",
			})
			if err != nil {
				reportDone <- err
				return
			}
			if resp == nil || !resp.Accepted {
				reportDone <- errors.New("status report was not accepted")
				return
			}
			reportDone <- nil
		}()

		statusReportTimeout := coordinatorTestTimeout(time.Second)
		select {
		case <-writeStarted:
		case <-time.After(statusReportTimeout):
			require.FailNow(t, "timed out waiting for status report to reach write")
		}

		detectDone := make(chan struct{})
		go func() {
			defer close(detectDone)
			h.detectStaleLeases(ctx)
		}()

		select {
		case <-detectDone:
			require.FailNow(t, "stale-lease repair completed while status report held the run mutex")
		case <-time.After(50 * time.Millisecond):
		}

		close(releaseWrite)
		select {
		case err := <-reportDone:
			require.NoError(t, err)
		case <-time.After(statusReportTimeout):
			require.FailNow(t, "timed out waiting for status report")
		}
		select {
		case <-detectDone:
		case <-time.After(statusReportTimeout):
			require.FailNow(t, "timed out waiting for stale-lease repair")
		}

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Running, status.Status)
		lease, err := leaseStore.Get(ctx, "lease-key-1")
		require.NoError(t, err)
		assert.Greater(t, lease.LastHeartbeatAt, staleAt.UnixMilli())
	})

	t.Run("DetectStaleLeasesFailsSubDAGLeasedRunWhenFreshWorkerHeartbeatDropsAttempt", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		store := newMockDAGRunStore()
		baseDir := filepath.Join(t.TempDir(), "distributed")
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		heartbeatStore := newTestWorkerHeartbeatStore(baseDir)
		h := NewHandler(HandlerConfig{
			DAGRunRepository:        store.repository,
			DAGRunLeaseStore:        leaseStore,
			WorkerHeartbeatStore:    heartbeatStore,
			StaleHeartbeatThreshold: time.Minute,
			StaleLeaseThreshold:     time.Second,
		})

		root := ir.NewDAGRunRef("root-dag", "root-run")
		subRun := ir.NewDAGRunRef("sub-dag", "sub-run")
		attemptKey := "sub-attempt-key"
		attemptID := "sub-attempt-id"
		attempt := store.addSubAttempt(root, subRun.ID, &ir.DAGRunStatus{
			Name:       subRun.Name,
			DAGRunID:   subRun.ID,
			Root:       root,
			AttemptID:  attemptID,
			AttemptKey: attemptKey,
			Status:     ir.Running,
			WorkerID:   "worker-1",
			Nodes: []*ir.Node{
				{Status: ir.NodeRunning},
			},
		})

		staleAt := time.Now().Add(-10 * time.Second).UTC()
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      attemptKey,
			DAGRun:          subRun,
			Root:            root,
			AttemptID:       attemptID,
			QueueName:       subRun.Name,
			WorkerID:        "worker-1",
			LastHeartbeatAt: staleAt.UnixMilli(),
			ClaimedAt:       staleAt.UnixMilli(),
		}))
		require.NoError(t, heartbeatStore.Upsert(ctx, dispatch.WorkerHeartbeatRecord{
			WorkerID:        "worker-1",
			LastHeartbeatAt: time.Now().UTC().UnixMilli(),
			Stats: &dispatch.WorkerStats{
				RunningTasks: []*dispatch.RunningTask{},
			},
		}))

		h.detectStaleLeases(ctx)

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.Failed, status.Status)
		require.Equal(t, dispatch.DistributedLeaseExpiredReason("worker-1"), status.Error)
		require.Equal(t, ir.NodeFailed, status.Nodes[0].Status)
		require.Equal(t, dispatch.DistributedLeaseExpiredReason("worker-1"), status.Nodes[0].Error)

		_, err = leaseStore.Get(ctx, attemptKey)
		assert.ErrorIs(t, err, dispatch.ErrDAGRunLeaseNotFound)
	})

	t.Run("DetectStaleLeasesKeepsLeasedRunWhenFreshWorkerHeartbeatStillReportsAttempt", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		store := newMockDAGRunStore()
		baseDir := filepath.Join(t.TempDir(), "distributed")
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		heartbeatStore := newTestWorkerHeartbeatStore(baseDir)
		h := NewHandler(HandlerConfig{
			DAGRunRepository:        store.repository,
			WorkerHeartbeatStore:    heartbeatStore,
			DAGRunLeaseStore:        leaseStore,
			StaleHeartbeatThreshold: time.Minute,
			StaleLeaseThreshold:     time.Second,
		})

		ref := ir.DAGRunRef{Name: "lease-dag", ID: "run-lease"}
		attemptKey := "lease-key-1"
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "lease-dag",
			DAGRunID:   "run-lease",
			AttemptID:  "attempt-1",
			AttemptKey: attemptKey,
			Status:     ir.Running,
			WorkerID:   "worker-1",
			Nodes: []*ir.Node{
				{Status: ir.NodeRunning},
			},
		})

		staleAt := time.Now().Add(-10 * time.Second).UTC()
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      attemptKey,
			DAGRun:          ref,
			Root:            ref,
			AttemptID:       "attempt-1",
			QueueName:       "lease-dag",
			WorkerID:        "worker-1",
			LastHeartbeatAt: staleAt.UnixMilli(),
			ClaimedAt:       staleAt.UnixMilli(),
		}))
		require.NoError(t, heartbeatStore.Upsert(ctx, dispatch.WorkerHeartbeatRecord{
			WorkerID:        "worker-1",
			LastHeartbeatAt: time.Now().UTC().UnixMilli(),
			Stats: &dispatch.WorkerStats{
				RunningTasks: []*dispatch.RunningTask{
					{
						DAGRunID:       "run-lease",
						DAGName:        "lease-dag",
						RootDAGRunID:   "run-lease",
						RootDAGRunName: "lease-dag",
						AttemptKey:     attemptKey,
					},
				},
			},
		}))

		h.detectStaleLeases(ctx)

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Running, status.Status)
		assert.Equal(t, ir.NodeRunning, status.Nodes[0].Status)

		lease, err := leaseStore.Get(ctx, attemptKey)
		require.NoError(t, err)
		assert.Equal(t, attemptKey, lease.AttemptKey)
		assert.Equal(t, "worker-1", lease.WorkerID)
		assert.Greater(t, lease.LastHeartbeatAt, staleAt.UnixMilli())
	})

	t.Run("DetectStaleLeasesRestoresMissingLeaseWhenFreshWorkerHeartbeatStillReportsOrphanedRun", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		store := newMockDAGRunStore()
		baseDir := filepath.Join(t.TempDir(), "distributed")
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		heartbeatStore := newTestWorkerHeartbeatStore(baseDir)
		h := NewHandler(HandlerConfig{
			DAGRunRepository:        store.repository,
			WorkerHeartbeatStore:    heartbeatStore,
			DAGRunLeaseStore:        leaseStore,
			StaleHeartbeatThreshold: time.Minute,
			StaleLeaseThreshold:     time.Second,
		})

		ref := ir.DAGRunRef{Name: "lease-dag", ID: "run-lease"}
		attemptKey := "lease-key-1"
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "lease-dag",
			DAGRunID:   "run-lease",
			AttemptID:  "attempt-1",
			AttemptKey: attemptKey,
			Status:     ir.Running,
			WorkerID:   "worker-1",
			Nodes: []*ir.Node{
				{Status: ir.NodeRunning},
			},
		})

		require.NoError(t, heartbeatStore.Upsert(ctx, dispatch.WorkerHeartbeatRecord{
			WorkerID:        "worker-1",
			LastHeartbeatAt: time.Now().UTC().UnixMilli(),
			Stats: &dispatch.WorkerStats{
				RunningTasks: []*dispatch.RunningTask{
					{
						DAGRunID:       "run-lease",
						DAGName:        "lease-dag",
						RootDAGRunID:   "run-lease",
						RootDAGRunName: "lease-dag",
						AttemptKey:     attemptKey,
					},
				},
			},
		}))

		h.detectStaleLeases(ctx)

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Running, status.Status)
		assert.Equal(t, ir.NodeRunning, status.Nodes[0].Status)

		lease, err := leaseStore.Get(ctx, attemptKey)
		require.NoError(t, err)
		assert.Equal(t, attemptKey, lease.AttemptKey)
		assert.Equal(t, "worker-1", lease.WorkerID)
	})

	t.Run("DetectStaleLeasesFailsLeasedRunWhenFreshWorkerHeartbeatDropsAttempt", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		store := newMockDAGRunStore()
		baseDir := filepath.Join(t.TempDir(), "distributed")
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		heartbeatStore := newTestWorkerHeartbeatStore(baseDir)
		h := NewHandler(HandlerConfig{
			DAGRunRepository:        store.repository,
			WorkerHeartbeatStore:    heartbeatStore,
			DAGRunLeaseStore:        leaseStore,
			StaleHeartbeatThreshold: time.Minute,
			StaleLeaseThreshold:     time.Second,
		})

		ref := ir.DAGRunRef{Name: "lease-dag", ID: "run-lease"}
		attemptKey := "lease-key-1"
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "lease-dag",
			DAGRunID:   "run-lease",
			AttemptID:  "attempt-1",
			AttemptKey: attemptKey,
			Status:     ir.Running,
			WorkerID:   "worker-1",
			Nodes: []*ir.Node{
				{Status: ir.NodeRunning},
			},
		})

		staleAt := time.Now().Add(-10 * time.Second).UTC()
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      attemptKey,
			DAGRun:          ref,
			Root:            ref,
			AttemptID:       "attempt-1",
			QueueName:       "lease-dag",
			WorkerID:        "worker-1",
			LastHeartbeatAt: staleAt.UnixMilli(),
			ClaimedAt:       staleAt.UnixMilli(),
		}))
		require.NoError(t, heartbeatStore.Upsert(ctx, dispatch.WorkerHeartbeatRecord{
			WorkerID:        "worker-1",
			LastHeartbeatAt: time.Now().UTC().UnixMilli(),
			Stats: &dispatch.WorkerStats{
				RunningTasks: []*dispatch.RunningTask{},
			},
		}))

		h.detectStaleLeases(ctx)

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Failed, status.Status)
		assert.Equal(t, dispatch.DistributedLeaseExpiredReason("worker-1"), status.Error)
		assert.Equal(t, ir.NodeFailed, status.Nodes[0].Status)

		_, err = leaseStore.Get(ctx, attemptKey)
		assert.ErrorIs(t, err, dispatch.ErrDAGRunLeaseNotFound)
	})

	t.Run("DetectStaleLeasesFailsOrphanedDistributedStatusWithoutLease", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		h := NewHandler(HandlerConfig{
			DAGRunRepository:    store.repository,
			DAGRunLeaseStore:    leaseStore,
			StaleLeaseThreshold: time.Second,
		})
		ctx := context.Background()

		ref := ir.DAGRunRef{Name: "lease-dag", ID: "run-lease"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "lease-dag",
			DAGRunID:   "run-lease",
			AttemptID:  "attempt-1",
			AttemptKey: "lease-key-1",
			Status:     ir.Running,
			WorkerID:   "worker-1",
			Nodes: []*ir.Node{
				{Status: ir.NodeRunning},
			},
		})

		h.detectStaleLeases(ctx)

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Failed, status.Status)
		assert.Equal(t, dispatch.DistributedLeaseExpiredReason("worker-1"), status.Error)
		assert.Equal(t, ir.NodeFailed, status.Nodes[0].Status)
	})

	t.Run("DetectStaleLeasesRestoresMissingLeaseFromActiveIndexWhenFreshWorkerHeartbeatStillReportsAttempt", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		store := newMockDAGRunStore()
		baseDir := filepath.Join(t.TempDir(), "distributed")
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		heartbeatStore := newTestWorkerHeartbeatStore(baseDir)
		activeStore := newTestActiveDistributedRunStore(baseDir)
		h := NewHandler(HandlerConfig{
			DAGRunRepository:          store.repository,
			WorkerHeartbeatStore:      heartbeatStore,
			DAGRunLeaseStore:          leaseStore,
			ActiveDistributedRunStore: activeStore,
			StaleHeartbeatThreshold:   time.Minute,
			StaleLeaseThreshold:       time.Second,
		})

		ref := ir.DAGRunRef{Name: "lease-dag", ID: "run-lease"}
		attemptKey := "lease-key-1"
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "lease-dag",
			DAGRunID:   "run-lease",
			AttemptID:  "attempt-1",
			AttemptKey: attemptKey,
			Status:     ir.Running,
			WorkerID:   "worker-1",
			Nodes: []*ir.Node{
				{Status: ir.NodeRunning},
			},
		})
		staleAt := time.Now().Add(-10 * time.Second).UTC()
		require.NoError(t, activeStore.Upsert(ctx, dispatch.ActiveDistributedRun{
			AttemptKey: attemptKey,
			DAGRun:     ref,
			Root:       ref,
			AttemptID:  "attempt-1",
			WorkerID:   "worker-1",
			Status:     ir.Running,
			UpdatedAt:  staleAt.UnixMilli(),
		}))
		require.NoError(t, heartbeatStore.Upsert(ctx, dispatch.WorkerHeartbeatRecord{
			WorkerID:        "worker-1",
			LastHeartbeatAt: time.Now().UTC().UnixMilli(),
			Stats: &dispatch.WorkerStats{
				RunningTasks: []*dispatch.RunningTask{
					{
						DAGRunID:       "run-lease",
						DAGName:        "lease-dag",
						RootDAGRunID:   "run-lease",
						RootDAGRunName: "lease-dag",
						AttemptKey:     attemptKey,
					},
				},
			},
		}))

		h.detectStaleLeases(ctx)

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Running, status.Status)
		assert.Equal(t, ir.NodeRunning, status.Nodes[0].Status)

		lease, err := leaseStore.Get(ctx, attemptKey)
		require.NoError(t, err)
		assert.Equal(t, attemptKey, lease.AttemptKey)
		assert.Equal(t, "worker-1", lease.WorkerID)

		record, err := activeStore.Get(ctx, attemptKey)
		require.NoError(t, err)
		assert.Equal(t, attemptKey, record.AttemptKey)
		assert.Equal(t, "worker-1", record.WorkerID)
	})

	t.Run("DetectStaleLeasesRebuildsActiveIndexFromLeasesWithoutStatusScan", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		store := newMockDAGRunStore()
		baseDir := filepath.Join(t.TempDir(), "distributed")
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		activeStore := newTestActiveDistributedRunStore(baseDir)
		h := NewHandler(HandlerConfig{
			DAGRunRepository:          store.repository,
			DAGRunLeaseStore:          leaseStore,
			ActiveDistributedRunStore: activeStore,
			StaleLeaseThreshold:       time.Minute,
		})

		ref := ir.DAGRunRef{Name: "lease-dag", ID: "run-lease"}
		attemptKey := "lease-key-1"
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "lease-dag",
			DAGRunID:   "run-lease",
			AttemptID:  "attempt-1",
			AttemptKey: attemptKey,
			Status:     ir.Running,
			WorkerID:   "worker-1",
			Nodes: []*ir.Node{
				{Status: ir.NodeRunning},
			},
		})
		freshAt := time.Now().UTC()
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      attemptKey,
			DAGRun:          ref,
			Root:            ref,
			AttemptID:       "attempt-1",
			QueueName:       "lease-dag",
			WorkerID:        "worker-1",
			LastHeartbeatAt: freshAt.UnixMilli(),
			ClaimedAt:       freshAt.UnixMilli(),
		}))

		h.detectStaleLeases(ctx)

		assert.Zero(t, store.ListStatusesCallCount())

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Running, status.Status)

		record, err := activeStore.Get(ctx, attemptKey)
		require.NoError(t, err)
		assert.Equal(t, ref, record.DAGRun)
		assert.Equal(t, "attempt-1", record.AttemptID)
		assert.Equal(t, "worker-1", record.WorkerID)
	})

	t.Run("DetectIndexedDistributedStatusesFailsActiveEntryWhenLeaseMissing", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		store := newMockDAGRunStore()
		baseDir := filepath.Join(t.TempDir(), "distributed")
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		activeStore := newTestActiveDistributedRunStore(baseDir)
		h := NewHandler(HandlerConfig{
			DAGRunRepository:          store.repository,
			DAGRunLeaseStore:          leaseStore,
			ActiveDistributedRunStore: activeStore,
			StaleLeaseThreshold:       time.Second,
		})

		ref := ir.DAGRunRef{Name: "lease-dag", ID: "run-lease"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "lease-dag",
			DAGRunID:   "run-lease",
			AttemptID:  "attempt-1",
			AttemptKey: "lease-key-1",
			Status:     ir.Running,
			WorkerID:   "worker-1",
			Nodes: []*ir.Node{
				{Status: ir.NodeRunning},
			},
		})
		require.NoError(t, activeStore.Upsert(ctx, dispatch.ActiveDistributedRun{
			AttemptKey: "lease-key-1",
			DAGRun:     ref,
			Root:       ref,
			AttemptID:  "attempt-1",
			WorkerID:   "worker-1",
			Status:     ir.Running,
		}))

		h.detectStaleLeases(ctx)

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Failed, status.Status)
		assert.Equal(t, dispatch.DistributedLeaseExpiredReason("worker-1"), status.Error)

		records, err := activeStore.ListAll(ctx)
		require.NoError(t, err)
		assert.Empty(t, records)
	})

	t.Run("DetectStaleLeasesDoesNotScanStatusesWhenActiveIndexMissesRun", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		store := newMockDAGRunStore()
		baseDir := filepath.Join(t.TempDir(), "distributed")
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		activeStore := newTestActiveDistributedRunStore(baseDir)
		h := NewHandler(HandlerConfig{
			DAGRunRepository:          store.repository,
			DAGRunLeaseStore:          leaseStore,
			ActiveDistributedRunStore: activeStore,
			StaleLeaseThreshold:       time.Second,
		})

		ref := ir.DAGRunRef{Name: "lease-dag", ID: "run-missing-index"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "lease-dag",
			DAGRunID:   "run-missing-index",
			AttemptID:  "attempt-1",
			AttemptKey: "lease-key-missing-index",
			Status:     ir.Running,
			WorkerID:   "worker-1",
			Nodes: []*ir.Node{
				{Status: ir.NodeRunning},
			},
		})

		h.detectStaleLeases(ctx)

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Running, status.Status)
		assert.Zero(t, store.ListStatusesCallCount())

		records, err := activeStore.ListAll(ctx)
		require.NoError(t, err)
		assert.Empty(t, records)
	})

	// A status that stays corrupted for the stale lease threshold drops the
	// lease and the active-run record on the next stale-run pass, also when
	// passes run less often than the coordinator keeps unreported attempts.
	t.Run("DetectStaleLeasesDeletesTrackingForCorruptedStatus", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		store := newMockDAGRunStore()
		baseDir := filepath.Join(t.TempDir(), "distributed")
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		activeStore := newTestActiveDistributedRunStore(baseDir)
		h := NewHandler(HandlerConfig{
			DAGRunRepository:          store.repository,
			DAGRunLeaseStore:          leaseStore,
			ActiveDistributedRunStore: activeStore,
			StaleLeaseThreshold:       time.Second,
		})
		now := time.Now().UTC()
		h.clock = func() time.Time { return now }
		const interval = 15 * time.Minute
		stopped, stop := context.WithCancel(ctx)
		stop()
		h.StartZombieDetector(stopped, interval)
		h.WaitZombieDetector()

		ref := ir.DAGRunRef{Name: "lease-dag", ID: "run-corrupted"}
		attemptKey := "lease-key-corrupted"
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "lease-dag",
			DAGRunID:   "run-corrupted",
			AttemptID:  "attempt-1",
			AttemptKey: attemptKey,
			Status:     ir.Running,
			WorkerID:   "worker-1",
		})
		attempt.readStatusError = dagrun.ErrCorruptedStatusData

		staleAt := time.Now().Add(-10 * time.Second).UTC()
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      attemptKey,
			DAGRun:          ref,
			Root:            ref,
			AttemptID:       "attempt-1",
			QueueName:       "lease-dag",
			WorkerID:        "worker-1",
			LastHeartbeatAt: staleAt.UnixMilli(),
			ClaimedAt:       staleAt.UnixMilli(),
		}))
		require.NoError(t, activeStore.Upsert(ctx, dispatch.ActiveDistributedRun{
			AttemptKey: attemptKey,
			DAGRun:     ref,
			Root:       ref,
			AttemptID:  "attempt-1",
			WorkerID:   "worker-1",
			Status:     ir.Running,
		}))

		h.detectStaleLeases(ctx)
		_, err := leaseStore.Get(ctx, attemptKey)
		require.NoError(t, err)

		now = now.Add(interval)
		h.detectStaleLeases(ctx)

		assert.Zero(t, store.ListStatusesCallCount())
		_, err = leaseStore.Get(ctx, attemptKey)
		assert.ErrorIs(t, err, dispatch.ErrDAGRunLeaseNotFound)
		_, err = activeStore.Get(ctx, attemptKey)
		assert.ErrorIs(t, err, dispatch.ErrActiveRunNotFound)
	})

	// A deleted lease never comes back for a running attempt, so one read
	// that misses the run during a storage stall must not delete it. Once
	// storage recovers, heartbeats keep the run going past the threshold.
	t.Run("DetectStaleLeasesKeepsLeaseThroughMissedRead", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		store := newMockDAGRunStore()
		baseDir := filepath.Join(t.TempDir(), "distributed")
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		activeStore := newTestActiveDistributedRunStore(baseDir)
		h := NewHandler(HandlerConfig{
			DAGRunRepository:          store.repository,
			DAGRunLeaseStore:          leaseStore,
			ActiveDistributedRunStore: activeStore,
			StaleLeaseThreshold:       time.Minute,
		})
		now := time.Now().UTC()
		h.clock = func() time.Time { return now }

		ref := ir.DAGRunRef{Name: "lease-dag", ID: "run-1"}
		attemptKey := "lease-key-1"
		store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "lease-dag",
			DAGRunID:   "run-1",
			Root:       ref,
			AttemptID:  "attempt-1",
			AttemptKey: attemptKey,
			Status:     ir.Running,
			WorkerID:   "worker-1",
		})
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      attemptKey,
			DAGRun:          ref,
			Root:            ref,
			AttemptID:       "attempt-1",
			QueueName:       "lease-dag",
			WorkerID:        "worker-1",
			LastHeartbeatAt: now.UnixMilli(),
			ClaimedAt:       now.UnixMilli(),
		}))
		require.NoError(t, activeStore.Upsert(ctx, dispatch.ActiveDistributedRun{
			AttemptKey: attemptKey,
			DAGRun:     ref,
			Root:       ref,
			AttemptID:  "attempt-1",
			WorkerID:   "worker-1",
			Status:     ir.Running,
		}))

		store.findAttemptErr = dagrun.ErrDAGRunIDNotFound
		h.detectStaleLeases(ctx)
		store.findAttemptErr = nil

		_, err := leaseStore.Get(ctx, attemptKey)
		require.NoError(t, err)
		_, err = activeStore.Get(ctx, attemptKey)
		require.NoError(t, err)

		now = now.Add(time.Minute)
		resp, err := h.RunHeartbeat(ctx, &coordinatorv1.RunHeartbeatRequest{
			WorkerId: "worker-1",
			RunningTasks: []*coordinatorv1.RunningTask{
				{AttemptKey: attemptKey, DagRunId: "run-1", DagName: "lease-dag"},
			},
		})
		require.NoError(t, err)
		assert.Empty(t, resp.CancelledRuns)
	})
}

// A run on a worker records its outputs where a local run does, from the
// nodes of its final status, before that status is written. A status that is
// not final records none, and a node reported as null is passed over.
func TestReportStatusRecordsRunOutputs(t *testing.T) {
	t.Parallel()

	store := newMockDAGRunStore()
	h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
	ref := ir.DAGRunRef{Name: "etl", ID: "run-1"}
	attempt := store.addAttempt(ref, &ir.DAGRunStatus{
		Name: ref.Name, DAGRunID: ref.ID, AttemptID: "attempt-1", Status: ir.Running,
	})
	report := func(status ir.Status) {
		t.Helper()
		result, published := "hello", `{"count":2}`
		protoStatus, err := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name: ref.Name, DAGRunID: ref.ID, AttemptID: "attempt-1", Status: status,
			FinishedAt: "2026-12-12T09:00:00Z", ParamsList: []string{"day=mon"},
			Nodes: []*ir.Node{
				{Step: ir.Step{Name: "fetch", Output: "RESULT"}, Status: ir.NodeSucceeded, OutputValue: &result},
				{Step: ir.Step{Name: "count"}, Status: ir.NodeSucceeded, OutputsValue: &published},
				nil,
			},
		})
		require.NoError(t, err)
		resp, err := h.ReportStatus(t.Context(), &coordinatorv1.ReportStatusRequest{Status: protoStatus})
		require.NoError(t, err)
		require.True(t, resp.Accepted, resp.Error)
	}

	report(ir.Running)
	outputs, err := attempt.ReadOutputs(t.Context())
	require.NoError(t, err)
	assert.Nil(t, outputs)

	report(ir.Succeeded)
	outputs, err = attempt.ReadOutputs(t.Context())
	require.NoError(t, err)
	require.NotNil(t, outputs)
	assert.Equal(t, map[string]string{"result": "hello", "count": "2"}, outputs.Outputs)
	assert.Equal(t, ir.OutputsMetadata{
		DAGName: "etl", DAGRunID: "run-1", AttemptID: "attempt-1", Status: "succeeded",
		CompletedAt: "2026-12-12T09:00:00Z", Params: `["day=mon"]`,
	}, outputs.Metadata)
	assert.Equal(t, ir.Running, attempt.statusAtOutputs, "outputs come before the final status")
}

// The outputs of a run on a worker hold the results that its DAG declares. A
// worker that predates them reports no declaration, so the one recorded at
// dispatch counts.
func TestReportStatusRecordsResults(t *testing.T) {
	t.Parallel()

	declared := map[string]ir.DAGOutput{"total": {Step: "count", Output: "orders"}}
	for name, reported := range map[string]map[string]ir.DAGOutput{"Reported": declared, "OlderWorker": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			store := newMockDAGRunStore()
			h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
			ref := ir.DAGRunRef{Name: "etl", ID: "run-1"}
			attempt := store.addAttempt(ref, &ir.DAGRunStatus{
				Name: ref.Name, DAGRunID: ref.ID, AttemptID: "attempt-1", Status: ir.Running, DAGOutputs: declared,
			})
			published := `{"orders":"12"}`
			protoStatus, err := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
				Name: ref.Name, DAGRunID: ref.ID, AttemptID: "attempt-1", Status: ir.Succeeded, DAGOutputs: reported,
				Nodes: []*ir.Node{{
					Step:             ir.Step{ID: "count", Outputs: []ir.StepOutputDeclaration{{Name: "orders"}}},
					Status:           ir.NodeSucceeded,
					StepOutputsValue: &published,
				}},
			})
			require.NoError(t, err)
			resp, err := h.ReportStatus(t.Context(), &coordinatorv1.ReportStatusRequest{Status: protoStatus})
			require.NoError(t, err)
			require.True(t, resp.Accepted, resp.Error)

			outputs, err := attempt.ReadOutputs(t.Context())
			require.NoError(t, err)
			require.NotNil(t, outputs)
			assert.Equal(t, map[string]string{"total": "12"}, outputs.Outputs)
			saved, err := attempt.ReadStatus(t.Context())
			require.NoError(t, err)
			assert.Equal(t, declared, saved.DAGOutputs)
		})
	}
}

func TestHandler_ReportStatus(t *testing.T) {
	t.Parallel()

	t.Run("ReleasesAdmissionBeforeLease", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		dir := t.TempDir()
		tasks, leases, _ := newTestDispatchAdmissionTaskStore(dir)
		scheduler, _, _ := newTestDispatchAdmissionTaskStore(dir)
		runs := newMockDAGRunStore()
		ref := ir.NewDAGRunRef("test-dag", "running")
		running := ir.DAGRunStatus{
			Name: ref.Name, DAGRunID: ref.ID, AttemptID: "a", AttemptKey: "running-key",
			WorkerID: "worker-1", ProcGroup: "queue", Status: ir.Running,
		}
		runs.addAttempt(ref, &running)
		slot, err := tasks.ReserveAdmission(ctx, dispatch.DispatchAdmissionRequest{
			QueueName: "queue", MaxConcurrency: 1, DAGRun: ref,
			AttemptID: running.AttemptID, AttemptKey: running.AttemptKey,
		})
		require.NoError(t, err)
		require.True(t, slot.Reserved)
		require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey: running.AttemptKey, AttemptID: running.AttemptID, DAGRun: ref,
			Root: ref, WorkerID: running.WorkerID, QueueName: "queue",
		}))

		// A separate scheduler can try to reserve the slot the instant the file disappears.
		var next *dispatch.DispatchAdmissionDecision
		h := NewHandler(HandlerConfig{
			DAGRunRepository:  runs.repository,
			DispatchTaskStore: tasks,
			DAGRunLeaseStore: hookedLeaseStore{DAGRunLeaseStore: leases, afterDelete: func() {
				var reserveErr error
				next, reserveErr = scheduler.ReserveAdmission(ctx, dispatch.DispatchAdmissionRequest{
					QueueName: "queue", MaxConcurrency: 1, DAGRun: ir.NewDAGRunRef(ref.Name, "waiting"),
					AttemptID: "b", AttemptKey: "waiting-key",
				})
				require.NoError(t, reserveErr)
			}},
		})
		finished := running
		finished.Status = ir.Succeeded
		report, err := convert.DAGRunStatusToProto(&finished)
		require.NoError(t, err)
		resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
			WorkerId: running.WorkerID, Status: report,
		})
		require.NoError(t, err)
		require.True(t, resp.Accepted)
		require.NotNil(t, next)
		require.True(t, next.Reserved, "lease removal woke a full queue: %s", next.Reason)
	})

	t.Run("ValidStatusReport", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		// Create an attempt for the DAG run
		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		store.addAttempt(ref, &ir.DAGRunStatus{
			Name:     "test-dag",
			DAGRunID: "run-123",
			Status:   ir.Running,
		})

		// Report status
		protoStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:     "test-dag",
			DAGRunID: "run-123",
			Status:   ir.Running,
		})
		require.NoError(t, convErr)

		req := &coordinatorv1.ReportStatusRequest{
			Status: protoStatus,
		}

		resp, err := h.ReportStatus(ctx, req)
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.True(t, resp.Accepted)
	})

	t.Run("CoordinatorStampsLeaseAtOnReportStatus", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:     "test-dag",
			DAGRunID: "run-123",
			Status:   ir.Running,
		})

		protoStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:     "test-dag",
			DAGRunID: "run-123",
			Status:   ir.Running,
			LeaseAt:  1,
		})
		require.NoError(t, convErr)

		_, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{Status: protoStatus})
		require.NoError(t, err)

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Greater(t, status.LeaseAt, int64(1))
		assert.WithinDuration(t, time.Now(), time.UnixMilli(status.LeaseAt), 2*time.Second)
	})

	t.Run("PreservesPersistedLabels", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:      ref.Name,
			DAGRunID:  ref.ID,
			AttemptID: "attempt-1",
			Status:    ir.Running,
			Labels:    []string{"workspace=ops"},
		})

		protoStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:      ref.Name,
			DAGRunID:  ref.ID,
			AttemptID: "attempt-1",
			Status:    ir.Failed,
		})
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{Status: protoStatus})
		require.NoError(t, err)
		require.True(t, resp.Accepted)

		persisted, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, []string{"workspace=ops"}, persisted.Labels)
	})

	// A worker that fails to load or start a DAG reports a status built from
	// the task alone, without the run's ownership attributes.
	t.Run("PreservesRunOwnershipAttributes", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		subject := &ir.TriggerSubject{Type: "a2a", ID: "caller-1"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:           ref.Name,
			DAGRunID:       ref.ID,
			AttemptID:      "attempt-1",
			Status:         ir.Queued,
			TriggerSubject: subject,
			RetryDisabled:  true,
			A2AContextID:   "ctx-1",
			A2AContextKey:  "context-key",
			TargetNodes:    []string{"web01"},
			NodeList:       &ir.NodeListRecord{Ran: true},
		})

		protoStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:      ref.Name,
			DAGRunID:  ref.ID,
			AttemptID: "attempt-1",
			Status:    ir.Failed,
			CreatedAt: 1,
		})
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{Status: protoStatus})
		require.NoError(t, err)
		require.True(t, resp.Accepted)

		persisted, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Failed, persisted.Status)
		assert.True(t, persisted.RetryDisabled)
		assert.Equal(t, subject, persisted.TriggerSubject)
		assert.Equal(t, "ctx-1", persisted.A2AContextID)
		assert.Equal(t, "context-key", persisted.A2AContextKey)
		assert.Equal(t, []string{"web01"}, persisted.TargetNodes, "a report from a worker without node lists")
		assert.Equal(t, &ir.NodeListRecord{Ran: true}, persisted.NodeList)
	})

	// A run held for a worker was queued by the coordinator, which the worker
	// started without a queued status does not know. The queue time stays,
	// so a failure that another process wrote first keeps its event ID.
	t.Run("KeepsQueueTimeOfHeldRun", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:      ref.Name,
			DAGRunID:  ref.ID,
			AttemptID: "attempt-1",
			Status:    ir.Queued,
			QueuedAt:  "2026-03-13T10:00:00Z",
		})

		protoStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:      ref.Name,
			DAGRunID:  ref.ID,
			AttemptID: "attempt-1",
			Status:    ir.Failed,
			CreatedAt: 1,
			StartedAt: "2026-03-13T10:05:00Z",
		})
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{Status: protoStatus})
		require.NoError(t, err)
		require.True(t, resp.Accepted)

		persisted, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, "2026-03-13T10:00:00Z", persisted.QueuedAt)
	})

	// A worker that cannot start an attempt builds its report from the task,
	// so the attempt keeps the status that it was handed out with.
	t.Run("KeepsStatusOfAttemptThatFailedToStart", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		stored := &ir.DAGRunStatus{
			Name:           ref.Name,
			DAGRunID:       ref.ID,
			AttemptID:      "attempt-1",
			AttemptKey:     "attempt-key",
			Status:         ir.Queued,
			TriggerType:    ir.TriggerTypeRetry,
			CreatedAt:      1,
			ScheduleTime:   "2026-03-13T10:00:00Z",
			AutoRetryCount: 1,
			AutoRetryLimit: 3,
			ProcGroup:      "batch",
			ParamsList:     []string{"DIR=/tmp/a b"},
			Params:         "DIR=/tmp/a b",
			// The execution that this queued attempt retries started then.
			StartedAt: "2026-03-13T10:00:00Z",
			Nodes: []*ir.Node{
				{Step: ir.Step{Name: "build"}, Status: ir.NodeSucceeded, StartedAt: "2026-03-13T10:00:01Z"},
				{Step: ir.Step{Name: "deploy"}, Status: ir.NodeNotStarted},
				{Step: ir.Step{Name: "announce"}, Status: ir.NodeOnHold, Hold: &ir.StepHold{By: "alice"}},
			},
		}
		attempt := store.addAttempt(ref, stored)

		report := ir.DAGRunStatus{
			Name:       ref.Name,
			DAGRunID:   ref.ID,
			Root:       ref,
			AttemptID:  "attempt-1",
			ClaimKey:   "attempt-key",
			Status:     ir.Failed,
			FinishedAt: "2026-03-13T10:05:00.000Z",
			Error:      "prepare DAG tools: no registry",
			Params:     `DIR="/tmp/a b"`,
		}
		protoStatus, err := convert.DAGRunStatusToProto(&report)
		require.NoError(t, err)

		want := *stored
		want.Root, want.ClaimKey, want.WorkerID = ref, "attempt-key", "worker-1"
		want.Status, want.StartedAt, want.FinishedAt, want.Error = report.Status, "", report.FinishedAt, report.Error
		want.Nodes = []*ir.Node{stored.Nodes[0], {
			Step: ir.Step{Name: "deploy"}, Status: ir.NodeFailed, FinishedAt: report.FinishedAt, Error: report.Error,
		}, {
			Step: ir.Step{Name: "announce"}, Status: ir.NodeAborted, Hold: &ir.StepHold{By: "alice"},
		}}
		// The worker repeats a report whose answer it missed.
		for range 2 {
			resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{WorkerId: "worker-1", Status: protoStatus})
			require.NoError(t, err)
			require.True(t, resp.Accepted)

			persisted, err := attempt.ReadStatus(ctx)
			require.NoError(t, err)
			want.LeaseAt = persisted.LeaseAt
			assert.Equal(t, &want, persisted)
		}
	})

	// An agent that fails without a step, as before it has a plan, reports its
	// own status, which holds more than the first one.
	t.Run("KeepsAgentReportWithoutSteps", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:      ref.Name,
			DAGRunID:  ref.ID,
			AttemptID: "attempt-1",
			Status:    ir.NotStarted,
		})
		report := ir.NewStatusBuilder(&ir.DAG{Name: ref.Name}).Create(ref.ID, ir.Failed, 42, time.Time{},
			ir.WithHierarchyRefs(ref, ir.DAGRunRef{}), ir.WithAttemptID("attempt-1"), ir.WithWorkingDir("/work"))
		protoStatus, err := convert.DAGRunStatusToProto(&report)
		require.NoError(t, err)

		resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{WorkerId: "worker-1", Status: protoStatus})
		require.NoError(t, err)
		require.True(t, resp.Accepted)
		persisted, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.PID(42), persisted.PID)
		assert.Equal(t, "/work", persisted.WorkingDir)
		assert.Equal(t, report.CreatedAt, persisted.CreatedAt)
	})

	t.Run("WaitingStatusClosesCachedAttemptBeforePersisting", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:      ref.Name,
			DAGRunID:  ref.ID,
			AttemptID: "attempt-1",
			Status:    ir.Running,
		})
		runningProto, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:      ref.Name,
			DAGRunID:  ref.ID,
			AttemptID: "attempt-1",
			Status:    ir.Running,
		})
		require.NoError(t, convErr)
		runningResp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{Status: runningProto})
		require.NoError(t, err)
		require.True(t, runningResp.Accepted)

		protoStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:       ref.Name,
			DAGRunID:   ref.ID,
			AttemptID:  "attempt-1",
			Status:     ir.Waiting,
			FinishedAt: time.Now().UTC().Format(time.RFC3339),
		})
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{Status: protoStatus})
		require.NoError(t, err)
		require.True(t, resp.Accepted)
		assert.True(t, attempt.WasClosed())
		assert.Equal(t, 1, store.CompareAndSwapCallCount())

		h.attemptsMu.RLock()
		_, cached := h.openAttempts[ref.ID]
		h.attemptsMu.RUnlock()
		assert.False(t, cached)
	})

	t.Run("RejectsWaitingStatusThatRegressesCompletedHumanTask", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ref := ir.NewDAGRunRef("test-dag", "run-123")
		completedAt := time.Now().UTC().Format(time.RFC3339)
		outputs := `{"environment":"production"}`
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       ref.Name,
			DAGRunID:   ref.ID,
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Waiting,
			Nodes: []*ir.Node{{
				Step:                   ir.Step{ID: "review", HumanTask: &ir.HumanTaskConfig{Prompt: "Review"}},
				Status:                 ir.NodeSucceeded,
				FinishedAt:             completedAt,
				StepOutputsValue:       &outputs,
				HumanTaskInput:         []byte(`{"environment":"production"}`),
				HumanTaskCompletedBy:   "operator",
				HumanTaskCompletedByID: "user-1",
			}},
		})
		incoming, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:       ref.Name,
			DAGRunID:   ref.ID,
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Waiting,
			Nodes: []*ir.Node{{
				Step:   ir.Step{ID: "review", HumanTask: &ir.HumanTaskConfig{Prompt: "Review"}},
				Status: ir.NodeWaiting,
			}},
		})
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(t.Context(), &coordinatorv1.ReportStatusRequest{Status: incoming})
		require.NoError(t, err)
		require.False(t, resp.Accepted)
		assert.Equal(t, remoteAttemptRejectedManualAction, resp.Error)

		persisted, err := attempt.ReadStatus(t.Context())
		require.NoError(t, err)
		require.Len(t, persisted.Nodes, 1)
		assert.Equal(t, ir.NodeSucceeded, persisted.Nodes[0].Status)
		assert.JSONEq(t, `{"environment":"production"}`, string(persisted.Nodes[0].HumanTaskInput))
		assert.Equal(t, "operator", persisted.Nodes[0].HumanTaskCompletedBy)
		assert.Equal(t, "user-1", persisted.Nodes[0].HumanTaskCompletedByID)
		require.NotNil(t, persisted.Nodes[0].StepOutputsValue)
		assert.JSONEq(t, outputs, *persisted.Nodes[0].StepOutputsValue)
	})

	t.Run("RejectsWaitingStatusThatRegressesCompletedApproval", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ref := ir.NewDAGRunRef("test-dag", "run-123")
		approvedAt := time.Now().UTC().Format(time.RFC3339)
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       ref.Name,
			DAGRunID:   ref.ID,
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Waiting,
			Nodes: []*ir.Node{{
				Step:         ir.Step{Name: "review", Approval: &ir.ApprovalConfig{}},
				Status:       ir.NodeSucceeded,
				ApprovedAt:   approvedAt,
				ApprovedBy:   "operator",
				ApprovedByID: "user-1",
				ApprovalInputs: map[string]string{
					"environment": "production",
				},
			}},
		})
		incoming, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:       ref.Name,
			DAGRunID:   ref.ID,
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Waiting,
			Nodes: []*ir.Node{{
				Step:   ir.Step{Name: "review", Approval: &ir.ApprovalConfig{}},
				Status: ir.NodeWaiting,
			}},
		})
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(t.Context(), &coordinatorv1.ReportStatusRequest{Status: incoming})
		require.NoError(t, err)
		require.False(t, resp.Accepted)
		assert.Equal(t, remoteAttemptRejectedManualAction, resp.Error)

		persisted, err := attempt.ReadStatus(t.Context())
		require.NoError(t, err)
		require.Len(t, persisted.Nodes, 1)
		assert.Equal(t, ir.NodeSucceeded, persisted.Nodes[0].Status)
		assert.Equal(t, approvedAt, persisted.Nodes[0].ApprovedAt)
		assert.Equal(t, "operator", persisted.Nodes[0].ApprovedBy)
		assert.Equal(t, "user-1", persisted.Nodes[0].ApprovedByID)
		assert.Equal(t, map[string]string{"environment": "production"}, persisted.Nodes[0].ApprovalInputs)
	})

	t.Run("AcceptsWaitingStatusOfRetryThatDropsActionOfRetriedRun", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ref := ir.NewDAGRunRef("test-dag", "run-123")
		step := ir.Step{Name: "review", Approval: &ir.ApprovalConfig{}}
		reported := ir.DAGRunStatus{Name: ref.Name, DAGRunID: ref.ID, AttemptID: "attempt-2", AttemptKey: "attempt-key-2"}
		dispatched := reported
		dispatched.Status = ir.NotStarted
		dispatched.Nodes = []*ir.Node{{Step: step, Status: ir.NodeFailed, ApprovedAt: time.Now().UTC().Format(time.RFC3339)}}
		store.addAttempt(ref, &dispatched)
		reported.Status = ir.Waiting
		reported.Nodes = []*ir.Node{{Step: step, Status: ir.NodeWaiting}}
		incoming, convErr := convert.DAGRunStatusToProto(&reported)
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(t.Context(), &coordinatorv1.ReportStatusRequest{Status: incoming})
		require.NoError(t, err)
		require.True(t, resp.Accepted, resp.Error)
	})

	t.Run("RejectsWaitingStatusThatRegressesPushBack", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ref := ir.NewDAGRunRef("test-dag", "run-123")
		pushedBackAt := time.Now().UTC().Format(time.RFC3339)
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       ref.Name,
			DAGRunID:   ref.ID,
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Waiting,
			Nodes: []*ir.Node{{
				Step:                   ir.Step{ID: "prepare", Name: "prepare"},
				StartedAt:              "-",
				FinishedAt:             "-",
				Status:                 ir.NodeNotStarted,
				ApprovalIteration:      1,
				PushBackInputs:         map[string]string{"FEEDBACK": "revise"},
				PushBackPreviousStdout: "/tmp/prepare.out",
				PushBackHistory: []ir.PushBackEntry{{
					Iteration: 1,
					By:        "operator",
					ByID:      "user-1",
					At:        pushedBackAt,
					Inputs:    map[string]string{"FEEDBACK": "revise"},
				}},
			}},
		})
		incoming, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:       ref.Name,
			DAGRunID:   ref.ID,
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Waiting,
			Nodes: []*ir.Node{{
				Step:       ir.Step{ID: "prepare", Name: "prepare"},
				StartedAt:  pushedBackAt,
				FinishedAt: pushedBackAt,
				Status:     ir.NodeSucceeded,
				Stdout:     "/tmp/prepare.out",
			}},
		})
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(t.Context(), &coordinatorv1.ReportStatusRequest{Status: incoming})
		require.NoError(t, err)
		require.False(t, resp.Accepted)
		assert.Equal(t, remoteAttemptRejectedManualAction, resp.Error)

		persisted, err := attempt.ReadStatus(t.Context())
		require.NoError(t, err)
		require.Len(t, persisted.Nodes, 1)
		assert.Equal(t, ir.NodeNotStarted, persisted.Nodes[0].Status)
		assert.Equal(t, 1, persisted.Nodes[0].ApprovalIteration)
		assert.Equal(t, map[string]string{"FEEDBACK": "revise"}, persisted.Nodes[0].PushBackInputs)
		assert.Equal(t, "/tmp/prepare.out", persisted.Nodes[0].PushBackPreviousStdout)
		require.Len(t, persisted.Nodes[0].PushBackHistory, 1)
		assert.Equal(t, "user-1", persisted.Nodes[0].PushBackHistory[0].ByID)
	})

	t.Run("AcceptsWaitingStatusThatPreservesPushBack", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ref := ir.NewDAGRunRef("test-dag", "run-123")
		pushedBackAt := time.Now().UTC().Format(time.RFC3339)
		history := []ir.PushBackEntry{{
			Iteration: 1,
			By:        "operator",
			ByID:      "user-1",
			At:        pushedBackAt,
			Inputs:    map[string]string{"FEEDBACK": "revise"},
		}}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       ref.Name,
			DAGRunID:   ref.ID,
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Running,
			Nodes: []*ir.Node{{
				Step:                   ir.Step{ID: "prepare", Name: "prepare"},
				StartedAt:              "-",
				FinishedAt:             "-",
				Status:                 ir.NodeNotStarted,
				ApprovalIteration:      1,
				PushBackInputs:         map[string]string{"FEEDBACK": "revise"},
				PushBackHistory:        history,
				PushBackPreviousStdout: "/tmp/prepare.out",
			}},
		})
		incoming, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:       ref.Name,
			DAGRunID:   ref.ID,
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Waiting,
			Nodes: []*ir.Node{{
				Step:                   ir.Step{ID: "prepare", Name: "prepare"},
				StartedAt:              pushedBackAt,
				FinishedAt:             pushedBackAt,
				Status:                 ir.NodeSucceeded,
				ApprovalIteration:      1,
				PushBackInputs:         map[string]string{"FEEDBACK": "revise"},
				PushBackHistory:        history,
				PushBackPreviousStdout: "/tmp/prepare.out",
			}},
		})
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(t.Context(), &coordinatorv1.ReportStatusRequest{Status: incoming})
		require.NoError(t, err)
		require.True(t, resp.Accepted)

		persisted, err := attempt.ReadStatus(t.Context())
		require.NoError(t, err)
		require.Len(t, persisted.Nodes, 1)
		assert.Equal(t, ir.NodeSucceeded, persisted.Nodes[0].Status)
		assert.Equal(t, 1, persisted.Nodes[0].ApprovalIteration)
		assert.Equal(t, history, persisted.Nodes[0].PushBackHistory)
	})

	t.Run("AcceptsWaitingStatusThatPreservesCompletedHumanTask", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ref := ir.NewDAGRunRef("test-dag", "run-123")
		completedAt := time.Now().UTC().Format(time.RFC3339)
		completedNode := &ir.Node{
			Step:                   ir.Step{ID: "review", HumanTask: &ir.HumanTaskConfig{Prompt: "Review"}},
			Status:                 ir.NodeSucceeded,
			FinishedAt:             completedAt,
			HumanTaskInput:         []byte(`{"approved":true}`),
			HumanTaskCompletedBy:   "operator",
			HumanTaskCompletedByID: "user-1",
		}
		store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       ref.Name,
			DAGRunID:   ref.ID,
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Queued,
			Nodes:      []*ir.Node{completedNode},
		})
		incoming, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:       ref.Name,
			DAGRunID:   ref.ID,
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Waiting,
			Nodes: []*ir.Node{
				completedNode,
				{
					Step:   ir.Step{ID: "publish", HumanTask: &ir.HumanTaskConfig{Prompt: "Publish"}},
					Status: ir.NodeWaiting,
				},
			},
		})
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(t.Context(), &coordinatorv1.ReportStatusRequest{Status: incoming})
		require.NoError(t, err)
		require.True(t, resp.Accepted)
	})

	t.Run("RejectsLateStatusForLeaseCleanedAttempt", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		h := NewHandler(HandlerConfig{
			DAGRunRepository: store.repository,
			DAGRunLeaseStore: leaseStore,
			Owner:            dispatch.CoordinatorEndpoint{ID: "coord-a"},
		})
		ctx := context.Background()

		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-123",
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Failed,
		})

		protoStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-123",
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Running,
		})
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
			Status:             protoStatus,
			WorkerId:           "worker-1",
			OwnerCoordinatorId: "coord-a",
		})
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.False(t, resp.Accepted)
		assert.Equal(t, remoteAttemptRejectedLeaseInactive, resp.Error)
		assert.False(t, attempt.WasWritten())

		current, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Failed, current.Status)

		_, err = leaseStore.Get(ctx, "attempt-key-1")
		assert.ErrorIs(t, err, dispatch.ErrDAGRunLeaseNotFound)
	})

	t.Run("RejectsStatusWithoutRequestWorkerIdentity", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		h := NewHandler(HandlerConfig{
			DAGRunRepository: store.repository,
			DAGRunLeaseStore: leaseStore,
			Owner:            dispatch.CoordinatorEndpoint{ID: "coord-a"},
		})
		ctx := context.Background()

		ref := ir.NewDAGRunRef("test-dag", "run-123")
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       ref.Name,
			DAGRunID:   ref.ID,
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			WorkerID:   "worker-1",
			Status:     ir.Running,
		})
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey: "attempt-key-1",
			DAGRun:     ref,
			Root:       ref,
			AttemptID:  "attempt-1",
			WorkerID:   "worker-1",
		}))
		incoming, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:      ref.Name,
			DAGRunID:  ref.ID,
			AttemptID: "attempt-1",
			WorkerID:  "worker-1",
			Status:    ir.Succeeded,
		})
		require.NoError(t, convErr)

		_, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{Status: incoming})
		require.Error(t, err)
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
		assert.False(t, attempt.WasWritten())
		_, err = leaseStore.Get(ctx, "attempt-key-1")
		require.NoError(t, err)
	})

	t.Run("BootstrapsMissingSubAttemptFromRemoteStatus", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		baseDir := filepath.Join(t.TempDir(), "distributed")
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		activeStore := newTestActiveDistributedRunStore(baseDir)
		h := NewHandler(HandlerConfig{
			DAGRunRepository:          store.repository,
			DAGRunLeaseStore:          leaseStore,
			ActiveDistributedRunStore: activeStore,
			Owner:                     dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
		})
		ctx := context.Background()

		rootRef := ir.DAGRunRef{Name: "root-dag", ID: "root-run-123"}
		rootAttemptID := "root-attempt-1"
		rootAttemptKey := ir.GenerateAttemptKey(rootRef.Name, rootRef.ID, rootRef.Name, rootRef.ID, rootAttemptID)
		store.addAttempt(rootRef, &ir.DAGRunStatus{
			Name:       rootRef.Name,
			DAGRunID:   rootRef.ID,
			Root:       rootRef,
			AttemptID:  rootAttemptID,
			AttemptKey: rootAttemptKey,
			Status:     ir.Running,
			WorkerID:   "worker-1",
		})
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey: rootAttemptKey,
			DAGRun:     rootRef,
			Root:       rootRef,
			AttemptID:  rootAttemptID,
			WorkerID:   "worker-1",
			Owner:      dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
		}))

		runningProto, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:      "child-dag",
			DAGRunID:  "child-run-123",
			Root:      rootRef,
			AttemptID: "child-attempt-1",
			ProcGroup: "child-queue",
			Status:    ir.Running,
			WorkerID:  "worker-1",
		})
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
			Status:             runningProto,
			WorkerId:           "worker-1",
			OwnerCoordinatorId: "coord-a",
			SourceFile:         "/dags/child-file.yaml",
			Labels:             "workspace=ops, team=platform",
		})
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.True(t, resp.Accepted)

		attempt, err := store.FindSubAttempt(ctx, rootRef, "child-run-123")
		require.NoError(t, err)
		storedAttempt, ok := attempt.(*mockAttempt)
		require.True(t, ok)
		current, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)

		attemptKey := ir.GenerateAttemptKey(rootRef.Name, rootRef.ID, "child-dag", "child-run-123", "child-attempt-1")
		assert.Equal(t, "child-dag", current.Name)
		assert.Equal(t, "child-run-123", current.DAGRunID)
		assert.Equal(t, rootRef, current.Root)
		assert.Equal(t, "child-attempt-1", current.AttemptID)
		assert.Equal(t, attemptKey, current.AttemptKey)
		assert.Equal(t, rootAttemptKey, current.ClaimKey)
		assert.Equal(t, ir.Running, current.Status)
		assert.Equal(t, "worker-1", current.WorkerID)
		assert.Equal(t, []string{"workspace=ops", "team=platform"}, current.Labels)
		dag, err := attempt.ReadDAG(ctx)
		require.NoError(t, err)
		assert.Equal(t, "child-dag", dag.Name)
		assert.Equal(t, "/dags/child-file.yaml", dag.SourceFile)

		lease, err := leaseStore.Get(ctx, rootAttemptKey)
		require.NoError(t, err)
		assert.Equal(t, rootAttemptID, lease.AttemptID)
		assert.Equal(t, "worker-1", lease.WorkerID)
		assert.Equal(t, "coord-a", lease.Owner.ID)

		record, err := activeStore.Get(ctx, attemptKey)
		require.NoError(t, err)
		assert.Equal(t, "child-attempt-1", record.AttemptID)
		assert.Equal(t, "worker-1", record.WorkerID)
		assert.Equal(t, ir.Running, record.Status)

		succeededProto, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:       "child-dag",
			DAGRunID:   "child-run-123",
			Root:       rootRef,
			AttemptID:  "child-attempt-1",
			AttemptKey: attemptKey,
			Status:     ir.Succeeded,
			WorkerID:   "worker-1",
		})
		require.NoError(t, convErr)

		resp, err = h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
			Status:             succeededProto,
			WorkerId:           "worker-1",
			OwnerCoordinatorId: "coord-a",
		})
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.True(t, resp.Accepted)

		_, err = leaseStore.Get(ctx, rootAttemptKey)
		require.NoError(t, err)

		_, err = activeStore.Get(ctx, attemptKey)
		assert.ErrorIs(t, err, dispatch.ErrActiveRunNotFound)
		assert.True(t, storedAttempt.WasClosed())

		h.attemptsMu.RLock()
		_, cached := h.openAttempts["child-run-123"]
		h.attemptsMu.RUnlock()
		assert.False(t, cached)
	})

	t.Run("ClosesBootstrappedAttemptAfterWriteError", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		store.attemptWriteErr = errors.New("status write failed")
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		rootRef := ir.NewDAGRunRef("root-dag", "root-run-123")
		store.addAttempt(rootRef, &ir.DAGRunStatus{
			Name:     rootRef.Name,
			DAGRunID: rootRef.ID,
			Status:   ir.Running,
		})
		incoming, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:      "child-dag",
			DAGRunID:  "child-run-123",
			Root:      rootRef,
			AttemptID: "child-attempt-1",
			WorkerID:  "worker-1",
			Status:    ir.Failed,
		})
		require.NoError(t, convErr)

		_, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
			Status:   incoming,
			WorkerId: "worker-1",
		})
		require.Error(t, err)
		assert.Equal(t, codes.Internal, status.Code(err))

		attempt := store.subAttempts[rootRef.ID+":child-run-123"]
		require.NotNil(t, attempt)
		assert.True(t, attempt.WasClosed())

		h.attemptsMu.RLock()
		_, cached := h.openAttempts["child-run-123"]
		h.attemptsMu.RUnlock()
		assert.False(t, cached)
	})

	t.Run("RejectsMissingSubAttemptWithoutRootLease", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		h := NewHandler(HandlerConfig{
			DAGRunRepository: store.repository,
			DAGRunLeaseStore: leaseStore,
			Owner:            dispatch.CoordinatorEndpoint{ID: "coord-a"},
		})
		ctx := context.Background()

		rootRef := ir.NewDAGRunRef("root-dag", "root-run-123")
		store.addAttempt(rootRef, &ir.DAGRunStatus{
			Name:       rootRef.Name,
			DAGRunID:   rootRef.ID,
			Root:       rootRef,
			AttemptID:  "root-attempt-1",
			AttemptKey: "root-attempt-key-1",
			WorkerID:   "worker-1",
			Status:     ir.Running,
		})
		incoming, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:      "child-dag",
			DAGRunID:  "child-run-123",
			Root:      rootRef,
			AttemptID: "child-attempt-1",
			WorkerID:  "worker-1",
			Status:    ir.Running,
		})
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
			Status:   incoming,
			WorkerId: "worker-1",
		})
		require.NoError(t, err)
		require.False(t, resp.Accepted)
		assert.Equal(t, remoteAttemptRejectedLeaseInactive, resp.Error)
		_, err = store.FindSubAttempt(ctx, rootRef, "child-run-123")
		assert.ErrorIs(t, err, dagrun.ErrDAGRunIDNotFound)
	})

	t.Run("BootstrapsMissingSubAttemptRecomputesLogPathsAfterAttemptID", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		baseDir := filepath.Join(t.TempDir(), "distributed")
		logDir := filepath.Join(t.TempDir(), "logs")
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		h := NewHandler(HandlerConfig{
			DAGRunRepository: store.repository,
			DAGRunLeaseStore: leaseStore,
			LogDir:           logDir,
			Owner:            dispatch.CoordinatorEndpoint{ID: "coord-a"},
		})
		ctx := context.Background()

		rootRef := ir.DAGRunRef{Name: "root-dag", ID: "root-run-123"}
		rootAttemptID := "root-attempt-1"
		rootAttemptKey := ir.GenerateAttemptKey(rootRef.Name, rootRef.ID, rootRef.Name, rootRef.ID, rootAttemptID)
		store.addAttempt(rootRef, &ir.DAGRunStatus{
			Name:       rootRef.Name,
			DAGRunID:   rootRef.ID,
			Root:       rootRef,
			AttemptID:  rootAttemptID,
			AttemptKey: rootAttemptKey,
			Status:     ir.Running,
			WorkerID:   "worker-1",
		})
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey: rootAttemptKey,
			DAGRun:     rootRef,
			Root:       rootRef,
			AttemptID:  rootAttemptID,
			WorkerID:   "worker-1",
			Owner:      dispatch.CoordinatorEndpoint{ID: "coord-a"},
		}))

		runningProto, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:      "child-dag",
			DAGRunID:  "child-run-123",
			Root:      rootRef,
			ProcGroup: "child-queue",
			Status:    ir.Running,
			WorkerID:  "worker-1",
			Nodes: []*ir.Node{
				{
					Step:   ir.Step{Name: "child-step"},
					Status: ir.NodeRunning,
				},
			},
		})
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
			Status:             runningProto,
			WorkerId:           "worker-1",
			OwnerCoordinatorId: "coord-a",
		})
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.True(t, resp.Accepted)

		attempt, err := store.FindSubAttempt(ctx, rootRef, "child-run-123")
		require.NoError(t, err)
		current, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)

		assert.Equal(t, "test-attempt", current.AttemptID)
		assert.Equal(t, rootAttemptKey, current.ClaimKey)
		expectedDir := filepath.Join(logDir, "root-dag", "root-run-123", "test-attempt")
		assert.Equal(t, filepath.Join(expectedDir, "scheduler.log"), current.Log)
		require.Len(t, current.Nodes, 1)
		assert.Equal(t, filepath.Join(expectedDir, "child-step.stdout.log"), current.Nodes[0].Stdout)
		assert.Equal(t, filepath.Join(expectedDir, "child-step.stderr.log"), current.Nodes[0].Stderr)
	})

	t.Run("DoesNotBootstrapMissingSubAttemptWithoutRootAttempt", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		rootRef := ir.DAGRunRef{Name: "root-dag", ID: "missing-root-run"}
		protoStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:     "child-dag",
			DAGRunID: "child-run-123",
			Root:     rootRef,
			Status:   ir.Running,
			WorkerID: "worker-1",
		})
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
			Status:   protoStatus,
			WorkerId: "worker-1",
		})
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.False(t, resp.Accepted)
		assert.Equal(t, remoteAttemptRejectedLeaseInactive, resp.Error)

		_, err = store.FindSubAttempt(ctx, rootRef, "child-run-123")
		assert.ErrorIs(t, err, dagrun.ErrDAGRunIDNotFound)
	})

	t.Run("DoesNotBootstrapMissingSubAttemptUnderTerminalRoot", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		rootRef := ir.DAGRunRef{Name: "root-dag", ID: "root-run-123"}
		store.addAttempt(rootRef, &ir.DAGRunStatus{
			Name:     rootRef.Name,
			DAGRunID: rootRef.ID,
			Root:     rootRef,
			Status:   ir.Succeeded,
		})

		protoStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:     "child-dag",
			DAGRunID: "child-run-123",
			Root:     rootRef,
			Status:   ir.Running,
			WorkerID: "worker-1",
		})
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
			Status:   protoStatus,
			WorkerId: "worker-1",
		})
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.False(t, resp.Accepted)
		assert.Equal(t, remoteAttemptRejectedLeaseInactive, resp.Error)

		_, err = store.FindSubAttempt(ctx, rootRef, "child-run-123")
		assert.ErrorIs(t, err, dagrun.ErrDAGRunIDNotFound)
	})

	t.Run("DoesNotBootstrapMissingSubAttemptWithMismatchedWorkerID", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		rootRef := ir.DAGRunRef{Name: "root-dag", ID: "root-run-123"}
		store.addAttempt(rootRef, &ir.DAGRunStatus{
			Name:     rootRef.Name,
			DAGRunID: rootRef.ID,
			Root:     rootRef,
			Status:   ir.Running,
		})

		protoStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:     "child-dag",
			DAGRunID: "child-run-123",
			Root:     rootRef,
			Status:   ir.Running,
			WorkerID: "worker-1",
		})
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
			Status:   protoStatus,
			WorkerId: "worker-2",
		})
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.False(t, resp.Accepted)
		assert.Equal(t, remoteAttemptRejectedLeaseInactive, resp.Error)

		_, err = store.FindSubAttempt(ctx, rootRef, "child-run-123")
		assert.ErrorIs(t, err, dagrun.ErrDAGRunIDNotFound)
	})

	t.Run("AcceptsCancelledTerminalStatusAfterLeaseFailure", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		baseDir := filepath.Join(t.TempDir(), "distributed")
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		activeStore := newTestActiveDistributedRunStore(baseDir)
		h := NewHandler(HandlerConfig{
			DAGRunRepository:          store.repository,
			DAGRunLeaseStore:          leaseStore,
			ActiveDistributedRunStore: activeStore,
			Owner:                     dispatch.CoordinatorEndpoint{ID: "coord-a"},
		})
		ctx := context.Background()

		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		attempt := store.addAbortingAttempt(ref, &ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-123",
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			WorkerID:   "worker-1",
			Status:     ir.Failed,
		})

		protoStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-123",
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			WorkerID:   "worker-1",
			Status:     ir.Aborted,
			Error:      context.Canceled.Error(),
		})
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
			Status:             protoStatus,
			WorkerId:           "worker-1",
			OwnerCoordinatorId: "coord-a",
		})
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.True(t, resp.Accepted)
		assert.True(t, attempt.WasWritten())

		current, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Aborted, current.Status)
		assert.Equal(t, context.Canceled.Error(), current.Error)

		_, err = leaseStore.Get(ctx, "attempt-key-1")
		assert.ErrorIs(t, err, dispatch.ErrDAGRunLeaseNotFound)

		_, err = activeStore.Get(ctx, "attempt-key-1")
		assert.ErrorIs(t, err, dispatch.ErrActiveRunNotFound)
	})

	t.Run("RejectsSupersededAttemptStatus", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-123",
			AttemptID:  "attempt-2",
			AttemptKey: "attempt-key-2",
			Status:     ir.Running,
		})

		protoStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-123",
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Running,
		})
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{Status: protoStatus})
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.False(t, resp.Accepted)
		assert.Equal(t, remoteAttemptRejectedSuperseded, resp.Error)
		assert.False(t, attempt.WasWritten())

		current, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, "attempt-2", current.AttemptID)
		assert.Equal(t, "attempt-key-2", current.AttemptKey)
	})

	t.Run("AcceptsDuplicateTerminalStatusAndPersistsFollowUpData", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		baseDir := filepath.Join(t.TempDir(), "distributed")
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		activeStore := newTestActiveDistributedRunStore(baseDir)
		h := NewHandler(HandlerConfig{
			DAGRunRepository:          store.repository,
			DAGRunLeaseStore:          leaseStore,
			ActiveDistributedRunStore: activeStore,
			Owner:                     dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
		})
		ctx := context.Background()

		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-123",
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			WorkerID:   "worker-1",
			Status:     ir.Failed,
		})
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      "attempt-key-1",
			DAGRun:          ref,
			Root:            ref,
			AttemptID:       "attempt-1",
			QueueName:       "queue-a",
			WorkerID:        "worker-1",
			ClaimedAt:       time.Now().UTC().UnixMilli(),
			LastHeartbeatAt: time.Now().UTC().UnixMilli(),
		}))
		require.NoError(t, activeStore.Upsert(ctx, dispatch.ActiveDistributedRun{
			AttemptKey: "attempt-key-1",
			DAGRun:     ref,
			Root:       ref,
			AttemptID:  "attempt-1",
			WorkerID:   "worker-1",
			Status:     ir.Running,
		}))

		protoStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-123",
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			WorkerID:   "worker-1",
			Status:     ir.Failed,
			Error:      "duplicate terminal payload",
			Nodes: []*ir.Node{
				{
					Step:   ir.Step{Name: "chat-step"},
					Status: ir.NodeFailed,
					ChatMessages: []ir.LLMMessage{
						{Role: ir.LLMRoleAssistant, Content: "final summary"},
					},
				},
			},
		})
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
			Status:             protoStatus,
			OwnerCoordinatorId: "coord-a",
			WorkerId:           "worker-1",
		})
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.True(t, resp.Accepted)
		assert.True(t, attempt.WasWritten())

		current, readErr := attempt.ReadStatus(ctx)
		require.NoError(t, readErr)
		assert.Equal(t, "duplicate terminal payload", current.Error)
		assert.True(t, attempt.WasClosed())

		h.attemptsMu.RLock()
		_, cached := h.openAttempts[ref.ID]
		h.attemptsMu.RUnlock()
		assert.False(t, cached)

		messages := attempt.GetStepMessages("chat-step")
		require.Len(t, messages, 1)
		assert.Equal(t, "final summary", messages[0].Content)

		_, err = leaseStore.Get(ctx, "attempt-key-1")
		assert.ErrorIs(t, err, dispatch.ErrDAGRunLeaseNotFound)

		_, err = activeStore.Get(ctx, "attempt-key-1")
		assert.ErrorIs(t, err, dispatch.ErrActiveRunNotFound)
	})

	t.Run("ClosesAttemptAfterStatusWriteError", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		ref := ir.NewDAGRunRef("test-dag", "run-123")
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       ref.Name,
			DAGRunID:   ref.ID,
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Running,
		})
		attempt.writeError = errors.New("status write failed")
		incoming, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:       ref.Name,
			DAGRunID:   ref.ID,
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Failed,
		})
		require.NoError(t, convErr)

		_, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{Status: incoming})
		require.Error(t, err)
		assert.Equal(t, codes.Internal, status.Code(err))
		assert.True(t, attempt.WasClosed())

		h.attemptsMu.RLock()
		_, cached := h.openAttempts[ref.ID]
		h.attemptsMu.RUnlock()
		assert.False(t, cached)
	})

	t.Run("MissingStatusReturnsError", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		req := &coordinatorv1.ReportStatusRequest{
			Status: nil,
		}

		_, err := h.ReportStatus(ctx, req)
		require.Error(t, err)
		st, ok := status.FromError(err)
		require.True(t, ok)
		require.Equal(t, codes.InvalidArgument, st.Code())
	})

	t.Run("EmptyStatusReturnsError", func(t *testing.T) {
		t.Parallel()
		h := NewHandler(HandlerConfig{DAGRunRepository: newMockDAGRunStore().repository})

		_, err := h.ReportStatus(t.Context(), &coordinatorv1.ReportStatusRequest{Status: &coordinatorv1.DAGRunStatusProto{}})
		require.Equal(t, codes.InvalidArgument, status.Code(err))
	})

	t.Run("EmptyEntriesAreNotStored", func(t *testing.T) {
		t.Parallel()
		for _, entries := range []string{`"nodes":[null]`, `"pendingStepRetries":[null]`} {
			store := newMockDAGRunStore()
			h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
			ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
			attempt := store.addAttempt(ref, &ir.DAGRunStatus{Name: ref.Name, DAGRunID: ref.ID, Status: ir.Running})

			_, err := h.ReportStatus(t.Context(), &coordinatorv1.ReportStatusRequest{Status: &coordinatorv1.DAGRunStatusProto{
				JsonData: `{"name":"test-dag","dagRunId":"run-123","status":4,` + entries + `}`,
			}})
			require.Equal(t, codes.InvalidArgument, status.Code(err), entries)
			assert.False(t, attempt.WasWritten(), entries)
		}
	})

	t.Run("NilDAGRunRepositoryReturnsError", func(t *testing.T) {
		t.Parallel()

		h := NewHandler(HandlerConfig{}) // No dagRunRepository
		ctx := context.Background()

		protoStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:     "test-dag",
			DAGRunID: "run-123",
			Status:   ir.Running,
		})
		require.NoError(t, convErr)

		req := &coordinatorv1.ReportStatusRequest{
			Status: protoStatus,
		}

		_, err := h.ReportStatus(ctx, req)
		require.Error(t, err)
		st, ok := status.FromError(err)
		require.True(t, ok)
		require.Equal(t, codes.FailedPrecondition, st.Code())
	})

	t.Run("ChatMessagesPersistence", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		// Create an attempt for the DAG run
		ref := ir.DAGRunRef{Name: "chat-dag", ID: "chat-run-123"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:     "chat-dag",
			DAGRunID: "chat-run-123",
			Status:   ir.Running,
		})

		// Create status with ChatMessages
		statusWithMessages := &ir.DAGRunStatus{
			Name:     "chat-dag",
			DAGRunID: "chat-run-123",
			Status:   ir.Running,
			Nodes: []*ir.Node{
				{
					Step:   ir.Step{Name: "chat-step"},
					Status: ir.NodeSucceeded,
					ChatMessages: []ir.LLMMessage{
						{Role: ir.LLMRoleUser, Content: "Hello!"},
						{Role: ir.LLMRoleAssistant, Content: "Hi there!", Metadata: &ir.LLMMessageMetadata{
							Provider:    "openai",
							Model:       "gpt-4",
							TotalTokens: 10,
						}},
					},
				},
				{
					Step:   ir.Step{Name: "no-messages-step"},
					Status: ir.NodeSucceeded,
					// No ChatMessages
				},
			},
		}

		protoStatus, convErr := convert.DAGRunStatusToProto(statusWithMessages)
		require.NoError(t, convErr)

		req := &coordinatorv1.ReportStatusRequest{
			Status: protoStatus,
		}

		resp, err := h.ReportStatus(ctx, req)
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.True(t, resp.Accepted)

		// Verify ChatMessages were persisted via WriteStepMessages
		chatStepMessages := attempt.GetStepMessages("chat-step")
		require.Len(t, chatStepMessages, 2)
		assert.Equal(t, ir.LLMRoleUser, chatStepMessages[0].Role)
		assert.Equal(t, "Hello!", chatStepMessages[0].Content)
		assert.Equal(t, ir.LLMRoleAssistant, chatStepMessages[1].Role)
		assert.Equal(t, "Hi there!", chatStepMessages[1].Content)
		require.NotNil(t, chatStepMessages[1].Metadata)
		assert.Equal(t, "openai", chatStepMessages[1].Metadata.Provider)
		assert.Equal(t, "gpt-4", chatStepMessages[1].Metadata.Model)
		assert.Equal(t, 10, chatStepMessages[1].Metadata.TotalTokens)

		// Verify no messages were written for step without ChatMessages
		noMsgStepMessages := attempt.GetStepMessages("no-messages-step")
		assert.Nil(t, noMsgStepMessages)
	})

	t.Run("ChatMessagesPersistence_HandlerNodesFallbackNames", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		// Create an existing attempt
		ref := ir.DAGRunRef{Name: "handler-dag", ID: "handler-run-123"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:     "handler-dag",
			DAGRunID: "handler-run-123",
			Status:   ir.Running,
		})

		// Create status with handler nodes that have empty step names
		statusWithHandlers := &ir.DAGRunStatus{
			Name:     "handler-dag",
			DAGRunID: "handler-run-123",
			Status:   ir.Succeeded,
			// OnInit handler with empty step name - should use "on_init" fallback
			OnInit: &ir.Node{
				Step:   ir.Step{}, // Empty name
				Status: ir.NodeSucceeded,
				ChatMessages: []ir.LLMMessage{
					{Role: ir.LLMRoleAssistant, Content: "Init completed"},
				},
			},
			// OnSuccess handler with explicit name - should use explicit name
			OnSuccess: &ir.Node{
				Step:   ir.Step{Name: "my-success-handler"},
				Status: ir.NodeSucceeded,
				ChatMessages: []ir.LLMMessage{
					{Role: ir.LLMRoleAssistant, Content: "Success!"},
				},
			},
		}

		protoStatus, convErr := convert.DAGRunStatusToProto(statusWithHandlers)
		require.NoError(t, convErr)

		req := &coordinatorv1.ReportStatusRequest{
			Status: protoStatus,
		}

		resp, err := h.ReportStatus(ctx, req)
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.True(t, resp.Accepted)

		// Verify OnInit messages were persisted with fallback name "on_init"
		onInitMessages := attempt.GetStepMessages("on_init")
		require.Len(t, onInitMessages, 1)
		assert.Equal(t, "Init completed", onInitMessages[0].Content)

		// Verify OnSuccess messages were persisted with explicit name
		onSuccessMessages := attempt.GetStepMessages("my-success-handler")
		require.Len(t, onSuccessMessages, 1)
		assert.Equal(t, "Success!", onSuccessMessages[0].Content)
	})

	t.Run("ChatMessagesPersistence_WriteErrorDoesNotFailStatus", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		// Create an existing attempt with error injection
		ref := ir.DAGRunRef{Name: "error-dag", ID: "error-run-123"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:     "error-dag",
			DAGRunID: "error-run-123",
			Status:   ir.Running,
		})

		// Inject error for WriteStepMessages
		attempt.writeStepMessagesError = errors.New("simulated write failure")

		// Create status with ChatMessages
		statusWithMessages := &ir.DAGRunStatus{
			Name:     "error-dag",
			DAGRunID: "error-run-123",
			Status:   ir.Succeeded,
			Nodes: []*ir.Node{
				{
					Step:   ir.Step{Name: "chat-step"},
					Status: ir.NodeSucceeded,
					ChatMessages: []ir.LLMMessage{
						{Role: ir.LLMRoleUser, Content: "Hello!"},
					},
				},
			},
		}

		protoStatus, convErr := convert.DAGRunStatusToProto(statusWithMessages)
		require.NoError(t, convErr)

		req := &coordinatorv1.ReportStatusRequest{
			Status: protoStatus,
		}

		// ReportStatus should succeed even when WriteStepMessages fails
		resp, err := h.ReportStatus(ctx, req)
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.True(t, resp.Accepted)

		// Verify the main status was still written
		require.True(t, attempt.WasWritten())
	})

	// The messages of a chat step that waits after its turn are part of the
	// report: when they cannot be written, the report fails and the step
	// does not wait, as a turn on the server's host fails when it cannot
	// save them.
	t.Run("ChatStepMessagesWriteErrorFailsStatus", func(t *testing.T) {
		t.Parallel()

		for _, reported := range []ir.Status{ir.Waiting, ir.Running} {
			store := newMockDAGRunStore()
			h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
			ref := ir.DAGRunRef{Name: "chat-dag", ID: "chat-run-" + reported.String()}
			attempt := store.addAttempt(ref, &ir.DAGRunStatus{
				Name: ref.Name, DAGRunID: ref.ID, AttemptID: "attempt-1", AttemptKey: "attempt-key-1", Status: ir.Running,
			})
			attempt.writeStepMessagesError = errors.New("simulated write failure")

			protoStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
				Name: ref.Name, DAGRunID: ref.ID, AttemptID: "attempt-1", AttemptKey: "attempt-key-1", Status: reported,
				Nodes: []*ir.Node{{
					Step:         ir.Step{Name: "plan", Chat: true},
					Status:       ir.NodeWaiting,
					ChatMessages: []ir.LLMMessage{{Role: ir.LLMRoleUser, Content: "Propose a plan."}},
				}},
			})
			require.NoError(t, convErr)

			_, err := h.ReportStatus(t.Context(), &coordinatorv1.ReportStatusRequest{Status: protoStatus})
			require.Equal(t, codes.Internal, status.Code(err), reported.String())
			current, err := attempt.ReadStatus(t.Context())
			require.NoError(t, err)
			assert.Equal(t, ir.Running, current.Status, reported.String())
			assert.Empty(t, current.Nodes, reported.String())
		}
	})

	t.Run("ReportStatusSyncsSharedLeaseWithoutStampingLeaseAt", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		h := NewHandler(HandlerConfig{
			DAGRunRepository: store.repository,
			DAGRunLeaseStore: leaseStore,
			Owner:            dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
		})
		ctx := context.Background()

		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:     "test-dag",
			DAGRunID: "run-123",
			Status:   ir.NotStarted,
		})

		protoStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-123",
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			ProcGroup:  "test-queue",
			Status:     ir.Running,
			WorkerID:   "worker-1",
			LeaseAt:    1,
		})
		require.NoError(t, convErr)

		_, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
			Status:             protoStatus,
			OwnerCoordinatorId: "coord-a",
			WorkerId:           "worker-1",
		})
		require.NoError(t, err)

		status, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, int64(1), status.LeaseAt)

		lease, err := leaseStore.Get(ctx, "attempt-key-1")
		require.NoError(t, err)
		assert.Equal(t, "attempt-1", lease.AttemptID)
		assert.Equal(t, "test-queue", lease.QueueName)
		assert.Equal(t, "worker-1", lease.WorkerID)
		assert.Equal(t, "coord-a", lease.Owner.ID)
	})

	t.Run("ReportStatusPreservesExistingLeaseQueueName", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		h := NewHandler(HandlerConfig{
			DAGRunRepository: store.repository,
			DAGRunLeaseStore: leaseStore,
			Owner:            dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
		})
		ctx := context.Background()

		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		store.addAttempt(ref, &ir.DAGRunStatus{
			Name:     "test-dag",
			DAGRunID: "run-123",
			Status:   ir.NotStarted,
		})

		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      "attempt-key-1",
			DAGRun:          ref,
			Root:            ref,
			AttemptID:       "attempt-1",
			QueueName:       "queue-a",
			WorkerID:        "worker-1",
			ClaimedAt:       time.Now().Add(-time.Second).UTC().UnixMilli(),
			LastHeartbeatAt: time.Now().Add(-time.Second).UTC().UnixMilli(),
		}))

		protoStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-123",
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Running,
			WorkerID:   "worker-1",
		})
		require.NoError(t, convErr)

		_, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
			Status:             protoStatus,
			OwnerCoordinatorId: "coord-a",
			WorkerId:           "worker-1",
		})
		require.NoError(t, err)

		lease, err := leaseStore.Get(ctx, "attempt-key-1")
		require.NoError(t, err)
		assert.Equal(t, "queue-a", lease.QueueName)
	})

	t.Run("ReportStatusRejectsLeaseProfileChange", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		h := NewHandler(HandlerConfig{
			DAGRunRepository: store.repository,
			DAGRunLeaseStore: leaseStore,
		})
		ctx := context.Background()

		ref := ir.NewDAGRunRef("test-dag", "run-123")
		latest := &ir.DAGRunStatus{
			Name:        ref.Name,
			DAGRunID:    ref.ID,
			AttemptID:   "attempt-1",
			AttemptKey:  "attempt-key-1",
			Status:      ir.Running,
			WorkerID:    "worker-1",
			ProfileName: "prod",
		}
		store.addAttempt(ref, latest)
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      latest.AttemptKey,
			DAGRun:          ref,
			Root:            ref,
			AttemptID:       latest.AttemptID,
			WorkerID:        latest.WorkerID,
			ClaimedAt:       time.Now().Add(-time.Second).UTC().UnixMilli(),
			LastHeartbeatAt: time.Now().Add(-time.Second).UTC().UnixMilli(),
		}))

		incoming := *latest
		incoming.ProfileName = "other"
		protoStatus, convErr := convert.DAGRunStatusToProto(&incoming)
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
			Status:   protoStatus,
			WorkerId: latest.WorkerID,
		})
		require.NoError(t, err)
		require.False(t, resp.Accepted)
		assert.Equal(t, remoteAttemptRejectedSuperseded, resp.Error)

		lease, err := leaseStore.Get(ctx, latest.AttemptKey)
		require.NoError(t, err)
		assert.Empty(t, lease.ProfileName)
	})

	t.Run("ReportStatusAcceptsMissingLegacyProfile", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		h := NewHandler(HandlerConfig{
			DAGRunRepository: store.repository,
			DAGRunLeaseStore: leaseStore,
		})
		ctx := context.Background()

		ref := ir.NewDAGRunRef("test-dag", "run-123")
		latest := &ir.DAGRunStatus{
			Name:        ref.Name,
			DAGRunID:    ref.ID,
			AttemptID:   "attempt-1",
			AttemptKey:  "attempt-key-1",
			Status:      ir.Running,
			WorkerID:    "worker-1",
			ProfileName: "prod",
		}
		store.addAttempt(ref, latest)
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      latest.AttemptKey,
			DAGRun:          ref,
			Root:            ref,
			AttemptID:       latest.AttemptID,
			ProfileName:     latest.ProfileName,
			WorkerID:        latest.WorkerID,
			ClaimedAt:       time.Now().Add(-time.Second).UTC().UnixMilli(),
			LastHeartbeatAt: time.Now().Add(-time.Second).UTC().UnixMilli(),
		}))

		incoming := *latest
		incoming.ProfileName = ""
		protoStatus, convErr := convert.DAGRunStatusToProto(&incoming)
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
			Status:   protoStatus,
			WorkerId: latest.WorkerID,
		})
		require.NoError(t, err)
		require.True(t, resp.Accepted)

		persisted, err := store.repository.FindAttempt(ctx, ref)
		require.NoError(t, err)
		persistedStatus, err := persisted.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, "prod", persistedStatus.ProfileName)
	})

	t.Run("ReportStatusRecoversLegacyChildProfile", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		h := NewHandler(HandlerConfig{
			DAGRunRepository: store.repository,
			DAGRunLeaseStore: leaseStore,
		})
		ctx := context.Background()

		root := ir.NewDAGRunRef("root", "root-run")
		rootStatus := &ir.DAGRunStatus{
			Name:        root.Name,
			DAGRunID:    root.ID,
			AttemptID:   "root-attempt",
			AttemptKey:  "claim-key",
			Status:      ir.Running,
			WorkerID:    "worker-1",
			ProfileName: "prod",
		}
		store.addAttempt(root, rootStatus)

		child := ir.NewDAGRunRef("child", "child-run")
		childStatus := &ir.DAGRunStatus{
			Name:       child.Name,
			DAGRunID:   child.ID,
			Root:       root,
			AttemptID:  "child-attempt",
			AttemptKey: "child-key",
			Status:     ir.NotStarted,
			WorkerID:   "worker-1",
		}
		store.addSubAttempt(root, child.ID, childStatus)
		require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey:      rootStatus.AttemptKey,
			DAGRun:          root,
			Root:            root,
			AttemptID:       rootStatus.AttemptID,
			WorkerID:        rootStatus.WorkerID,
			ClaimedAt:       time.Now().Add(-time.Second).UTC().UnixMilli(),
			LastHeartbeatAt: time.Now().Add(-time.Second).UTC().UnixMilli(),
		}))

		incoming := *childStatus
		incoming.ClaimKey = rootStatus.AttemptKey
		incoming.Status = ir.Running
		incoming.ProfileName = rootStatus.ProfileName
		protoStatus, convErr := convert.DAGRunStatusToProto(&incoming)
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
			Status:   protoStatus,
			WorkerId: rootStatus.WorkerID,
		})
		require.NoError(t, err)
		require.True(t, resp.Accepted)

		persisted, err := store.repository.FindSubAttempt(ctx, root, child.ID)
		require.NoError(t, err)
		persistedStatus, err := persisted.ReadStatus(ctx)
		require.NoError(t, err)
		assert.Equal(t, "prod", persistedStatus.ProfileName)
		lease, err := leaseStore.Get(ctx, rootStatus.AttemptKey)
		require.NoError(t, err)
		assert.Equal(t, "prod", lease.ProfileName)
	})

	t.Run("ReportStatusSyncsActiveDistributedRunIndex", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		baseDir := filepath.Join(t.TempDir(), "distributed")
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		activeStore := newTestActiveDistributedRunStore(baseDir)
		h := NewHandler(HandlerConfig{
			DAGRunRepository:          store.repository,
			DAGRunLeaseStore:          leaseStore,
			ActiveDistributedRunStore: activeStore,
			Owner:                     dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
		})
		ctx := context.Background()

		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-123",
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.NotStarted,
			WorkerID:   "worker-1",
		})

		runningProto, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-123",
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Running,
			WorkerID:   "worker-1",
		})
		require.NoError(t, convErr)

		resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
			Status:             runningProto,
			OwnerCoordinatorId: "coord-a",
			WorkerId:           "worker-1",
		})
		require.NoError(t, err)
		require.True(t, resp.Accepted)

		record, err := activeStore.Get(ctx, "attempt-key-1")
		require.NoError(t, err)
		require.NotNil(t, record)
		assert.Equal(t, "attempt-1", record.AttemptID)
		assert.Equal(t, "worker-1", record.WorkerID)
		assert.Equal(t, ir.Running, record.Status)

		succeededProto, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-123",
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Succeeded,
			WorkerID:   "worker-1",
		})
		require.NoError(t, convErr)

		resp, err = h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
			Status:             succeededProto,
			OwnerCoordinatorId: "coord-a",
			WorkerId:           "worker-1",
		})
		require.NoError(t, err)
		require.True(t, resp.Accepted)

		_, err = activeStore.Get(ctx, "attempt-key-1")
		assert.ErrorIs(t, err, dispatch.ErrActiveRunNotFound)
		assert.True(t, attempt.WasClosed())

		h.attemptsMu.RLock()
		_, cached := h.openAttempts[ref.ID]
		h.attemptsMu.RUnlock()
		assert.False(t, cached)
	})

	t.Run("AckTaskClaimCreatesLeaseAndDeletesClaim", func(t *testing.T) {
		t.Parallel()

		baseDir := filepath.Join(t.TempDir(), "distributed")
		dispatchStore := newTestDispatchTaskStore(baseDir)
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		activeStore := newTestActiveDistributedRunStore(baseDir)
		h := NewHandler(HandlerConfig{
			DispatchTaskStore:         dispatchStore,
			DAGRunLeaseStore:          leaseStore,
			ActiveDistributedRunStore: activeStore,
			Owner:                     dispatch.CoordinatorEndpoint{ID: "coord-b", Host: "coordinator-b", Port: 5678},
		})
		ctx := context.Background()

		task := &dispatch.DispatchTask{
			DAGRunID:       "run-123",
			Target:         "test-dag",
			AttemptID:      "attempt-1",
			AttemptKey:     "attempt-key-1",
			QueueName:      "queue-a",
			RootDAGRunName: "test-dag",
			RootDAGRunID:   "run-123",
		}
		require.NoError(t, dispatchStore.Enqueue(ctx, task))

		claimed, err := dispatchStore.ClaimNext(ctx, dispatch.DispatchTaskClaim{
			WorkerID: "worker-1",
			PollerID: "poller-1",
			Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "coordinator-a", Port: 1234},
		})
		require.NoError(t, err)
		require.NotNil(t, claimed)

		ackRequest := &coordinatorv1.AckTaskClaimRequest{
			ClaimToken: claimed.ClaimToken,
			WorkerId:   "worker-1",
			AttemptKey: "attempt-key-1",
		}
		resp, err := h.AckTaskClaim(ctx, ackRequest)
		require.NoError(t, err)
		require.True(t, resp.Accepted)

		lease, err := leaseStore.Get(ctx, "attempt-key-1")
		require.NoError(t, err)
		assert.Equal(t, "queue-a", lease.QueueName)
		assert.Equal(t, "worker-1", lease.WorkerID)
		assert.Equal(t, dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "coordinator-a", Port: 1234}, lease.Owner)
		assert.Equal(t, claimed.ClaimToken, lease.ClaimToken)

		record, err := activeStore.Get(ctx, "attempt-key-1")
		require.NoError(t, err)
		assert.Equal(t, "test-dag", record.DAGRun.Name)
		assert.Equal(t, "run-123", record.DAGRun.ID)
		assert.Equal(t, "attempt-1", record.AttemptID)
		assert.Equal(t, "worker-1", record.WorkerID)
		assert.Equal(t, ir.Queued, record.Status)

		_, err = dispatchStore.GetClaim(ctx, claimed.ClaimToken)
		assert.ErrorIs(t, err, dispatch.ErrDispatchTaskNotFound)

		resp, err = h.AckTaskClaim(ctx, ackRequest)
		require.NoError(t, err)
		require.True(t, resp.Accepted)
	})

	t.Run("AckTaskClaimUsesClaimedWorkerWhenRequestWorkerMissing", func(t *testing.T) {
		t.Parallel()

		baseDir := filepath.Join(t.TempDir(), "distributed")
		dispatchStore := newTestDispatchTaskStore(baseDir)
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		activeStore := newTestActiveDistributedRunStore(baseDir)
		h := NewHandler(HandlerConfig{
			DispatchTaskStore:         dispatchStore,
			DAGRunLeaseStore:          leaseStore,
			ActiveDistributedRunStore: activeStore,
			Owner:                     dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
		})
		ctx := context.Background()

		task := &dispatch.DispatchTask{
			DAGRunID:   "run-123",
			Target:     "test-dag",
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			QueueName:  "queue-a",
		}
		require.NoError(t, dispatchStore.Enqueue(ctx, task))

		claimed, err := dispatchStore.ClaimNext(ctx, dispatch.DispatchTaskClaim{
			WorkerID: "worker-1",
			PollerID: "poller-1",
			Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234},
		})
		require.NoError(t, err)
		require.NotNil(t, claimed)

		resp, err := h.AckTaskClaim(ctx, &coordinatorv1.AckTaskClaimRequest{
			ClaimToken: claimed.ClaimToken,
		})
		require.NoError(t, err)
		require.True(t, resp.Accepted)

		lease, err := leaseStore.Get(ctx, "attempt-key-1")
		require.NoError(t, err)
		assert.Equal(t, "worker-1", lease.WorkerID)

		record, err := activeStore.Get(ctx, "attempt-key-1")
		require.NoError(t, err)
		assert.Equal(t, "worker-1", record.WorkerID)
	})

	t.Run("AckTaskClaimRejectsConflictingLease", func(t *testing.T) {
		t.Parallel()

		baseDir := filepath.Join(t.TempDir(), "distributed")
		dispatchStore := newTestDispatchTaskStore(baseDir)
		leaseStore := newTestDAGRunLeaseStore(baseDir)
		activeStore := newTestActiveDistributedRunStore(baseDir)
		owner := dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "coordinator", Port: 1234}
		h := NewHandler(HandlerConfig{
			DispatchTaskStore:         dispatchStore,
			DAGRunLeaseStore:          leaseStore,
			ActiveDistributedRunStore: activeStore,
			Owner:                     owner,
		})
		ctx := context.Background()

		record := dispatch.DAGRunLease{
			AttemptKey: "attempt-key-1",
			DAGRun:     ir.NewDAGRunRef("test-dag", "run-123"),
			WorkerID:   "worker-1",
			Owner:      owner,
			ClaimToken: "claim-1",
		}
		require.NoError(t, leaseStore.Upsert(ctx, record))
		require.NoError(t, dispatchStore.Enqueue(ctx, &dispatch.DispatchTask{
			DAGRunID:   "run-123",
			Target:     "test-dag",
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
		}))

		claimed, err := dispatchStore.ClaimNext(ctx, dispatch.DispatchTaskClaim{
			WorkerID: "worker-2",
			PollerID: "poller-2",
			Owner:    owner,
		})
		require.NoError(t, err)
		require.NotNil(t, claimed)

		resp, err := h.AckTaskClaim(ctx, &coordinatorv1.AckTaskClaimRequest{
			ClaimToken: claimed.ClaimToken,
			WorkerId:   "worker-2",
			AttemptKey: "attempt-key-1",
		})
		require.NoError(t, err)
		require.False(t, resp.Accepted)
		assert.Contains(t, resp.Error, "conflicts with the active lease")

		lease, err := leaseStore.Get(ctx, "attempt-key-1")
		require.NoError(t, err)
		assert.Equal(t, "worker-1", lease.WorkerID)
		assert.Equal(t, "claim-1", lease.ClaimToken)
	})
}

func TestHandler_GetDAGRunStatus(t *testing.T) {
	t.Parallel()

	t.Run("TopLevelDAGLookup", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		// Create an attempt with status
		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		store.addAttempt(ref, &ir.DAGRunStatus{
			Name:     "test-dag",
			DAGRunID: "run-123",
			Status:   ir.Running,
		})

		req := &coordinatorv1.GetDAGRunStatusRequest{
			DagName:  "test-dag",
			DagRunId: "run-123",
		}

		resp, err := h.GetDAGRunStatus(ctx, req)
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.True(t, resp.Found)
		require.NotNil(t, resp.Status)
	})

	t.Run("NotFoundReturnsFalse", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		req := &coordinatorv1.GetDAGRunStatusRequest{
			DagName:  "nonexistent-dag",
			DagRunId: "run-999",
		}

		resp, err := h.GetDAGRunStatus(ctx, req)
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.False(t, resp.Found)
	})

	t.Run("LookupFailureReturnsInternalError", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		store.findAttemptErr = errors.New("storage unavailable")
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})

		_, err := h.GetDAGRunStatus(context.Background(), &coordinatorv1.GetDAGRunStatusRequest{
			DagName:  "test-dag",
			DagRunId: "run-123",
		})
		require.Error(t, err)
		assert.Equal(t, codes.Internal, status.Code(err))
	})

	t.Run("ReadFailureReturnsInternalError", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		attempt := store.addAttempt(ir.DAGRunRef{Name: "test-dag", ID: "run-123"}, &ir.DAGRunStatus{})
		attempt.readStatusError = errors.New("status read failed")
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})

		_, err := h.GetDAGRunStatus(context.Background(), &coordinatorv1.GetDAGRunStatusRequest{
			DagName:  "test-dag",
			DagRunId: "run-123",
		})
		require.Error(t, err)
		assert.Equal(t, codes.Internal, status.Code(err))
	})

	t.Run("NilDAGRunRepositoryReturnsError", func(t *testing.T) {
		t.Parallel()

		h := NewHandler(HandlerConfig{}) // No dagRunRepository
		ctx := context.Background()

		req := &coordinatorv1.GetDAGRunStatusRequest{
			DagName:  "test-dag",
			DagRunId: "run-123",
		}

		_, err := h.GetDAGRunStatus(ctx, req)
		require.Error(t, err)
		st, ok := status.FromError(err)
		require.True(t, ok)
		require.Equal(t, codes.FailedPrecondition, st.Code())
	})

	t.Run("MissingRequiredFieldsReturnsError", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		// Missing DagName
		req := &coordinatorv1.GetDAGRunStatusRequest{
			DagRunId: "run-123",
		}

		_, err := h.GetDAGRunStatus(ctx, req)
		require.Error(t, err)
		st, ok := status.FromError(err)
		require.True(t, ok)
		require.Equal(t, codes.InvalidArgument, st.Code())
	})
}

func TestHandler_StreamLogs(t *testing.T) {
	t.Parallel()

	t.Run("EmptyLogDirReturnsError", func(t *testing.T) {
		t.Parallel()

		h := NewHandler(HandlerConfig{}) // No logDir
		// StreamLogs requires a mock stream, but we can test the precondition check
		// by checking that logDir is empty
		require.Empty(t, h.defaults.LogDir)
	})

	t.Run("WithLogDirConfigured", func(t *testing.T) {
		t.Parallel()

		logDir := t.TempDir()
		h := NewHandler(HandlerConfig{LogDir: logDir})
		require.Equal(t, logDir, h.defaults.LogDir)
	})
}

func TestCalculateHealthStatus(t *testing.T) {
	t.Parallel()

	t.Run("LessThan5SecondsIsHealthy", func(t *testing.T) {
		t.Parallel()

		status := calculateHealthStatus(0 * time.Second)
		require.Equal(t, coordinatorv1.WorkerHealthStatus_WORKER_HEALTH_STATUS_HEALTHY, status)

		status = calculateHealthStatus(4 * time.Second)
		require.Equal(t, coordinatorv1.WorkerHealthStatus_WORKER_HEALTH_STATUS_HEALTHY, status)
	})

	t.Run("Between5And15SecondsIsWarning", func(t *testing.T) {
		t.Parallel()

		status := calculateHealthStatus(5 * time.Second)
		require.Equal(t, coordinatorv1.WorkerHealthStatus_WORKER_HEALTH_STATUS_WARNING, status)

		status = calculateHealthStatus(10 * time.Second)
		require.Equal(t, coordinatorv1.WorkerHealthStatus_WORKER_HEALTH_STATUS_WARNING, status)

		status = calculateHealthStatus(14 * time.Second)
		require.Equal(t, coordinatorv1.WorkerHealthStatus_WORKER_HEALTH_STATUS_WARNING, status)
	})

	t.Run("GreaterThan15SecondsIsUnhealthy", func(t *testing.T) {
		t.Parallel()

		status := calculateHealthStatus(15 * time.Second)
		require.Equal(t, coordinatorv1.WorkerHealthStatus_WORKER_HEALTH_STATUS_UNHEALTHY, status)

		status = calculateHealthStatus(30 * time.Second)
		require.Equal(t, coordinatorv1.WorkerHealthStatus_WORKER_HEALTH_STATUS_UNHEALTHY, status)

		status = calculateHealthStatus(60 * time.Second)
		require.Equal(t, coordinatorv1.WorkerHealthStatus_WORKER_HEALTH_STATUS_UNHEALTHY, status)
	})
}

func TestHandler_Close(t *testing.T) {
	t.Parallel()

	t.Run("ClosesOpenAttempts", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		// Create and cache an attempt
		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		attempt := store.addAttempt(ref, &ir.DAGRunStatus{
			Name:     "test-dag",
			DAGRunID: "run-123",
			Status:   ir.Running,
		})

		// Manually add to open attempts cache
		h.attemptsMu.Lock()
		h.openAttempts["run-123"] = attempt
		h.attemptsMu.Unlock()

		// Close handler
		h.Close(ctx)

		// Verify attempt was closed
		require.True(t, attempt.WasClosed())

		// Verify cache is cleared
		h.attemptsMu.RLock()
		require.Empty(t, h.openAttempts)
		h.attemptsMu.RUnlock()
	})
}

func TestHandler_GetCancelledRunsForWorker(t *testing.T) {
	t.Parallel()

	t.Run("ReturnsNilWithNilStore", func(t *testing.T) {
		t.Parallel()

		h := NewHandler(HandlerConfig{}) // No dagRunRepository
		ctx := context.Background()

		stats := &coordinatorv1.WorkerStats{
			RunningTasks: []*coordinatorv1.RunningTask{
				{DagRunId: "run-123", DagName: "test-dag"},
			},
		}

		result := h.getCancelledRunsForWorker(ctx, "worker-1", stats)
		require.Nil(t, result)
	})

	t.Run("ReturnsNilWithNilStats", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		result := h.getCancelledRunsForWorker(ctx, "worker-1", nil)
		require.Nil(t, result)
	})

	t.Run("ReturnsNilWithEmptyRunningTasks", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		stats := &coordinatorv1.WorkerStats{
			RunningTasks: []*coordinatorv1.RunningTask{},
		}

		result := h.getCancelledRunsForWorker(ctx, "worker-1", stats)
		require.Nil(t, result)
	})
}

func TestHandlerOptions(t *testing.T) {
	t.Parallel()

	t.Run("WithDAGRunRepository", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})

		require.Same(t, store.repository, h.defaults.DAGRunRepository)
	})

	t.Run("WithLogDir", func(t *testing.T) {
		t.Parallel()

		logDir := "/var/log/test"
		h := NewHandler(HandlerConfig{LogDir: logDir})

		require.Equal(t, logDir, h.defaults.LogDir)
	})

	t.Run("MultipleOptions", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		logDir := "/var/log/test"
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository, LogDir: logDir})

		require.Same(t, store.repository, h.defaults.DAGRunRepository)
		require.Equal(t, logDir, h.defaults.LogDir)
	})
}

// mockStreamLogsServer implements coordinatorv1.CoordinatorService_StreamLogsServer for testing
type mockStreamLogsServer struct {
	chunks   []*coordinatorv1.LogChunk
	idx      int
	response *coordinatorv1.StreamLogsResponse
	ctx      context.Context
}

func (m *mockStreamLogsServer) Recv() (*coordinatorv1.LogChunk, error) {
	if m.idx >= len(m.chunks) {
		return nil, io.EOF
	}
	chunk := m.chunks[m.idx]
	m.idx++
	return chunk, nil
}

func (m *mockStreamLogsServer) SendAndClose(resp *coordinatorv1.StreamLogsResponse) error {
	m.response = resp
	return nil
}

func (m *mockStreamLogsServer) SetHeader(_ metadata.MD) error  { return nil }
func (m *mockStreamLogsServer) SendHeader(_ metadata.MD) error { return nil }
func (m *mockStreamLogsServer) SetTrailer(_ metadata.MD)       {}
func (m *mockStreamLogsServer) Context() context.Context       { return m.ctx }
func (m *mockStreamLogsServer) SendMsg(_ any) error            { return nil }
func (m *mockStreamLogsServer) RecvMsg(_ any) error            { return nil }

func TestHandler_StreamLogs_Full(t *testing.T) {
	t.Parallel()

	t.Run("ReturnsErrorWhenLogDirEmpty", func(t *testing.T) {
		t.Parallel()

		h := NewHandler(HandlerConfig{}) // No logDir
		stream := &mockStreamLogsServer{
			chunks: []*coordinatorv1.LogChunk{{DagName: "test-dag", DagRunId: "run-123", AttemptId: "attempt-1"}},
			ctx:    context.Background(),
		}

		err := h.StreamLogs(stream)
		require.Error(t, err)
		st, ok := status.FromError(err)
		require.True(t, ok)
		assert.Equal(t, codes.FailedPrecondition, st.Code())
		assert.Contains(t, st.Message(), "logDir is empty")
	})

	t.Run("WritesLogsToFileSystem", func(t *testing.T) {
		t.Parallel()

		logDir := t.TempDir()
		h := NewHandler(HandlerConfig{LogDir: logDir})

		chunks := []*coordinatorv1.LogChunk{
			{
				DagName:    "test-dag",
				DagRunId:   "run-123",
				AttemptId:  "attempt-1",
				StepName:   "step1",
				StreamType: coordinatorv1.LogStreamType_LOG_STREAM_TYPE_STDOUT,
				Data:       []byte("test log data\n"),
			},
			{
				DagName:    "test-dag",
				DagRunId:   "run-123",
				AttemptId:  "attempt-1",
				StepName:   "step1",
				StreamType: coordinatorv1.LogStreamType_LOG_STREAM_TYPE_STDOUT,
				IsFinal:    true,
			},
		}

		stream := &mockStreamLogsServer{
			chunks: chunks,
			ctx:    context.Background(),
		}

		err := h.StreamLogs(stream)
		require.NoError(t, err)
		require.NotNil(t, stream.response)
		assert.Equal(t, uint64(2), stream.response.ChunksReceived)
		assert.Equal(t, uint64(14), stream.response.BytesWritten)
	})

	t.Run("AcceptsPreviousOwnerAtDifferentCoordinatorEndpoint", func(t *testing.T) {
		t.Parallel()

		logDir := t.TempDir()
		leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		attemptKey := ir.GenerateAttemptKey("test-dag", "run-123", "test-dag", "run-123", "attempt-1")
		require.NoError(t, leaseStore.Upsert(t.Context(), dispatch.DAGRunLease{
			AttemptKey:      attemptKey,
			DAGRun:          ir.NewDAGRunRef("test-dag", "run-123"),
			Root:            ir.NewDAGRunRef("test-dag", "run-123"),
			AttemptID:       "attempt-1",
			WorkerID:        "worker-1",
			Owner:           dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "coordinator", Port: 50055},
			LastHeartbeatAt: time.Now().UTC().UnixMilli(),
		}))
		h := NewHandler(HandlerConfig{
			LogDir:           logDir,
			DAGRunLeaseStore: leaseStore,
			Owner:            dispatch.CoordinatorEndpoint{ID: "coord-b", Host: "coordinator-b", Port: 50056},
		})
		stream := &mockStreamLogsServer{
			ctx: t.Context(),
			chunks: []*coordinatorv1.LogChunk{
				{
					WorkerId:           "worker-1",
					DagName:            "test-dag",
					DagRunId:           "run-123",
					AttemptId:          "attempt-1",
					StepName:           "step1",
					StreamType:         coordinatorv1.LogStreamType_LOG_STREAM_TYPE_STDOUT,
					Data:               []byte("continued\n"),
					OwnerCoordinatorId: "coord-a",
				},
				{
					WorkerId:           "worker-1",
					DagName:            "test-dag",
					DagRunId:           "run-123",
					AttemptId:          "attempt-1",
					StepName:           "step1",
					StreamType:         coordinatorv1.LogStreamType_LOG_STREAM_TYPE_STDOUT,
					IsFinal:            true,
					OwnerCoordinatorId: "coord-a",
				},
			},
		}

		require.NoError(t, h.StreamLogs(stream))
		content, err := os.ReadFile(filepath.Join(logDir, "test-dag", "run-123", "attempt-1", "step1.stdout.log"))
		require.NoError(t, err)
		assert.Equal(t, "continued\n", string(content))
	})

	t.Run("AcceptsChildLogsAuthorizedByRootClaim", func(t *testing.T) {
		t.Parallel()

		logDir := t.TempDir()
		leaseStore := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
		root := ir.NewDAGRunRef("root-dag", "root-run")
		claimKey := ir.GenerateAttemptKey(root.Name, root.ID, root.Name, root.ID, "root-attempt")
		require.NoError(t, leaseStore.Upsert(t.Context(), dispatch.DAGRunLease{
			AttemptKey:      claimKey,
			DAGRun:          root,
			Root:            root,
			AttemptID:       "root-attempt",
			WorkerID:        "worker-1",
			Owner:           dispatch.CoordinatorEndpoint{Host: "coordinator", Port: 50055},
			LastHeartbeatAt: time.Now().UTC().UnixMilli(),
		}))
		h := NewHandler(HandlerConfig{
			LogDir:           logDir,
			DAGRunLeaseStore: leaseStore,
			Owner:            dispatch.CoordinatorEndpoint{Host: "coordinator", Port: 50055},
		})
		stream := &mockStreamLogsServer{
			ctx: t.Context(),
			chunks: []*coordinatorv1.LogChunk{
				{
					WorkerId:       "worker-1",
					DagName:        "child-dag",
					DagRunId:       "child-run",
					AttemptId:      "child-attempt",
					RootDagRunName: root.Name,
					RootDagRunId:   root.ID,
					AttemptKey:     claimKey,
					StepName:       "step1",
					StreamType:     coordinatorv1.LogStreamType_LOG_STREAM_TYPE_STDOUT,
					Data:           []byte("child output\n"),
				},
				{
					WorkerId:       "worker-1",
					DagName:        "child-dag",
					DagRunId:       "child-run",
					AttemptId:      "child-attempt",
					RootDagRunName: root.Name,
					RootDagRunId:   root.ID,
					AttemptKey:     claimKey,
					StepName:       "step1",
					StreamType:     coordinatorv1.LogStreamType_LOG_STREAM_TYPE_STDOUT,
					IsFinal:        true,
				},
			},
		}

		require.NoError(t, h.StreamLogs(stream))
		content, err := os.ReadFile(filepath.Join(logDir, root.Name, root.ID, "child-attempt", "step1.stdout.log"))
		require.NoError(t, err)
		assert.Equal(t, "child output\n", string(content))
	})

}

func TestHandler_GetCancelledRunsForWorker_Full(t *testing.T) {
	t.Parallel()

	t.Run("ReturnsCancelledRuns", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		// Create an attempt that is aborting (cancelled)
		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		store.addAbortingAttempt(ref, &ir.DAGRunStatus{
			Name:     "test-dag",
			DAGRunID: "run-123",
			Status:   ir.Running, // Status doesn't matter, IsAborting is what's checked
		})

		expectedAttemptKey := "test-attempt-key-123"
		stats := &coordinatorv1.WorkerStats{
			RunningTasks: []*coordinatorv1.RunningTask{
				{DagRunId: "run-123", DagName: "test-dag", AttemptKey: expectedAttemptKey},
			},
		}

		result := h.getCancelledRunsForWorker(ctx, "worker-1", stats)
		require.Len(t, result, 1)
		assert.Equal(t, expectedAttemptKey, result[0].AttemptKey)
	})

	t.Run("DoesNotReturnRunningTasks", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		// Create an attempt that is running (not cancelled)
		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-456"}
		store.addAttempt(ref, &ir.DAGRunStatus{
			Name:     "test-dag",
			DAGRunID: "run-456",
			Status:   ir.Running,
		})

		stats := &coordinatorv1.WorkerStats{
			RunningTasks: []*coordinatorv1.RunningTask{
				{DagRunId: "run-456", DagName: "test-dag"},
			},
		}

		result := h.getCancelledRunsForWorker(ctx, "worker-1", stats)
		assert.Empty(t, result)
	})

	// A stalled read that misses the newest attempt's status returns an older
	// attempt, so an attempt whose run names another attempt is cancelled only
	// once that lasts for the stale lease threshold.
	t.Run("ReturnsCancelledRunsForSupersededAttempts", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{
			DAGRunRepository:    store.repository,
			StaleLeaseThreshold: time.Minute,
		})
		now := time.Now().UTC()
		h.clock = func() time.Time { return now }
		ctx := context.Background()

		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-789"}
		store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-789",
			AttemptID:  "attempt-2",
			AttemptKey: "attempt-key-2",
			Status:     ir.Running,
		})

		stats := &coordinatorv1.WorkerStats{
			RunningTasks: []*coordinatorv1.RunningTask{
				{DagRunId: "run-789", DagName: "test-dag", AttemptKey: "attempt-key-1"},
			},
		}

		assert.Empty(t, h.getCancelledRunsForWorker(ctx, "worker-1", stats))

		now = now.Add(time.Minute)
		result := h.getCancelledRunsForWorker(ctx, "worker-1", stats)
		require.Len(t, result, 1)
		assert.Equal(t, "attempt-key-1", result[0].AttemptKey)
	})

	t.Run("ReturnsCancelledRunsForTerminalAttempts", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-999"}
		store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-999",
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Failed,
		})

		stats := &coordinatorv1.WorkerStats{
			RunningTasks: []*coordinatorv1.RunningTask{
				{DagRunId: "run-999", DagName: "test-dag", AttemptKey: "attempt-key-1"},
			},
		}

		result := h.getCancelledRunsForWorker(ctx, "worker-1", stats)
		require.Len(t, result, 1)
		assert.Equal(t, "attempt-key-1", result[0].AttemptKey)
	})

	// A brief storage stall can report a running attempt's run as missing.
	// The attempt is cancelled only once its run stays missing for the stale
	// lease threshold, counted from the latest stall.
	t.Run("ReturnsCancelledRunsForRunsThatStayMissing", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{
			DAGRunRepository:    store.repository,
			StaleLeaseThreshold: time.Minute,
		})
		now := time.Now().UTC()
		h.clock = func() time.Time { return now }
		ctx := context.Background()

		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-123"}
		store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-123",
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Running,
		})
		stats := &coordinatorv1.WorkerStats{
			RunningTasks: []*coordinatorv1.RunningTask{
				{DagRunId: "run-123", DagName: "test-dag", AttemptKey: "attempt-key-1"},
			},
		}

		store.findAttemptErr = dagrun.ErrDAGRunIDNotFound
		assert.Empty(t, h.getCancelledRunsForWorker(ctx, "worker-1", stats))

		now = now.Add(30 * time.Second)
		store.findAttemptErr = nil
		assert.Empty(t, h.getCancelledRunsForWorker(ctx, "worker-1", stats))

		now = now.Add(20 * time.Second)
		store.findAttemptErr = dagrun.ErrNoStatusData
		assert.Empty(t, h.getCancelledRunsForWorker(ctx, "worker-1", stats))

		now = now.Add(time.Minute - time.Millisecond)
		assert.Empty(t, h.getCancelledRunsForWorker(ctx, "worker-1", stats))

		now = now.Add(time.Millisecond)
		result := h.getCancelledRunsForWorker(ctx, "worker-1", stats)
		require.Len(t, result, 1)
		assert.Equal(t, "attempt-key-1", result[0].AttemptKey)
	})

	t.Run("DoesNotReturnCancelledRunsForSuccessfulTerminalAttempts", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		ref := ir.DAGRunRef{Name: "test-dag", ID: "run-success"}
		store.addAttempt(ref, &ir.DAGRunStatus{
			Name:       "test-dag",
			DAGRunID:   "run-success",
			AttemptID:  "attempt-1",
			AttemptKey: "attempt-key-1",
			Status:     ir.Succeeded,
		})

		stats := &coordinatorv1.WorkerStats{
			RunningTasks: []*coordinatorv1.RunningTask{
				{DagRunId: "run-success", DagName: "test-dag", AttemptKey: "attempt-key-1"},
			},
		}

		result := h.getCancelledRunsForWorker(ctx, "worker-1", stats)
		assert.Empty(t, result)
	})
}

func TestHandler_RequestCancel(t *testing.T) {
	t.Parallel()

	t.Run("FinalizesNotStartedSubAttempt", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		rootRef := ir.DAGRunRef{Name: "parent-dag", ID: "root-run"}
		attempt := store.addSubAttempt(rootRef, "child-run", &ir.DAGRunStatus{
			Name:      "child-dag",
			DAGRunID:  "child-run",
			AttemptID: "attempt-1",
			Status:    ir.NotStarted,
			// The child resumes a step that waits on a child of its own.
			Nodes: []*ir.Node{{Step: ir.Step{Name: "call"}, Status: ir.NodeWaiting}, {Step: ir.Step{Name: "after"}}},
		})

		resp, err := h.RequestCancel(ctx, &coordinatorv1.RequestCancelRequest{
			DagName:        "child-dag",
			DagRunId:       "child-run",
			RootDagRunName: rootRef.Name,
			RootDagRunId:   rootRef.ID,
		})
		require.NoError(t, err)
		require.True(t, resp.Accepted)

		attempt.mu.Lock()
		defer attempt.mu.Unlock()
		require.True(t, attempt.aborting)
		require.True(t, attempt.opened)
		require.True(t, attempt.closed)
		require.True(t, attempt.written)
		require.NotNil(t, attempt.status)
		require.Equal(t, ir.Aborted, attempt.status.Status)
		require.NotEmpty(t, attempt.status.FinishedAt)
		require.Equal(t, notStartedCancellationReason, attempt.status.Error)
		require.Equal(t, ir.NodeAborted, attempt.status.Nodes[0].Status)
		require.Equal(t, ir.NodeNotStarted, attempt.status.Nodes[1].Status)
	})

	t.Run("LeavesActiveSubAttemptForWorkerShutdown", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		rootRef := ir.DAGRunRef{Name: "parent-dag", ID: "root-run"}
		attempt := store.addSubAttempt(rootRef, "child-run", &ir.DAGRunStatus{
			Name:      "child-dag",
			DAGRunID:  "child-run",
			AttemptID: "attempt-1",
			Status:    ir.Running,
		})

		resp, err := h.RequestCancel(ctx, &coordinatorv1.RequestCancelRequest{
			DagName:        "child-dag",
			DagRunId:       "child-run",
			RootDagRunName: rootRef.Name,
			RootDagRunId:   rootRef.ID,
		})
		require.NoError(t, err)
		require.True(t, resp.Accepted)

		attempt.mu.Lock()
		defer attempt.mu.Unlock()
		require.True(t, attempt.aborting)
		require.False(t, attempt.opened)
		require.False(t, attempt.closed)
		require.False(t, attempt.written)
		require.NotNil(t, attempt.status)
		require.Equal(t, ir.Running, attempt.status.Status)
	})
}

func TestHandler_GetOrOpenSubAttempt(t *testing.T) {
	t.Parallel()

	t.Run("OpensSubAttemptOnFirstAccess", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		// Add a sub-attempt
		rootRef := ir.DAGRunRef{Name: "parent-dag", ID: "root-123"}
		subDAGRunID := "sub-456"
		storedAttempt := store.addSubAttempt(rootRef, subDAGRunID, &ir.DAGRunStatus{
			Name:     "child-dag",
			DAGRunID: subDAGRunID,
			Status:   ir.Running,
		})

		// Get the sub-attempt
		attempt, err := h.getOrOpenSubAttempt(ctx, rootRef, subDAGRunID)
		require.NoError(t, err)
		require.NotNil(t, attempt)

		// Verify it was opened
		assert.True(t, storedAttempt.WasOpened())
	})

	t.Run("ReturnsCachedAttemptOnSecondAccess", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		// Add a sub-attempt
		rootRef := ir.DAGRunRef{Name: "parent-dag", ID: "root-789"}
		subDAGRunID := "sub-101"
		store.addSubAttempt(rootRef, subDAGRunID, &ir.DAGRunStatus{
			Name:     "child-dag",
			DAGRunID: subDAGRunID,
			Status:   ir.Running,
		})

		// Get the sub-attempt twice
		attempt1, err := h.getOrOpenSubAttempt(ctx, rootRef, subDAGRunID)
		require.NoError(t, err)

		attempt2, err := h.getOrOpenSubAttempt(ctx, rootRef, subDAGRunID)
		require.NoError(t, err)

		// Both should be the same instance
		assert.Same(t, attempt1, attempt2)
	})

	t.Run("ReturnsErrorWhenSubAttemptNotFound", func(t *testing.T) {
		t.Parallel()

		store := newMockDAGRunStore()
		h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
		ctx := context.Background()

		rootRef := ir.DAGRunRef{Name: "parent-dag", ID: "root-999"}

		// Try to get a non-existent sub-attempt
		_, err := h.getOrOpenSubAttempt(ctx, rootRef, "non-existent")
		assert.Error(t, err)
	})
}

// A status written before timestamps carried milliseconds names the same
// instant in another form. An older worker that reports a stored time drops
// its milliseconds.
func TestSameTimestamp(t *testing.T) {
	t.Parallel()

	assert.True(t, sameTimestamp("2026-05-19T01:02:03Z", "2026-05-19T01:02:03.000Z"))
	assert.True(t, sameTimestamp("2026-05-19T01:02:03Z", "2026-05-19T01:02:03.456Z"))
	assert.True(t, sameTimestamp("", ""))
	assert.False(t, sameTimestamp("2026-05-19T01:02:03Z", "2026-05-19T01:02:04.000Z"))
	assert.False(t, sameTimestamp("2026-05-19T01:02:03.123Z", "2026-05-19T01:02:03.456Z"))
	assert.False(t, sameTimestamp("", "2026-05-19T01:02:03.000Z"))
}

// A run in flight across an upgrade keeps the logs that a released version
// named by SafeName, for a step that alone had that name. Paths this version
// stored stay as they are.
func TestKeepLegacyLogPaths(t *testing.T) {
	t.Parallel()

	logDir := t.TempDir()
	legacyDir := filepath.Join(logDir, "etl_daily", "run-1", "attempt-1")
	newDir := filepath.Join(logDir, "etl%2Edaily", "run-1", "attempt-1")
	require.NoError(t, os.MkdirAll(legacyDir, 0o750))
	for _, file := range []string{"scheduler.log", "fetch_data.stdout.log", "a_b.stdout.log"} {
		require.NoError(t, os.WriteFile(filepath.Join(legacyDir, file), nil, 0o600))
	}
	report := func() *ir.DAGRunStatus {
		return &ir.DAGRunStatus{Name: "etl.daily", DAGRunID: "run-1", AttemptID: "attempt-1", Nodes: []*ir.Node{
			{Step: ir.Step{Name: "fetch data"}}, {Step: ir.Step{Name: "a.b"}}, {Step: ir.Step{Name: "a b"}},
		}}
	}
	h := NewHandler(HandlerConfig{LogDir: logDir})

	// A released coordinator stored every path under SafeName.
	released := report()
	released.Log = filepath.Join(legacyDir, "scheduler.log")
	for _, node := range released.Nodes {
		node.Stdout = filepath.Join(legacyDir, "fetch_data.stdout.log")
		node.Stderr = filepath.Join(legacyDir, "fetch_data.stderr.log")
	}
	released.Nodes[1].Stdout = filepath.Join(legacyDir, "a_b.stdout.log")
	released.Nodes[2].Stdout = filepath.Join(legacyDir, "a_b.stdout.log")

	status := report()
	status.Nodes[0].Chat = &ir.NodeChat{Reply: &ir.ChatReply{}}
	h.transformLogPaths(t.Context(), status)
	h.keepLegacyLogPaths(t.Context(), released, status)
	assert.Equal(t, filepath.Join(legacyDir, "scheduler.log"), status.Log)
	assert.Equal(t, filepath.Join(legacyDir, "fetch_data.stdout.log"), status.Nodes[0].Stdout)
	assert.Equal(t, status.Nodes[0].Stdout, status.Nodes[0].Chat.Reply.Stdout)
	assert.Equal(t, filepath.Join(newDir, "fetch%20data.stderr.log"), status.Nodes[0].Stderr)
	assert.Equal(t, filepath.Join(newDir, "a%2Eb.stdout.log"), status.Nodes[1].Stdout)
	assert.Equal(t, filepath.Join(newDir, "a%20b.stdout.log"), status.Nodes[2].Stdout)

	stored := report()
	h.transformLogPaths(t.Context(), stored)
	status = report()
	h.transformLogPaths(t.Context(), status)
	h.keepLegacyLogPaths(t.Context(), stored, status)
	assert.Equal(t, filepath.Join(newDir, "scheduler.log"), status.Log)
	assert.Equal(t, filepath.Join(newDir, "fetch%20data.stdout.log"), status.Nodes[0].Stdout)
}

// The last reply of a chat keeps its logs on the coordinator, also after a later
// attempt whose turn failed. No path of a worker is left to end the chat with.
func TestLogPathsOfChatReply(t *testing.T) {
	t.Parallel()

	logDir := t.TempDir()
	h := NewHandler(HandlerConfig{LogDir: logDir})
	log := func(attemptID, file string) string { return filepath.Join(logDir, "deploy", "run-1", attemptID, file) }
	report := func(attemptID string, reply ir.ChatReply) *ir.Node {
		node := &ir.Node{
			Step:   ir.Step{Name: "plan", Chat: true},
			Stdout: "/worker/plan.out", Stderr: "/worker/plan.err",
			Chat: &ir.NodeChat{Reply: &reply},
		}
		status := &ir.DAGRunStatus{Name: "deploy", DAGRunID: "run-1", AttemptID: attemptID, Nodes: []*ir.Node{node}}
		h.transformLogPaths(t.Context(), status)
		h.keepLegacyLogPaths(t.Context(), nil, status)
		return node
	}

	replied := report("attempt-1", ir.ChatReply{Stdout: "/worker/plan.out", Stderr: "/worker/plan.err"})
	reply := ir.ChatReply{Stdout: log("attempt-1", "plan.stdout.log"), Stderr: log("attempt-1", "plan.stderr.log")}
	assert.Equal(t, reply, *replied.Chat.Reply)
	assert.Equal(t, reply.Stdout, replied.Stdout)

	failed := report("attempt-2", reply)
	assert.Equal(t, reply, *failed.Chat.Reply)
	assert.Equal(t, log("attempt-2", "plan.stdout.log"), failed.Stdout)
}

// A status report that bootstraps a missing sub-DAG attempt closes the handle
// that its cache entry held before.
func TestReportStatusBootstrapClosesReplacedAttempt(t *testing.T) {
	t.Parallel()

	store := newMockDAGRunStore()
	baseDir := filepath.Join(t.TempDir(), "distributed")
	leaseStore := newTestDAGRunLeaseStore(baseDir)
	owner := dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "127.0.0.1", Port: 1234}
	h := NewHandler(HandlerConfig{
		DAGRunRepository:          store.repository,
		DAGRunLeaseStore:          leaseStore,
		ActiveDistributedRunStore: newTestActiveDistributedRunStore(baseDir),
		Owner:                     owner,
	})
	ctx := context.Background()

	rootRef := ir.DAGRunRef{Name: "root-dag", ID: "root-run-123"}
	rootAttemptKey := ir.GenerateAttemptKey(rootRef.Name, rootRef.ID, rootRef.Name, rootRef.ID, "root-attempt-1")
	store.addAttempt(rootRef, &ir.DAGRunStatus{
		Name: rootRef.Name, DAGRunID: rootRef.ID, Root: rootRef,
		AttemptID: "root-attempt-1", AttemptKey: rootAttemptKey, Status: ir.Running, WorkerID: "worker-1",
	})
	require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: rootAttemptKey, DAGRun: rootRef, Root: rootRef,
		AttemptID: "root-attempt-1", WorkerID: "worker-1", Owner: owner,
	}))
	stale := &mockAttempt{status: &ir.DAGRunStatus{AttemptID: "stale-attempt"}, isOpen: true}
	h.attemptsMu.Lock()
	h.openAttempts["child-run-123"] = stale
	h.attemptsMu.Unlock()

	running, err := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
		Name: "child-dag", DAGRunID: "child-run-123", Root: rootRef,
		AttemptID: "child-attempt-1", Status: ir.Running, WorkerID: "worker-1",
	})
	require.NoError(t, err)
	resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
		Status: running, WorkerId: "worker-1", OwnerCoordinatorId: "coord-a",
	})
	require.NoError(t, err)
	require.True(t, resp.Accepted)

	assert.True(t, stale.WasClosed(), "the replaced cached attempt must be closed")
}

// A sub DAG-run whose first report failed before its status was written,
// such as when its chat step's messages could not be saved, accepts a
// later report.
func TestReportStatusRecoversStatuslessSubAttempt(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	runStore := filedagrun.NewStore(filepath.Join(t.TempDir(), "dag-runs"))
	repo := persis.NewDAGRunRepository(runStore, nil, persis.DAGRunRepositoryOptions{})
	h := NewHandler(HandlerConfig{DAGRunRepository: repo})
	// The handler keeps the attempt of a running report open; Windows removes
	// the temporary directory only once it is closed.
	t.Cleanup(func() { h.Close(context.Background()) })
	rootRef := ir.NewDAGRunRef("root-dag", "root-run")
	root, err := repo.CreateAttempt(ctx, &ir.DAG{Name: rootRef.Name}, time.Now(), rootRef.ID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, root.Open(ctx))
	require.NoError(t, root.Write(ctx, ir.DAGRunStatus{Name: rootRef.Name, DAGRunID: rootRef.ID, AttemptID: root.ID(), Status: ir.Running}))
	require.NoError(t, root.Close(ctx))
	_, err = repo.CreateAttempt(ctx, &ir.DAG{Name: "child-dag"}, time.Now(), "child-run", persis.DAGRunCreateAttemptOptions{RootDAGRun: rootRef})
	require.NoError(t, err)

	report, err := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
		Name: "child-dag", DAGRunID: "child-run", Root: rootRef, Parent: rootRef,
		AttemptID: "child-attempt", WorkerID: "worker-1", Status: ir.Running,
	})
	require.NoError(t, err)
	resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{Status: report, WorkerId: "worker-1"})
	require.NoError(t, err)
	require.True(t, resp.Accepted, resp.Error)
	child, err := repo.FindSubAttempt(ctx, rootRef, "child-run")
	require.NoError(t, err)
	saved, err := child.ReadStatus(ctx)
	require.NoError(t, err)
	assert.Equal(t, ir.Running, saved.Status)
}

// A sub DAG-run in the process of its caller on a worker reports an attempt ID
// that is not the one of its stored attempt. It can wait for a message, and a
// later attempt of its caller reads its messages to continue it. That is an
// attempt of its own, which no late report of the one before can change.
func TestSubDAGRunInWorkerProcessWaits(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	runStore := filedagrun.NewStore(filepath.Join(t.TempDir(), "dag-runs"),
		filedagrun.WithHistoryFileCache(fileutil.NewCache[*ir.DAGRunStatus]("dag_run_status", 16, time.Hour)))
	repo := persis.NewDAGRunRepository(runStore, nil, persis.DAGRunRepositoryOptions{})
	leases := newTestDAGRunLeaseStore(filepath.Join(t.TempDir(), "distributed"))
	h := NewHandler(HandlerConfig{DAGRunRepository: repo, DAGRunLeaseStore: leases, StaleLeaseThreshold: time.Minute})
	t.Cleanup(func() { h.Close(context.Background()) })
	rootRef := ir.NewDAGRunRef("root-dag", "root-run")
	root, err := repo.CreateAttempt(ctx, &ir.DAG{Name: rootRef.Name}, time.Now(), rootRef.ID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, root.Open(ctx))
	require.NoError(t, root.Write(ctx, ir.DAGRunStatus{Name: rootRef.Name, DAGRunID: rootRef.ID, AttemptID: root.ID(), Status: ir.Running}))
	require.NoError(t, root.Close(ctx))
	lease := func(root ir.DAGRunRef, attemptID string) *coordinatorv1.CallerAttempt {
		t.Helper()
		caller := &coordinatorv1.CallerAttempt{
			WorkerId: "worker-1", AttemptId: attemptID, ClaimToken: "token-" + attemptID,
			AttemptKey: ir.GenerateAttemptKey(root.Name, root.ID, root.Name, root.ID, attemptID),
		}
		require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey: caller.AttemptKey, AttemptID: attemptID, DAGRun: root, Root: root,
			WorkerID: caller.WorkerId, ClaimToken: caller.ClaimToken, LastHeartbeatAt: time.Now().UnixMilli(),
		}))
		return caller
	}
	caller := lease(rootRef, root.ID())

	messages := []ir.LLMMessage{{Role: ir.LLMRoleUser, Content: "Propose a plan."}, {Role: ir.LLMRoleAssistant, Content: "Plan A."}}
	report := func(attemptID, retries string, runStatus ir.Status, node *ir.Node) *coordinatorv1.ReportStatusResponse {
		t.Helper()
		reported, err := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name: "child-dag", DAGRunID: "child-run", Root: rootRef, Parent: rootRef,
			AttemptID: attemptID, ClaimKey: caller.AttemptKey, WorkerID: "worker-1", Status: runStatus, Nodes: []*ir.Node{node},
		})
		require.NoError(t, err)
		resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{
			Status: reported, WorkerId: "worker-1", ContinuesSubRuns: true, RetriesAttemptId: retries,
		})
		require.NoError(t, err)
		return resp
	}
	step := ir.Step{Name: "plan", Chat: true}
	running := &ir.Node{Step: step, Status: ir.NodeRunning}
	resp := report("child-run", "", ir.Running, running)
	require.True(t, resp.Accepted, resp.Error)
	resp = report("child-run", "", ir.Waiting, &ir.Node{Step: step, Status: ir.NodeWaiting, ChatMessages: messages})
	require.True(t, resp.Accepted, resp.Error)

	read := func(caller *coordinatorv1.CallerAttempt, withMessages bool) (*ir.DAGRunStatus, error) {
		resp, err := h.GetDAGRunStatus(ctx, &coordinatorv1.GetDAGRunStatusRequest{
			DagName: "child-dag", DagRunId: "child-run", RootDagRunName: rootRef.Name, RootDagRunId: rootRef.ID,
			Caller: caller, WithChatMessages: withMessages,
		})
		if err != nil {
			return nil, err
		}
		return convert.ProtoToDAGRunStatus(resp.Status)
	}
	saved, err := read(caller, true)
	require.NoError(t, err)
	assert.Equal(t, ir.Waiting, saved.Status)
	assert.Equal(t, messages, saved.Nodes[0].ChatMessages)
	// The first read left the cached status alone.
	saved, err = read(nil, false)
	require.NoError(t, err)
	assert.Equal(t, ir.Waiting, saved.Status)
	assert.Empty(t, saved.Nodes[0].ChatMessages)

	// What the status of a DAG-run tells about its attempt is no proof.
	withoutToken := proto.Clone(caller).(*coordinatorv1.CallerAttempt)
	withoutToken.ClaimToken = ""
	for name, caller := range map[string]*coordinatorv1.CallerAttempt{
		"no caller":        nil,
		"no claim token":   withoutToken,
		"another DAG-run":  lease(ir.NewDAGRunRef("other-dag", "other-run"), "other-attempt"),
		"no fresh attempt": {WorkerId: "worker-1", AttemptId: "gone", AttemptKey: "gone", ClaimToken: "gone"},
	} {
		_, err := read(caller, true)
		assert.Equal(t, codes.PermissionDenied, status.Code(err), "%s: %v", name, err)
	}

	succeeded := &ir.Node{Step: step, Status: ir.NodeSucceeded}
	for _, retry := range []struct{ attemptID, retries string }{{"second", "child-run"}, {"third", "second"}} {
		resp = report(retry.attemptID, retry.retries, ir.Running, running)
		require.True(t, resp.Accepted, resp.Error)
		resp = report(retry.attemptID, retry.retries, ir.Succeeded, succeeded)
		require.True(t, resp.Accepted, resp.Error)
	}
	assert.False(t, report("second", "child-run", ir.Running, running).Accepted)
	assert.False(t, report("child-run", "", ir.Running, running).Accepted)
	require.NoError(t, leases.Delete(ctx, caller.AttemptKey))
	assert.False(t, report("fourth", "third", ir.Running, running).Accepted, "the claim ended")
	saved, err = read(nil, false)
	require.NoError(t, err)
	assert.Equal(t, "third", saved.AttemptID)
	assert.Equal(t, ir.Succeeded, saved.Status)
}

// An accepted status report names the attempt of the status the coordinator
// saved, for the report that creates the sub-DAG attempt and for a later one.
func TestReportStatusNamesSavedAttempt(t *testing.T) {
	t.Parallel()

	store := newMockDAGRunStore()
	h := NewHandler(HandlerConfig{DAGRunRepository: store.repository})
	ctx := context.Background()
	rootRef := ir.DAGRunRef{Name: "root-dag", ID: "root-run"}
	store.addAttempt(rootRef, &ir.DAGRunStatus{
		Name: rootRef.Name, DAGRunID: rootRef.ID, Root: rootRef, AttemptID: "root-attempt", Status: ir.Running,
	})

	for _, state := range []ir.Status{ir.Running, ir.Succeeded} {
		status, err := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			Name: "child-dag", DAGRunID: "child-run", Root: rootRef, Parent: rootRef,
			AttemptID: "child-attempt", Status: state,
		})
		require.NoError(t, err)
		resp, err := h.ReportStatus(ctx, &coordinatorv1.ReportStatusRequest{Status: status, WorkerId: "worker-1"})
		require.NoError(t, err)
		require.True(t, resp.Accepted, state.String())
		assert.Equal(t, "child-attempt", resp.SavedAttemptId, state.String())
	}
}

func TestDispatchDynamicQueue(t *testing.T) {
	t.Parallel()
	registerCommandExecutorCapsForCoordinatorTest()

	const def = "params:\n  - DEVICE_ID\nqueue: \"bench-${params.DEVICE_ID}\"\nsteps:\n  - name: wait\n    run: echo ok\n"
	setup := func(t *testing.T) (*Handler, *mockDAGRunStore, dispatch.DAGRunLeaseStore) {
		t.Helper()
		ctx, baseDir := t.Context(), t.TempDir()
		hs := newTestWorkerHeartbeatStore(baseDir)
		require.NoError(t, hs.Upsert(ctx, dispatch.WorkerHeartbeatRecord{WorkerID: "worker-1", LastHeartbeatAt: time.Now().UnixMilli()}))
		runs := newMockDAGRunStore()
		ls := newTestDAGRunLeaseStore(baseDir)
		h := NewHandler(HandlerConfig{DAGRunRepository: runs.repository, DispatchTaskStore: newTestDispatchTaskStore(baseDir), DAGRunLeaseStore: ls, WorkerHeartbeatStore: hs})
		t.Cleanup(func() { h.Close(context.Background()) })
		return h, runs, ls
	}

	pollAndAck := func(t *testing.T, h *Handler, ls dispatch.DAGRunLeaseStore, task *coordinatorv1.Task, wantQueue string) {
		t.Helper()
		ctx := t.Context()
		_, err := h.Dispatch(ctx, &coordinatorv1.DispatchRequest{Task: task})
		require.NoError(t, err)
		polled, err := h.Poll(ctx, &coordinatorv1.PollRequest{WorkerId: "worker-1", PollerId: "poller-1"})
		require.NoError(t, err)
		require.NotNil(t, polled.Task)
		assert.Equal(t, wantQueue, polled.Task.QueueName)
		ack, err := h.AckTaskClaim(ctx, &coordinatorv1.AckTaskClaimRequest{WorkerId: "worker-1", ClaimToken: polled.Task.ClaimToken, AttemptKey: polled.Task.AttemptKey})
		require.NoError(t, err)
		require.True(t, ack.Accepted)
		lease, err := ls.Get(ctx, polled.Task.AttemptKey)
		require.NoError(t, err)
		assert.Equal(t, wantQueue, lease.QueueName)
	}

	h, runs, ls := setup(t)
	prev := &ir.DAGRunStatus{Name: "dyn-dag", DAGRunID: "run-q", AttemptID: "att-q", Status: ir.Queued, ProcGroup: "bench-bench-a", ParamsList: []string{"DEVICE_ID=bench-a"}}
	runs.addAttempt(ir.DAGRunRef{Name: "dyn-dag", ID: "run-q"}, prev).SetDAG(&ir.DAG{Name: "dyn-dag", Queue: "bench-bench-a", YamlData: []byte(def)})
	protoPrev, err := convert.DAGRunStatusToProto(prev)
	require.NoError(t, err)
	pollAndAck(t, h, ls, &coordinatorv1.Task{Operation: coordinatorv1.Operation_OPERATION_RETRY, DagRunId: "run-q", Target: "dyn-dag", QueueName: "bench-bench-a", Definition: def, PreviousStatus: protoPrev}, "bench-bench-a")

	admitted, err := h.admittedRepeat(t.Context(), &coordinatorv1.Task{DagRunId: "run-q", Target: "dyn-dag", AttemptId: "att-q", Definition: def}, false)
	require.NoError(t, err)
	assert.True(t, admitted)

	pollAndAck(t, h, ls, &coordinatorv1.Task{Operation: coordinatorv1.Operation_OPERATION_START, DagRunId: "run-s", Target: "dyn-dag", Params: "DEVICE_ID=bench-b", Definition: def}, "bench-bench-b")
}
