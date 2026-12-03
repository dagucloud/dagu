// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package intake

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/artifactpath"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/logpath"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/queue"
)

// QueueRequest describes a DAG-run intake operation that persists a queued
// attempt before publishing the queue item.
type QueueRequest struct {
	DAGRunRepository *persis.DAGRunRepository
	QueueStore       queue.QueueStore
	DAG              *ir.DAG
	DAGRunID         string

	QueueName string

	LogBaseDir      string
	ArtifactBaseDir string

	Root         ir.DAGRunRef
	Parent       ir.DAGRunRef
	TriggerType  ir.TriggerType
	TriggerActor string
	ParallelItem string
	ScheduleTime string
	// ScheduleWindow is the window the slot at ScheduleTime owns.
	ScheduleWindow ir.ScheduleWindow
	// Dates are the run's dates. When nil, the run resolves them as it
	// starts.
	Dates []ir.DateValue
	// DefaultSlot marks ScheduleTime as the default slot of a run that
	// named none.
	DefaultSlot  bool
	ProfileName  string
	DefinitionID string
	NoReuse      bool
	// BackfillID names the backfill the run belongs to, which also gives
	// the run low queue priority.
	BackfillID string
	// TriggerSubject and RetryDisabled are run ownership attributes kept by
	// every later attempt.
	TriggerSubject *ir.TriggerSubject
	RetryDisabled  bool
	// TargetNodes narrows the run's steps with nodes to the nodes it names.
	TargetNodes []string
	// BoundWorker is the worker node the run is bound to (BoundWorker), or
	// empty.
	BoundWorker string

	AttemptOptions persis.DAGRunCreateAttemptOptions

	// ProceedOnStatusCloseErr preserves legacy CLI enqueue behavior: publish
	// the queue item after best-effort close so readers can see the queued status.
	ProceedOnStatusCloseErr bool

	Now func() time.Time
}

// QueuedRun is the result of successful DAG-run queue intake.
type QueuedRun struct {
	DAGRun      ir.DAGRunRef
	Attempt     dagrun.Attempt
	Status      ir.DAGRunStatus
	QueueName   string
	LogFile     string
	ArtifactDir string
	// StatusCloseErr is set only when ProceedOnStatusCloseErr allowed intake
	// to continue after the status attempt close failed.
	StatusCloseErr error
}

// EnqueueRun creates a queued DAG-run attempt, writes the queued status, closes
// the attempt, then publishes the queue item. If a step before the status is
// written fails, the created attempt is rolled back. When the queue store
// records admissions, a run whose status is written is kept, and a failed
// publication is left to queue.RepairAdmissions; with any other queue store, a
// failed publication rolls the run back.
func EnqueueRun(ctx context.Context, req QueueRequest) (*QueuedRun, error) {
	if err := req.validate(); err != nil {
		return nil, err
	}

	now := req.now()
	dagRun := ir.NewDAGRunRef(req.DAG.Name, req.DAGRunID)
	queueName := req.queueName()

	logFile, err := logpath.Generate(ctx, req.LogBaseDir, req.DAG.LogDir, req.DAG.Name, req.DAGRunID)
	if err != nil {
		return nil, fmt.Errorf("failed to generate log file name: %w", err)
	}

	artifactDir, err := runArtifactDir(ctx, req.ArtifactBaseDir, req.DAG, req.DAGRunID)
	if err != nil {
		return nil, err
	}

	attempt, err := req.DAGRunRepository.CreateAttempt(ctx, req.DAG, now, req.DAGRunID, req.AttemptOptions)
	if err != nil {
		return nil, fmt.Errorf("failed to create queued DAG run: %w", err)
	}

	committed := false
	defer func() {
		if committed {
			return
		}
		if rmErr := req.DAGRunRepository.RemoveDAGRun(context.WithoutCancel(ctx), dagRun, persis.DAGRunRemoveOptions{}); rmErr != nil {
			logger.Error(ctx, "Failed to rollback queued DAG run",
				tag.DAG(req.DAG.Name),
				tag.RunID(req.DAGRunID),
				tag.Error(rmErr),
			)
		}
	}()

	status := queuedStatus(req, dagRun, attempt.ID(), logFile, artifactDir, now)
	admissions, recoverable := req.QueueStore.(queue.AdmissionStore)
	var admission queue.Admission
	if recoverable {
		// Recorded before the status, so every run recorded as queued has an
		// admission the scheduler can publish.
		admission = queue.NewAdmission(queueName, &status)
		if err := admissions.RecordAdmission(ctx, admission); err != nil {
			return nil, fmt.Errorf("failed to record queue admission: %w", err)
		}
	}
	writeResult, err := writeQueuedStatus(ctx, attempt, status, req.ProceedOnStatusCloseErr)
	if err != nil {
		return nil, err
	}

	if recoverable {
		publishAdmission(ctx, req, admissions, admission)
	} else if err := req.QueueStore.Enqueue(ctx, queueName, queue.PriorityOf(&status), dagRun); err != nil {
		return nil, joinCloseAndEnqueue(
			wrapCloseErr(writeResult.closeErr),
			fmt.Errorf("failed to enqueue DAG run: %w", err),
		)
	}
	committed = true

	return &QueuedRun{
		DAGRun:         dagRun,
		Attempt:        attempt,
		Status:         status,
		QueueName:      queueName,
		LogFile:        logFile,
		ArtifactDir:    artifactDir,
		StatusCloseErr: writeResult.closeErr,
	}, nil
}

// publishAdmission puts a recorded run on its queue. A request for the same
// run ID may have been refused since the run was recorded, so a failure keeps
// the run, and its admission stays recorded for the scheduler to publish.
func publishAdmission(ctx context.Context, req QueueRequest, store queue.AdmissionStore, admission queue.Admission) {
	if err := queue.PublishAdmission(ctx, req.DAGRunRepository, store, admission); err != nil {
		logger.Warn(ctx, "Failed to publish queued DAG run; the scheduler will publish it",
			tag.DAG(req.DAG.Name),
			tag.RunID(req.DAGRunID),
			tag.Error(err),
		)
		return
	}
	if err := store.ForgetAdmission(ctx, admission); err != nil {
		logger.Warn(ctx, "Failed to forget published queue admission",
			tag.DAG(req.DAG.Name),
			tag.RunID(req.DAGRunID),
			tag.Error(err),
		)
	}
}

func (r QueueRequest) validate() error {
	if r.DAGRunRepository == nil {
		return fmt.Errorf("DAG-run repository is required")
	}
	if r.QueueStore == nil {
		return fmt.Errorf("queue store is required")
	}
	if r.DAG == nil {
		return fmt.Errorf("dag is required")
	}
	if r.DAGRunID == "" {
		return fmt.Errorf("dag-run ID is required")
	}
	return nil
}

func (r QueueRequest) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r QueueRequest) queueName() string {
	if r.QueueName != "" {
		return r.QueueName
	}
	return r.DAG.ProcGroup()
}

func runArtifactDir(ctx context.Context, baseDir string, dag *ir.DAG, dagRunID string) (string, error) {
	if !dag.ArtifactsEnabled() {
		return "", nil
	}

	dir, err := artifactpath.NewRunDir(ctx, baseDir, dag.Artifacts.Dir, dag.Name, dagRunID, time.Now())
	if err != nil {
		return "", fmt.Errorf("failed to generate artifact directory: %w", err)
	}
	return dir, nil
}

func queuedStatus(req QueueRequest, dagRun ir.DAGRunRef, attemptID, logFile, archiveDir string, now time.Time) ir.DAGRunStatus {
	root := req.Root
	if root.Zero() {
		root = dagRun
	}

	opts := []ir.StatusOption{
		ir.WithLogFilePath(logFile),
		ir.WithArchiveDir(archiveDir),
		ir.WithAttemptID(attemptID),
		ir.WithPreconditions(req.DAG.Preconditions),
		ir.WithQueuedAt(stringutil.FormatTime(now)),
		ir.WithHierarchyRefs(root, req.Parent),
		ir.WithTriggerType(req.TriggerType),
		ir.WithTriggerActor(req.TriggerActor),
		ir.WithParallelItem(req.ParallelItem),
		ir.WithRuntimeProfile(req.ProfileName, "", nil),
		ir.WithDAGDefinitionID(req.DefinitionID),
		ir.WithNoReuse(req.NoReuse),
		ir.WithEphemeral(req.AttemptOptions.Ephemeral),
		ir.WithBackfillID(req.BackfillID),
		ir.WithTriggerSubject(req.TriggerSubject),
		ir.WithRetryDisabled(req.RetryDisabled),
		ir.WithTargetNodes(req.TargetNodes),
		ir.WithBoundWorker(req.BoundWorker),
	}
	if req.ScheduleTime != "" {
		opts = append(opts, ir.WithScheduleTime(req.ScheduleTime), ir.WithScheduleWindow(req.ScheduleWindow))
	}
	opts = append(opts, ir.WithDates(req.Dates), ir.WithDefaultSlot(req.DefaultSlot))

	return ir.NewStatusBuilder(req.DAG).Create(req.DAGRunID, ir.Queued, 0, time.Time{}, opts...)
}

// queuedStatusWriteResult captures non-fatal status write side effects.
type queuedStatusWriteResult struct {
	// closeErr is set when closing the status attempt failed but the request
	// allowed queue publication to continue.
	closeErr error
}

func writeQueuedStatus(ctx context.Context, attempt dagrun.Attempt, status ir.DAGRunStatus, proceedOnCloseErr bool) (queuedStatusWriteResult, error) {
	if err := attempt.Open(ctx); err != nil {
		return queuedStatusWriteResult{}, fmt.Errorf("failed to open queued DAG run: %w", err)
	}
	if err := attempt.Write(ctx, status); err != nil {
		_ = attempt.Close(ctx)
		return queuedStatusWriteResult{}, fmt.Errorf("failed to save queued DAG run status: %w", err)
	}
	if err := attempt.Close(ctx); err != nil {
		if proceedOnCloseErr {
			return queuedStatusWriteResult{closeErr: err}, nil
		}
		return queuedStatusWriteResult{}, fmt.Errorf("failed to close queued DAG run: %w", err)
	}
	return queuedStatusWriteResult{}, nil
}

func wrapCloseErr(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("failed to close queued DAG run: %w", err)
}

func joinCloseAndEnqueue(closeErr, enqueueErr error) error {
	if closeErr == nil {
		return enqueueErr
	}
	return errors.Join(closeErr, enqueueErr)
}
