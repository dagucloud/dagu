// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent_test

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/runtime/agent"
	secretref "github.com/dagucloud/dagu/v3/internal/secret/ref"
	"github.com/dagucloud/dagu/v3/internal/test"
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
	// value is the value to fetch, or "" for stepSecretValue.
	value string
}

func (r *stepResolver) ResolveStepReference(_ context.Context, step string, ref secretref.Ref) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.steps = append(r.steps, step+"/"+ref.Name)
	return cmp.Or(r.value, stepSecretValue), nil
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

// A value that a path selects from a secret which a step fetches is masked as
// the secret is, in the log and in the outputs of the run.
func TestAgentMasksPathOfStepSecret(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the steps use a POSIX shell")
	}
	th := test.Setup(t)
	resolver := &stepResolver{value: `{"password":"` + stepSecretValue + `"}`}
	dag := th.DAG(t, strings.Replace(stepSecretDAG, "${REG}", "${REG.password}", 1))
	dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{SecretReferenceResolver: resolver}))
	dagAgent.RunSuccess(t)

	assert.Equal(t, "token *******", dag.ReadOutputs(t)["response"])
	stdout, err := os.ReadFile(dagAgent.Status(th.Context).Nodes[1].Stdout)
	require.NoError(t, err)
	assert.Equal(t, "token *******\n", string(stdout))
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

// A child run masks what a path selects from a JSON secret that a variable of
// its caller holds.
func TestAgentMasksPathOfCallerEnv(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the steps use a POSIX shell")
	}
	const secret, password = `{"password":"caller-pw-xyz789"}`, "caller-pw-xyz789"
	for name, opts := range map[string]agent.Options{
		"Passed":    {ExtraEnvs: []string{"CONN=" + secret}},
		"Inherited": {InheritedEnvs: []cmnvalue.EnvEntry{{Key: "CONN", Value: secret, Source: cmnvalue.EnvSourceDAGEnv}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts.ParentSecrets = []string{secret}
			dag := test.Setup(t).DAG(t, `
steps:
  - name: main
    run: echo "password ${CONN.password}"
    output: RESPONSE
`)
			dag.Agent(test.WithAgentOptions(opts)).RunSuccess(t)

			response := dag.ReadOutputs(t)["response"]
			assert.NotContains(t, response, password)
			assert.Contains(t, response, "password *******")
		})
	}
}

// The status that the socket of a running run serves holds no secret value
// of the run in any field, such as the params of a child run or the working
// directory: another process of the Dagu user can read the socket (Spec 103).
func TestAgentSocketMasksSecrets(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the steps use a POSIX shell")
	}
	const secret = "s0ck3t-value-xyz789"
	th := test.Setup(t)
	dir := t.TempDir()
	started, release := filepath.Join(dir, "started file"), filepath.Join(dir, "release file")
	workDir := filepath.Join(t.TempDir(), "work-"+secret)
	require.NoError(t, os.MkdirAll(workDir, 0o750))
	// The child waits for the release file for about 30 seconds at most:
	// 600 rounds of 50 ms, with no shell variable for Dagu to expand.
	wait := fmt.Sprintf(`printf started > %s
for a in 0 1 2 3 4 5 6 7 8 9; do for b in 0 1 2 3 4 5 6 7 8 9; do for c in 0 1 2 3 4 5; do
  [ -f %s ] && exit 0
  sleep 0.05
done; done; done
`, test.PosixQuote(started), test.PosixQuote(release))
	th.CreateDAGFile(t, th.Config.Paths.DAGsDir, "socket-child", fmt.Appendf(nil, `
params:
  - TOKEN: default
steps:
  - name: wait
    run: %q
`, wait))
	parent := th.DAG(t, fmt.Sprintf(`
working_dir: %q
steps:
  - name: child
    action: dag.run
    with:
      dag: socket-child
      params:
        TOKEN: %s
`, workDir, secret))

	a := parent.Agent(test.WithAgentOptions(agent.Options{ParentSecrets: []string{secret}}))
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.RunSuccess(t)
	}()
	t.Cleanup(func() {
		_ = os.WriteFile(release, []byte("ok"), 0o600)
		<-done
	})

	// The socket serves the run once it has started.
	waitForTestFile(t, started, 2*time.Minute)
	var body string
	require.Eventually(t, func() bool {
		rw := mockResponseWriter{}
		a.HandleHTTP(th.Context)(&rw, &http.Request{Method: http.MethodGet, URL: &url.URL{Path: "/status"}})
		body = rw.body
		return rw.status == http.StatusOK && strings.Contains(body, `"children"`) && strings.Contains(body, `"workingDir"`)
	}, 30*time.Second, 50*time.Millisecond)
	assert.NotContains(t, body, secret)
	assert.Contains(t, body, "*******")
}
