// Copyright The Dagu Authors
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

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/skill"
)

// Spec 091, "Skills": the agent directory of an attempt, with each skill of
// the step mounted for the CLI, and the copies in the working directory for
// a provider that agent.run does not drive.

// reasonSkillsMount is the reason of an attempt whose skills Dagu could not
// mount.
const reasonSkillsMount = "skills_mount"

const (
	// mountDirPerm and mountFilePerm let only the owner read the mount.
	mountDirPerm  = 0o700
	mountFilePerm = 0o400
)

// agentDirName is the agent directory in the folder of the attempt. The
// removal of that folder also removes an agent directory that the CLI renamed
// inside it.
const agentDirName = "agent"

// skillMount is the result of a mount of the skills of a step.
type skillMount struct {
	// dir is the agent directory, or "" when no skill is mounted.
	dir string
	// skills are the skills as the mount read them.
	skills []*skill.Skill
	// remove removes the folder of the attempt. The caller calls it after a
	// failed mount too.
	remove func() error
}

// noMount is the mount of no skill.
func noMount() skillMount {
	return skillMount{remove: func() error { return nil }}
}

// mountSkills reads each skill of the step stepName as it is now and copies
// its whole folder into <agent directory>/<files.Dir>/<name>/, in a new
// temp folder of the attempt of the CLI named cli. A skill that is gone or
// refused fails the mount, and so does the end of ctx.
func mountSkills(ctx context.Context, stepName, cli string, files agentcli.SkillFiles, entries []ir.SkillEntry) (skillMount, error) {
	if len(entries) == 0 {
		return noMount(), nil
	}
	skills, err := runtime.ReadStepSkills(ctx, stepName, entries)
	if err != nil {
		return noMount(), err
	}
	dir, remove, err := newTempDir("dagu-" + cli + "-agent-")
	if err != nil {
		return noMount(), fmt.Errorf("create the agent directory: %w", err)
	}
	err = copySkills(ctx, dir, files.Dir, skills)
	// A stop that comes after the last check of a step still fails the mount.
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return skillMount{remove: remove}, err
	}
	return skillMount{dir: filepath.Join(dir, agentDirName), skills: skills, remove: remove}, nil
}

// copySkills writes the files of each skill below skillsDir of the agent
// directory in dir. Every write stays in dir, whatever the name of a file.
func copySkills(ctx context.Context, dir, skillsDir string, skills []*skill.Skill) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, sk := range skills {
		if err := ctx.Err(); err != nil {
			return err
		}
		folder := path.Join(agentDirName, skillsDir, sk.Name)
		if err := root.MkdirAll(filepath.FromSlash(folder), mountDirPerm); err != nil {
			return fmt.Errorf("skill %q: create its folder: %w", sk.Name, err)
		}
		for _, file := range sk.Files {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := copySkillFile(ctx, root, sk, folder, file.Path, mountDirPerm, mountFilePerm); err != nil {
				return fmt.Errorf("skill %q: file %s: %w", sk.Name, file.Path, pathCause(err))
			}
		}
	}
	return nil
}

// copySkillFile copies the file rel of sk, with the bytes that its hash
// covers, to folder/rel in root, creating folders with dirPerm and the file
// with filePerm.
func copySkillFile(ctx context.Context, root *os.Root, sk *skill.Skill, folder, rel string, dirPerm, filePerm os.FileMode) error {
	target := path.Join(folder, rel)
	if err := root.MkdirAll(filepath.FromSlash(path.Dir(target)), dirPerm); err != nil {
		return err
	}
	src, err := sk.Open(rel)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := root.OpenFile(filepath.FromSlash(target), os.O_WRONLY|os.O_CREATE|os.O_EXCL, filePerm)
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

// mountSkills mounts the skills of an attempt for a CLI that reads them as
// files, and mounts none for one that gets them through tools. A failed
// mount is a skillsFailure.
func (a *agentHarness) mountSkills(ctx context.Context, skills []ir.SkillEntry, masker *masking.Masker) (skillMount, error) {
	mount := noMount()
	stopped, err := a.whileSkillsLoad(ctx, func(ctx context.Context) error {
		if a.driver == nil {
			return nil
		}
		files, ok := a.driver.Skills.(agentcli.SkillFiles)
		if !ok {
			return nil
		}
		var err error
		mount, err = mountSkills(ctx, a.step.Name, a.cli.Name, files, skills)
		return err
	})
	if err != nil {
		return mount, skillsFailure(stopped, err, masker)
	}
	return mount, nil
}

// provisionWorkDirSkills gives the skills of the step to a provider that takes
// them in the working directory, as harness.run gives them, records them, and
// returns prompt with the line that names them. It returns prompt as it is
// for any other provider. A skill that Dagu cannot give is a skillsFailure.
func (a *agentHarness) provisionWorkDirSkills(ctx context.Context, prompt string, secrets []string) (string, error) {
	cfg := a.configs[0]
	if cfg.skillRoot == "" {
		return prompt, nil
	}
	masker := masking.NewValueMasker(secrets)
	skills, err := a.provisionSkills(ctx, cfg)
	if err != nil {
		return "", skillsFailure(ctx.Err() != nil || a.isStopRequested(), err, masker)
	}
	a.skills = skillDefinitions(skills, masker)
	prompt += a.skillPrompt
	// The joined text can spell a secret that neither part holds.
	if holdsSecret(prompt, secrets) {
		return "", errors.New("agent.run: the prompt with the list of the skills holds the value of a secret of the run, which never goes in the arguments of the CLI")
	}
	return prompt, nil
}

// whileSkillsLoad runs load with a context that a stop of the step ends as
// the end of ctx does, and reports whether the step stopped.
func (a *agentHarness) whileSkillsLoad(ctx context.Context, load func(context.Context) error) (bool, error) {
	a.mu.Lock()
	if a.stopRequested {
		a.mu.Unlock()
		return true, context.Canceled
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
	err := load(ctx)
	return ctx.Err() != nil, err
}

// skillsFailure is the error of an attempt whose skills Dagu could not give
// the agent: the reason is interrupted after a stop and skills_mount
// otherwise. It holds no value of masker.
func skillsFailure(stopped bool, err error, masker *masking.Masker) error {
	reason := reasonSkillsMount
	if stopped {
		reason = reasonInterrupted
	}
	return executor.NewAgentError(ir.AgentKindError, 1, reason, errors.New(masker.MaskString(err.Error())))
}

// skillDefinitions returns the record of skills, with the secret values of
// the run masked in each description.
func skillDefinitions(skills []*skill.Skill, masker *masking.Masker) []ir.SkillDefinition {
	var definitions []ir.SkillDefinition
	for _, sk := range skills {
		definitions = append(definitions, ir.SkillDefinition{
			Name: sk.Name, Description: masker.MaskString(sk.Meta.Description), Hash: sk.Hash,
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
