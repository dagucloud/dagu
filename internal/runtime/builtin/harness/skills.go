// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/untrusted"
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

func (e *harnessExecutor) provisionSkills(ctx context.Context, agent string) error {
	if agent == "" {
		return errors.New("harness: no skills installer agent configured")
	}
	if e.step.Container != nil || e.step.Nodes != nil || rootContainerConfigured(ctx) || untrusted.FromContext(ctx) != nil {
		return errors.New("harness: skills require trusted host-local execution")
	}
	if e.isStopRequested() {
		return context.Canceled
	}
	workDir, err := filepath.Abs(e.workDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(workDir, 0o750); err != nil {
		return err
	}

	envs := runtime.AllEnvsMap(ctx)
	npx, err := resolveBinaryPath("npx", workDir, envs)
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

func (e *harnessExecutor) installSkill(ctx context.Context, workDir, npx, agent string, skill ir.HarnessSkill, envs map[string]string) error {
	staging, err := os.MkdirTemp("", "dagu-skill-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(staging) }()

	cmd := exec.CommandContext(ctx, npx, "--yes", skillsCLI, "add", skill.Source, "--skill", skill.Name, "--agent", agent, "--copy", "--yes") //nolint:gosec // Validated declarative skill and pinned installer.
	cmd.Dir = staging
	cmd.Env = runtime.AllEnvs(ctx)
	if err := adaptBatchCommand(cmd, func(name string) (string, error) {
		return resolveBinaryPath(name, workDir, envs)
	}); err != nil {
		return err
	}
	if err := cmd.Run(); err != nil {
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
		if err := publishSkill(workDir, source, root, skill.Name); err != nil {
			return err
		}
	}
	return nil
}

// stagedSkillRoots discovers the actual layout emitted by the installer.
// Supported built-in agents use project-local .<agent>/skills directories.
// No provider-specific path mapping or installer lockfile is copied.
func stagedSkillRoots(staging, name string) ([]string, error) {
	entries, err := os.ReadDir(staging)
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

// publishSkill never overwrites an existing project skill. An identical
// installation can be reused; a different revision needs an explicit cleanup.
func publishSkill(workDir, source, agentRoot, name string) error {
	agents := filepath.Join(workDir, agentRoot)
	if err := ensureSkillDirectory(agents); err != nil {
		return err
	}
	root := filepath.Join(agents, "skills")
	if err := ensureSkillDirectory(root); err != nil {
		return err
	}

	// An exclusive temporary directory coordinates Dagu processes publishing
	// into this worktree. A conflicting publisher fails rather than overwrites.
	lock := filepath.Join(agents, ".dagu-skill-install")
	if err := os.Mkdir(lock, 0o700); err != nil {
		return fmt.Errorf("acquire skill installation lock: %w", err)
	}
	defer func() { _ = os.Remove(lock) }()

	wanted, err := skillTree(source)
	if err != nil {
		return err
	}
	dest := filepath.Join(root, name)
	if err := os.Mkdir(dest, 0o750); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		existing, err := skillTree(dest)
		if err == nil && maps.Equal(wanted, existing) {
			return nil
		}
		return fmt.Errorf("existing project skill %q differs from requested source; refusing to overwrite", name)
	}
	if err := os.CopyFS(dest, os.DirFS(source)); err != nil {
		_ = os.RemoveAll(dest)
		return fmt.Errorf("copy skill directory: %w", err)
	}
	return nil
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
	fsys := os.DirFS(root)
	err = fs.WalkDir(fsys, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			tree[path] = skillFile{mode: fs.ModeDir}
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("skill contains non-regular file %q", path)
		}
		file, err := fsys.Open(path)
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
		return nil
	})
	return tree, err
}
