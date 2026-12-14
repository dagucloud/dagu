// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package harness

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/require"
)

// Not parallel: umask is process-wide.
func TestPublishSkillPreservesExecutableBits(t *testing.T) {
	source, workDir := t.TempDir(), t.TempDir()
	script := filepath.Join(source, "script.sh")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\n"), 0o600))
	require.NoError(t, os.Chmod(script, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("skill"), 0o600))
	old := syscall.Umask(0o027)
	defer syscall.Umask(old)

	require.NoError(t, publishSkill(t.Context(), workDir, source, ".agents", "implement", "owner/repo"))
	dest := filepath.Join(workDir, ".agents", "skills", "implement", "script.sh")
	info, err := os.Stat(dest)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o111), info.Mode().Perm()&0o111)
	require.NoError(t, publishSkill(t.Context(), workDir, source, ".agents", "implement", "owner/repo"))
	require.NoError(t, os.Chmod(dest, 0o644))
	require.ErrorContains(t, publishSkill(t.Context(), workDir, source, ".agents", "implement", "owner/repo"), "refusing to overwrite")
}

// npm ci runs once per tools directory with the embedded lockfile; later
// provisioning reuses the locked installer.
func TestSkillInstallerInstalledOnce(t *testing.T) {
	t.Parallel()
	nodeDir, workDir := writeNodeStubs(t), t.TempDir()
	path := nodeDir + string(os.PathListSeparator) + os.Getenv("PATH")
	e, ctx := newSkillTestExecutor(t, workDir, path, "owner/repo")

	require.NoError(t, e.provisionSkills(ctx, skillAgent(t, "opencode")))
	require.NoError(t, e.provisionSkills(ctx, skillAgent(t, "opencode")))
	require.FileExists(t, filepath.Join(workDir, ".agents", "skills", "implement", "SKILL.md"))
	npmRuns := readStubLog(t, filepath.Join(nodeDir, "npm.log"))
	require.Len(t, npmRuns, 1)
	require.Contains(t, npmRuns[0], "ci --ignore-scripts")
	require.Len(t, readStubLog(t, filepath.Join(nodeDir, "node.log")), 2)
}

// A copy Dagu published from a full commit SHA needs neither Node.js nor the
// network again, until it is edited.
func TestPinnedSkillReusedOffline(t *testing.T) {
	t.Parallel()
	pin := "owner/repo@" + strings.Repeat("a", 40)
	source, workDir := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("skill"), 0o600))
	// The pin is recorded even when it matches a copy published unpinned.
	require.NoError(t, publishSkill(t.Context(), workDir, source, ".claude", "implement", skillOrigin("owner/repo")))
	require.NoError(t, publishSkill(t.Context(), workDir, source, ".claude", "implement", skillOrigin(pin)))
	// PATH has no npx, so any installation attempt fails.
	e, ctx := newSkillTestExecutor(t, workDir, t.TempDir(), pin)

	require.NoError(t, e.provisionSkills(ctx, skillAgent(t, "claude")))
	require.False(t, publishedPinnedSkill(workDir, skillAgent(t, "claude"), ir.HarnessSkill{
		Source: "owner/repo@" + strings.Repeat("b", 40), Name: "implement",
	}))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, ".claude", "skills", "implement", "SKILL.md"), []byte("edited"), 0o600))
	require.Error(t, e.provisionSkills(ctx, skillAgent(t, "claude")))
}

// writeNodeStubs models a Node.js directory: npm ci installs an installer
// that writes the requested skill. npm and node log each run beside them.
func writeNodeStubs(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, script := range map[string]string{
		"npx": "#!/bin/sh\nexit 1\n",
		"npm": "#!/bin/sh\n" +
			"[ \"$1\" = ci ] && [ -f package-lock.json ] || exit 3\n" +
			"echo \"$*\" >> \"$(dirname \"$0\")/npm.log\"\n" +
			"mkdir -p node_modules/skills/bin && : > node_modules/skills/bin/cli.mjs\n",
		// Arguments: cli.mjs add <source> --skill <name> ...
		"node": "#!/bin/sh\n" +
			"echo \"$*\" >> \"$(dirname \"$0\")/node.log\"\n" +
			"mkdir -p \".agents/skills/$5\" && echo skill > \".agents/skills/$5/SKILL.md\"\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700))
	}
	return dir
}

func newSkillTestExecutor(t *testing.T, workDir, path, source string) (*harnessExecutor, context.Context) {
	t.Helper()
	skills := []ir.HarnessSkill{{Source: source, Name: "implement"}}
	step := ir.Step{ExecutorConfig: ir.ExecutorConfig{
		Type:   "harness",
		Config: map[string]any{"skills": []map[string]any{{"source": source, "name": "implement"}}},
	}}
	ctx := newHarnessTestContext(t, &ir.DAG{WorkingDir: workDir}, step, "PATH="+path)
	ctx = config.WithConfig(ctx, &config.Config{Paths: config.PathsConfig{ToolsDir: t.TempDir()}})
	return &harnessExecutor{step: step, workDir: workDir, stderr: &strings.Builder{}, skills: skills}, ctx
}

func readStubLog(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}
