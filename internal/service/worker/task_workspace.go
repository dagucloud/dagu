// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/runtime/untrusted"
	"github.com/dagucloud/dagu/v2/internal/runtime/workspacebundle"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

type taskWorkspace struct {
	dir     string
	dagFile string
	desc    workspacebundle.Descriptor
	archive []byte
}

func taskWorkspaceDir(runDir string) string {
	return filepath.Join(runDir, "workspace")
}

func taskWorkspaceDescriptor(task *coordinatorv1.Task) (workspacebundle.Descriptor, bool, error) {
	if task == nil || strings.TrimSpace(task.WorkspaceBundleDigest) == "" {
		return workspacebundle.Descriptor{}, false, nil
	}
	if !workspacebundle.ValidDigest(task.WorkspaceBundleDigest) {
		return workspacebundle.Descriptor{}, false, fmt.Errorf("invalid workspace bundle digest %q", task.WorkspaceBundleDigest)
	}
	dagPath, err := workspacebundle.NormalizeRelativePath(task.WorkspaceBundleDagPath)
	if err != nil {
		return workspacebundle.Descriptor{}, false, fmt.Errorf("invalid workspace bundle DAG path: %w", err)
	}
	if task.WorkspaceBundleSize <= 0 {
		return workspacebundle.Descriptor{}, false, fmt.Errorf("workspace bundle size is required")
	}
	return workspacebundle.Descriptor{
		Digest:      task.WorkspaceBundleDigest,
		Size:        task.WorkspaceBundleSize,
		DAGPath:     dagPath,
		OriginalRef: task.WorkspaceBundleOriginalRef,
		ResolvedRef: task.WorkspaceBundleResolvedRef,
	}, true, nil
}

func materializeTaskWorkspace(
	ctx context.Context,
	task *coordinatorv1.Task,
	client workspacebundle.Client,
	workDir string,
) (*taskWorkspace, error) {
	desc, ok, err := taskWorkspaceDescriptor(task)
	if err != nil || !ok {
		return nil, err
	}
	if client == nil {
		return nil, fmt.Errorf("coordinator client does not support workspace bundles")
	}
	data, err := client.GetWorkspaceBundle(ctx, desc.Digest)
	if err != nil {
		return nil, fmt.Errorf("download workspace bundle %s: %w", desc.Digest, err)
	}
	if int64(len(data)) != desc.Size {
		return nil, fmt.Errorf("workspace bundle size mismatch: got %d, want %d", len(data), desc.Size)
	}
	if err := workspacebundle.Extract(data, workDir, desc, workspacebundle.DefaultLimits()); err != nil {
		extractErr := fmt.Errorf("extract workspace bundle %s: %w", desc.Digest, err)
		if cleanupErr := os.RemoveAll(workDir); cleanupErr != nil {
			return nil, errors.Join(extractErr, fmt.Errorf("cleanup workspace %q: %w", workDir, cleanupErr))
		}
		return nil, extractErr
	}
	return &taskWorkspace{
		dir:     workDir,
		dagFile: filepath.Join(workDir, filepath.FromSlash(desc.DAGPath)),
		desc:    desc,
		archive: data,
	}, nil
}

// remoteWorkspacePrivateDir makes the private folder of a task's run, which
// holds its workspace and files of the run only (Spec 103), and returns it
// with its file info for the cleanup. Its random name keeps another user from
// making it first in the shared temp folder, which no other user may be able
// to replace with the isolation of sandbox.
func remoteWorkspacePrivateDir(task *coordinatorv1.Task, sandbox config.SandboxConfig) (string, os.FileInfo, error) {
	if err := untrusted.CheckTempDir(sandbox); err != nil {
		return "", nil, err
	}
	dir, err := os.MkdirTemp("", remoteWorkspacePrefix(task))
	if err != nil {
		return "", nil, err
	}
	made, err := os.Lstat(dir)
	if err != nil {
		return "", nil, err
	}
	return dir, made, nil
}

func remoteWorkspacePrefix(task *coordinatorv1.Task) string {
	return fmt.Sprintf("dagu_%s_%s-", fileutil.SafeKey(task.Target), task.DagRunId)
}
