// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package distr_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/chatstep"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/dagucloud/dagu/v2/internal/test/opencodetest"
	"github.com/stretchr/testify/require"
)

// An agent on a worker goes on with its answer, or starts over, while the root run runs:
// in that, and in a child run that waits. Each answer reaches its session once. When the
// OpenCode server of the worker was replaced, the question is gone with it, so an answer
// is refused and the step waits. A root run on another host than the session cannot see
// that, so it takes only the restart.
func TestAnswerAgent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	parallelUnlessWindows(t)

	const onWorker = "worker_selector: {type: test-worker}"
	for name, tc := range map[string]struct{ root, child string }{
		"InCallerProcess": {root: onWorker},
		"Dispatched":      {root: onWorker, child: onWorker},
		"LocalRoot":       {child: onWorker},
	} {
		t.Run(name, func(t *testing.T) {
			parallelUnlessWindows(t)
			dir := t.TempDir()
			agent := opencodetest.New(t)
			ask := fmt.Sprintf(`
  - id: ask
    action: harness.run
    with:
      provider: opencode
      prompt: Deploy the service.
  - id: after
    depends: ask
    run: echo after >> %s/runs
`, test.PosixQuote(dir))
			rootAsk, answered := ask, tc.root != ""
			if !answered {
				rootAsk = ""
			}
			f := newTestFixture(t, fmt.Sprintf(`
type: graph
%[2]s
steps:
  - id: build
    run: while [ ! -f %[1]s/go ]; do sleep 0.05; done
  - id: call
    action: dag.run
    with:
      dag: service
%[3]s`, test.PosixQuote(dir), tc.root, rootAsk), withLabels(map[string]string{"type": "test-worker"}), withIsolatedWorker(), withCoordinatorEnabled(),
				withConfigMutator(func(c *config.Config) { c.OpenCode.Executable = agent.Executable }))
			defer f.cleanup()
			f.coord.CreateDAGFile(t, f.coord.Config.Paths.DAGsDir, "service", []byte("type: graph\n"+tc.child+"\nsteps:"+ask))
			defer func() {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "go"), nil, 0o600))
				f.waitForOwnerEnd()
			}()
			require.NoError(t, f.enqueue())
			f.waitForQueued()
			f.startScheduler(90 * time.Second)
			run := f.waitForStatus(ir.Running, 20*time.Second)

			var childID string
			require.Eventually(t, func() bool {
				stored, err := f.latestStoredStatus()
				if err == nil && len(requireNodeByID(t, stored, "call").SubRuns) > 0 {
					childID = requireNodeByID(t, stored, "call").SubRuns[0].DAGRunID
				}
				return childID != ""
			}, distrTestTimeout(20*time.Second), 50*time.Millisecond)
			// waitForStep returns the step of the run once it is as want tells.
			waitForStep := func(childID, step string, want func(*ir.Node) bool) (node *ir.Node) {
				t.Helper()
				require.Eventually(t, func() bool {
					attempt, err := f.coord.DAGRunRepository.FindAttempt(f.coord.Context, run.DAGRun())
					if childID != "" {
						attempt, err = f.coord.DAGRunRepository.FindSubAttempt(f.coord.Context, run.DAGRun(), childID)
					}
					if err != nil {
						return false
					}
					stored, err := attempt.ReadStatus(f.coord.Context)
					if err != nil {
						return false
					}
					// A child run has no steps in its status until its worker reports.
					node, err = stored.NodeByName(step)
					return err == nil && want(node)
				}, distrTestTimeout(20*time.Second), 50*time.Millisecond, step)
				return node
			}
			asks := func(generation int) func(*ir.Node) bool {
				return func(node *ir.Node) bool {
					return node.Status == ir.NodeWaiting && node.AgentSession.Generation == generation &&
						node.AgentSession.Interactions[0].Status == ir.AgentInteractionPending
				}
			}
			owner := f.runOwner()
			steps := &chatstep.Service{DAGRunRepository: f.coord.DAGRunRepository, ProcRepository: f.coord.ProcRepository, Owner: &owner}
			alice := chatstep.Actor{Name: "alice"}
			var want []string
			answer := func(target chatstep.Target, node *ir.Node) error {
				session := node.AgentSession
				_, err := steps.AnswerAgent(f.coord.Context, target, dagrun.AgentAnswer{
					InteractionID: session.Interactions[0].ID, Answers: [][]string{{"answer to " + session.SessionID}},
				}, alice)
				if err == nil {
					want = append(want, fmt.Sprintf("%[1]s: [[answer to %[1]s]]", session.SessionID))
				}
				return err
			}

			targets, refusal := []string{"", childID}, "The agent session is gone"
			if !answered {
				targets, refusal = targets[1:], "The agent session is on another host"
			}
			// The end of the server fails a step that is still sending its prompt.
			for _, id := range targets {
				waitForStep(id, "ask", asks(1))
			}
			for _, id := range targets {
				target := chatstep.Target{Root: run.DAGRun(), SubDAGRunID: id, Step: "ask"}
				first := waitForStep(id, "ask", asks(1))
				require.Equal(t, "worker-1", first.AgentSession.OwnerWorkerID)
				agent.Kill(t)
				// Until the worker sees the end of the server, the run cannot reach it.
				var err error
				require.Eventually(t, func() bool {
					err = answer(target, first)
					return err == nil || strings.Contains(err.Error(), refusal)
				}, distrTestTimeout(20*time.Second), 50*time.Millisecond)
				require.ErrorIs(t, err, chatstep.ErrConflict)
				waitForStep(id, "ask", asks(1))

				_, err = steps.RestartAgent(f.coord.Context, target, alice)
				require.NoError(t, err)
				second := waitForStep(id, "ask", asks(2))
				if !answered {
					require.ErrorContains(t, answer(target, second), refusal)
					continue
				}
				require.NoError(t, answer(target, second))
				require.Error(t, answer(target, second))
				waitForStep(id, "after", func(node *ir.Node) bool { return node.Status == ir.NodeSucceeded })
			}
			stored, err := f.latestStoredStatus()
			require.NoError(t, err)
			require.Equal(t, ir.Running, stored.Status)
			require.Equal(t, run.AttemptID, stored.AttemptID)
			require.ElementsMatch(t, want, agent.Answers())
			if answered {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "go"), nil, 0o600))
				f.waitForStatus(ir.Succeeded, 20*time.Second)
				data, err := os.ReadFile(filepath.Join(dir, "runs"))
				require.NoError(t, err)
				require.Equal(t, "after\nafter\n", string(data))
			}
		})
	}
}
