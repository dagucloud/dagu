// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package sandboxstep

import (
	"context"
	"io"
	"path/filepath"
	goruntime "runtime"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/clicache"
	"github.com/dagucloud/dagu/v2/internal/sandbox/owner"
)

// Dagu fetches the CLI of a step early only for a sandbox that it makes from
// the default image, in the build for the C library of that image, and holds
// the build until the step ends.
func TestFetchEarly(t *testing.T) {
	host := owner.Host{Dir: t.TempDir()}
	claude := &Agent{Binary: "claude", Release: releaseOf("claude")}
	build, ok := claude.Release.Build(goruntime.GOARCH, agentcli.LibcGNU)
	require.True(t, ok)
	placeBuild(t, host, "claude", build)
	fetch := func(agent *Agent, image string) *earlyCLI {
		return fetchEarly(context.Background(), host, owner.Namespace{}, agent, image, io.Discard)
	}

	require.Nil(t, fetch(claude, "alpine:3.22"))
	require.Nil(t, fetch(nil, sandbox.DefaultImage))
	require.Nil(t, fetch(&Agent{Binary: "omp"}, sandbox.DefaultImage))

	early := fetch(claude, sandbox.DefaultImage)
	require.NoError(t, early.wait(context.Background()))
	require.Equal(t, filepath.Join(host.Dir, "clis", build.SHA256, "claude"), early.held.Program)
	require.False(t, removeBuild(t, host))
	require.NoError(t, early.close())
	require.True(t, removeBuild(t, host))
}

// The context that opens a sandbox ends before the early download does. Only
// the end of the step, or a CLI that the sandbox has, ends the download.
func TestEarlyCLIEnds(t *testing.T) {
	for name, end := range map[string]func(*earlyCLI){
		"close": func(e *earlyCLI) { require.NoError(t, e.close()) },
		"stop":  (*earlyCLI).stop,
	} {
		t.Run(name, func(t *testing.T) {
			opening, opened := context.WithCancel(context.Background())
			var ended error
			early := startEarlyCLI(opening, func(ctx context.Context) (*clicache.Held, error) {
				<-ctx.Done()
				ended = ctx.Err()
				return nil, ended
			})
			opened()
			require.ErrorIs(t, early.wait(opening), context.Canceled)
			select {
			case <-early.done:
				t.Fatal("the download ended with the context that opened the sandbox")
			default:
			}
			end(early)
			require.ErrorIs(t, ended, context.Canceled)
		})
	}
}

// A step without an early download waits for none.
func TestNoEarlyCLI(t *testing.T) {
	var early *earlyCLI
	require.NoError(t, early.wait(context.Background()))
	early.stop()
	require.NoError(t, early.close())
}
