// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"bytes"
	"context"
	"crypto/sha256"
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

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/untrusted"
	dagutools "github.com/dagucloud/dagu/v2/internal/tools"
)

// Pin the installer independently of the skill source revision.
const skillsCLI = "skills@1.10.1"

func skillPrompt(prompt string, skills []ir.HarnessSkill) string {
	names := make([]string, 0, len(skills))
	for _, skill := range skills {
		names = append(names, skill.Name)
	}
	return prompt + "\n\nLoad and follow these installed Agent Skills using your native skill discovery: " + strings.Join(names, ", ") + "."
}

// configureSkillProvider validates the effective provider, including fallbacks.
func configureSkillProvider(cfg *providerConfig) error {
	agent, ok := ir.HarnessSkillAgent(cfg.name)
	if !ok || cfg.definition != nil {
		return fmt.Errorf("harness: skills are not supported for provider %q; use a supported built-in host-local CLI provider", cfg.name)
	}
	if cfg.required {
		return errors.New("harness: skills do not support managed OpenCode; set managed: false")
	}
	cfg.skillAgent = agent
	if cfg.managed {
		cfg.managed = false
		cfg.modeReason = "declared skills require the local CLI"
	}
	return nil
}

// validateSkillWorkingDirectory keeps native skill discovery rooted at the
// Dagu step directory. Provider directory overrides must not change that root.
func validateSkillWorkingDirectory(cfg providerConfig, workDir string) error {
	var key string
	switch cfg.name {
	case "codex":
		key = "cd"
	case "opencode":
		key = "dir"
	case "cursor":
		key = "workspace"
	default:
		return nil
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

func (e *harnessExecutor) provisionSkills(ctx context.Context, agent string) error {
	if agent == "" {
		return errors.New("harness: no skills installer agent configured")
	}
	if e.step.Container != nil || e.step.Nodes != nil || rootContainerConfigured(ctx) || untrusted.FromContext(ctx) != nil {
		return errors.New("harness: skills require trusted host-local execution")
	}
	// Stop must cancel the whole provisioning operation, even between
	// subprocess exit and publishing the completed skill.
	e.mu.Lock()
	if e.stopRequested {
		e.mu.Unlock()
		return context.Canceled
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
	workDir, err := filepath.Abs(e.workDir)
	if err != nil {
		return err
	}
	if err := fileutil.MkdirAll(workDir, 0o750); err != nil {
		return err
	}

	envs := runtime.AllEnvsMap(ctx)
	npx, err := resolveSkillInstaller(workDir, envs)
	if err != nil {
		return fmt.Errorf("harness: resolve skills installer: %w", err)
	}

	// Stage outside the project: the installer can overwrite skill directories
	// and generates a project lockfile. Only the requested directory is copied.
	for _, skill := range e.skills {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := e.installSkill(ctx, workDir, npx, agent, skill, envs); err != nil {
			return fmt.Errorf("harness: provision skill %q: %w", skill.Name, err)
		}
	}
	return nil
}

// resolveSkillInstaller uses the actual Node package entrypoint, not the
// flattened command shim. On Windows npx.cmd locates npm beside itself.
func resolveSkillInstaller(workDir string, envs map[string]string) (string, error) {
	if path := envs[dagutools.EnvManifest]; path != "" {
		manifest, err := dagutools.ReadManifest(path)
		if err != nil {
			return "", err
		}
		npx, ok := manifest.Commands["npx"]
		if !ok || npx.Package != "nodejs/node" || !filepath.IsAbs(npx.TargetPath) {
			return "", errors.New("tool manifest does not contain the original Node.js npx entrypoint")
		}
		return resolveBinaryPath(npx.TargetPath, workDir, envs)
	}
	return resolveBinaryPath("npx", workDir, envs)
}

// skillInstallerEnvironment lists what the installer and Git need to reach
// the network and their caches. Workflow variables and secrets stay out: npx
// resolves the installer's dependencies at run time. Leaving out GIT_* also
// keeps Git away from the workflow's repository.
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

func (e *harnessExecutor) installSkill(ctx context.Context, workDir, npx, agent string, skill ir.HarnessSkill, envs map[string]string) error {
	staging, err := os.MkdirTemp("", "dagu-skill-")
	if err != nil {
		return err
	}
	defer func() { _ = fileutil.RemoveAll(staging) }()

	// Resolve explicit revisions ourselves: tags must not select same-named
	// branches, and full commit pins must match the fetched commit. The same
	// installer then discovers skills from the private checkout.
	installSource := skill.Source
	if repo, revision, versioned := strings.Cut(skill.Source, "@"); versioned {
		git, err := resolveBinaryPath("git", workDir, envs)
		if err != nil {
			return fmt.Errorf("resolve git for versioned skill: %w", err)
		}
		checkout, err := os.MkdirTemp("", "dagu-skill-source-")
		if err != nil {
			return err
		}
		defer func() { _ = fileutil.RemoveAll(checkout) }()
		if err := e.checkoutSkillRevision(ctx, git, "https://github.com/"+repo+".git", revision, checkout); err != nil {
			return err
		}
		installSource = checkout
	}

	cmd := exec.CommandContext(ctx, npx, "--yes", skillsCLI, "add", installSource, "--skill", skill.Name, "--agent", agent, "--copy", "--yes") //nolint:gosec // Validated declarative skill and pinned installer.
	cmd.Dir = staging
	// npx's directory comes first so its children use the same Node and npm.
	cmd.Env = skillInstallerEnv(envs, filepath.Dir(npx))
	// ManagedProcess owns cancellation of the whole process group.
	cmd.Cancel = nil
	if err := adaptBatchCommand(cmd, func(name string) (string, error) {
		return resolveBinaryPath(name, workDir, envs)
	}); err != nil {
		return err
	}
	if err := e.runSkillInstaller(ctx, cmd); err != nil {
		return fmt.Errorf("skills CLI failed: %w", err)
	}
	roots, err := stagedSkillRoots(staging, skill.Name)
	if err != nil {
		return err
	}
	for _, root := range roots {
		if err := ctx.Err(); err != nil {
			return err
		}
		source := filepath.Join(staging, root, "skills", skill.Name)
		if e.isStopRequested() {
			return context.Canceled
		}
		if err := publishSkill(ctx, workDir, source, root, skill.Name); err != nil {
			return err
		}
	}
	return nil
}

// checkoutSkillRevision fetches a full commit SHA or an exact tag into a fresh
// repository. A branch cannot substitute for a tag, and a SHA-shaped ref cannot
// silently substitute different content for a full commit pin.
func (e *harnessExecutor) checkoutSkillRevision(ctx context.Context, git, remote, revision, checkout string) error {
	env := skillInstallerEnv(runtime.AllEnvsMap(ctx), "")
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
	encoding := runtime.GetEnv(ctx).LogEncodingCharset
	tw := executor.NewTailWriterWithEncoding(e.stderrWriter(), 0, encoding)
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
	output, err := e.startAndWaitLocked(ctx, cmd, spool, tw, encoding)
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
// any other existing skill.
func publishSkill(ctx context.Context, workDir, source, agentRoot, name string) error {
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

	wanted, err := skillTree(source)
	if err != nil {
		return err
	}
	dest := filepath.Join(root, name)
	// The record of the published copy stays outside the discovery root.
	record := filepath.Join(agents, ".dagu-skill-"+name+".sha256")
	replace := false
	if _, err := os.Lstat(dest); err == nil {
		existing, err := skillTree(dest)
		if err == nil && maps.Equal(wanted, existing) {
			return nil
		}
		if err != nil || !publishedSkill(record, existing) {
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
			existing, treeErr := skillTree(dest)
			if treeErr == nil && maps.Equal(wanted, existing) {
				return nil
			}
			return fmt.Errorf("existing project skill %q differs from requested source; refusing to overwrite", name)
		}
		return err
	}
	return fileutil.WriteFileAtomic(record, []byte(skillTreeDigest(wanted)+"\n"), 0o600)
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

// publishedSkill reports whether tree is the copy named by record: one Dagu
// published that has not changed since.
func publishedSkill(record string, tree map[string]skillFile) bool {
	data, err := fileutil.ReadFile(record)
	return err == nil && strings.TrimSpace(string(data)) == skillTreeDigest(tree)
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

func skillTree(root string) (map[string]skillFile, error) {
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
			if installerSkipsEntry(entry) {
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

// installerSkipsEntry reports whether the pinned installer leaves an entry out
// of a skill it copies. Running a skill can create such entries, such as a
// Python bytecode cache, and they must not make a published copy look edited.
func installerSkipsEntry(entry fs.DirEntry) bool {
	switch entry.Name() {
	case "metadata.json":
		return true
	case ".git", "__pycache__", "__pypackages__":
		return entry.IsDir()
	default:
		return false
	}
}
