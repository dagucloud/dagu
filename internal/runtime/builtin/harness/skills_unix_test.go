// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package harness

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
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

	for range 2 {
		_, err := e.provisionSkills(ctx, skillConfig(t, "opencode"))
		require.NoError(t, err)
	}
	require.FileExists(t, filepath.Join(workDir, ".agents", "skills", "implement", "SKILL.md"))
	npmRuns := readStubLog(t, filepath.Join(nodeDir, "npm.log"))
	require.Len(t, npmRuns, 1)
	require.Contains(t, npmRuns[0], "ci --ignore-scripts")
	require.Len(t, readStubLog(t, filepath.Join(nodeDir, "node.log")), 2)
}

// The prompt names the SKILL.md that the installer wrote, also when it wrote
// the skill outside the folder of the provider.
func TestSkillPromptNamesInstalledCopy(t *testing.T) {
	t.Parallel()
	nodeDir, workDir := writeNodeStubs(t), t.TempDir()
	path := nodeDir + string(os.PathListSeparator) + os.Getenv("PATH")
	e, ctx := newSkillTestExecutor(t, workDir, path, "owner/repo")

	_, err := e.provisionSkills(ctx, skillConfig(t, "claude"))
	require.NoError(t, err)
	installed := filepath.Join(workDir, ".agents", "skills", "implement", "SKILL.md")
	require.FileExists(t, installed)
	require.Contains(t, e.skillPrompt, "implement at "+installed)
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

	claude := skillConfig(t, "claude")
	_, err := e.provisionSkills(ctx, claude)
	require.NoError(t, err)
	require.False(t, publishedPinnedSkill(workDir, claude.skillAgent, ir.HarnessSkill{
		Source: "owner/repo@" + strings.Repeat("b", 40), Name: "implement",
	}))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, ".claude", "skills", "implement", "SKILL.md"), []byte("edited"), 0o600))
	_, err = e.provisionSkills(ctx, claude)
	require.Error(t, err)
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

// A harness.run step gives a custom harness each skill of the skills directory
// that it names: the attempt copies the skill as it is now, execute bits
// included, into the shared folder of the working directory, and the prompt
// names its SKILL.md. An edit of the skill reaches the next run (Spec 067
// "Skills").
func TestProjectSkillsForCustomHarness(t *testing.T) {
	t.Parallel()
	skillsDir, workDir := t.TempDir(), t.TempDir()
	const front = "---\nname: refund-policy\ndescription: Refund rules. Use when a customer asks for a refund.\n---\n"
	writeSkillFolder(t, skillsDir, "refund-policy", map[string]string{
		"SKILL.md": front + "Refund within 30 days.\n", "references/regions.md": "EU: 14 days.\n",
		"scripts/refund.sh": "#!/bin/sh\necho refunded\n", "assets/metadata.json": "{\"version\":1}\n",
	})
	require.NoError(t, os.Chmod(filepath.Join(skillsDir, "refund-policy", "scripts", "refund.sh"), 0o755))
	entry := ir.SkillEntry{Name: "refund-policy"}
	agent := writeHarnessTestBinary(t, "agent", "#!/bin/sh\nprintf '%s' \"$1\"\n")
	dag := &ir.DAG{Name: "support", WorkingDir: workDir, Harnesses: ir.HarnessDefinitions{
		"mycli": {Binary: agent, PromptMode: ir.HarnessPromptModeArg, FlagStyle: ir.HarnessFlagStyleGNULong},
	}}
	step := ir.Step{
		Name:     "reply",
		Commands: []ir.CommandEntry{{Command: "Draft the reply."}},
		ExecutorConfig: ir.ExecutorConfig{Type: "harness", Config: map[string]any{
			"provider": "mycli", "skills": []any{"refund-policy"},
		}},
		HarnessSkills: []ir.SkillEntry{entry},
	}
	run := func() string {
		ctx := runtime.NewContext(context.Background(), dag, "run-1", "", runtime.WithSkillsDir(skillsDir))
		ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))
		e, err := newHarness(ctx, step)
		require.NoError(t, err)
		var stdout strings.Builder
		e.SetStdout(&stdout)
		e.SetStderr(io.Discard)
		require.NoError(t, e.Run(ctx))
		return stdout.String()
	}

	installed := filepath.Join(workDir, ".agents", "skills", "refund-policy")
	prompt := run()
	require.True(t, strings.HasPrefix(prompt, "Draft the reply."), prompt)
	require.Contains(t, prompt, "refund-policy at "+filepath.Join(installed, "SKILL.md"))
	data, err := os.ReadFile(filepath.Join(installed, "references", "regions.md"))
	require.NoError(t, err)
	require.Equal(t, "EU: 14 days.\n", string(data))
	// A script keeps its execute bit, and the other files get none. The
	// process umask may clear the bits of others.
	script, err := os.Stat(filepath.Join(installed, "scripts", "refund.sh"))
	require.NoError(t, err)
	require.NotZero(t, script.Mode().Perm()&0o100)
	doc, err := os.Stat(filepath.Join(installed, "SKILL.md"))
	require.NoError(t, err)
	require.Zero(t, doc.Mode().Perm()&0o111)

	// A cache that running a script leaves in the copy does not make it
	// look edited, and an edit of any file of the skill reaches the copy,
	// metadata.json included, which only the GitHub installer leaves out.
	require.NoError(t, os.MkdirAll(filepath.Join(installed, "scripts", "__pycache__"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(installed, "scripts", "__pycache__", "refund.pyc"), []byte{0}, 0o600))
	writeSkillFolder(t, skillsDir, "refund-policy", map[string]string{"assets/metadata.json": "{\"version\":2}\n"})
	run()
	data, err = os.ReadFile(filepath.Join(installed, "assets", "metadata.json"))
	require.NoError(t, err)
	require.Equal(t, "{\"version\":2}\n", string(data))

	writeSkillFolder(t, skillsDir, "refund-policy", map[string]string{"SKILL.md": front + "Refund within 60 days.\n"})
	run()
	data, err = os.ReadFile(filepath.Join(installed, "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, front+"Refund within 60 days.\n", string(data))
}
