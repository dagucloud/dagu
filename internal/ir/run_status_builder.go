// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
)

// StatusBuilder creates DAG-run statuses for a DAG definition.
type StatusBuilder struct {
	dag *DAG
}

// NewStatusBuilder returns a status builder for dag.
func NewStatusBuilder(dag *DAG) *StatusBuilder {
	return &StatusBuilder{dag: dag}
}

// StatusOption configures a DAG-run status during construction.
type StatusOption func(*DAGRunStatus)

// WithHierarchyRefs sets the root and parent DAG-run references.
func WithHierarchyRefs(root, parent DAGRunRef) StatusOption {
	return func(status *DAGRunStatus) {
		status.Root = root
		status.Parent = parent
	}
}

// WithAttemptID sets the attempt identifier.
func WithAttemptID(attemptID string) StatusOption {
	return func(status *DAGRunStatus) {
		status.AttemptID = attemptID
	}
}

// WithQueuedAt sets the time at which the run was queued.
func WithQueuedAt(formattedTime string) StatusOption {
	return func(status *DAGRunStatus) {
		status.QueuedAt = formattedTime
	}
}

// WithCreatedAt sets the creation time, defaulting to the current time when zero.
func WithCreatedAt(createdAt int64) StatusOption {
	return func(status *DAGRunStatus) {
		if createdAt == 0 {
			createdAt = time.Now().UnixMilli()
		}
		status.CreatedAt = createdAt
	}
}

// WithScheduleTime sets the scheduled execution time.
func WithScheduleTime(formattedTime string) StatusOption {
	return func(status *DAGRunStatus) {
		status.ScheduleTime = formattedTime
	}
}

// WithScheduleWindow sets the window the run's schedule slot owns.
func WithScheduleWindow(window ScheduleWindow) StatusOption {
	return func(status *DAGRunStatus) {
		status.IntervalStart = formatWindowInstant(window.Start)
		status.NextScheduledAt = formatWindowInstant(window.Next)
		status.ScheduleTimezone = window.Timezone
	}
}

// WithDefaultSlot marks the run's slot as the default of a run started
// without one.
func WithDefaultSlot(isDefault bool) StatusOption {
	return func(status *DAGRunStatus) {
		status.DefaultSlot = isDefault
	}
}

// WithDates sets the run's dates.
func WithDates(dates []DateValue) StatusOption {
	return func(status *DAGRunStatus) {
		status.Dates = dates
	}
}

// WithFinishedAt sets the completion time.
func WithFinishedAt(finishedAt time.Time) StatusOption {
	return func(status *DAGRunStatus) {
		status.FinishedAt = stringutil.FormatTime(finishedAt)
	}
}

// WithLogFilePath sets the DAG-run log path.
func WithLogFilePath(logFilePath string) StatusOption {
	return func(status *DAGRunStatus) {
		status.Log = logFilePath
	}
}

// WithWorkingDir sets the effective DAG-run working directory.
func WithWorkingDir(workingDir string) StatusOption {
	return func(status *DAGRunStatus) {
		status.WorkingDir = workingDir
	}
}

// WithArchiveDir sets the artifact archive directory.
func WithArchiveDir(archiveDir string) StatusOption {
	return func(status *DAGRunStatus) {
		status.ArchiveDir = archiveDir
	}
}

// WithError sets the top-level error message.
func WithError(err string) StatusOption {
	return func(status *DAGRunStatus) {
		status.Error = err
	}
}

// WithIncomplete marks an aborted run as incomplete, with the error that names
// the steps left.
func WithIncomplete(err string) StatusOption {
	return func(status *DAGRunStatus) {
		status.Incomplete = true
		status.Error = err
	}
}

// WithPreconditions initializes DAG-level precondition results.
func WithPreconditions(conditions []*Condition) StatusOption {
	return func(status *DAGRunStatus) {
		status.Preconditions = conditionResults(conditions)
	}
}

// WithPreconditionResults sets evaluated DAG-level preconditions.
func WithPreconditionResults(results []ConditionResult) StatusOption {
	return func(status *DAGRunStatus) {
		if results == nil {
			return
		}
		status.Preconditions = slices.Clone(results)
	}
}

// WithWorkerID sets the worker identifier.
func WithWorkerID(workerID string) StatusOption {
	return func(status *DAGRunStatus) {
		status.WorkerID = workerID
	}
}

// WithPIDStartedAt sets the operating-system process start time.
func WithPIDStartedAt(startedAt int64) StatusOption {
	return func(status *DAGRunStatus) {
		status.PIDStartedAt = startedAt
	}
}

// WithTriggerType sets the run trigger type.
func WithTriggerType(triggerType TriggerType) StatusOption {
	return func(status *DAGRunStatus) {
		status.TriggerType = triggerType
	}
}

// WithBackfillID sets the backfill that started the run.
func WithBackfillID(backfillID string) StatusOption {
	return func(status *DAGRunStatus) {
		status.BackfillID = backfillID
	}
}

// WithTriggerSubject sets the subject the run was started for. Nil clears it.
func WithTriggerSubject(subject *TriggerSubject) StatusOption {
	return func(status *DAGRunStatus) {
		status.TriggerSubject = subject
	}
}

// WithA2AContextID sets the A2A contextId the run was started with.
func WithA2AContextID(id string) StatusOption {
	return func(status *DAGRunStatus) {
		status.A2AContextID = id
	}
}

// WithA2AContextKey sets the authenticated A2A context key of the run.
func WithA2AContextKey(key string) StatusOption {
	return func(status *DAGRunStatus) {
		status.A2AContextKey = key
	}
}

// WithRetryDisabled marks the run as not retryable once terminal.
func WithRetryDisabled(disabled bool) StatusOption {
	return func(status *DAGRunStatus) {
		status.RetryDisabled = disabled
	}
}

// WithTriggerActor sets the attributable trigger actor.
func WithTriggerActor(actor string) StatusOption {
	return func(status *DAGRunStatus) {
		status.TriggerActor = actor
	}
}

// WithParallelItem sets the value bound to ITEM for a parallel child run.
func WithParallelItem(item string) StatusOption {
	return func(status *DAGRunStatus) {
		status.ParallelItem = item
	}
}

// WithBoundNode sets the inventory node a bound child run runs on.
func WithBoundNode(node string) StatusOption {
	return func(status *DAGRunStatus) {
		status.BoundNode = node
	}
}

// WithBoundWorker sets the worker node a run was started bound to.
func WithBoundWorker(worker string) StatusOption {
	return func(status *DAGRunStatus) {
		status.BoundWorker = worker
	}
}

// WithTargetNodes sets the nodes the run is narrowed to.
func WithTargetNodes(nodes []string) StatusOption {
	return func(status *DAGRunStatus) {
		status.TargetNodes = nodes
	}
}

// WithNodeListRecord sets what a narrowed run's steps with nodes did with
// its list.
func WithNodeListRecord(record *NodeListRecord) StatusOption {
	return func(status *DAGRunStatus) {
		status.NodeList = record
	}
}

// WithAutoRetryCount sets the current automatic retry count.
func WithAutoRetryCount(autoRetryCount int) StatusOption {
	return func(status *DAGRunStatus) {
		status.AutoRetryCount = autoRetryCount
	}
}

// WithPendingStepRetries sets parent-managed step retries awaiting scheduling.
func WithPendingStepRetries(retries []PendingStepRetry) StatusOption {
	return func(status *DAGRunStatus) {
		status.PendingStepRetries = retries
	}
}

// WithConditions sets the current DAG-run conditions.
func WithConditions(conditions []DAGRunCondition) StatusOption {
	return func(status *DAGRunStatus) {
		status.Conditions = MergeDAGRunConditions(nil, conditions...)
	}
}

// WithRuntimeProfile sets the selected runtime profile metadata.
func WithRuntimeProfile(name, resolvedAt string, entries []RuntimeProfileEntry) StatusOption {
	return func(status *DAGRunStatus) {
		status.ProfileName = name
		status.ProfileResolvedAt = resolvedAt
		status.ProfileEntries = append([]RuntimeProfileEntry(nil), entries...)
	}
}

// WithDefinitionDigest sets the digest of the YAML the run ran.
func WithDefinitionDigest(digest string) StatusOption {
	return func(status *DAGRunStatus) {
		if digest != "" {
			status.DefinitionDigest = digest
		}
	}
}

// WithDAGDefinitionID records the stable identity of the persisted DAG definition.
func WithDAGDefinitionID(id string) StatusOption {
	return func(status *DAGRunStatus) {
		if id != "" {
			status.DefinitionID = id
		}
	}
}

// WithNoReuse records whether manifest reuse is disabled.
func WithNoReuse(disabled bool) StatusOption {
	return func(status *DAGRunStatus) {
		status.NoReuse = disabled
	}
}

// WithEphemeral marks the run as one that leaves no trace.
func WithEphemeral(ephemeral bool) StatusOption {
	return func(status *DAGRunStatus) {
		status.Ephemeral = ephemeral
	}
}

// WithSkipHandlers marks the run as one that does not call the end-of-run
// handlers of the DAG.
func WithSkipHandlers(skip bool) StatusOption {
	return func(status *DAGRunStatus) {
		status.SkipHandlers = skip
	}
}

// WithReusedInputs records where the carried outputs of skipped steps come from.
func WithReusedInputs(inputs []ReusedInput) StatusOption {
	return func(status *DAGRunStatus) {
		status.ReusedInputs = append([]ReusedInput(nil), inputs...)
	}
}

// WithAnswers sets the answers to the latest commands of the run.
func WithAnswers(answers []CommandAnswer) StatusOption {
	return func(status *DAGRunStatus) {
		status.Answers = answers
	}
}

// WithAgentSessions carries Dagu-owned provider sessions across DAG-run attempts.
func WithAgentSessions(resources []AgentSessionResource) StatusOption {
	return func(status *DAGRunStatus) {
		status.AgentSessions = append([]AgentSessionResource(nil), resources...)
	}
}

// WithRetriedRun gives an attempt what all attempts of a run share, as recorded
// in retried, the status of the run that it retries. WithRetriedSteps gives it
// the steps.
func WithRetriedRun(retried *DAGRunStatus) StatusOption {
	return func(status *DAGRunStatus) {
		for _, share := range []StatusOption{
			WithQueuedAt(retried.QueuedAt),
			WithCreatedAt(retried.CreatedAt),
			WithDates(retried.Dates),
			WithBackfillID(retried.BackfillID),
			WithTriggerSubject(retried.TriggerSubject),
			WithA2AContextID(retried.A2AContextID),
			WithA2AContextKey(retried.A2AContextKey),
			WithRetryDisabled(retried.RetryDisabled),
			WithAutoRetryCount(retried.AutoRetryCount),
			WithDAGDefinitionID(retried.DefinitionID),
			WithDefinitionDigest(retried.DefinitionDigest),
			WithWorkingDir(retried.WorkingDir),
			WithParallelItem(retried.ParallelItem),
			WithBoundNode(retried.BoundNode),
			WithBoundWorker(retried.BoundWorker),
			WithTargetNodes(retried.TargetNodes),
			WithNodeListRecord(retried.NodeList),
			WithNoReuse(retried.NoReuse),
			WithEphemeral(retried.Ephemeral),
			WithSkipHandlers(retried.SkipHandlers),
			WithReusedInputs(retried.ReusedInputs),
			WithAgentSessions(retried.AgentSessions),
		} {
			share(status)
		}
		if retried.ScheduleTime != "" {
			WithScheduleTime(retried.ScheduleTime)(status)
			WithScheduleWindow(retried.ScheduleWindow())(status)
			WithDefaultSlot(retried.DefaultSlot)(status)
		}
	}
}

// WithRetriedSteps gives an attempt that has started no step the steps of
// retried, the status of the run that it retries. An attempt that ends before
// its first step so keeps what the run did, and the message that a chat step
// answers. A step retry that was pending then is what the attempt runs, so none
// is pending in it. The steps are copies, whose secrets can be masked while
// others read retried.
func WithRetriedSteps(retried *DAGRunStatus) StatusOption {
	return func(status *DAGRunStatus) {
		status.Nodes = slices.Clone(retried.Nodes)
		for i, node := range status.Nodes {
			if node != nil {
				status.Nodes[i] = new(*node)
			}
		}
		status.PendingStepRetries = []PendingStepRetry{}
	}
}

// Create builds a DAG-run status.
func (builder *StatusBuilder) Create(
	dagRunID string,
	status Status,
	pid int,
	startedAt time.Time,
	opts ...StatusOption,
) DAGRunStatus {
	result := InitialStatus(builder.dag)
	result.DAGRunID = dagRunID
	result.Status = status
	result.PID = PID(pid)
	result.StartedAt = stringutil.FormatTime(startedAt)
	result.CreatedAt = time.Now().UnixMilli()

	for _, opt := range opts {
		opt(&result)
	}
	result.AgentSessions = MergeAgentSessionResources(result.AgentSessions, result.Nodes)
	for _, handler := range result.handlerNodes() {
		result.AgentSessions = MergeAgentSessionResources(result.AgentSessions, []*Node{handler.node})
	}
	NormalizeDAGRunConditions(&result)

	if result.PendingStepRetries == nil {
		result.PendingStepRetries = PendingStepRetriesFromStatus(&result)
	}

	if result.AttemptKey == "" && result.AttemptID != "" {
		rootName := result.Root.Name
		rootID := result.Root.ID
		if rootName == "" {
			rootName = result.Name
			rootID = result.DAGRunID
		}
		result.AttemptKey = GenerateAttemptKey(
			rootName,
			rootID,
			result.Name,
			result.DAGRunID,
			result.AttemptID,
		)
	}

	return result
}
