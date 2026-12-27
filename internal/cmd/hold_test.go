// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"errors"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/stretchr/testify/require"
)

// A release that resumes the run in the foreground always runs the resume, and
// tells of the release only once the resume cannot undo it anymore.
func TestReleaseResumesRun(t *testing.T) {
	t.Parallel()
	held := func(t *testing.T) *chatFixture {
		f := newChatFixture(t)
		nodes := chatTestNodes()
		nodes[0].Status, nodes[0].Hold = ir.NodeOnHold, &ir.StepHold{By: "alice"}
		f.writeRun(t, chatTestRoot, ir.DAGRunRef{}, nodes)
		return f
	}

	t.Run("Released", func(t *testing.T) {
		t.Parallel()
		f := held(t)
		f.onRun = func(launcher.CmdSpec) {
			require.Equal(t, "Releasing step plan; the DAG-run resumes.\n", f.output.String())
			require.Nil(t, f.node(t, chatTestRoot, ir.DAGRunRef{}).Hold)
		}
		require.NoError(t, runSetHold(f.context(t, Release(), ""), "deploy", false, f.deps()))
		require.Len(t, f.specs, 1)
		require.Equal(t, "Releasing step plan; the DAG-run resumes.\nReleased step plan.\n", f.output.String())
	})

	t.Run("RetryFails", func(t *testing.T) {
		t.Parallel()
		f := held(t)
		f.runErr = errors.New("exec failed")
		require.ErrorIs(t, runSetHold(f.context(t, Release(), ""), "deploy", false, f.deps()), f.runErr)
		require.NotContains(t, f.output.String(), "Released")
		node := f.node(t, chatTestRoot, ir.DAGRunRef{})
		require.Equal(t, ir.NodeOnHold, node.Status)
		require.NotNil(t, node.Hold)
	})

	t.Run("OutputFails", func(t *testing.T) {
		t.Parallel()
		f := held(t)
		ctx := f.context(t, Release(), "")
		out := failingWriter{err: errors.New("disk full")}
		ctx.Command.SetOut(out)
		require.ErrorIs(t, runSetHold(ctx, "deploy", false, f.deps()), out.err)
		require.Len(t, f.specs, 1)
	})
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }
