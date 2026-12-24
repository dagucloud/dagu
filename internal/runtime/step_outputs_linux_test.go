// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

// A program of a sandbox can put a symbolic link in place of the output file,
// which must not lead the host to read another of its files. Sandboxes run on
// Linux only.
func TestSandboxedStepOutputRefusesSymbolicLink(t *testing.T) {
	hostFile := filepath.Join(t.TempDir(), "host")
	require.NoError(t, os.WriteFile(hostFile, []byte("image_tag=leaked\n"), 0o600))
	var linked bool
	executorType := registerOutputExecutor(t, registry.ExecutorCapabilities{Sandbox: true}, func(ctx context.Context, _ *declaredOutputExecutor) error {
		outputPath := outputFilePathFromContext(t, ctx)
		if err := os.Remove(outputPath); err != nil {
			return err
		}
		if err := os.Symlink(hostFile, outputPath); err != nil {
			return err
		}
		linked = true
		return nil
	})
	node := newSandboxedOutputNode(t, executorType)
	ctx := runtime.NewContext(context.Background(), &ir.DAG{}, "run-1", "dag.log")

	err := runtime.NewStepExecutor().Execute(ctx, node)
	require.True(t, linked)
	require.ErrorContains(t, err, "is a symbolic link")
	require.Nil(t, node.State().StepOutputsValue)
}
