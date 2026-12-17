// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

// RetryExecution identifies one execution of a run. A direct dispatch owns
// its attempt ID. An admitted queue retry owns its queue timestamp and can
// keep its source attempt ID on a worker or create a new one locally.
type RetryExecution struct {
	AttemptID string
	QueuedAt  string
}

// RetryExecution returns the retry identity recorded by this status.
func (st DAGRunStatus) RetryExecution() RetryExecution {
	execution := RetryExecution{AttemptID: st.AttemptID}
	// Old directly held retries recorded a queue timestamp with no trigger.
	if !st.DispatchHeld && (st.TriggerType == TriggerTypeRetry || st.TriggerType == TriggerTypeBackfill) {
		execution.QueuedAt = st.QueuedAt
	}
	return execution
}

// Matches reports whether observed describes the execution being awaited.
func (e RetryExecution) Matches(observed RetryExecution) bool {
	if e.QueuedAt != "" {
		return e.QueuedAt == observed.QueuedAt
	}
	return observed.QueuedAt == "" && e.AttemptID == observed.AttemptID
}

// SameRetrySource checks a snapshot before using it for another admission.
// The physical source attempt must still own the checkpoint.
func (st DAGRunStatus) SameRetrySource(source DAGRunStatus) bool {
	return st.Status == source.Status && st.QueuedAt == source.QueuedAt &&
		st.RetryExecution() == source.RetryExecution()
}
