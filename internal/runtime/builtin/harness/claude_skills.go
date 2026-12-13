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

// skillsDirFunc returns the skills directory that holds the version of entry
// that a step names.
type skillsDirFunc func(ctx context.Context, entry ir.SkillEntry) (string, error)

// mountSkills copies the whole folder of each skill from skillsDir into
// <agent directory>/.claude/skills/<name>/, in a new folder of the attempt
// that the CLI of step can read and cannot change. Each skill must still have
// the version that the run names: a skill that changed, is gone or is refused
// fails the mount, and so does the end of ctx. It returns the agent directory,
// or "" when there is no skill, and the func that removes the folder of the
// attempt. The caller calls that func after a failed mount too.
func mountSkills(ctx context.Context, step *untrusted.Step, skillsDir skillsDirFunc, skills []ir.SkillEntry) (string, func() error, error) {
	if len(skills) == 0 {
		return "", func() error { return nil }, nil
	}
	noop := func() error { return nil }
	if skillsDir == nil {
		return "", noop, errors.New("this run has no skills directory to mount the skills from")
	}
	dir, remove, err := step.ReadOnlyDir("dagu-claude-agent-")
	if err != nil {
		return "", noop, fmt.Errorf("create the agent directory: %w", err)
	}
	err = copySkills(ctx, dir, skillsDir, skills)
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
func copySkills(ctx context.Context, dir string, skillsDir skillsDirFunc, skills []ir.SkillEntry) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, entry := range skills {
		if err := ctx.Err(); err != nil {
			return err
		}
		from, err := skillsDir(ctx, entry)
		if err != nil {
			return err
		}
		sk, err := skill.NewStore(from).ReadVersion(ctx, entry.Name, entry.Hash)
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
	dir, remove, err := a.dialect.mountSkills(ctx, untrusted.FromContext(ctx), stepSkillsDir(ctx, a.step.Name), skills)
	if err != nil {
		reason := reasonSkillsMount
		if ctx.Err() != nil {
			reason = reasonInterrupted
		}
		return "", remove, executor.NewAgentError(executor.AgentKindError, 1, reason, errors.New(masker.MaskString(err.Error())))
	}
	return dir, remove, nil
}

// errChildSkillsOnWorker fails the mount of a step of a child DAG that runs
// in the process of a worker.
var errChildSkillsOnWorker = errors.New("a step of a child DAG that runs in the process of a worker cannot mount skills yet; only a step of the DAG that the coordinator dispatched can")

// stepSkillsDir returns where the step stepName finds its skills: the source
// of skill files of the run, or else its skills directory. On a worker, a
// run without a source is a child DAG in the process of the worker, whose
// skills the coordinator does not serve yet. It is nil when the run has
// neither.
func stepSkillsDir(ctx context.Context, stepName string) skillsDirFunc {
	rCtx, ok := runtime.LookupDAGContext(ctx)
	switch {
	case !ok:
		return nil
	case rCtx.SkillFiles != nil:
		var dagName string
		if rCtx.DAG != nil {
			dagName = rCtx.DAG.Name
		}
		return func(ctx context.Context, entry ir.SkillEntry) (string, error) {
			return rCtx.SkillFiles.SkillsDir(ctx, dagName, stepName, entry)
		}
	case rCtx.LogWriterFactory != nil:
		return func(context.Context, ir.SkillEntry) (string, error) { return "", errChildSkillsOnWorker }
	case rCtx.SkillsDir != "":
		return func(context.Context, ir.SkillEntry) (string, error) { return rCtx.SkillsDir, nil }
	}
	return nil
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
