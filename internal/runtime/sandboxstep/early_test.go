// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package sandboxstep

import (
	"context"
	"io"
	goruntime "runtime"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/owner"
)

// Dagu fetches the CLI of a step early only for a sandbox that it makes from
// the default image, and does not hold the build, which the step may not need.
func TestFetchEarly(t *testing.T) {
	host := owner.Host{Dir: t.TempDir()}
	claude := &Agent{Binary: "claude", Release: releaseOf("claude")}
	build, ok := claude.Release.Build(goruntime.GOARCH, agentcli.LibcGNU)
	require.True(t, ok)
	placeBuild(t, host, "claude", build)
	fetch := func(agent *Agent, image string) *earlyCLI {
		return fetchEarly(context.Background(), host, agent, image, io.Discard)
	}

	require.Nil(t, fetch(claude, "alpine:3.22"))
	require.Nil(t, fetch(nil, sandbox.DefaultImage))
	require.Nil(t, fetch(&Agent{Binary: "omp"}, sandbox.DefaultImage))

	early := fetch(claude, sandbox.DefaultImage)
	require.NotNil(t, early)
	require.NoError(t, early.wait(context.Background()))
	require.True(t, removeBuild(t, host))
}

// The context that opens a sandbox ends before the early download does, which
// ends with the step, or once the step finds the CLI in the sandbox.
func TestEarlyCLIEnds(t *testing.T) {
	opening, opened := context.WithCancel(context.Background())
	var ended error
	early := startEarlyCLI(opening, func(ctx context.Context) {
		<-ctx.Done()
		ended = ctx.Err()
	})
	opened()
	require.ErrorIs(t, early.wait(opening), context.Canceled)
	select {
	case <-early.done:
		t.Fatal("the download ended with the context that opened the sandbox")
	default:
	}
	early.stop()
	require.ErrorIs(t, ended, context.Canceled)
}

// A step without an early download waits for none.
func TestNoEarlyCLI(t *testing.T) {
	var early *earlyCLI
	require.NoError(t, early.wait(context.Background()))
	early.stop()
}
