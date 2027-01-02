// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/agentcli"
	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/sandboxstep"
	dagutools "github.com/dagucloud/dagu/v3/internal/tools"
	"github.com/stretchr/testify/require"
)

func TestPublishSkill(t *testing.T) {
	t.Parallel()
	source, workDir := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("skill"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(source, "references"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(source, "references", "guide.md"), []byte("guide"), 0o600))

	require.NoError(t, publishSkill(context.Background(), workDir, source, ".agents", "implement", "owner/repo"))
	dest := filepath.Join(workDir, ".agents", "skills", "implement")
	data, err := fileutil.ReadFile(filepath.Join(dest, "references", "guide.md"))
	require.NoError(t, err)
	require.Equal(t, "guide", string(data))

	require.NoError(t, publishSkill(context.Background(), workDir, source, ".agents", "implement", "owner/repo"))

	// A new revision replaces the copy Dagu published.
	require.NoError(t, os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("revision 2"), 0o600))
	require.NoError(t, publishSkill(context.Background(), workDir, source, ".agents", "implement", "owner/repo"))
	data, err = fileutil.ReadFile(filepath.Join(dest, "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "revision 2", string(data))
	require.FileExists(t, filepath.Join(dest, "references", "guide.md"))

	// A copy edited in the project is no longer Dagu's to replace.
	require.NoError(t, os.WriteFile(filepath.Join(dest, "SKILL.md"), []byte("edited"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("revision 3"), 0o600))
	require.ErrorContains(t, publishSkill(context.Background(), workDir, source, ".agents", "implement", "owner/repo"), "refusing to overwrite")
	data, err = fileutil.ReadFile(filepath.Join(dest, "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "edited", string(data))
}

func TestPublishSkillKeepsProjectSkill(t *testing.T) {
	t.Parallel()
	source, workDir := t.TempDir(), t.TempDir()
	dest := filepath.Join(workDir, ".agents", "skills", "implement")
	require.NoError(t, os.MkdirAll(dest, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dest, "SKILL.md"), []byte("project"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("skill"), 0o600))

	require.ErrorContains(t, publishSkill(context.Background(), workDir, source, ".agents", "implement", "owner/repo"), "refusing to overwrite")
	data, err := fileutil.ReadFile(filepath.Join(dest, "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "project", string(data))
}

// Running a skill can leave entries the installer never copies, such as a
// Python bytecode cache. They must not block reuse or a later replacement.
func TestPublishSkillIgnoresRuntimeCache(t *testing.T) {
	t.Parallel()
	source, workDir := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("skill"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(source, "scripts"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(source, "scripts", "helper.py"), []byte("pass"), 0o600))
	require.NoError(t, publishSkill(context.Background(), workDir, source, ".agents", "implement", "owner/repo"))

	dest := filepath.Join(workDir, ".agents", "skills", "implement")
	cache := filepath.Join(dest, "scripts", "__pycache__")
	require.NoError(t, os.Mkdir(cache, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(cache, "helper.cpython-312.pyc"), []byte("bytecode"), 0o600))
	require.NoError(t, publishSkill(context.Background(), workDir, source, ".agents", "implement", "owner/repo"))

	require.NoError(t, os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("revision 2"), 0o600))
	require.NoError(t, publishSkill(context.Background(), workDir, source, ".agents", "implement", "owner/repo"))
	data, err := fileutil.ReadFile(filepath.Join(dest, "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "revision 2", string(data))
}

// A copy published from the skills directory stays Dagu's to replace when
// the same name later comes from GitHub, also when the copy holds a file
// that the comparison of an installed copy leaves out.
func TestPublishSkillReplacesCopyOfOtherOrigin(t *testing.T) {
	t.Parallel()
	project, github, workDir := t.TempDir(), t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(project, "SKILL.md"), []byte("project"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(project, "assets"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(project, "assets", "metadata.json"), []byte("{}"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(github, "SKILL.md"), []byte("github"), 0o600))

	require.NoError(t, publishSkill(context.Background(), workDir, project, ".agents", "implement", projectSkillOrigin))
	require.NoError(t, publishSkill(context.Background(), workDir, github, ".agents", "implement", skillOrigin("owner/repo")))
	data, err := fileutil.ReadFile(filepath.Join(workDir, ".agents", "skills", "implement", "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "github", string(data))
}

func TestSkillPrompt(t *testing.T) {
	t.Parallel()
	workDir := t.TempDir()
	prompt := skillPrompt(workDir, []installedSkill{{name: "test-driven-development", root: ".agents"}, {name: "refund-policy", root: ".claude"}})
	require.Contains(t, prompt, "test-driven-development at "+filepath.Join(workDir, ".agents", "skills", "test-driven-development", "SKILL.md"))
	require.Contains(t, prompt, "refund-policy at "+filepath.Join(workDir, ".claude", "skills", "refund-policy", "SKILL.md"))
	require.Empty(t, agentcli.Invocation{}.Flags(map[string]any{"skills": []any{"ignored"}}))
}

// Skills from GitHub need a CLI that the installer knows, which a harnesses
// entry does not become by taking the name of one, and managed OpenCode takes
// no skill.
func TestSkillProviderRefused(t *testing.T) {
	t.Parallel()
	noInstallerAgent := cliConfig(t, "aider")
	require.ErrorContains(t, configureSkillProvider(&noInstallerAgent, true), "not supported for provider")
	entry := providerConfig{name: "claude", definition: &ir.HarnessDefinition{}}
	require.ErrorContains(t, configureSkillProvider(&entry, true), "not supported for provider")
	managed := cliConfig(t, "opencode")
	managed.mode.Required = true
	require.ErrorContains(t, configureSkillProvider(&managed, false), "managed OpenCode")
}

// Skills of the skills directory go to any provider that runs on this host,
// in the shared folder when the provider has no folder of its own.
func TestProjectSkillProviders(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]providerConfig{
		"CLI without a skills folder": cliConfig(t, "aider"),
		"harnesses entry":             {name: "mycli", definition: &ir.HarnessDefinition{Binary: "mycli"}},
	} {
		require.NoError(t, configureSkillProvider(&cfg, false), name)
		require.Equal(t, ".agents", cfg.skillRoot, name)
	}
	claude := cliConfig(t, "claude")
	require.NoError(t, configureSkillProvider(&claude, false))
	require.Equal(t, ".claude", claude.skillRoot)
	remote := providerConfig{name: "remote", definition: &ir.HarnessDefinition{
		Protocol: ir.HarnessProtocolACP, Transport: ir.HarnessTransportWebSocket, URL: "wss://agent.example.com",
	}}
	require.ErrorContains(t, configureSkillProvider(&remote, false), "remote ACP agent")
}

// cliConfig returns the attempt of the built-in CLI provider.
func cliConfig(t *testing.T, provider string) providerConfig {
	t.Helper()
	cfg, err := resolveProvider(map[string]any{"provider": provider}, nil)
	require.NoError(t, err)
	return cfg
}

// skillConfig returns the attempt of the built-in CLI provider, configured for
// skills from GitHub.
func skillConfig(t *testing.T, provider string) providerConfig {
	t.Helper()
	cfg := cliConfig(t, provider)
	require.NoError(t, configureSkillProvider(&cfg, true))
	return cfg
}

func TestStagedSkillRoots(t *testing.T) {
	t.Parallel()
	staging, workDir := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(staging, "skills-lock.json"), []byte("{}"), 0o600))
	for _, root := range []string{".agents", ".claude", ".factory"} {
		source := filepath.Join(staging, root, "skills", "implement")
		require.NoError(t, os.MkdirAll(source, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("skill"), 0o600))
	}
	roots, err := stagedSkillRoots(staging, "implement")
	require.NoError(t, err)
	require.Equal(t, []string{".agents", ".claude", ".factory"}, roots)
	for _, root := range roots {
		require.NoError(t, publishSkill(context.Background(), workDir, filepath.Join(staging, root, "skills", "implement"), root, "implement", "owner/repo"))
		require.FileExists(t, filepath.Join(workDir, root, "skills", "implement", "SKILL.md"))
	}
	require.NoFileExists(t, filepath.Join(workDir, "skills-lock.json"))
	_, err = stagedSkillRoots(staging, "missing")
	require.Error(t, err)
}

func TestPublishSkillLockRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	source, workDir := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("skill"), 0o600))
	root := filepath.Join(workDir, ".agents")
	require.NoError(t, os.Mkdir(root, 0o750))
	lock, err := fileutil.TryLockFile(ctx, filepath.Join(root, ".dagu-skill-install.lock"), 0o600)
	require.NoError(t, err)
	blockedCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, publishSkill(blockedCtx, workDir, source, ".agents", "implement", "owner/repo"), context.DeadlineExceeded)
	require.NoFileExists(t, filepath.Join(root, "skills", "implement", "SKILL.md"))
	require.NoError(t, lock.Unlock())
	require.NoError(t, publishSkill(ctx, workDir, source, ".agents", "implement", "owner/repo"))
	require.NoError(t, publishSkill(ctx, workDir, source, ".agents", "implement", "owner/repo"))
}

func TestPublishSkillRejectsPartialSource(t *testing.T) {
	t.Parallel()
	source, workDir := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("skill"), 0o600))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, publishSkill(ctx, workDir, source, ".agents", "implement", "owner/repo"), context.Canceled)
	require.NoFileExists(t, filepath.Join(workDir, ".agents", "skills", "implement", "SKILL.md"))
}

// Test the actual managed-process path without fetching a skill or using npm.
func TestSkillInstallerDiagnosticsAndStop(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("shell-based subprocess test")
	}
	t.Run("diagnostics go to stderr", func(t *testing.T) {
		ctx := runtime.WithEnv(t.Context(), runtime.Env{})
		var stderr, stdout strings.Builder
		e := &harnessExecutor{stdout: &stdout, stderr: &stderr}
		cmd := exec.CommandContext(ctx, "sh", "-c", "echo installer-output; echo registry-failure >&2; exit 1")
		cmd.Cancel = nil
		err := e.runSkillInstaller(ctx, cmd)
		require.Error(t, err)
		require.Contains(t, stderr.String(), "registry-failure")
		require.Contains(t, stderr.String(), "installer-output")
		require.Empty(t, stdout.String())
		require.Nil(t, e.process)
	})
	t.Run("force stop reaches installer", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(runtime.WithEnv(t.Context(), runtime.Env{}), 10*time.Second)
		defer cancel()
		e := &harnessExecutor{}
		cmd := exec.CommandContext(ctx, "sh", "-c", "sleep 60")
		cmd.Cancel = nil
		done := make(chan error, 1)
		go func() { done <- e.runSkillInstaller(ctx, cmd) }()
		require.Eventually(t, func() bool {
			e.mu.Lock()
			defer e.mu.Unlock()
			return e.process != nil
		}, 3*time.Second, 10*time.Millisecond)
		require.NoError(t, e.Stop(cmdutil.ForceTermination()))
		select {
		case err := <-done:
			require.Error(t, err)
			require.Nil(t, e.process)
		case <-ctx.Done():
			t.Fatal("installer did not stop promptly")
		}
	})
}

func TestPublishSkillConcurrentReuse(t *testing.T) {
	t.Parallel()
	source, workDir := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("skill"), 0o600))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	root := filepath.Join(workDir, ".agents")
	require.NoError(t, os.Mkdir(root, 0o750))
	lock, err := fileutil.TryLockFile(ctx, filepath.Join(root, ".dagu-skill-install.lock"), 0o600)
	require.NoError(t, err)
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- publishSkill(ctx, workDir, source, ".agents", "implement", "owner/repo") }()
	}
	select {
	case err := <-done:
		_ = lock.Unlock()
		t.Fatalf("publisher returned before lock release: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	require.NoError(t, lock.Unlock())
	for range 2 {
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-ctx.Done():
			t.Fatal("publisher did not finish")
		}
	}
	require.FileExists(t, filepath.Join(root, "skills", "implement", "SKILL.md"))
}

func TestSkillInstallerPreservesRequestedStopCode(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("shell-based subprocess test")
	}
	for _, tc := range []struct {
		name   string
		intent cmdutil.TerminationIntent
		code   int
	}{
		{name: "graceful", intent: cmdutil.TerminationFromSignal(syscall.SIGTERM), code: 143},
		{name: "forced", intent: cmdutil.ForceTermination(), code: 137},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, timeout := context.WithTimeout(runtime.WithEnv(t.Context(), runtime.Env{}), 10*time.Second)
			defer timeout()
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			e := &harnessExecutor{skillCancel: cancel}
			cmd := exec.CommandContext(ctx, "sh", "-c", "sleep 60")
			cmd.Cancel = nil
			done := make(chan error, 1)
			go func() { done <- e.runSkillInstaller(ctx, cmd) }()
			require.Eventually(t, func() bool {
				e.mu.Lock()
				defer e.mu.Unlock()
				return e.process != nil
			}, 3*time.Second, 10*time.Millisecond)
			require.NoError(t, e.Stop(tc.intent))
			select {
			case err := <-done:
				require.Error(t, err)
				require.Equal(t, tc.code, e.acpStopCode)
			case <-time.After(5 * time.Second):
				t.Fatal("installer did not stop promptly")
			}
		})
	}
}

func TestCheckoutSkillCommit(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	ctx := runtime.WithEnv(t.Context(), runtime.Env{})
	repo := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(git, args...)
		cmd.Dir = repo
		// Keep an inherited GIT_DIR (as in a Git hook) away from the fixture.
		for _, entry := range os.Environ() {
			if !strings.HasPrefix(strings.ToUpper(entry), "GIT_") {
				cmd.Env = append(cmd.Env, entry)
			}
		}
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
		return strings.TrimSpace(string(out))
	}
	run("init", "--quiet")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	run("config", "commit.gpgsign", "false")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "SKILL.md"), []byte("pinned"), 0o600))
	run("add", "SKILL.md")
	run("commit", "--quiet", "-m", "pinned")
	sha := run("rev-parse", "HEAD")
	run("tag", "--no-sign", "v1.2.3")
	run("tag", "--no-sign", "-a", "-m", "release", "v1.2.4")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "SKILL.md"), []byte("different"), 0o600))
	run("add", "SKILL.md")
	run("commit", "--quiet", "-m", "different")

	projectHead := run("rev-parse", "HEAD")
	// These values would otherwise redirect init/fetch/checkout into the
	// source project, changing its HEAD or index.
	ctx = runtime.WithEnv(ctx, runtime.Env{Scope: cmnvalue.NewEnvScope(nil, true).WithEntries(map[string]string{
		"GIT_DIR":              filepath.Join(repo, ".git"),
		"GIT_WORK_TREE":        repo,
		"GIT_INDEX_FILE":       filepath.Join(repo, ".git", "index"),
		"GIT_OBJECT_DIRECTORY": filepath.Join(repo, ".git", "objects"),
	}, cmnvalue.EnvSourceStepEnv)})
	e := &harnessExecutor{}
	checkout := t.TempDir()
	require.NoError(t, e.checkoutSkillRevision(ctx, git, repo, sha, checkout))
	require.Equal(t, projectHead, run("rev-parse", "HEAD"))
	data, err := fileutil.ReadFile(filepath.Join(checkout, "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "pinned", string(data))

	// Both lightweight and annotated tags resolve to the tagged commit, even
	// when a branch of the same name points to different content.
	run("branch", "v1.2.3")
	run("branch", "v1.2.4")
	for _, tag := range []string{"v1.2.3", "v1.2.4"} {
		t.Run(tag, func(t *testing.T) {
			checkout := t.TempDir()
			require.NoError(t, e.checkoutSkillRevision(ctx, git, repo, tag, checkout))
			data, err := fileutil.ReadFile(filepath.Join(checkout, "SKILL.md"))
			require.NoError(t, err)
			require.Equal(t, "pinned", string(data))
		})
	}
	run("branch", "branch-only")
	for _, tag := range []string{"branch-only", "missing-tag"} {
		checkout := t.TempDir()
		require.Error(t, e.checkoutSkillRevision(ctx, git, repo, tag, checkout))
		require.NoFileExists(t, filepath.Join(checkout, "SKILL.md"))
	}
	require.Equal(t, projectHead, run("rev-parse", "HEAD"))

	// Git allows a branch or tag whose name is a full object ID. Even if
	// transport resolves that name, different content must never be accepted.
	run("branch", sha)
	run("tag", sha)
	checkout = t.TempDir()
	if err := e.checkoutSkillRevision(ctx, git, repo, sha, checkout); err == nil {
		data, err := fileutil.ReadFile(filepath.Join(checkout, "SKILL.md"))
		require.NoError(t, err)
		require.Equal(t, "pinned", string(data))
	} else {
		require.NoFileExists(t, filepath.Join(checkout, "SKILL.md"))
	}
}

// Model a flattened Aqua toolset bin and an original Node package directory.
// The installer must run from the original package even when the shim exists.
func TestResolveNodeDirUsesPackageEntrypoint(t *testing.T) {
	t.Parallel()
	name := "npx"
	if goruntime.GOOS == "windows" {
		name += ".cmd"
	}
	bin, pkg := t.TempDir(), t.TempDir()
	shim, target := filepath.Join(bin, name), filepath.Join(pkg, name)
	require.NoError(t, os.WriteFile(shim, []byte("flattened shim"), 0o700))
	require.NoError(t, os.WriteFile(target, []byte("original wrapper"), 0o700))
	manifestPath := filepath.Join(t.TempDir(), "manifest.json")
	manifest := dagutools.Manifest{Commands: map[string]dagutools.Command{
		"npx": {Name: "npx", Package: "nodejs/node", Path: shim, TargetPath: target},
	}}
	data, err := json.Marshal(manifest)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(manifestPath, data, 0o600))
	got, err := resolveNodeDir(t.TempDir(), map[string]string{
		"PATH": bin, dagutools.EnvManifest: manifestPath,
	})
	require.NoError(t, err)
	require.Equal(t, pkg, got)
}

// npm and the installer reach the network, so they receive only host and
// network settings, never workflow variables or secrets.
func TestSkillInstallerEnv(t *testing.T) {
	t.Parallel()
	sep := string(os.PathListSeparator)
	envs := map[string]string{
		"PATH": "/usr/bin", "HOME": "/home/dagu", "https_proxy": "http://proxy:3128",
		"npm_config_registry": "https://npm.example", "API_TOKEN": "secret",
		"GIT_DIR": "/project/.git", "DAG_RUN_ID": "run-1",
	}
	require.ElementsMatch(t, []string{
		"HOME=/home/dagu", "https_proxy=http://proxy:3128", "npm_config_registry=https://npm.example",
		"PATH=/opt/node/bin" + sep + "/usr/bin", "DISABLE_TELEMETRY=1", "DO_NOT_TRACK=1",
	}, skillInstallerEnv(envs, "/opt/node/bin"))
}

// The installer of the skills of a sandboxed step runs on this host, so it
// gets the settings of the Dagu process and the Node.js of Dagu, and not the
// variables of the step.
func TestSandboxSkillInstallerEnvs(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://host-proxy:3128")
	dag := &ir.DAG{Name: "skills", Env: []string{"HTTPS_PROXY=http://dag-proxy:3128", "PATH=/dag/bin", "FROM_DAG=1"}}
	ctx := runtime.NewContext(context.Background(), dag, "run-1", "", runtime.WithToolEnvs("PATH=/node/bin"))
	ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, ir.Step{Name: "agent"}))

	e := &harnessExecutor{sandbox: &sandboxstep.Sandbox{}}
	envs := e.skillInstallerEnvs(ctx)
	require.Equal(t, "http://host-proxy:3128", envs["HTTPS_PROXY"])
	require.Equal(t, "/node/bin", envs["PATH"])
	require.NotContains(t, envs, "FROM_DAG")
}

func TestSkillWorkingDirectory(t *testing.T) {
	t.Parallel()
	workDir := t.TempDir()
	for _, tc := range []struct {
		name   string
		suffix string
		cd     any
		fail   bool
	}{
		{name: "default"},
		{name: "same absolute", cd: workDir},
		{name: "same relative", cd: "."},
		{name: "different absolute", cd: t.TempDir(), fail: true},
		{name: "different relative", cd: "subdirectory", fail: true},
		{name: "multiple values", cd: []string{".", "other"}, fail: true},
		{name: "embedded value", suffix: "=../other", cd: "private", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, provider := range []struct{ name, key string }{{"codex", "cd"}, {"cursor", "workspace"}, {"grok", "cwd"}, {"omp", "cwd"}} {
				cfg := cliConfig(t, provider.name)
				cfg.flags = map[string]any{provider.key + tc.suffix: tc.cd}
				err := validateSkillWorkingDirectory(cfg, workDir)
				if tc.fail {
					require.ErrorContains(t, err, "working_dir")
					if tc.suffix != "" {
						require.Contains(t, err.Error(), "--"+provider.key)
						require.NotContains(t, err.Error(), "../other")
						require.NotContains(t, err.Error(), "private")
					}
				} else {
					require.NoError(t, err)
				}
			}
		})
	}
}

func TestSkillWorkingDirectoryRejectsFallbackBeforeExecution(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, key string
		value     any
	}{
		{name: "plain", key: "cd", value: "../other"},
		{name: "embedded", key: "cd=../other", value: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dag := &ir.DAG{WorkingDir: t.TempDir()}
			step := ir.Step{
				Name:     "implement",
				Commands: []ir.CommandEntry{{Command: "Implement"}},
				ExecutorConfig: ir.ExecutorConfig{
					Type: "harness",
					Config: map[string]any{
						"provider": "claude",
						"skills":   []map[string]any{{"source": "owner/repo", "name": "implement"}},
						"fallback": []map[string]any{{"provider": "codex", tc.key: tc.value}},
					},
				},
			}
			ctx := newHarnessTestContext(t, dag, step)
			_, err := newHarness(ctx, step)
			require.ErrorContains(t, err, "working_dir")
			require.NotContains(t, err.Error(), "../other")
		})
	}
}

func TestStoppedHostHarnessPreservesExitCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		intent cmdutil.TerminationIntent
		code   int
	}{
		{name: "graceful", intent: cmdutil.TerminationFromSignal(syscall.SIGTERM), code: 143},
		{name: "forced", intent: cmdutil.ForceTermination(), code: 137},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &harnessExecutor{configs: []providerConfig{{name: "codex"}, {name: "claude"}}}
			require.NoError(t, e.Stop(tc.intent))
			ctx := runtime.WithEnv(t.Context(), runtime.Env{})
			require.ErrorIs(t, e.Run(ctx), context.Canceled)
			require.Equal(t, tc.code, e.ExitCode())
		})
	}
}

func TestFallbackSkillsRejectedAtRuntime(t *testing.T) {
	t.Parallel()
	_, err := buildProviderConfigs(map[string]any{
		"provider": "claude",
		"fallback": []map[string]any{{
			"provider": "codex",
			"skills":   []map[string]any{{"source": "owner/repo", "name": "implement"}},
		}},
	}, nil)
	require.ErrorContains(t, err, "declare skills on the step, not inside fallback providers")
}

func TestSkillWorkingDirectoryWindowsVolumeCase(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS != "windows" {
		t.Skip("Windows drive letter spelling")
	}
	workDir := t.TempDir()
	volume := filepath.VolumeName(workDir)
	if len(volume) != 2 || volume[1] != ':' {
		t.Skip("requires a drive-letter path")
	}
	for _, spelling := range []string{strings.ToLower(volume), strings.ToUpper(volume)} {
		cfg := cliConfig(t, "codex")
		cfg.flags = map[string]any{"cd": spelling + workDir[len(volume):]}
		require.NoError(t, validateSkillWorkingDirectory(cfg, workDir))
	}
}

func TestSkillWorkingDirectoryNormalizesProviderOverride(t *testing.T) {
	t.Parallel()
	workDir := t.TempDir()
	for _, provider := range []struct{ name, key string }{{"codex", "cd"}, {"cursor", "workspace"}, {"grok", "cwd"}, {"omp", "cwd"}} {
		cfg := cliConfig(t, provider.name)
		cfg.flags = map[string]any{provider.key: "link/.."}
		require.NoError(t, validateSkillWorkingDirectory(cfg, workDir))
		require.Equal(t, workDir, cfg.flags[provider.key])
	}
}

func TestEnvPathValue(t *testing.T) {
	t.Parallel()
	require.Equal(t, "/a", envPathValue(map[string]string{"PATH": "/a"}))
	require.Empty(t, envPathValue(nil))
	if goruntime.GOOS == "windows" {
		require.Equal(t, `C:\b`, envPathValue(map[string]string{"Path": `C:\b`}))
	}
}
