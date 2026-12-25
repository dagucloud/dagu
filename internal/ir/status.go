// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

// Status represents the canonical lifecycle phases for a DAG execution.
type Status int

const (
	NotStarted Status = iota
	Running
	Failed
	Aborted
	Succeeded
	Queued
	PartiallySucceeded
	Waiting
	Rejected
)

// String returns the canonical lowercase token used across APIs, logs, and
// environment variables.
func (s Status) String() string {
	switch s {
	case NotStarted:
		return "not_started"
	case Running:
		return "running"
	case Failed:
		return "failed"
	case Aborted:
		return "aborted"
	case Succeeded:
		return "succeeded"
	case Queued:
		return "queued"
	case PartiallySucceeded:
		return "partially_succeeded"
	case Waiting:
		return "waiting"
	case Rejected:
		return "rejected"
	default:
		return "unknown"
	}
}

// IsActive checks if the status is active (not yet completed).
// This includes running, queued, and waiting executions.
func (s Status) IsActive() bool {
	return s == Running || s == Queued || s == Waiting
}

// IsTerminal checks if the status is final: the run has finished and will not
// change again. A waiting run is not final, since it resumes once its waiting
// steps are resolved. Statuses not listed here are not terminal.
func (s Status) IsTerminal() bool {
	switch s {
	case Failed, Aborted, Succeeded, PartiallySucceeded, Rejected:
		return true
	case NotStarted, Running, Queued, Waiting:
		return false
	default:
		return false
	}
}

// IsSuccess checks if the status indicates a successful execution.
func (s Status) IsSuccess() bool {
	return s == Succeeded || s == PartiallySucceeded
}

// IsWaiting checks if the status requires manual action before it can continue.
func (s Status) IsWaiting() bool {
	return s == Waiting
}

// NodeStatus represents the canonical lifecycle phases for an individual node.
type NodeStatus int

const (
	// Keep numeric values stable because NodeStatus is persisted in run status
	// snapshots and older files/tests depend on the historical encoding.
	NodeNotStarted         NodeStatus = 0
	NodeRunning            NodeStatus = 1
	NodeFailed             NodeStatus = 2
	NodeAborted            NodeStatus = 3
	NodeSucceeded          NodeStatus = 4
	NodeSkipped            NodeStatus = 5
	NodePartiallySucceeded NodeStatus = 6
	NodeWaiting            NodeStatus = 7
	NodeRejected           NodeStatus = 8
	NodeRetrying           NodeStatus = 9
	// NodeOnHold is a step that a person holds, and that its run has reached.
	NodeOnHold NodeStatus = 10
)

// IsSuccess checks if the node status indicates a successful execution.
func (s NodeStatus) IsSuccess() bool {
	return s == NodeSucceeded || s == NodePartiallySucceeded
}

// IsWaiting checks if the node status requires manual action before it can
// continue: an answer to the step, or the release of a step on hold.
func (s NodeStatus) IsWaiting() bool {
	return s == NodeWaiting || s == NodeOnHold
}

// IsDone checks if the node has completed (success, failure, skipped, aborted, rejected, or partially succeeded).
func (s NodeStatus) IsDone() bool {
	return s == NodeSucceeded ||
		s == NodeFailed ||
		s == NodeSkipped ||
		s == NodeAborted ||
		s == NodePartiallySucceeded ||
		s == NodeRejected
}

// String returns the canonical lowercase token for the node lifecycle phase.
func (s NodeStatus) String() string {
	switch s {
	case NodeNotStarted:
		return "not_started"
	case NodeRunning:
		return "running"
	case NodeRetrying:
		return "retrying"
	case NodeFailed:
		return "failed"
	case NodeAborted:
		return "aborted"
	case NodeSucceeded:
		return "succeeded"
	case NodeSkipped:
		return "skipped"
	case NodePartiallySucceeded:
		return "partially_succeeded"
	case NodeWaiting:
		return "waiting"
	case NodeRejected:
		return "rejected"
	case NodeOnHold:
		return "on_hold"
	default:
		return "unknown"
	}
}

// TriggerType represents how a DAG run was initiated.
type TriggerType int

const (
	TriggerTypeUnknown TriggerType = iota
	TriggerTypeScheduler
	TriggerTypeManual
	TriggerTypeWebhook
	TriggerTypeSubDAG
	TriggerTypeRetry
	TriggerTypeCatchUp
	// TriggerTypeFile is a run started by a file arriving in a watched folder.
	TriggerTypeFile
	TriggerTypeRestart
	// TriggerTypeBackfill is a run a backfill started for a past slot. Its
	// retries keep this type.
	TriggerTypeBackfill
	// TriggerTypeA2A is a run an authorized A2A client started by SendMessage.
	TriggerTypeA2A
)

// String returns the canonical lowercase token for the trigger type.
func (t TriggerType) String() string {
	switch t {
	case TriggerTypeUnknown:
		return "unknown"
	case TriggerTypeScheduler:
		return "scheduler"
	case TriggerTypeManual:
		return "manual"
	case TriggerTypeWebhook:
		return "webhook"
	case TriggerTypeSubDAG:
		return "subdag"
	case TriggerTypeRetry:
		return "retry"
	case TriggerTypeCatchUp:
		return "catchup"
	case TriggerTypeFile:
		return "file"
	case TriggerTypeRestart:
		return "restart"
	case TriggerTypeBackfill:
		return "backfill"
	case TriggerTypeA2A:
		return "a2a"
	default:
		return "unknown"
	}
}

// ParseTriggerType parses a string into a TriggerType.
func ParseTriggerType(s string) TriggerType {
	switch s {
	case "scheduler":
		return TriggerTypeScheduler
	case "manual":
		return TriggerTypeManual
	case "webhook":
		return TriggerTypeWebhook
	case "subdag":
		return TriggerTypeSubDAG
	case "retry":
		return TriggerTypeRetry
	case "catchup":
		return TriggerTypeCatchUp
	case "file":
		return TriggerTypeFile
	case "restart":
		return TriggerTypeRestart
	case "backfill":
		return TriggerTypeBackfill
	case "a2a":
		return TriggerTypeA2A
	default:
		return TriggerTypeUnknown
	}
}
