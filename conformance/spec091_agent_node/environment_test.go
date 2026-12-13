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

// An agent.run step starts its CLI with no secret of the run, with no DAGU_
// variable but DAGU_OUTPUT_FILE, and with the PATH of its step. Without
// sandbox: true it runs as the Dagu user, which its log says (Spec 103).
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
