// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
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

// explainMissingSchema adds to err, the failed load of a DAG from the workspace
// of desc, how the file of a relative params.schema gets there. The workspace of
// an action holds all files of the action, so its err stays as it is.
func explainMissingSchema(err error, desc workspacebundle.Descriptor) error {
	params, ok := errors.AsType[*ir.ValidationError](err)
	if !ok || params.Field != "params" || desc.OriginalRef != "" {
		return err
	}
	schema, ok := errors.AsType[*ir.ValidationError](params.Err)
	if !ok || schema.Field != "schema" {
		return err
	}
	ref, _ := schema.Value.(string)
	if path := os.ExpandEnv(ref); filepath.IsAbs(path) || strings.HasPrefix(path, "~") {
		return err
	}
	return fmt.Errorf("the workspace of the run has no params.schema %q: keep the file in the working directory and list it in the dependencies of a step: %w", ref, err)
}

// remoteWorkspaceRunDir makes the folder that holds the workspace of a
// task's run. Its random name keeps another user from making it first in the
// shared temp folder.
func remoteWorkspaceRunDir(task *coordinatorv1.Task) (string, error) {
	return os.MkdirTemp("", remoteWorkspacePrefix(task))
}

func remoteWorkspacePrefix(task *coordinatorv1.Task) string {
	return fmt.Sprintf("dagu_%s_%s-", fileutil.SafeKey(task.Target), task.DagRunId)
}
