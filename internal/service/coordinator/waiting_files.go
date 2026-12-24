// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/runtime/workspacebundle"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// waitingBundleFile holds, in the server's directory of a run, the workspace
// bundle that the run last waited with.
const waitingBundleFile = ".dagu-waiting-bundle.tar.gz"

const (
	waitingBundleMissingMessage = "The files that this run waited with are not stored, so it goes on with the current files, which may differ from the reviewed ones"
	waitingBundleUsedMessage    = "The files changed since this run waited for a person, and it goes on with the files that it waited with, not with the changed ones"
)

// keepWaitingBundle keeps the workspace bundle of lease for a run that starts
// to wait, so that what a person reviews is what runs then. The bundle store
// drops a bundle that no task or lease has named for a while. A failure does
// not stop the run from waiting.
func (h *Handler) keepWaitingBundle(ctx context.Context, runStatus *ir.DAGRunStatus, lease *dispatch.DAGRunLease) {
	// A sub DAG-run in the process of its caller has the lease of that caller.
	if runStatus.Status != ir.Waiting || lease == nil || lease.WorkspaceBundleDigest == "" ||
		lease.DAGRun.ID != runStatus.DAGRunID || h.workspaceBundleStore == nil {
		return
	}
	if err := h.saveWaitingBundle(ctx, runStatus, lease.WorkspaceBundleDigest); err != nil {
		logger.Error(ctx, "Failed to store the files of a waiting run",
			tag.DAG(runStatus.Name), tag.RunID(runStatus.DAGRunID), tag.Error(err))
	}
}

func (h *Handler) saveWaitingBundle(ctx context.Context, runStatus *ir.DAGRunStatus, digest string) error {
	path, err := h.waitingBundlePath(ctx, runStatus)
	if err != nil {
		return err
	}
	// The bundle of an earlier wait must not outlive a failure below.
	if err := fileutil.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove the earlier workspace bundle: %w", err)
	}
	bundle, _, err := h.workspaceBundleStore.Open(ctx, digest)
	if err != nil {
		return err
	}
	defer func() { _ = bundle.Close() }()
	if err := os.Link(bundle.Name(), path); err == nil {
		return nil
	}
	// The run's directory can be on another volume than the store.
	data, err := io.ReadAll(bundle)
	if err != nil {
		return fmt.Errorf("read workspace bundle: %w", err)
	}
	return fileutil.WriteFileAtomic(path, data, 0o600)
}

// restoreWaitingBundle gives a task that usesWaitedFiles the files that its run
// waited with, in place of the current ones that it carries, and warns when
// they differ. Without them, the task keeps the current files, with a warning
// when the run did wait.
func (h *Handler) restoreWaitingBundle(ctx context.Context, task *coordinatorv1.Task) error {
	if task.WorkspaceBundleDigest == "" || h.workspaceBundleStore == nil || h.stores(ctx).DAGRunRepository == nil {
		return nil
	}
	previous, err := retriedStatus(task)
	if err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	if !usesWaitedFiles(previous) {
		return nil
	}
	path, err := h.waitingBundlePath(ctx, previous)
	if err != nil {
		return status.Error(codes.Internal, err.Error())
	}
	bundle, err := os.Open(path) //nolint:gosec // path is in the run's own directory.
	if errors.Is(err, fs.ErrNotExist) {
		if !goesOnAfterWait(previous) {
			return nil
		}
		return warnOfFiles(ctx, task, previous, waitingBundleMissingMessage)
	}
	if err != nil {
		return status.Error(codes.Internal, "failed to open the files of a waiting run: "+err.Error())
	}
	defer func() { _ = bundle.Close() }()
	hash := sha256.New()
	size, err := io.Copy(hash, bundle)
	if err == nil {
		_, err = bundle.Seek(0, io.SeekStart)
	}
	desc := workspacebundle.Descriptor{Digest: hex.EncodeToString(hash.Sum(nil)), Size: size}
	if err == nil && desc.Digest == task.WorkspaceBundleDigest {
		return nil
	}
	if err == nil {
		err = h.workspaceBundleStore.PutReader(ctx, desc, bundle)
	}
	if err != nil {
		return status.Error(codes.Internal, "failed to restore the files of a waiting run: "+err.Error())
	}
	task.WorkspaceBundleDigest, task.WorkspaceBundleSize = desc.Digest, desc.Size
	return warnOfFiles(ctx, task, previous, waitingBundleUsedMessage)
}

// dropWaitingBundle removes the files that the run of task waited with once a
// retry takes the current ones, so that no later step retry uses them.
func (h *Handler) dropWaitingBundle(ctx context.Context, task *coordinatorv1.Task) {
	previous, err := retriedStatus(task)
	if err != nil || previous.DAGRunID == "" || task.WorkspaceBundleDigest == "" || usesWaitedFiles(previous) {
		return
	}
	path, err := h.waitingBundlePath(ctx, previous)
	if err == nil {
		err = fileutil.Remove(path)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		logger.Error(ctx, "Failed to remove the files that a run waited with",
			tag.DAG(previous.Name), tag.RunID(previous.DAGRunID), tag.Error(err))
	}
}

// warnOfFiles logs message, and has the worker of task write it to the run's
// log, where the worker's output replaces what the coordinator writes. The
// condition is only in the status that the task carries.
func warnOfFiles(ctx context.Context, task *coordinatorv1.Task, previous *ir.DAGRunStatus, message string) error {
	logger.Warn(ctx, message, tag.DAG(previous.Name), tag.RunID(previous.DAGRunID))
	previous.Conditions = []ir.DAGRunCondition{ir.NewDAGRunCondition(ir.DAGRunConditionRunnable,
		ir.DAGRunConditionStatusTrue, "FilesOfWait", message, time.Now())}
	encoded, err := convert.DAGRunStatusToProto(previous)
	if err != nil {
		return status.Error(codes.Internal, "failed to encode the previous status of a waiting run: "+err.Error())
	}
	task.PreviousStatus = encoded
	return nil
}

// usesWaitedFiles reports whether a retry of the run of previous uses the files
// that the run waited with, if it did wait. A step retry that the caller of a
// sub DAG-run queued does so too, as no person acts before it.
func usesWaitedFiles(previous *ir.DAGRunStatus) bool {
	return goesOnAfterWait(previous) || len(ir.PendingStepRetriesFromStatus(previous)) > 0
}

// goesOnAfterWait reports whether the run of previous goes on after a person
// acted, or a step of it still waits for one.
func goesOnAfterWait(previous *ir.DAGRunStatus) bool {
	return previous.Status == ir.Waiting || (previous.Status == ir.Queued && previous.Resume) ||
		slices.ContainsFunc(previous.Nodes, func(node *ir.Node) bool { return node != nil && node.Status == ir.NodeWaiting })
}

func (h *Handler) waitingBundlePath(ctx context.Context, runStatus *ir.DAGRunStatus) (string, error) {
	dir, err := h.stores(ctx).DAGRunRepository.MaterializeWorkDir(ctx,
		dagrun.WorkDirRef{RootDAGRun: runStatus.Root, DAGRun: runStatus.DAGRun()})
	if err == nil && dir == "" {
		err = errors.New("the server has no directory for it")
	}
	if err != nil {
		return "", fmt.Errorf("find the directory of the run: %w", err)
	}
	return filepath.Join(dir, waitingBundleFile), nil
}
