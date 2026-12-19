// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package eventstore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

const (
	dagRunStatusSnapshotDataKey       = "dag_run_status"
	notificationStatusSnapshotDataKey = "notification_status"
	DAGFileNameDataKey                = "dag_file"
	// WorkerSelectorDataKey carries the worker labels a run requires, so a
	// consumer can open matching capacity for a run that waits for a worker.
	WorkerSelectorDataKey = "worker_selector"
	// ServiceDAGDataKey is true when the DAG of the run is a service DAG. A
	// consumer can then limit how often these runs wake a stream.
	ServiceDAGDataKey = "service_dag"
	// MaxSnapshotDependencySteps caps the number of named regular steps whose
	// dependency edges and model usage a terminal snapshot retains.
	MaxSnapshotDependencySteps = 200
	// MaxSnapshotStepModels caps the models whose usage a terminal snapshot
	// retains per step: those that used the most tokens.
	MaxSnapshotStepModels = 5
)

type DAGRunCursor struct {
	LastInboxFile    string            `json:"last_inbox_file,omitempty"`
	CommittedOffsets map[string]int64  `json:"committed_offsets,omitempty"`
	InboxEventIDs    map[string]string `json:"inbox_event_ids,omitempty"`
}

func (c DAGRunCursor) Normalize() DAGRunCursor {
	if c.CommittedOffsets == nil {
		c.CommittedOffsets = make(map[string]int64)
	}
	if c.InboxEventIDs == nil {
		c.InboxEventIDs = make(map[string]string)
	}
	return c
}

func (c DAGRunCursor) Equal(other DAGRunCursor) bool {
	return c.LastInboxFile == other.LastInboxFile &&
		maps.Equal(c.CommittedOffsets, other.CommittedOffsets) &&
		maps.Equal(c.InboxEventIDs, other.InboxEventIDs)
}

type DAGRunReader interface {
	DAGRunHeadCursor(ctx context.Context) (DAGRunCursor, error)
	ReadDAGRunEvents(ctx context.Context, cursor DAGRunCursor) ([]*Event, DAGRunCursor, error)
}

type DAGRunNodeSnapshot struct {
	Stdout            string                `json:"stdout,omitempty"`
	Stderr            string                `json:"stderr,omitempty"`
	StepID            string                `json:"step_id,omitempty"`
	StepName          string                `json:"step_name,omitempty"`
	StepDepends       []int                 `json:"step_depends,omitempty"` // Positions in the run snapshot's Nodes.
	StartedAt         string                `json:"started_at,omitempty"`
	FinishedAt        string                `json:"finished_at,omitempty"`
	Status            ir.NodeStatus         `json:"status,omitempty"`
	Error             string                `json:"error,omitempty"`
	Unsettled         bool                  `json:"unsettled,omitempty"`
	StatusDetails     []ir.NodeStatusDetail `json:"status_details,omitempty"`
	RetryCount        int                   `json:"retry_count,omitempty"`
	DoneCount         int                   `json:"done_count,omitempty"`
	ApprovalIteration int                   `json:"approval_iteration,omitempty"`
	// Connection and ConnectionCause decide whether a broken connection
	// caused a failed run. Connection is set only for a step whose
	// connection handed it no token, and holds no account.
	Connection      *ir.NodeConnection `json:"connection,omitempty"`
	ConnectionCause []string           `json:"connection_cause,omitempty"`
	// MCPConnections holds the connections of the step's mcp_servers that
	// failed its start, with no account or outcome.
	MCPConnections []ir.NodeMCPConnection `json:"mcp_connections,omitempty"`
	// ModelUsage is what the step used on models, its sub-runs included, by
	// model, and the tool whose usage could not be read. Only a final
	// snapshot holds it.
	ModelUsage *ir.StepModelUsage `json:"model_usage,omitempty"`
}

func newDAGRunNodeSnapshot(node *ir.Node) *DAGRunNodeSnapshot {
	if node == nil {
		return nil
	}
	return &DAGRunNodeSnapshot{
		Stdout:            node.Stdout,
		Stderr:            node.Stderr,
		StepID:            node.Step.ID,
		StepName:          node.Step.Name,
		StartedAt:         node.StartedAt,
		FinishedAt:        node.FinishedAt,
		Status:            node.Status,
		Error:             node.Error,
		Unsettled:         node.Unsettled,
		StatusDetails:     append([]ir.NodeStatusDetail(nil), node.StatusDetails...),
		RetryCount:        node.RetryCount,
		DoneCount:         node.DoneCount,
		ApprovalIteration: node.ApprovalIteration,
		Connection:        failedConnection(node.Connection),
		ConnectionCause:   slices.Clone(node.ConnectionCause),
		MCPConnections:    failedMCPConnections(node.MCPConnections),
	}
}

// failedMCPConnections returns the part of conns that a run event carries:
// the name and failure of each connection that failed the step's start.
func failedMCPConnections(conns []ir.NodeMCPConnection) []ir.NodeMCPConnection {
	var failed []ir.NodeMCPConnection
	for _, conn := range conns {
		if conn.Failure != "" {
			failed = append(failed, ir.NodeMCPConnection{Name: conn.Name, Failure: conn.Failure})
		}
	}
	return failed
}

// failedConnection returns the part of conn that a run event carries: its
// name and failure, or nil when the connection handed out its token, so a
// healthy run's events stay their size.
func failedConnection(conn *ir.NodeConnection) *ir.NodeConnection {
	if conn == nil || conn.Failure == "" {
		return nil
	}
	return &ir.NodeConnection{Name: conn.Name, Failure: conn.Failure}
}

func (s *DAGRunNodeSnapshot) Node() *ir.Node {
	if s == nil {
		return nil
	}
	return &ir.Node{
		Stdout:            s.Stdout,
		Stderr:            s.Stderr,
		Step:              ir.Step{ID: s.StepID, Name: s.StepName},
		StartedAt:         s.StartedAt,
		FinishedAt:        s.FinishedAt,
		Status:            s.Status,
		Error:             s.Error,
		Unsettled:         s.Unsettled,
		StatusDetails:     append([]ir.NodeStatusDetail(nil), s.StatusDetails...),
		RetryCount:        s.RetryCount,
		DoneCount:         s.DoneCount,
		ApprovalIteration: s.ApprovalIteration,
		Connection:        s.Connection.Clone(),
		ConnectionCause:   slices.Clone(s.ConnectionCause),
		MCPConnections:    slices.Clone(s.MCPConnections),
		ModelUsage:        s.ModelUsage,
	}
}

type DAGRunRefSnapshot struct {
	Name     string `json:"name,omitempty"`
	DAGRunID string `json:"dag_run_id,omitempty"`
}

func newDAGRunRefSnapshot(ref ir.DAGRunRef) DAGRunRefSnapshot {
	return DAGRunRefSnapshot{
		Name:     ref.Name,
		DAGRunID: ref.ID,
	}
}

func (s DAGRunRefSnapshot) DAGRunRef() ir.DAGRunRef {
	if s.Name == "" || s.DAGRunID == "" {
		return ir.DAGRunRef{}
	}
	return ir.NewDAGRunRef(s.Name, s.DAGRunID)
}

type DAGRunStatusSnapshot struct {
	Root           DAGRunRefSnapshot `json:"root"`
	Parent         DAGRunRefSnapshot `json:"parent"`
	Name           string            `json:"name"`
	DAGFile        string            `json:"dag_file,omitempty"`
	Labels         []string          `json:"labels"`
	DAGRunID       string            `json:"dag_run_id"`
	AttemptID      string            `json:"attempt_id"`
	ProcGroup      string            `json:"proc_group,omitempty"`
	Status         ir.Status         `json:"status"`
	TriggerType    ir.TriggerType    `json:"trigger_type,omitempty"`
	BackfillID     string            `json:"backfill_id,omitempty"`
	Error          string            `json:"error,omitempty"`
	Log            string            `json:"log,omitempty"`
	QueuedAt       string            `json:"queued_at,omitempty"`
	StartedAt      string            `json:"started_at,omitempty"`
	FinishedAt     string            `json:"finished_at,omitempty"`
	AutoRetryCount int               `json:"auto_retry_count,omitempty"`
	AutoRetryLimit int               `json:"auto_retry_limit,omitempty"`
	// Conditions say why a queued run has not started, such as no worker
	// matching its selector.
	Conditions []ir.DAGRunCondition `json:"conditions,omitempty"`
	// ModelUsage is what the run used on models, by model. Only a final
	// snapshot holds it.
	ModelUsage []ir.ModelUsage      `json:"model_usage,omitempty"`
	Nodes      []DAGRunNodeSnapshot `json:"nodes,omitempty"`
	OnInit     *DAGRunNodeSnapshot  `json:"on_init,omitempty"`
	OnSuccess  *DAGRunNodeSnapshot  `json:"on_success,omitempty"`
	OnFailure  *DAGRunNodeSnapshot  `json:"on_failure,omitempty"`
	OnAbort    *DAGRunNodeSnapshot  `json:"on_abort,omitempty"`
	OnExit     *DAGRunNodeSnapshot  `json:"on_exit,omitempty"`
	OnWait     *DAGRunNodeSnapshot  `json:"on_wait,omitempty"`
}

func (s *DAGRunStatusSnapshot) Validate() error {
	if s == nil {
		return errors.New("eventstore: dag-run snapshot is nil")
	}
	if s.DAGRunID == "" {
		return errors.New("eventstore: invalid dag-run snapshot: missing dag_run_id")
	}
	if s.AttemptID == "" {
		return errors.New("eventstore: invalid dag-run snapshot: missing attempt_id")
	}
	if s.Name == "" {
		return errors.New("eventstore: invalid dag-run snapshot: missing name")
	}
	switch s.Status { //nolint:exhaustive // persisted DAG-run events only allow lifecycle states
	case ir.Queued, ir.Running, ir.Waiting, ir.Succeeded, ir.PartiallySucceeded, ir.Failed, ir.Aborted, ir.Rejected:
	default:
		return errors.New("eventstore: invalid dag-run snapshot: missing or unsupported status")
	}
	return nil
}

// newDAGRunStatusSnapshot returns the snapshot of status. A final snapshot,
// the one that ends a top-level run, also holds the model usage of the run
// and of its handlers, and the dependencies and model usage of its first
// MaxSnapshotDependencySteps named regular steps.
func newDAGRunStatusSnapshot(status *ir.DAGRunStatus, dagFile string, final bool) *DAGRunStatusSnapshot {
	if status == nil {
		return nil
	}
	handlerSnapshot := func(node *ir.Node) *DAGRunNodeSnapshot {
		snapshot := newDAGRunNodeSnapshot(node)
		if final && snapshot != nil {
			snapshot.ModelUsage = stepModelUsage(node.ModelUsage)
		}
		return snapshot
	}

	nodes := make([]DAGRunNodeSnapshot, 0, len(status.Nodes))
	type dependencySource struct {
		step  *ir.Step
		index int
	}
	var sources []dependencySource
	positions := map[string]int{}
	for _, node := range status.Nodes {
		snapshot := newDAGRunNodeSnapshot(node)
		if snapshot == nil {
			continue
		}
		if final && snapshot.StepName != "" && len(sources) < MaxSnapshotDependencySteps {
			snapshot.ModelUsage = stepModelUsage(node.ModelUsage)
			positions[snapshot.StepName] = len(sources)
			sources = append(sources, dependencySource{step: &node.Step, index: len(nodes)})
		}
		nodes = append(nodes, *snapshot)
	}
	for _, source := range sources {
		var seen [MaxSnapshotDependencySteps]bool
		for _, name := range source.step.AllDepends() {
			if position, ok := positions[name]; ok && !seen[position] {
				seen[position] = true
				nodes[source.index].StepDepends = append(nodes[source.index].StepDepends, sources[position].index)
			}
		}
	}

	var modelUsage []ir.ModelUsage
	if final {
		modelUsage = status.ModelUsageTotal()
	}
	return &DAGRunStatusSnapshot{
		Root:           newDAGRunRefSnapshot(status.Root),
		Parent:         newDAGRunRefSnapshot(status.Parent),
		Name:           status.Name,
		DAGFile:        dagFile,
		Labels:         append([]string{}, status.Labels...),
		DAGRunID:       status.DAGRunID,
		AttemptID:      status.AttemptID,
		ProcGroup:      status.ProcGroup,
		Status:         status.Status,
		TriggerType:    status.TriggerType,
		BackfillID:     status.BackfillID,
		Error:          status.Error,
		Log:            status.Log,
		QueuedAt:       status.QueuedAt,
		StartedAt:      status.StartedAt,
		FinishedAt:     status.FinishedAt,
		AutoRetryCount: status.AutoRetryCount,
		AutoRetryLimit: status.AutoRetryLimit,
		Conditions:     append([]ir.DAGRunCondition(nil), status.Conditions...),
		ModelUsage:     modelUsage,
		Nodes:          nodes,
		OnInit:         handlerSnapshot(status.OnInit),
		OnSuccess:      handlerSnapshot(status.OnSuccess),
		OnFailure:      handlerSnapshot(status.OnFailure),
		OnAbort:        handlerSnapshot(status.OnAbort),
		OnExit:         handlerSnapshot(status.OnExit),
		OnWait:         handlerSnapshot(status.OnWait),
	}
}

func (s *DAGRunStatusSnapshot) DAGRunStatus() *ir.DAGRunStatus {
	if s == nil {
		return nil
	}

	nodes := make([]*ir.Node, 0, len(s.Nodes))
	for _, snapshot := range s.Nodes {
		node := snapshot.Node()
		for _, position := range snapshot.StepDepends {
			if position >= 0 && position < len(s.Nodes) {
				node.Step.Depends = append(node.Step.Depends, s.Nodes[position].StepName)
			}
		}
		nodes = append(nodes, node)
	}

	return &ir.DAGRunStatus{
		Root:           s.Root.DAGRunRef(),
		Parent:         s.Parent.DAGRunRef(),
		Name:           s.Name,
		Labels:         append([]string(nil), s.Labels...),
		DAGRunID:       s.DAGRunID,
		AttemptID:      s.AttemptID,
		Status:         s.Status,
		TriggerType:    s.TriggerType,
		BackfillID:     s.BackfillID,
		ProcGroup:      s.ProcGroup,
		Error:          s.Error,
		Log:            s.Log,
		QueuedAt:       s.QueuedAt,
		StartedAt:      s.StartedAt,
		FinishedAt:     s.FinishedAt,
		AutoRetryCount: s.AutoRetryCount,
		AutoRetryLimit: s.AutoRetryLimit,
		Conditions:     append([]ir.DAGRunCondition(nil), s.Conditions...),
		Nodes:          nodes,
		OnInit:         s.OnInit.Node(),
		OnSuccess:      s.OnSuccess.Node(),
		OnFailure:      s.OnFailure.Node(),
		OnAbort:        s.OnAbort.Node(),
		OnExit:         s.OnExit.Node(),
		OnWait:         s.OnWait.Node(),
	}
}

// stepModelUsage is usage as a final snapshot holds it: the step's total of
// the MaxSnapshotStepModels models that used the most tokens, with no
// source, and the tool whose usage could not be read; nil for a step that
// used no model and ran no such tool.
func stepModelUsage(usage *ir.StepModelUsage) *ir.StepModelUsage {
	models := usage.Total()
	if len(models) == 0 && (usage == nil || usage.NotReported == "") {
		return nil
	}
	slices.SortStableFunc(models, func(a, b ir.ModelUsage) int {
		return cmp.Compare(b.InputTokens+b.OutputTokens, a.InputTokens+a.OutputTokens)
	})
	return &ir.StepModelUsage{Models: models[:min(len(models), MaxSnapshotStepModels)], NotReported: usage.NotReported}
}

func IsDAGRunEventType(kind EventKind, eventType EventType) bool {
	if kind != KindDAGRun {
		return false
	}
	switch eventType {
	case TypeDAGRunQueued,
		TypeDAGRunRunning,
		TypeDAGRunUpdated,
		TypeDAGRunWaiting,
		TypeDAGRunSucceeded,
		TypeDAGRunPartiallySucceeded,
		TypeDAGRunFailed,
		TypeDAGRunAborted,
		TypeDAGRunRejected:
		return true
	case TypeLLMUsageRecorded, TypeConnectionNeedsAttention, TypeConnectionRestored:
		return false
	default:
		return false
	}
}

func DAGRunStatusFromEvent(event *Event) (*ir.DAGRunStatus, error) {
	snapshot, err := DAGRunSnapshotFromEvent(event)
	if err != nil {
		return nil, err
	}
	return snapshot.DAGRunStatus(), nil
}

func DAGRunSnapshotFromEvent(event *Event) (*DAGRunStatusSnapshot, error) {
	if event == nil {
		return nil, errors.New("eventstore: event is nil")
	}
	if !IsDAGRunEventType(event.Kind, event.Type) {
		return nil, fmt.Errorf("eventstore: event %q is not a dag-run event", event.Type)
	}
	return dagRunSnapshotFromData(event.Data)
}

func dagRunSnapshotFromData(data map[string]any) (*DAGRunStatusSnapshot, error) {
	snapshot, err := dagRunStatusSnapshotFromData(data)
	if err != nil {
		return nil, err
	}
	if snapshot.DAGFile == "" {
		snapshot.DAGFile = dagRunFileNameFromData(data)
	}
	return snapshot, nil
}

func dagRunStatusSnapshotFromData(data map[string]any) (*DAGRunStatusSnapshot, error) {
	if len(data) == 0 {
		return nil, errors.New("eventstore: dag-run snapshot is missing")
	}

	raw, ok := data[dagRunStatusSnapshotDataKey]
	if !ok {
		raw, ok = data[notificationStatusSnapshotDataKey]
	}
	if !ok {
		return nil, errors.New("eventstore: dag-run snapshot is missing")
	}

	payload, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("eventstore: marshal dag-run snapshot: %w", err)
	}

	var snapshot DAGRunStatusSnapshot
	if err := json.Unmarshal(payload, &snapshot); err != nil {
		return nil, fmt.Errorf("eventstore: unmarshal dag-run snapshot: %w", err)
	}
	if err := snapshot.Validate(); err != nil {
		return nil, err
	}
	return &snapshot, nil
}

// IsServiceDAGEvent reports whether the event is of a run of a service DAG.
func IsServiceDAGEvent(event *Event) bool {
	if event == nil {
		return false
	}
	service, _ := event.Data[ServiceDAGDataKey].(bool)
	return service
}

func dagRunFileNameFromData(data map[string]any) string {
	if len(data) == 0 {
		return ""
	}
	raw, ok := data[DAGFileNameDataKey]
	if !ok {
		return ""
	}
	value, ok := raw.(string)
	if !ok {
		return ""
	}
	return value
}

func (s *Service) DAGRunHeadCursor(ctx context.Context) (DAGRunCursor, error) {
	if s == nil || s.store == nil {
		return DAGRunCursor{}, errors.New("eventstore: store is not configured")
	}
	if reader, ok := s.store.(DAGRunReader); ok {
		cursor, err := reader.DAGRunHeadCursor(ctx)
		if err != nil {
			return DAGRunCursor{}, err
		}
		return cursor.Normalize(), nil
	}
	return DAGRunCursor{}, errors.New("eventstore: dag-run reader is not configured")
}

func (s *Service) ReadDAGRunEvents(ctx context.Context, cursor DAGRunCursor) ([]*Event, DAGRunCursor, error) {
	if s == nil || s.store == nil {
		return nil, DAGRunCursor{}, errors.New("eventstore: store is not configured")
	}
	cursor = cursor.Normalize()
	if reader, ok := s.store.(DAGRunReader); ok {
		events, nextCursor, err := reader.ReadDAGRunEvents(ctx, cursor)
		if err != nil {
			return nil, DAGRunCursor{}, err
		}
		return events, nextCursor.Normalize(), nil
	}
	return nil, DAGRunCursor{}, errors.New("eventstore: dag-run reader is not configured")
}
