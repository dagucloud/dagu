// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux && !darwin

package sandboxstep

import (
	"context"
	"io"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// A sandboxed step fails before its command on a system that runs no
// sandbox.
func TestOpenRefusesHost(t *testing.T) {
	ctx := config.WithConfig(context.Background(), &config.Config{
		Sandbox: config.SandboxConfig{MaxMemory: 8 << 30},
	})
	step := ir.Step{Name: "build", Sandbox: &ir.Sandbox{Image: "alpine", CPUs: 1, Memory: 1 << 30, Disk: 1 << 30}}
	ctx = runtime.NewContext(ctx, &ir.DAG{Name: "host"}, "run-1", "")
	ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))

	_, err := Open(ctx, io.Discard, "")
	var hostErr *sandbox.HostError
	require.ErrorAs(t, err, &hostErr)
	require.True(t, hostErr.Unsupported, err.Error())
}
