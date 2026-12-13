// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec091_agent_node_test

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// An agent.run step starts its CLI with no secret of the run, with exactly
// one DAGU_ variable, DAGU_OUTPUT_FILE, and with the PATH of its step. A
// variable whose value holds a secret, such as the output: variable of an
// earlier step, does not reach the CLI, and the step log names it; an
// ordinary output: variable does. Without sandbox: true it runs as the Dagu
// user, which its log says (Spec 103).
func TestAgentStepEnvironment(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	p.env = append(p.env, "SPEC091_TOKEN=spec091-token-value")
	p.start("environment.yaml").ExpectExitCode(0)

	names := strings.Split(strings.TrimSpace(p.file("env.1.txt")), "\n")
	var dagu []string
	for _, name := range names {
		if strings.HasPrefix(strings.ToUpper(name), "DAGU_") {
			dagu = append(dagu, name)
		}
	}
	assert.Equal(t, []string{"DAGU_OUTPUT_FILE"}, dagu, "the DAGU_ variables of the CLI")
	assert.NotContains(t, names, "TOKEN", "the CLI gets no secret")
	assert.NotContains(t, names, "LEAKED", "the CLI gets no variable that holds a secret")
	assert.Contains(t, names, "PLAIN", "the CLI gets an ordinary output: variable")
	assert.True(t, strings.HasPrefix(p.file("path.1.txt"), p.dagu.ProjectPath("bin")), "the CLI keeps the PATH of its step")

	stderr, err := fileutil.ReadFile(p.node("environment", "review").Stderr)
	require.NoError(t, err)
	assert.Contains(t, string(stderr), "sandbox: off (this step runs as the Dagu user)")
	assert.Contains(t, string(stderr), "agent: the variable LEAKED holds the value of a secret of the run and does not reach the CLI")
	assert.NotContains(t, string(stderr), "spec091-token-value")
}

// A local child run knows the secret values of its parent: the agent.run
// step of the child does not get a param that carries one, and its step log
// names the param (Spec 103).
func TestChildAgentStepEnvironment(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	p.env = append(p.env, "SPEC091_TOKEN=spec091-child-token")
	p.start("child_environment.yaml").ExpectExitCode(0)

	names := strings.Split(strings.TrimSpace(p.file("env.1.txt")), "\n")
	assert.NotContains(t, names, "FORWARDED", "the CLI of the child gets no param that holds a parent secret")
	stderr, err := fileutil.ReadFile(p.node("child-review", "review").Stderr)
	require.NoError(t, err)
	assert.Contains(t, string(stderr), "agent: the variable FORWARDED holds the value of a secret of the run and does not reach the CLI")
	assert.NotContains(t, string(stderr), "spec091-child-token")
}

// On a host without a sandbox, an agent.run step with sandbox: true fails
// before its CLI starts, and the error names the step and the configuration
// file where Dagu looked for one (Spec 103, "Default and errors").
func TestSandboxedAgentStepNeedsHostSandbox(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	result := p.start("sandboxed.yaml")
	result.ExpectNonZeroExitCode()
	require.Contains(t, result.Stdout()+result.Stderr(), `agent step "review": with.sandbox: true needs a sandbox on this host: set "sandbox: {mode: user}" in `+
		strconv.Quote(filepath.Join(p.home, "config.yaml"))+` on Linux, or set with.sandbox: false`)
	require.Zero(t, p.attempts(), "the CLI did not start")
}
