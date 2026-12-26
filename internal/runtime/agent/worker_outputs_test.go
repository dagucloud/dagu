// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/agent"
	"github.com/dagucloud/dagu/v2/internal/runtime/transform"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lastStatusPusher keeps the last status an agent pushes, as the coordinator
// keeps the last one a worker reports.
type lastStatusPusher struct {
	mu     sync.Mutex
	status ir.DAGRunStatus
}

func (p *lastStatusPusher) Push(_ context.Context, status ir.DAGRunStatus) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.status = status
	return nil
}

// The coordinator records a worker run's outputs from the nodes of the final
// status the worker pushes. Those outputs equal the outputs.json that the
// same run writes where it runs, a secret-valued output included, so a run's
// outputs read and are masked the same on a worker as on the server. A result
// that the DAG declares is left out when it holds a secret.
func TestPushedStatusYieldsTheRunOutputs(t *testing.T) {
	t.Parallel()
	th := test.Setup(t)

	secretValue := "super-secret-token-xyz123"
	secretFile := th.TempFile(t, "secret.txt", []byte(secretValue))
	dag := th.DAG(t, `
secrets:
  - name: API_TOKEN
    provider: file
    key: `+secretFile+`
outputs:
  version: ${build.outputs.tag}
  leaked: ${build.outputs.token}
steps:
  - id: build
    run: |
      echo "tag=v1" >> "$DAGU_OUTPUT_FILE"
      echo "token=${API_TOKEN}" >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: tag
      - name: token
  - name: token
    run: echo "Token is ${API_TOKEN}"
    output: RESPONSE
  - name: plain
    run: echo hello
    output: GREETING
`)
	pusher := &lastStatusPusher{}
	dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{StatusPusher: pusher}))
	require.NoError(t, dagAgent.Run(dagAgent.Context))

	local := dag.ReadOutputs(t)
	require.Contains(t, local["response"], "*******")
	require.NotContains(t, local["response"], secretValue)
	require.Equal(t, "v1", local["version"])
	require.NotContains(t, local, "leaked")

	pusher.mu.Lock()
	final := pusher.status
	pusher.mu.Unlock()
	require.Equal(t, ir.Succeeded, final.Status)
	var nodes []runtime.NodeData
	for _, node := range final.NodesInRunOrder() {
		nodes = append(nodes, transform.ToNode(node).NodeData())
	}
	assert.Equal(t, local, runtime.RunOutputs(nodes, &final))
}

type failingFinalizer struct{}

func (failingFinalizer) Finalize(context.Context, string, string) error {
	return errors.New("storage unavailable")
}

// A run whose steps succeed but whose artifacts cannot be saved fails. Its parent
// reads the outcome from Status, so Status must not report the success of the
// steps, which would give the failed run results.
func TestStatusOfUnsavedRun(t *testing.T) {
	t.Parallel()
	th := test.Setup(t)

	dag := th.DAG(t, `
outputs:
  version: ${build.outputs.tag}
steps:
  - id: build
    run: echo "tag=v1" >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: tag
`)
	dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{
		ArtifactDir:       t.TempDir(),
		ArtifactFinalizer: failingFinalizer{},
	}))
	dagAgent.RunError(t)

	status := dagAgent.Status(dagAgent.Context)
	require.Empty(t, status.Results())
}
