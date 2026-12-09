// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package runtime_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/untrusted"
)

// A child run that an untrusted step started has no untrusted step of its
// own, yet a step file in the work directory of the parent run cannot pass a
// symbolic link that the untrusted step could have made (Spec 103).
func TestOpenStepFileInChildRun(t *testing.T) {
	t.Parallel()
	workDir := t.TempDir()
	target := filepath.Join(t.TempDir(), "worker.txt")
	require.NoError(t, os.WriteFile(target, []byte("worker"), 0o600))
	link := filepath.Join(workDir, "result.txt")
	require.NoError(t, os.Symlink(target, link))

	ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "tool"}, "child-1", "")
	step, err := untrusted.Begin(ctx, untrusted.Request{StepName: "ask", Config: config.UntrustedConfig{IsolationOff: true}, Log: io.Discard})
	require.NoError(t, err)
	child := untrusted.ForChildRun(untrusted.WithStep(ctx, step), workDir)

	_, err = runtime.OpenStepFile(child, link, os.O_WRONLY|os.O_APPEND, 0o600)
	require.ErrorContains(t, err, "symbolic link")
	file, err := runtime.OpenStepFile(child, filepath.Join(workDir, "plain.txt"), os.O_CREATE|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	assert.NoError(t, file.Close())
}
