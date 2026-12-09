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

	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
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

// mountSkills copies the whole folder of each skill from skillsDir into
// <agent directory>/.claude/skills/<name>/, in a new folder of the attempt
// that the CLI of step can read and cannot change. Each skill must still have
// the version that the run names: a skill that changed, is gone or is refused
// fails the mount. It returns the agent directory with the func that removes
// it, or "" when there is no skill.
func mountSkills(step *untrusted.Step, skillsDir string, skills []ir.SkillEntry) (string, func() error, error) {
	if len(skills) == 0 {
		return "", func() error { return nil }, nil
	}
	if skillsDir == "" {
		return "", nil, errors.New("this run has no skills directory to mount the skills from")
	}
	dir, remove, err := step.ReadOnlyDir("dagu-claude-agent-")
	if err != nil {
		return "", nil, fmt.Errorf("create the agent directory: %w", err)
	}
	err = copySkills(dir, skill.NewStore(skillsDir), skills)
	if err == nil {
		err = step.ShareReadOnlyTree(dir)
	}
	if err != nil {
		_ = remove()
		return "", nil, err
	}
	return dir, remove, nil
}

// copySkills writes the files of each skill below dir. Every write stays in
// dir, whatever the name of a file.
func copySkills(dir string, store *skill.Store, skills []ir.SkillEntry) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, entry := range skills {
		sk, err := readMountedSkill(store, entry)
		if err != nil {
			return err
		}
		folder := path.Join(claudeSkillsDir, sk.Name)
		if err := root.MkdirAll(filepath.FromSlash(folder), mountDirPerm); err != nil {
			return fmt.Errorf("skill %q: create its folder: %w", sk.Name, err)
		}
		for _, file := range sk.Files {
			if err := copySkillFile(root, sk, folder, file.Path); err != nil {
				return fmt.Errorf("skill %q: file %s: %w", sk.Name, file.Path, pathCause(err))
			}
		}
	}
	return nil
}

// readMountedSkill reads the folder of entry and checks that it is the
// version that the run names.
func readMountedSkill(store *skill.Store, entry ir.SkillEntry) (*skill.Skill, error) {
	sk, err := store.Read(entry.Name)
	switch {
	case errors.Is(err, skill.ErrNotFound):
		return nil, fmt.Errorf("skill %q no longer exists in the skills directory", entry.Name)
	case err != nil:
		return nil, fmt.Errorf("skill %q: %w", entry.Name, pathCause(err))
	}
	if err := sk.Err(); err != nil {
		return nil, err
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
func copySkillFile(root *os.Root, sk *skill.Skill, folder, rel string) error {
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
	_, err = io.Copy(dst, src)
	return errors.Join(err, dst.Close())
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
