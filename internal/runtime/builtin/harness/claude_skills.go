// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/untrusted"
	"github.com/dagucloud/dagu/v2/internal/skill"
)

// Spec 091, "Skills": the agent directory of an attempt, with each skill of
// the step mounted for the CLI.

// reasonSkillsMount is the reason of an attempt whose skills Dagu could not
// mount.
const reasonSkillsMount = "skills_mount"

// claudeSkillTool is the tool of the CLI that reads a mounted skill.
const claudeSkillTool = "Skill"

// claudeSkillsDir is the folder of the agent directory where the CLI finds
// the skills.
const claudeSkillsDir = ".claude/skills"

const (
	// mountDirPerm and mountFilePerm let only the owner read the mount. With
	// isolation, ShareReadOnlyTree then gives the restricted user read access.
	mountDirPerm  = 0o700
	mountFilePerm = 0o400
)

// agentDirName is the agent directory in the folder of the attempt. The
// removal of that folder also removes an agent directory that the CLI renamed
// inside it.
const agentDirName = "agent"

// mountSkills copies the whole folder of each skill from skillsDir into
// <agent directory>/.claude/skills/<name>/, in a new folder of the attempt
// that the CLI of step can read and cannot change. Each skill must still have
// the version that the run names: a skill that changed, is gone or is refused
// fails the mount, and so does the end of ctx. It returns the agent directory,
// or "" when there is no skill, and the func that removes the folder of the
// attempt. The caller calls that func after a failed mount too.
func mountSkills(ctx context.Context, step *untrusted.Step, skillsDir string, skills []ir.SkillEntry) (string, func() error, error) {
	if len(skills) == 0 {
		return "", func() error { return nil }, nil
	}
	noop := func() error { return nil }
	if skillsDir == "" {
		return "", noop, errors.New("this run has no skills directory to mount the skills from")
	}
	dir, remove, err := step.ReadOnlyDir("dagu-claude-agent-")
	if err != nil {
		return "", noop, fmt.Errorf("create the agent directory: %w", err)
	}
	err = copySkills(ctx, dir, skill.NewStore(skillsDir), skills)
	if err == nil {
		err = step.ShareReadOnlyTree(ctx, dir)
	}
	// A stop that comes after the last check of a step still fails the mount.
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return "", remove, err
	}
	return filepath.Join(dir, agentDirName), remove, nil
}

// copySkills writes the files of each skill below the agent directory in dir.
// Every write stays in dir, whatever the name of a file.
func copySkills(ctx context.Context, dir string, store *skill.Store, skills []ir.SkillEntry) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, entry := range skills {
		if err := ctx.Err(); err != nil {
			return err
		}
		sk, err := readMountedSkill(ctx, store, entry)
		if err != nil {
			return err
		}
		folder := path.Join(agentDirName, claudeSkillsDir, sk.Name)
		if err := root.MkdirAll(filepath.FromSlash(folder), mountDirPerm); err != nil {
			return fmt.Errorf("skill %q: create its folder: %w", sk.Name, err)
		}
		for _, file := range sk.Files {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := copySkillFile(ctx, root, sk, folder, file.Path); err != nil {
				return fmt.Errorf("skill %q: file %s: %w", sk.Name, file.Path, pathCause(err))
			}
		}
	}
	return nil
}

// readMountedSkill reads the folder of entry and checks that it is the
// version that the run names.
func readMountedSkill(ctx context.Context, store *skill.Store, entry ir.SkillEntry) (*skill.Skill, error) {
	sk, err := store.ReadContext(ctx, entry.Name)
	switch {
	case errors.Is(err, skill.ErrNotFound):
		return nil, fmt.Errorf("skill %q no longer exists in the skills directory", entry.Name)
	case err != nil:
		return nil, fmt.Errorf("skill %q: %w", entry.Name, pathCause(err))
	}
	// The issues are named by their rules: a message can quote the content of
	// a file, which can hold a secret of the run.
	if issues := sk.Errors(); len(issues) > 0 {
		rules := make([]string, len(issues))
		for i, issue := range issues {
			rules[i] = issue.Rule
		}
		return nil, fmt.Errorf("skill %q is refused because it no longer follows the Agent Skills format: rules %s",
			entry.Name, strings.Join(rules, ", "))
	}
	if entry.Hash == "" {
		return nil, fmt.Errorf("the run names no version of the skill %q", entry.Name)
	}
	if sk.Hash != entry.Hash {
		return nil, fmt.Errorf("skill %q changed after the run took version %s; start a new run to use the skill as it is now",
			entry.Name, entry.Hash)
	}
	return sk, nil
}

// copySkillFile copies the file rel of sk, with the bytes that its hash
// covers, to folder/rel in root.
func copySkillFile(ctx context.Context, root *os.Root, sk *skill.Skill, folder, rel string) error {
	target := path.Join(folder, rel)
	if err := root.MkdirAll(filepath.FromSlash(path.Dir(target)), mountDirPerm); err != nil {
		return err
	}
	src, err := sk.Open(rel)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := root.OpenFile(filepath.FromSlash(target), os.O_WRONLY|os.O_CREATE|os.O_EXCL, mountFilePerm)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, ctxReader{ctx: ctx, r: src})
	return errors.Join(err, dst.Close())
}

// ctxReader ends a read with the error of ctx once ctx ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// mountSkills mounts the skills of an attempt as the dialect of the step's
// provider does. A stop of the step ends the mount as the end of ctx does,
// with the reason interrupted. The error of a failed mount holds no value of
// masker. The caller calls the returned func after a failed mount too.
func (a *agentHarness) mountSkills(ctx context.Context, skills []ir.SkillEntry, masker *masking.Masker) (string, func() error, error) {
	a.mu.Lock()
	if a.stopRequested {
		a.mu.Unlock()
		return "", func() error { return nil }, executor.NewAgentError(executor.AgentKindError, 1, reasonInterrupted, context.Canceled)
	}
	ctx, cancel := context.WithCancel(ctx)
	a.skillCancel = cancel
	a.mu.Unlock()
	defer func() {
		cancel()
		a.mu.Lock()
		a.skillCancel = nil
		a.mu.Unlock()
	}()
	dir, remove, err := a.dialect.mountSkills(ctx, untrusted.FromContext(ctx), skillsDir(ctx), skills)
	if err != nil {
		reason := reasonSkillsMount
		if ctx.Err() != nil {
			reason = reasonInterrupted
		}
		return "", remove, executor.NewAgentError(executor.AgentKindError, 1, reason, errors.New(masker.MaskString(err.Error())))
	}
	return dir, remove, nil
}

// skillsDir returns the skills directory of the run's project, or "" when
// the run has none.
func skillsDir(ctx context.Context) string {
	if rCtx, ok := runtime.LookupDAGContext(ctx); ok {
		return rCtx.SkillsDir
	}
	return ""
}

// skillDefinitions returns the record of skills, with the secret values of
// the run masked in each description.
func skillDefinitions(skills []ir.SkillEntry, masker *masking.Masker) []ir.SkillDefinition {
	var definitions []ir.SkillDefinition
	for _, entry := range skills {
		definitions = append(definitions, ir.SkillDefinition{
			Name: entry.Name, Description: masker.MaskString(entry.Description), Hash: entry.Hash,
		})
	}
	return definitions
}

// pathCause drops the path of an error of the file system, which names a
// folder of the server.
func pathCause(err error) error {
	if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
		return pathErr.Err
	}
	return err
}
