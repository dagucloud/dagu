// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agent_test

import (
	"context"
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
// outputs read and are masked the same on a worker as on the server.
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
steps:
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

	pusher.mu.Lock()
	final := pusher.status
	pusher.mu.Unlock()
	require.Equal(t, ir.Succeeded, final.Status)
	var nodes []runtime.NodeData
	for _, node := range final.NodesInRunOrder() {
		nodes = append(nodes, transform.ToNode(node).NodeData())
	}
	assert.Equal(t, local, runtime.RunOutputs(nodes))
}
