// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intake

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/artifactpath"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/logpath"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/proc"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

var (
	ErrLocalExecutionAlreadyExists = errors.New("local execution already exists")
	ErrProcAcquisitionFailed       = errors.New("failed to acquire process handle")
)

// LocalAttemptBuilder creates or resolves the attempt that a local execution
// will own.
type LocalAttemptBuilder func(context.Context) (dagrun.Attempt, error)

// LocalProcRepository is the process-repository surface needed to claim local
// execution ownership.
type LocalProcRepository interface {
	WithLock(ctx context.Context, groupName string, fn func() error) error
	Acquire(ctx context.Context, groupName string, meta proc.ProcMeta) (proc.ProcHandle, error)
	FreshEntriesByDAGName(ctx context.Context, groupName, dagName string) ([]proc.ProcEntry, error)
}

// LocalRequest describes local DAG-run intake before execution starts.
type LocalRequest struct {
	ProcRepository LocalProcRepository
	DAG            *ir.DAG
	DAGRunID       string
	DefinitionID   string

	Root         ir.DAGRunRef
	Parent       ir.DAGRunRef
	TriggerType  ir.TriggerType
	TriggerActor string

	ScheduleTime string
	// ScheduleWindow is the window the slot at ScheduleTime owns.
	ScheduleWindow ir.ScheduleWindow
	ProfileName    string

	LogBaseDir      string
	ArtifactBaseDir string

	BuildAttempt LocalAttemptBuilder

	// DAGRunRepository tells whether the run of a live process has ended.
	// Without it, every live process holds a DAG that sets restart_policy.
	DAGRunRepository *persis.DAGRunRepository
}

// LocalPreparation is the successfully prepared local execution ownership.
type LocalPreparation struct {
	Attempt dagrun.Attempt
	Proc    proc.ProcHandle
}

// PrepareLocalExecution creates or resolves the execution attempt, acquires the
// local process heartbeat, and records a failed status if heartbeat acquisition
// fails after an attempt was prepared. A run that has a status keeps its steps
// and what else it recorded. The caller resets with owed the steps that the
// execution was to run again.
//
// The caller passes the error of an execution that then fails to recordFailure,
// with what else it knows of the run. It records a failed status, so that the
// run is listed, unless the run has a status already.
func PrepareLocalExecution(ctx context.Context, req LocalRequest, owed ...ir.StatusOption) (
	prepared *LocalPreparation,
	recordFailure func(cause error, opts ...ir.StatusOption) error,
	err error,
) {
	if err := req.validate(); err != nil {
		return nil, nil, err
	}
	if req.Root.Zero() {
		req.Root = ir.NewDAGRunRef(req.DAG.Name, req.DAGRunID)
	}

	err = req.ProcRepository.WithLock(ctx, req.DAG.ProcGroup(), func() error {
		if err := req.checkServiceProcess(ctx); err != nil {
			return err
		}

		attempt, err := req.BuildAttempt(ctx)
		if err != nil {
			if errors.Is(err, dagrun.ErrDAGRunAlreadyExists) {
				return fmt.Errorf("%w: dag-run ID %s already exists for DAG %s", ErrLocalExecutionAlreadyExists, req.DAGRunID, req.DAG.Name)
			}
			return fmt.Errorf("failed to prepare execution attempt: %w", err)
		}
		if attempt == nil {
			return fmt.Errorf("attempt builder returned nil attempt")
		}
		attempt.SetDAG(req.DAG)

		handle, err := req.ProcRepository.Acquire(ctx, req.DAG.ProcGroup(), proc.ProcMeta{
			StartedAt:    time.Now().Unix(),
			Name:         req.DAG.Name,
			DAGRunID:     req.DAGRunID,
			AttemptID:    attempt.ID(),
			RootName:     req.Root.Name,
			RootDAGRunID: req.Root.ID,
		})
		if err != nil {
			if recErr := recordPreparedAttemptFailure(ctx, req, attempt, err, owed); recErr != nil {
				return errors.Join(
					fmt.Errorf("%w: %w", ErrProcAcquisitionFailed, err),
					fmt.Errorf("failed to record prepared local execution failure: %w", recErr),
				)
			}
			return fmt.Errorf("%w: %w", ErrProcAcquisitionFailed, err)
		}
		prepared = &LocalPreparation{Attempt: attempt, Proc: handle}
		return nil
	})
	if err != nil {
		if persis.IsProcLockError(err) {
			return nil, nil, fmt.Errorf("failed to lock process group: %w", err)
		}
		return nil, nil, err
	}
	return prepared, func(cause error, opts ...ir.StatusOption) error {
		// The run ended, so its failure is recorded also when ctx did.
		ctx := context.WithoutCancel(ctx)
		if recorded, err := req.recordedStatus(ctx); err != nil || recorded != nil {
			return err
		}
		return req.recordFailedStatus(ctx, prepared.Attempt, cause, opts...)
	}, nil
}

// recordedStatus returns the latest status of the run, or nil when no attempt
// of it has one. The run that a retry continues has one, and so has a run that
// was queued or that a worker runs.
func (r LocalRequest) recordedStatus(ctx context.Context) (*ir.DAGRunStatus, error) {
	if r.DAGRunRepository == nil {
		return nil, nil
	}
	run := ir.NewDAGRunRef(r.DAG.Name, r.DAGRunID)
	var attempt dagrun.Attempt
	var err error
	if r.Root.ID == r.DAGRunID {
		attempt, err = r.DAGRunRepository.FindAttempt(ctx, run)
	} else {
		attempt, err = r.DAGRunRepository.FindSubAttempt(ctx, r.Root, r.DAGRunID)
	}
	if errors.Is(err, dagrun.ErrNoStatusData) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to find the status of dag-run %s: %w", run, err)
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to read the status of dag-run %s: %w", run, err)
	}
	return status, nil
}

// checkServiceProcess refuses a root run of a DAG that sets restart_policy next to
// the live process of another run that has not ended. It runs under the process
// lock, so of two starts that race, the second sees the first.
func (r LocalRequest) checkServiceProcess(ctx context.Context) error {
	if !r.DAG.RestartPolicy.Enabled() || !r.Parent.Zero() {
		return nil
	}
	entries, err := r.ProcRepository.FreshEntriesByDAGName(ctx, r.DAG.ProcGroup(), r.DAG.Name)
	if err != nil {
		return fmt.Errorf("failed to list live runs: %w", err)
	}
	for _, entry := range entries {
		if !entry.IsRoot() || entry.Meta.DAGRunID == r.DAGRunID || r.runEnded(ctx, entry) {
			continue
		}
		return fmt.Errorf("%w: run %s of DAG %s is running", runtime.ErrServiceRunActive, entry.Meta.DAGRunID, r.DAG.Name)
	}
	return nil
}

// runEnded reports whether the attempt of a live process has a final status.
// Such a process only cleans up after its run, which the status already shows
// as ended. A run that cannot be read has not ended.
func (r LocalRequest) runEnded(ctx context.Context, entry proc.ProcEntry) bool {
	if r.DAGRunRepository == nil {
		return false
	}
	attempt, err := r.DAGRunRepository.FindAttempt(ctx, entry.DAGRun())
	if err != nil {
		return false
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil || status == nil {
		return false
	}
	return status.AttemptID == entry.Meta.AttemptID && status.Status.IsTerminal()
}

func (r LocalRequest) validate() error {
	if r.ProcRepository == nil {
		return fmt.Errorf("proc repository is required")
	}
	if r.DAG == nil {
		return fmt.Errorf("dag is required")
	}
	if r.DAGRunID == "" {
		return fmt.Errorf("dag-run ID is required")
	}
	if r.BuildAttempt == nil {
		return fmt.Errorf("attempt builder is required")
	}
	return nil
}

// recordPreparedAttemptFailure records in attempt that the run failed with
// runErr before its first step. What the run recorded stays, apart from what
// owed resets, so a later retry runs the steps that this one was to run and no
// others.
func recordPreparedAttemptFailure(
	ctx context.Context,
	req LocalRequest,
	attempt dagrun.Attempt,
	runErr error,
	owed []ir.StatusOption,
) error {
	recorded, err := req.recordedStatus(ctx)
	if err != nil {
		return err
	}
	if recorded == nil {
		return req.recordFailedStatus(ctx, attempt, runErr, req.newRunPaths(ctx)...)
	}
	if req.TriggerType == ir.TriggerTypeUnknown {
		req.TriggerType = queue.ExecutionTriggerType(recorded)
	}
	opts := []ir.StatusOption{
		ir.WithRetriedRun(recorded),
		ir.WithDAGDefinitionID(cmp.Or(req.DefinitionID, recorded.DefinitionID)),
		ir.WithRetriedSteps(recorded),
		ir.WithLogFilePath(recorded.Log),
		ir.WithArchiveDir(recorded.ArchiveDir),
	}
	return req.recordFailedStatus(ctx, attempt, runErr, append(opts, owed...)...)
}

// newRunPaths returns the log file and the artifact directory of a run that has
// none yet.
func (r LocalRequest) newRunPaths(ctx context.Context) []ir.StatusOption {
	logFile, logErr := logpath.Generate(ctx, r.LogBaseDir, r.DAG.LogDir, r.DAG.Name, r.DAGRunID)
	if logErr != nil {
		logger.Warn(ctx, "Failed to generate log file path for prepared local execution failure",
			tag.Error(logErr),
			tag.DAG(r.DAG.Name),
			tag.RunID(r.DAGRunID),
		)
	}

	archiveDir, archiveErr := localArtifactDir(ctx, r)
	if archiveErr != nil {
		logger.Warn(ctx, "Failed to generate artifact directory for prepared local execution failure",
			tag.Error(archiveErr),
			tag.DAG(r.DAG.Name),
			tag.RunID(r.DAGRunID),
		)
	}
	return []ir.StatusOption{ir.WithLogFilePath(logFile), ir.WithArchiveDir(archiveDir)}
}

// recordFailedStatus records in attempt that the run failed with cause before
// its first step.
func (r LocalRequest) recordFailedStatus(ctx context.Context, attempt dagrun.Attempt, cause error, opts ...ir.StatusOption) error {
	known := []ir.StatusOption{
		ir.WithAttemptID(attempt.ID()),
		ir.WithDAGDefinitionID(r.DefinitionID),
		ir.WithHierarchyRefs(r.Root, r.Parent),
		ir.WithFinishedAt(time.Now()),
		ir.WithError(cause.Error()),
		ir.WithWorkerID("local"),
		ir.WithTriggerType(r.TriggerType),
		ir.WithTriggerActor(r.TriggerActor),
		ir.WithRuntimeProfile(r.ProfileName, "", nil),
	}
	if r.ScheduleTime != "" {
		known = append(known, ir.WithScheduleTime(r.ScheduleTime), ir.WithScheduleWindow(r.ScheduleWindow))
	}
	status := ir.NewStatusBuilder(r.DAG).Create(r.DAGRunID, ir.Failed, 0, time.Now(), append(known, opts...)...)

	if err := attempt.Open(ctx); err != nil {
		return fmt.Errorf("failed to open attempt for failure recording: %w", err)
	}
	defer func() {
		_ = attempt.Close(ctx)
	}()

	if err := attempt.Write(ctx, status); err != nil {
		return fmt.Errorf("failed to write failed status: %w", err)
	}
	return nil
}

func localArtifactDir(ctx context.Context, req LocalRequest) (string, error) {
	if !req.DAG.ArtifactsEnabled() {
		return "", nil
	}
	return artifactpath.NewRunDir(ctx, req.ArtifactBaseDir, req.DAG.Artifacts.Dir, req.DAG.Name, req.DAGRunID, time.Now())
}
