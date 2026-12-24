// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux

package sandboxstep

import (
	"context"
	"io"
	goruntime "runtime"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

// A sandboxed step fails before its command off Linux, also on macOS, where
// a sandbox starts but the files of the step would follow the symbolic links
// that its programs put in a shared folder.
func TestOpenRefusesHost(t *testing.T) {
	ctx := config.WithConfig(context.Background(), &config.Config{
		SandboxEnabled: true,
		Sandbox:        config.SandboxConfig{MaxMemory: 8 << 30},
	})
	step := ir.Step{Name: "build", Sandbox: &ir.Sandbox{Image: "alpine", CPUs: 1, Memory: 1 << 30, Disk: 1 << 30}}
	ctx = runtime.NewContext(ctx, &ir.DAG{Name: "host"}, "run-1", "")
	ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))

	_, err := Open(ctx, io.Discard)
	require.EqualError(t, err, "sandboxes do not run on "+goruntime.GOOS+" yet; they run on Linux")
}
