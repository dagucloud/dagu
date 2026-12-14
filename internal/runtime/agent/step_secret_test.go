// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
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

// dag.enqueue keeps in the status of the queued child each secret value of
// the parent run that the child's params carry, and no other, since the
// child may start after the parent ended (Spec 103).
func TestAgentEnqueueKeepsParentSecrets(t *testing.T) {
	t.Parallel()
	th := test.Setup(t)
	th.CreateDAGFile(t, th.Config.Paths.DAGsDir, "queued-child", []byte(`
params:
  - TARGET: default
steps:
  - name: main
    run: echo ok
`))
	parent := th.DAG(t, `
secrets:
  - name: REG
    ref: prod/reg
steps:
  - name: enqueue
    secrets: [REG]
    action: dag.enqueue
    with:
      dag: queued-child
      params:
        TARGET: ${REG}
`)
	a := parent.Agent(test.WithAgentOptions(agent.Options{
		SecretReferenceResolver: &recordingResolver{},
		ParentSecrets:           []string{"not-carried-xyz789"},
	}))
	a.RunSuccess(t)

	subRuns := a.Status(th.Context).Nodes[0].SubRuns
	require.Len(t, subRuns, 1)
	attempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef("queued-child", subRuns[0].DAGRunID))
	require.NoError(t, err)
	queued, err := attempt.ReadStatus(th.Context)
	require.NoError(t, err)
	assert.Equal(t, []string{stepSecretValue}, queued.ParentSecrets())
}

// A run that dag.enqueue admitted gets the secret values of its parent run
// from where its queued status locates them: it masks them in its outputs
// and in the status that its socket serves, and its status locates them
// again for a later attempt (Spec 103).
func TestAgentMasksQueuedParentSecrets(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the steps use a POSIX shell")
	}
	const parentValue = "parent-value-qu3u3d"
	th := test.Setup(t)
	release := filepath.Join(t.TempDir(), "release")
	dag := th.DAG(t, `
params:
  - TOKEN: `+parentValue+`
steps:
  - name: main
    run: echo "token ${TOKEN}"
    output: RESPONSE
  - name: wait
    depends: [main]
    run: until [ -f `+release+` ]; do sleep 0.05; done
`)
	const runID = "queued-child-run"
	prepared, err := th.DAGRunRepository.CreateAttempt(th.Context, dag.DAG, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, prepared.Open(th.Context))
	queued := ir.NewStatusBuilder(dag.DAG).Create(runID, ir.Queued, 0, time.Time{}, ir.WithAttemptID(prepared.ID()))
	queued.SetParentSecrets([]string{parentValue})
	require.NotEmpty(t, queued.ParentSecretSpans)
	require.NoError(t, prepared.Write(th.Context, queued))
	require.NoError(t, prepared.Close(th.Context))

	a := dag.Agent(test.WithAgentOptions(agent.Options{
		RetryTarget:   &queued,
		RunStateStore: persis.NewRunStateStore(th.DAGRunRepository, prepared),
	}))
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.RunSuccess(t)
	}()

	// Once main has run, the run is past its startup and serves its socket.
	var body string
	require.Eventually(t, func() bool {
		rw := mockResponseWriter{}
		a.HandleHTTP(th.Context)(&rw, &http.Request{Method: http.MethodGet, URL: &url.URL{Path: "/status"}})
		body = rw.body
		status, err := ir.StatusFromJSON(body)
		return err == nil && len(status.Nodes) == 2 && status.Nodes[0].Status == ir.NodeSucceeded
	}, 30*time.Second, 50*time.Millisecond)
	assert.Contains(t, body, "TOKEN")
	assert.NotContains(t, body, parentValue, "the socket serves no secret value")
	assert.NotContains(t, body, "parentSecretSpans")

	require.NoError(t, os.WriteFile(release, []byte("ok"), 0o600))
	<-done

	response := dag.ReadOutputs(t)["response"]
	assert.NotContains(t, response, parentValue)
	assert.Contains(t, response, "*******")
	assert.Equal(t, []string{parentValue}, a.Status(th.Context).ParentSecrets())
}
