// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent_test

import (
	"context"
	"runtime"
	"sync"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/runtime/agent"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const stepSecretValue = "registry-value-xyz123"

// stepSecretDAG has a registry secret that only the step main lists. The step
// other fails when its process has the variable.
const stepSecretDAG = `
secrets:
  - name: REG
    ref: prod/reg
steps:
  - name: other
    run: "! env | grep -q '^REG='"
  - name: main
    depends: [other]
    secrets: [REG]
    run: echo "token ${REG}"
    output: RESPONSE
`

// recordingResolver resolves every registry ref to stepSecretValue and
// records who asked for a value.
type recordingResolver struct {
	mu        sync.Mutex
	runStarts []string
}

func (r *recordingResolver) ResolveReference(_ context.Context, ref secretref.Ref) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runStarts = append(r.runStarts, ref.Name)
	return stepSecretValue, nil
}

func (*recordingResolver) CheckReferenceAccessibility(context.Context, secretref.Ref) error {
	return nil
}

// stepResolver is a recordingResolver that can also fetch a value for one
// step, as the resolver of a worker does.
type stepResolver struct {
	recordingResolver
	steps []string
}

func (r *stepResolver) ResolveStepReference(_ context.Context, step string, ref secretref.Ref) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.steps = append(r.steps, step+"/"+ref.Name)
	return stepSecretValue, nil
}

// Spec 103, "Resolution": with a resolver that fetches for a step, as on a
// worker, the run start asks for no value, and the step that lists the secret
// fetches it. The value is masked in the outputs of the run.
func TestAgentFetchesStepSecret(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the steps use a POSIX shell")
	}
	th := test.Setup(t)
	resolver := &stepResolver{}
	dag := th.DAG(t, stepSecretDAG)
	dag.Agent(test.WithAgentOptions(agent.Options{SecretReferenceResolver: resolver})).RunSuccess(t)

	assert.Empty(t, resolver.runStarts, "the run start asks for no value")
	assert.Equal(t, []string{"main/REG"}, resolver.steps)
	response := dag.ReadOutputs(t)["response"]
	assert.NotContains(t, response, stepSecretValue)
	assert.Contains(t, response, "*******")
}

// A process with no coordinator resolves a registry secret when the run
// starts, as before, and step scope still keeps it from the step other.
func TestAgentResolvesSecretAtRunStart(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the steps use a POSIX shell")
	}
	th := test.Setup(t)
	resolver := &recordingResolver{}
	dag := th.DAG(t, stepSecretDAG)
	dag.Agent(test.WithAgentOptions(agent.Options{SecretReferenceResolver: resolver})).RunSuccess(t)

	require.Equal(t, []string{"REG"}, resolver.runStarts)
	assert.NotContains(t, dag.ReadOutputs(t)["response"], stepSecretValue)
}

// A child run masks each secret value of its parent run that reaches it, such
// as a value that the parent passed in its params (Spec 103).
func TestAgentMasksParentSecrets(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the steps use a POSIX shell")
	}
	const parentValue = "parent-value-xyz789"
	th := test.Setup(t)
	dag := th.DAG(t, `
env:
  - TOKEN: `+parentValue+`
steps:
  - name: main
    run: echo "token ${TOKEN}"
    output: RESPONSE
`)
	dag.Agent(test.WithAgentOptions(agent.Options{ParentSecrets: []string{parentValue}})).RunSuccess(t)

	response := dag.ReadOutputs(t)["response"]
	assert.NotContains(t, response, parentValue)
	assert.Contains(t, response, "*******")
}
