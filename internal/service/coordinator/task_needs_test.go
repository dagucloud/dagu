// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"slices"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/spec"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const agentRunStep = "  - id: code\n    action: agent.run\n    with: {prompt: hello, provider: claude, connection: anthropic-main, model: claude-sonnet-4-6}\n"

// The needs load accepts what admission accepts, with no I/O: a queue
// override in place of a queue field that names an undeclared param, a
// params schema that a URL or a file names, which is not read, repeated
// values of a schema-backed param, and schedule overrides of such params.
func TestTaskNeedsLoadsWhatAdmissionAccepts(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		queue, prefix string
	}{
		"queue override": {"agents", "params:\n  - name: other\n    default: x\nqueue: ${params.lane}\n"},
		"schema URL":     {"", "params:\n  schema: http://127.0.0.1:1/schema.json\n  values: 'lane=first lane=last'\n"},
		// The schedule's overrides are checked against the schema, which the
		// load does not read, so the check is left to admission.
		"schema file with schedule params": {"", "params:\n  schema: ./params.schema.json\n" +
			"schedule:\n  - expression: \"0 5 * * *\"\n    params:\n      lane: fast\n"},
	} {
		for steps, want := range map[string]bool{
			"steps:\n" + agentRunStep:                true,
			"steps:\n  - id: build\n    run: make\n": false,
		} {
			task := &coordinatorv1.Task{Target: "needs", QueueName: tc.queue, Definition: tc.prefix + steps}
			_, err := loadNeedsDAG(t.Context(), task)
			require.NoError(t, err, name)
			consumers := loadTaskNeeds(t.Context(), task).connectionConsumers
			assert.Equal(t, want, slices.Contains(consumers, spec.ConnectionConsumerAgentRun), name)
		}
	}
}
