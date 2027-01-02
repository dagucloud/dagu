// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/dagucloud/dagu/v3/internal/agentcli"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/skill"
	dagutools "github.com/dagucloud/dagu/v3/internal/tools"
)

// The lockfile pins the installer and every dependency it loads, and npm
// checks each package against the lockfile's integrity hash.
//
//go:embed assets/skills/package.json assets/skills/package-lock.json
var skillsInstallerFiles embed.FS

const skillsInstallerAssets = "assets/skills"

// skillsInstallerID names one locked installer tree. It keys the installer
// cache and the record of where a published skill came from.
var skillsInstallerID = func() string {
	lock, err := skillsInstallerFiles.ReadFile(skillsInstallerAssets + "/package-lock.json")
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(lock)
	return "skills-" + hex.EncodeToString(sum[:8])
}()

// sharedSkillDir is the project directory of skills that most agents read. A
// provider without a directory of its own gets its skills there.
const sharedSkillDir = ".agents"

// skillAgentRoot is the project directory of the skills of an installer
// agent, or of a provider without one when agent is nil.
func skillAgentRoot(agent *agentcli.SkillAgent) string {
	if agent == nil {
		return sharedSkillDir
	}
	return cmp.Or(agent.Root, sharedSkillDir)
}

// projectSkillOrigin is the origin of a copy of a skill of the skills
// directory, in the record of a published copy.
const projectSkillOrigin = "dagu skills directory"

// sandboxSkillsDir is the folder of a sandbox where the CLI finds the skills of
// its attempt. It is the same for each attempt and each turn of a chat, since
// the first prompt of a conversation names the skills for all its turns.
const sandboxSkillsDir = "/run/dagu/skills"

// installedSkill is a skill of an attempt and the folder of the directory of
// the skills whose skills folder holds its copy.
type installedSkill struct {
	name string
	root string
}

// skillPrompt is the text that ends the prompt of an attempt. It names each
// skill of the step with the path of its SKILL.md, so an agent without native
// skill discovery can read it too.
func skillPrompt(dir string, skills []installedSkill) string {
	paths := make([]string, len(skills))
	for i, sk := range skills {
		paths[i] = sk.name + " at " + filepath.Join(dir, sk.root, "skills", sk.name, "SKILL.md")
	}
	return "\n\nLoad and follow these Agent Skills: " + strings.Join(paths, ", ") + "."
}

// skillsDir returns the folder that gets the skills of an attempt, and its path
// for the CLI: the working directory of the step, or for a step in a sandbox a
// new folder that ends with the step. A program of a sandbox can change the
// working directory while Dagu writes there, and lead the write out of it with
// a link.
func (e *harnessExecutor) skillsDir() (dir, cliDir string, err error) {
	if e.sandbox == nil {
		dir, err = filepath.Abs(e.workDir)
		return dir, dir, err
	}
	if dir, err = e.skillFiles.newDir(e.skillFiles.prefix); err != nil {
		return "", "", fmt.Errorf("harness: make the folder of the skills: %w", err)
	}
	e.skillDir = dir
	return dir, sandboxSkillsDir, nil
}

// skillInstallerEnvs returns the variables that decide how the skills
// installer runs on this host. A step in a sandbox decides none, since its
// variables, such as PATH, are for the sandbox: the installer gets those of
// the Dagu process, with the tools that Dagu provides for it.
func (e *harnessExecutor) skillInstallerEnvs(ctx context.Context) map[string]string {
	if e.sandbox == nil {
		return runtime.AllEnvsMap(ctx)
	}
	tools := runtime.GetEnv(ctx).Scope.AllBySource(cmnvalue.EnvSourceTools)
	return cmnvalue.NewEnvScope(nil, true).WithEntries(tools, cmnvalue.EnvSourceTools).ToMap()
}

// configureSkillProvider checks that the provider of an attempt can take the
// skills of the step, and sets the folder they go to. Skills from GitHub need
// a built-in CLI that the skills installer knows. Skills of the skills
// directory go to any provider that runs on this host: in the folder where
// the CLI reads skills, or in the shared folder.
func configureSkillProvider(cfg *providerConfig, fromGitHub bool) error {
	if cfg.definition != nil && cfg.definition.IsRemote() {
		return fmt.Errorf("harness: skills are not supported for remote ACP agent %q; use a provider that runs on this host", cfg.name)
	}
	var agent *agentcli.SkillAgent
	if cfg.cli != nil {
		agent = cfg.cli.SkillAgent
	}
	if fromGitHub && agent == nil {
		return fmt.Errorf("harness: skills from GitHub are not supported for provider %q; use a supported built-in host-local CLI provider, or a skill of the skills directory", cfg.name)
	}
	mode, err := cfg.mode.WithSkills()
	if err != nil {
		return fmt.Errorf("harness: %w", err)
	}
	cfg.mode = mode
	cfg.skillAgent = agent
	cfg.skillRoot = skillAgentRoot(agent)
	return nil
}

// validateSkillWorkingDirectory keeps native skill discovery rooted at the
// Dagu step directory. Provider directory overrides must not change that root.
func validateSkillWorkingDirectory(cfg providerConfig, workDir string) error {
	// The flags of a harnesses entry are its own.
	if cfg.cli == nil {
		return nil
	}
	key := cfg.cli.Harness.WorkDirOption
	if key == "" {
		return nil
	}
	args, _ := cfg.flags[ir.HarnessArgsKey].([]string)
	if err := cfg.cli.Harness.WorkDirArgsError(args); err != nil {
		return err
	}
	if err := cfg.cli.Harness.WorkDirOptionsError(cfg.flags); err != nil {
		return err
	}
	raw, ok := cfg.flags[key]
	if !ok || raw == nil {
		return nil
	}
	cd, ok := raw.(string)
	if !ok {
		return fmt.Errorf("harness: with.%s must be a single directory when using skills; use step working_dir", key)
	}
	if cd == "" {
		return nil
	}
	base, err := filepath.Abs(workDir)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(cd) {
		cd = filepath.Join(base, cd)
	}
	if sameSkillDirectory(base, filepath.Clean(cd)) {
		// Pass the validated absolute directory, not the original spelling:
		// a symlink followed by ".." can resolve differently from lexical
		// path cleaning when the provider interprets it.
		cfg.flags[key] = base
		return nil
	}
	return fmt.Errorf("harness: with.%s differs from the skill installation directory; use step working_dir instead", key)
}

// sameSkillDirectory accepts different spellings of the same directory,
// including drive-letter case on Windows. Do not equate distinct directories
// on a case-sensitive filesystem.
func sameSkillDirectory(base, other string) bool {
	if base == other {
		return true
	}
	if os.PathSeparator == '\\' {
		baseVolume, otherVolume := filepath.VolumeName(base), filepath.VolumeName(other)
		if strings.EqualFold(baseVolume, otherVolume) && base[len(baseVolume):] == other[len(otherVolume):] {
			return true
		}
	}
	baseInfo, err := fileutil.Stat(base)
	if err != nil || !baseInfo.IsDir() {
		return false
	}
	otherInfo, err := fileutil.Stat(other)
	return err == nil && otherInfo.IsDir() && os.SameFile(baseInfo, otherInfo)
}

// provisionSkills puts every skill of the step in the folder of the attempt
// that cfg configures, sets the prompt text that names them, and returns the
// skills of the skills directory as it read them.
func (e *harnessExecutor) provisionSkills(ctx context.Context, cfg providerConfig) ([]*skill.Skill, error) {
	if e.step.Container != nil || e.step.Nodes != nil || rootContainerConfigured(ctx) {
		return nil, errors.New("harness: skills require trusted host-local execution")
	}
	// Stop must cancel the whole provisioning operation, even between
	// subprocess exit and publishing the completed skill.
	e.mu.Lock()
	if e.stopRequested {
		e.mu.Unlock()
		return nil, context.Canceled
	}
	ctx, cancel := context.WithCancel(ctx)
	e.skillCancel = cancel
	e.mu.Unlock()
	defer func() {
		cancel()
		e.mu.Lock()
		e.skillCancel = nil
		e.mu.Unlock()
	}()
	dir, cliDir, err := e.skillsDir()
	if err != nil {
		return nil, err
	}
	if err := fileutil.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	installed, err := e.installSkills(ctx, dir, cfg.skillAgent)
	if err != nil {
		return nil, err
	}
	read, err := e.publishProjectSkills(ctx, dir, cfg.skillRoot)
	if err != nil {
		return nil, err
	}
	for _, entry := range e.projectSkills {
		installed = append(installed, installedSkill{name: entry.Name, root: cfg.skillRoot})
	}
	e.skillPrompt = skillPrompt(cliDir, installed)
	return read, nil
}

// installSkills installs the skills of the step from GitHub with the skills
// installer, for the installer's agent, and returns where each copy is.
func (e *harnessExecutor) installSkills(ctx context.Context, workDir string, agent *agentcli.SkillAgent) ([]installedSkill, error) {
	if len(e.skills) == 0 {
		return nil, nil
	}
	if agent == nil {
		return nil, errors.New("harness: no skills installer agent configured")
	}
	// A copy published from the same full commit SHA needs no network.
	installed := make([]installedSkill, len(e.skills))
	var pending []int
	for i, skill := range e.skills {
		installed[i] = installedSkill{name: skill.Name, root: skillAgentRoot(agent)}
		if !publishedPinnedSkill(workDir, agent, skill) {
			pending = append(pending, i)
		}
	}
	if len(pending) == 0 {
		return installed, nil
	}

	envs := e.skillInstallerEnvs(ctx)
	installer, err := e.prepareSkillsInstaller(ctx, workDir, envs)
	if err != nil {
		return nil, fmt.Errorf("harness: prepare skills installer: %w", err)
	}

	// Stage outside the project: the installer can overwrite skill directories
	// and generates a project lockfile. Only the requested directory is copied.
	for _, i := range pending {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		skill := e.skills[i]
		root, err := e.installSkill(ctx, workDir, installer, agent, skill, envs)
		if err != nil {
			return nil, fmt.Errorf("harness: provision skill %q: %w", skill.Name, err)
		}
		installed[i].root = root
	}
	return installed, nil
}

// publishProjectSkills copies each skill of the skills directory that the step
// names, as it is now, into root/skills/<name> of the working directory, and
// returns the skills as it read them.
func (e *harnessExecutor) publishProjectSkills(ctx context.Context, workDir, root string) ([]*skill.Skill, error) {
	if len(e.projectSkills) == 0 {
		return nil, nil
	}
	skills, err := runtime.ReadStepSkills(ctx, e.step.Name, e.projectSkills)
	if err != nil {
		return nil, fmt.Errorf("harness: %w", err)
	}
	staging, err := os.MkdirTemp("", "dagu-skill-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = fileutil.RemoveAll(staging) }()
	for _, sk := range skills {
		if e.isStopRequested() {
			return nil, context.Canceled
		}
		source := filepath.Join(staging, sk.Name)
		err := stageSkill(ctx, source, sk)
		if err == nil {
			err = publishSkill(ctx, workDir, source, root, sk.Name, projectSkillOrigin)
		}
		if err != nil {
			return nil, fmt.Errorf("harness: provision skill %q: %w", sk.Name, err)
		}
	}
	return skills, nil
}

// stageSkill writes the files of sk, with the bytes that its hash covers and
// their execute bits, into the new folder dir.
func stageSkill(ctx context.Context, dir string, sk *skill.Skill) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, file := range sk.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		perm := os.FileMode(0o644)
		if file.Executable {
			perm = 0o755
		}
		if err := copySkillFile(ctx, root, sk, ".", file.Path, 0o755, perm); err != nil {
			return fmt.Errorf("file %s: %w", file.Path, pathCause(err))
		}
	}
	return nil
}

// skillsInstaller is the locked installer, run with a specific Node.js.
type skillsInstaller struct {
	node    string
	cli     string
	nodeDir string
}

// prepareSkillsInstaller installs the locked installer once per tools
// directory and returns how to run it.
func (e *harnessExecutor) prepareSkillsInstaller(ctx context.Context, workDir string, envs map[string]string) (skillsInstaller, error) {
	nodeDir, err := resolveNodeDir(workDir, envs)
	if err != nil {
		return skillsInstaller{}, err
	}
	// Prefer the programs beside the selected npx so one Node.js runs all.
	lookup := map[string]string{"PATH": nodeDir + string(os.PathListSeparator) + envPathValue(envs)}
	node, err := resolveBinaryPath("node", workDir, lookup)
	if err != nil {
		return skillsInstaller{}, err
	}
	installer := skillsInstaller{node: node, nodeDir: nodeDir}

	cache := filepath.Join(skillsInstallerCacheRoot(ctx), skillsInstallerID)
	installer.cli = filepath.Join(cache, "node_modules", "skills", "bin", "cli.mjs")
	if regularFile(installer.cli) {
		return installer, nil
	}
	npm, err := resolveBinaryPath("npm", workDir, lookup)
	if err != nil {
		return skillsInstaller{}, err
	}
	if err := fileutil.MkdirAll(filepath.Dir(cache), 0o750); err != nil {
		return skillsInstaller{}, err
	}
	temp, err := os.MkdirTemp(filepath.Dir(cache), ".install-")
	if err != nil {
		return skillsInstaller{}, err
	}
	defer func() { _ = fileutil.RemoveAll(temp) }()
	for _, name := range []string{"package.json", "package-lock.json"} {
		data, err := skillsInstallerFiles.ReadFile(skillsInstallerAssets + "/" + name)
		if err != nil {
			return skillsInstaller{}, err
		}
		if err := os.WriteFile(filepath.Join(temp, name), data, 0o600); err != nil {
			return skillsInstaller{}, err
		}
	}
	cmd := exec.CommandContext(ctx, npm, "ci", "--ignore-scripts", "--omit=dev", "--no-audit", "--no-fund") //nolint:gosec // Fixed arguments and the resolved npm.
	cmd.Dir = temp
	cmd.Env = skillInstallerEnv(envs, nodeDir)
	cmd.Cancel = nil
	if err := adaptBatchCommand(cmd, func(name string) (string, error) {
		return resolveBinaryPath(name, workDir, lookup)
	}); err != nil {
		return skillsInstaller{}, err
	}
	if err := e.runSkillInstaller(ctx, cmd); err != nil {
		return skillsInstaller{}, fmt.Errorf("npm ci failed: %w", err)
	}
	// A cache entry without its entrypoint is incomplete; replace it. One
	// another process published meanwhile is complete and kept.
	if _, err := os.Lstat(cache); err == nil && !regularFile(installer.cli) {
		if err := fileutil.RemoveAll(cache); err != nil {
			return skillsInstaller{}, err
		}
	}
	if err := renameSkillDirectory(ctx, temp, cache); err != nil && !regularFile(installer.cli) {
		return skillsInstaller{}, err
	}
	return installer, nil
}

// skillsInstallerCacheRoot is shared by every run on the host.
func skillsInstallerCacheRoot(ctx context.Context) string {
	if dir := strings.TrimSpace(config.GetConfig(ctx).Paths.ToolsDir); dir != "" {
		return filepath.Join(dir, "harness-skills")
	}
	if dir, err := os.UserCacheDir(); err == nil {
		return filepath.Join(dir, "dagu", "harness-skills")
	}
	return filepath.Join(os.TempDir(), "dagu-harness-skills")
}

func regularFile(path string) bool {
	info, err := fileutil.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// resolveNodeDir finds the directory of the actual Node.js package, not the
// flattened command shims: on Windows npm.cmd locates its files beside itself.
func resolveNodeDir(workDir string, envs map[string]string) (string, error) {
	if path := envs[dagutools.EnvManifest]; path != "" {
		manifest, err := dagutools.ReadManifest(path)
		if err != nil {
			return "", err
		}
		npx, ok := manifest.Commands["npx"]
		if !ok || npx.Package != "nodejs/node" || !filepath.IsAbs(npx.TargetPath) {
			return "", errors.New("tool manifest does not contain the original Node.js npx entrypoint")
		}
		target, err := resolveBinaryPath(npx.TargetPath, workDir, envs)
		if err != nil {
			return "", err
		}
		return filepath.Dir(target), nil
	}
	npx, err := resolveBinaryPath("npx", workDir, envs)
	if err != nil {
		return "", err
	}
	return filepath.Dir(npx), nil
}

// skillInstallerEnvironment lists what npm, the installer and Git need to
// reach the network and their caches. Workflow variables and secrets stay
// out. Leaving out GIT_* also keeps Git away from the workflow's repository.
var skillInstallerEnvironment = map[string]bool{
	"ALL_PROXY": true, "APPDATA": true, "COMSPEC": true, "GIT_SSL_CAINFO": true,
	"HOME": true, "HTTP_PROXY": true, "HTTPS_PROXY": true, "LANG": true,
	"LOCALAPPDATA": true, "NODE_EXTRA_CA_CERTS": true, "NO_PROXY": true,
	"PATHEXT": true, "PROGRAMDATA": true, "SSL_CERT_DIR": true, "SSL_CERT_FILE": true,
	"SYSTEMROOT": true, "TEMP": true, "TMP": true, "TMPDIR": true,
	"USERPROFILE": true, "WINDIR": true, "XDG_CACHE_HOME": true, "XDG_CONFIG_HOME": true,
}

// skillInstallerEnv returns the allowed entries of envs, with binDir (if any)
// first on PATH and the installer's usage reporting turned off.
func skillInstallerEnv(envs map[string]string, binDir string) []string {
	env := make([]string, 0, len(skillInstallerEnvironment)+3)
	for key, value := range envs {
		normalized := strings.ToUpper(key)
		if skillInstallerEnvironment[normalized] || strings.HasPrefix(normalized, "LC_") ||
			strings.HasPrefix(normalized, "NPM_CONFIG_") {
			env = append(env, key+"="+value)
		}
	}
	pathValue := envPathValue(envs)
	if pathValue == "" {
		pathValue = os.Getenv("PATH")
	}
	if binDir != "" {
		pathValue = binDir + string(os.PathListSeparator) + pathValue
	}
	return append(env, "PATH="+pathValue, "DISABLE_TELEMETRY=1", "DO_NOT_TRACK=1")
}

// installSkill installs a skill from GitHub with the skills installer and
// returns the folder of the working directory whose skills folder holds the
// copy that the provider reads.
func (e *harnessExecutor) installSkill(ctx context.Context, workDir string, installer skillsInstaller, agent *agentcli.SkillAgent, skill ir.HarnessSkill, envs map[string]string) (string, error) {
	staging, err := os.MkdirTemp("", "dagu-skill-")
	if err != nil {
		return "", err
	}
	defer func() { _ = fileutil.RemoveAll(staging) }()

	// Resolve explicit revisions ourselves: tags must not select same-named
	// branches, and full commit pins must match the fetched commit. The same
	// installer then discovers skills from the private checkout.
	installSource := skill.Source
	if repo, revision, versioned := strings.Cut(skill.Source, "@"); versioned {
		git, err := resolveBinaryPath("git", workDir, envs)
		if err != nil {
			return "", fmt.Errorf("resolve git for versioned skill: %w", err)
		}
		checkout, err := os.MkdirTemp("", "dagu-skill-source-")
		if err != nil {
			return "", err
		}
		defer func() { _ = fileutil.RemoveAll(checkout) }()
		if err := e.checkoutSkillRevision(ctx, git, "https://github.com/"+repo+".git", revision, checkout); err != nil {
			return "", err
		}
		installSource = checkout
	}

	cmd := exec.CommandContext(ctx, installer.node, installer.cli, "add", installSource, "--skill", skill.Name, "--agent", agent.ID, "--copy", "--yes") //nolint:gosec // Validated declarative skill and locked installer.
	cmd.Dir = staging
	cmd.Env = skillInstallerEnv(envs, installer.nodeDir)
	// ManagedProcess owns cancellation of the whole process group.
	cmd.Cancel = nil
	// A host-provided node can be a batch wrapper on Windows.
	if err := adaptBatchCommand(cmd, func(name string) (string, error) {
		return resolveBinaryPath(name, workDir, envs)
	}); err != nil {
		return "", err
	}
	if err := e.runSkillInstaller(ctx, cmd); err != nil {
		return "", fmt.Errorf("skills CLI failed: %w", err)
	}
	roots, err := stagedSkillRoots(staging, skill.Name)
	if err != nil {
		return "", err
	}
	for _, root := range roots {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		source := filepath.Join(staging, root, "skills", skill.Name)
		if e.isStopRequested() {
			return "", context.Canceled
		}
		if err := publishSkill(ctx, workDir, source, root, skill.Name, skillOrigin(skill.Source)); err != nil {
			return "", err
		}
	}
	// The provider reads its own folder when the installer wrote one there.
	if root := skillAgentRoot(agent); slices.Contains(roots, root) {
		return root, nil
	}
	return roots[0], nil
}

// checkoutSkillRevision fetches a full commit SHA or an exact tag into a fresh
// repository. A branch cannot substitute for a tag, and a SHA-shaped ref cannot
// silently substitute different content for a full commit pin.
func (e *harnessExecutor) checkoutSkillRevision(ctx context.Context, git, remote, revision, checkout string) error {
	env := skillInstallerEnv(e.skillInstallerEnvs(ctx), "")
	run := func(stdout io.Writer, args ...string) error {
		cmd := exec.CommandContext(ctx, git, args...) //nolint:gosec // Git path and revision are validated by the caller.
		cmd.Dir = checkout
		cmd.Env = env
		cmd.Cancel = nil
		return e.runSkillCommand(ctx, cmd, stdout)
	}
	if err := run(nil, "init", "--quiet"); err != nil {
		return fmt.Errorf("initialize versioned skill checkout: %w", err)
	}
	pinned := ir.IsHarnessSkillCommitSHA(revision)
	ref := revision
	if !pinned {
		ref = "refs/tags/" + revision
	}
	if err := run(nil, "fetch", "--quiet", "--no-tags", "--depth=1", remote, ref); err != nil {
		return fmt.Errorf("fetch skill revision %s: %w", revision, err)
	}
	var actual bytes.Buffer
	if err := run(&actual, "rev-parse", "--verify", "FETCH_HEAD^{commit}"); err != nil {
		return fmt.Errorf("resolve fetched skill commit: %w", err)
	}
	commit := strings.TrimSpace(actual.String())
	if pinned && !strings.EqualFold(commit, revision) {
		return fmt.Errorf("pinned skill commit mismatch: requested %s, fetched %s", revision, commit)
	}
	if err := run(nil, "checkout", "--quiet", "--detach", commit); err != nil {
		return fmt.Errorf("check out skill revision %s: %w", revision, err)
	}
	return nil
}

// runSkillInstaller uses the same process registration, resource limits,
// cancellation, and stderr tail as a host CLI agent. Installer stdout is
// diagnostic output, not the step's agent result.
func (e *harnessExecutor) runSkillInstaller(ctx context.Context, cmd *exec.Cmd) error {
	return e.runSkillCommand(ctx, cmd, nil)
}

// runSkillCommand optionally captures machine-readable stdout separately.
func (e *harnessExecutor) runSkillCommand(ctx context.Context, cmd *exec.Cmd, stdout io.Writer) error {
	e.mu.Lock()
	if e.stopRequested {
		e.mu.Unlock()
		return context.Canceled
	}
	tw := runtime.NewOutputTail(ctx, e.stderrWriter())
	e.stderrTail = tw
	cmd.Stdout = tw
	if stdout != nil {
		cmd.Stdout = stdout
	}
	cmd.Stderr = tw
	spool, err := newStdoutSpool()
	if err != nil {
		e.mu.Unlock()
		return err
	}
	output, err := e.startAndWaitLocked(ctx, startHost(ctx, cmd, nil), spool, tw, nil, nil)
	e.mu.Lock()
	e.process = nil
	stopped := e.stopRequested
	e.mu.Unlock()
	if output != nil {
		_ = cleanupStdoutSpool(output)
	}
	if stopped && err == nil {
		return context.Canceled
	}
	return err
}

// stagedSkillRoots discovers the actual layout emitted by the installer.
// Supported built-in agents use project-local .<agent>/skills directories.
// No provider-specific path mapping or installer lockfile is copied.
func stagedSkillRoots(staging, name string) ([]string, error) {
	entries, err := fileutil.ReadDir(staging)
	if err != nil {
		return nil, err
	}
	var roots []string
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		root := filepath.Join(staging, entry.Name(), "skills")
		info, err := os.Lstat(root)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("installer skill root %q is not a real directory", root)
		}
		source := filepath.Join(root, name)
		info, err = os.Lstat(source)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("installed skill %q is not a real directory", source)
		}
		info, err = os.Lstat(filepath.Join(source, "SKILL.md"))
		if err != nil || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("installer did not produce a regular SKILL.md in %q", source)
		}
		roots = append(roots, entry.Name())
	}
	if len(roots) == 0 {
		return nil, errors.New("installer did not produce the requested SKILL.md")
	}
	return roots, nil
}

// publishSkill reuses an identical project skill and replaces a copy it
// published before, unless that copy has changed since. It never replaces
// any other existing skill. origin identifies the installer and source.
func publishSkill(ctx context.Context, workDir, source, agentRoot, name, origin string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	agents := filepath.Join(workDir, agentRoot)
	if err := ensureSkillDirectory(agents); err != nil {
		return err
	}
	root := filepath.Join(agents, "skills")
	if err := ensureSkillDirectory(root); err != nil {
		return err
	}

	// Keep the lock file: unlinking a locked inode can let another process
	// acquire a different inode. The OS releases ownership on process exit.
	lockPath := filepath.Join(agents, ".dagu-skill-install.lock")
	if info, err := os.Lstat(lockPath); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("skill installation lock must be a regular file: %q", lockPath)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	lock, err := waitSkillLock(ctx, lockPath)
	if err != nil {
		return fmt.Errorf("acquire skill installation lock: %w", err)
	}
	defer func() { _ = lock.Unlock() }()
	if err := ctx.Err(); err != nil {
		return err
	}

	skip := originSkipsEntry(origin)
	wanted, err := skillTree(source, skip)
	if err != nil {
		return err
	}
	dest := filepath.Join(root, name)
	record := skillRecordPath(agents, name)
	digest := skillTreeDigest(wanted)
	replace := false
	if _, err := os.Lstat(dest); err == nil {
		existing, err := skillTree(dest, skip)
		if err == nil && maps.Equal(wanted, existing) {
			// Note the new origin of Dagu's own copy, never claim another.
			if recorded, recordedOrigin, _ := readSkillRecord(record); recorded == digest && recordedOrigin != origin {
				return writeSkillRecord(record, digest, origin)
			}
			return nil
		}
		if err != nil || !publishedSkill(record, dest) {
			return fmt.Errorf("existing project skill %q differs from requested source and Dagu did not install it or it was edited since; refusing to overwrite", name)
		}
		replace = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	// Copy privately outside the discovery root first; a crash cannot
	// leave a partial discoverable skill. The lock serializes publishers.
	temp, err := os.MkdirTemp(agents, ".dagu-skill-")
	if err != nil {
		return err
	}
	defer func() { _ = fileutil.RemoveAll(temp) }()
	if err := os.CopyFS(temp, os.DirFS(source)); err != nil {
		return fmt.Errorf("copy skill directory: %w", err)
	}
	// CopyFS applies the process umask; restore the original execute bits
	// before publishing so scripts work and repeated installs compare equal.
	for path, entry := range wanted {
		if entry.mode.IsDir() {
			continue
		}
		target := filepath.Join(temp, path)
		info, err := os.Lstat(target)
		if err != nil {
			return err
		}
		mode := info.Mode().Perm()
		if mode&0o111 != entry.mode {
			if err := os.Chmod(target, mode&^0o111|entry.mode); err != nil {
				return fmt.Errorf("restore skill executable permissions: %w", err)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if replace {
		if err := replaceSkillDirectory(ctx, agents, temp, dest); err != nil {
			return fmt.Errorf("replace project skill %q: %w", name, err)
		}
	} else if err := renameSkillDirectory(ctx, temp, dest); err != nil {
		// External project tools do not take Dagu's lock. An atomic no-replace
		// rename protects even an empty directory created by such a tool.
		if _, statErr := os.Lstat(dest); statErr == nil {
			existing, treeErr := skillTree(dest, skip)
			if treeErr == nil && maps.Equal(wanted, existing) {
				return nil
			}
			return fmt.Errorf("existing project skill %q differs from requested source; refusing to overwrite", name)
		}
		return err
	}
	return writeSkillRecord(record, digest, origin)
}

// replaceSkillDirectory moves the old copy aside before moving the new one in,
// so a failed swap can put the old copy back.
func replaceSkillDirectory(ctx context.Context, agents, temp, dest string) error {
	aside, err := os.MkdirTemp(agents, ".dagu-skill-")
	if err != nil {
		return err
	}
	defer func() { _ = fileutil.RemoveAll(aside) }()
	old := filepath.Join(aside, filepath.Base(dest))
	if err := renameSkillDirectory(ctx, dest, old); err != nil {
		return err
	}
	if err := renameSkillDirectory(ctx, temp, dest); err != nil {
		return errors.Join(err, renameSkillDirectory(context.WithoutCancel(ctx), old, dest))
	}
	return nil
}

// renameSkillDirectory moves a directory to an absent target without replacing
// an existing one. NFS and SMB have no atomic no-replace rename, so there a
// plain rename runs once the target is confirmed absent. Publishers hold the
// skill lock; a plain rename still fails when the target is not empty.
func renameSkillDirectory(ctx context.Context, source, target string) error {
	err := fileutil.RenameDirNoReplace(ctx, source, target)
	if !errors.Is(err, errors.ErrUnsupported) && !errors.Is(err, syscall.EINVAL) {
		return err
	}
	if _, statErr := os.Lstat(target); !errors.Is(statErr, os.ErrNotExist) {
		return err
	}
	return fileutil.Rename(source, target)
}

// publishedSkill reports whether dir holds the copy named by record: one Dagu
// published that has not changed since. The copy is compared as its origin
// was, which can differ from the origin now requested.
func publishedSkill(record, dir string) bool {
	digest, origin, err := readSkillRecord(record)
	if err != nil {
		return false
	}
	tree, err := skillTree(dir, originSkipsEntry(origin))
	return err == nil && digest == skillTreeDigest(tree)
}

// publishedPinnedSkill reports whether Dagu's unchanged copy for agent came
// from the same installer and full commit SHA, so it can be reused offline.
func publishedPinnedSkill(workDir string, agent *agentcli.SkillAgent, skill ir.HarnessSkill) bool {
	_, revision, _ := strings.Cut(skill.Source, "@")
	if !ir.IsHarnessSkillCommitSHA(revision) {
		return false
	}
	agents := filepath.Join(workDir, skillAgentRoot(agent))
	digest, origin, err := readSkillRecord(skillRecordPath(agents, skill.Name))
	if err != nil || origin != skillOrigin(skill.Source) {
		return false
	}
	tree, err := skillTree(filepath.Join(agents, "skills", skill.Name), installerSkipsEntry)
	return err == nil && skillTreeDigest(tree) == digest
}

// skillRecordPath names the record of a published copy. It stays outside the
// discovery root.
func skillRecordPath(agents, name string) string {
	return filepath.Join(agents, ".dagu-skill-"+name+".sha256")
}

func skillOrigin(source string) string {
	return skillsInstallerID + " " + source
}

// readSkillRecord returns the digest of the published copy and its origin.
func readSkillRecord(path string) (digest, origin string, err error) {
	data, err := fileutil.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	digest, origin, _ = strings.Cut(strings.TrimSpace(string(data)), "\n")
	return strings.TrimSpace(digest), strings.TrimSpace(origin), nil
}

func writeSkillRecord(path, digest, origin string) error {
	return fileutil.WriteFileAtomic(path, []byte(digest+"\n"+origin+"\n"), 0o600)
}

// skillTreeDigest identifies the paths, contents and execute bits of a tree.
func skillTreeDigest(tree map[string]skillFile) string {
	hash := sha256.New()
	for _, path := range slices.Sorted(maps.Keys(tree)) {
		file := tree[path]
		_, _ = fmt.Fprintf(hash, "%s\x00%o\x00%x\n", filepath.ToSlash(path), file.mode, file.hash)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// waitSkillLock waits for the current publisher without blocking cancellation.
func waitSkillLock(ctx context.Context, path string) (*fileutil.FileLock, error) {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		lock, err := fileutil.TryLockFile(ctx, path, 0o600)
		if !errors.Is(err, fileutil.ErrLocked) {
			return lock, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

func ensureSkillDirectory(path string) error {
	if err := os.Mkdir(path, 0o750); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("skill path %q must be a real directory", path)
	}
	return nil
}

type skillFile struct {
	hash [sha256.Size]byte
	mode fs.FileMode
}

// skillTree lists the files of the skill at root, without the entries that
// skip names.
func skillTree(root string, skip func(fs.DirEntry) bool) (map[string]skillFile, error) {
	info, err := os.Lstat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("skill root must be a real directory")
	}
	tree := make(map[string]skillFile)
	// Traverse with the retrying filesystem helpers on Windows.
	var walk func(string) error
	walk = func(rel string) error {
		tree[rel] = skillFile{mode: fs.ModeDir}
		entries, err := fileutil.ReadDir(filepath.Join(root, rel))
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if skip(entry) {
				continue
			}
			path := filepath.Join(rel, entry.Name())
			if entry.IsDir() {
				if err := walk(path); err != nil {
					return err
				}
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("skill contains non-regular file %q", path)
			}
			file, err := fileutil.Open(filepath.Join(root, path))
			if err != nil {
				return err
			}
			hash := sha256.New()
			_, readErr := io.Copy(hash, file)
			if err := errors.Join(readErr, file.Close()); err != nil {
				return err
			}
			var sum [sha256.Size]byte
			copy(sum[:], hash.Sum(nil))
			tree[path] = skillFile{hash: sum, mode: info.Mode().Perm() & 0o111}
		}
		return nil
	}
	return tree, walk(".")
}

// originSkipsEntry returns the rule that leaves entries out of the comparison
// of a copy from origin.
func originSkipsEntry(origin string) func(fs.DirEntry) bool {
	if origin == projectSkillOrigin {
		return runSkipsEntry
	}
	return installerSkipsEntry
}

// installerSkipsEntry reports whether the pinned installer leaves an entry out
// of a skill it copies, or running the skill can create it.
func installerSkipsEntry(entry fs.DirEntry) bool {
	switch entry.Name() {
	case "metadata.json":
		return true
	case ".git":
		return entry.IsDir()
	default:
		return runSkipsEntry(entry)
	}
}

// runSkipsEntry reports whether running a skill can create an entry, such as
// a Python bytecode cache. Such an entry must not make a published copy look
// edited.
func runSkipsEntry(entry fs.DirEntry) bool {
	switch entry.Name() {
	case "__pycache__", "__pypackages__":
		return entry.IsDir()
	default:
		return false
	}
}
