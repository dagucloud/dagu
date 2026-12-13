// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec091_agent_node_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// An agent.run step starts its CLI with no secret of the run, with no DAGU_
// variable but DAGU_OUTPUT_FILE, and with the PATH of its step. With
// sandbox.mode: off it runs as the Dagu user, which its log says (Spec 103).
func TestAgentStepEnvironment(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	p.env = append(p.env, "SPEC091_TOKEN=spec091-token-value")
	p.start("environment.yaml").ExpectExitCode(0)

	names := strings.Split(strings.TrimSpace(p.file("env.1.txt")), "\n")
	for _, name := range names {
		if strings.HasPrefix(strings.ToUpper(name), "DAGU_") {
			assert.Equal(t, "DAGU_OUTPUT_FILE", name, "the only DAGU_ variable of the CLI")
		}
	}
	assert.NotContains(t, names, "TOKEN", "the CLI gets no secret")
	assert.True(t, strings.HasPrefix(p.file("path.1.txt"), p.dagu.ProjectPath("bin")), "the CLI keeps the PATH of its step")

	stderr, err := fileutil.ReadFile(p.node("environment", "review").Stderr)
	require.NoError(t, err)
	assert.Contains(t, string(stderr), "sandbox: off (this step runs as the Dagu user)")
}

// Without sandbox.mode, an agent.run step fails with sandbox_required before
// its CLI starts (Spec 103).
func TestAgentStepNeedsSandbox(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	result := p.dagu.RunWithEnv(p.env, "start", "minimal.yaml")
	result.ExpectNonZeroExitCode()
	require.Contains(t, result.Stdout()+result.Stderr(), "sandbox_required")
	require.Zero(t, p.attempts(), "the CLI did not start")
}
