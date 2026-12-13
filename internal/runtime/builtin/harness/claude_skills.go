// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

// maxMountBytes limits the files that one attempt mounts: every skill that
// a step can name, each at its size limit.
const maxMountBytes = skill.MaxSkillsPerStep * skill.MaxTotalBytes

// skillReader passes each file of the version of entry that the step names
// to file, with its path in the skill folder, its size and its content.
type skillReader func(ctx context.Context, entry ir.SkillEntry, file func(rel string, size int64, content io.Reader) error) error

// mountSkills copies the whole folder of each skill from read into
// <agent directory>/.claude/skills/<name>/, in a new folder of the attempt
// that the CLI of step can read and cannot change. Each skill must still have
// the version that the run names: a skill that changed, is gone or is refused
// fails the mount, and so do a file that breaks the layout or a limit of Spec
// 096 and the end of ctx. It returns the agent directory, or "" when there is
// no skill, and the func that removes the folder of the attempt. The caller
// calls that func after a failed mount too.
func mountSkills(ctx context.Context, step *untrusted.Step, read skillReader, skills []ir.SkillEntry) (string, func() error, error) {
	if len(skills) == 0 {
		return "", func() error { return nil }, nil
	}
	noop := func() error { return nil }
	if read == nil {
		return "", noop, errors.New("this run has no skills directory to mount the skills from")
	}
	dir, remove, err := step.ReadOnlyDir("dagu-claude-agent-")
	if err != nil {
		return "", noop, fmt.Errorf("create the agent directory: %w", err)
	}
	err = copySkills(ctx, dir, read, skills)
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
func copySkills(ctx context.Context, dir string, read skillReader, skills []ir.SkillEntry) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	var mounted int64
	for _, entry := range skills {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.Hash == "" {
			return fmt.Errorf("the run names no version of the skill %q", entry.Name)
		}
		if !skill.IsSafeFolderName(entry.Name) {
			return fmt.Errorf("the run names the skill %q, which is not the name of a skill folder", entry.Name)
		}
		folder := path.Join(agentDirName, claudeSkillsDir, entry.Name)
		if err := root.MkdirAll(filepath.FromSlash(folder), mountDirPerm); err != nil {
			return fmt.Errorf("skill %q: create its folder: %w", entry.Name, pathCause(err))
		}
		m := &skillMount{ctx: ctx, root: root, name: entry.Name, folder: folder, budget: maxMountBytes - mounted}
		if err := read(ctx, entry, m.file); err != nil {
			return err
		}
		if skill.HashFiles(m.files) != entry.Hash {
			return fmt.Errorf("skill %q: the files that Dagu received are not the version %s that the run names",
				entry.Name, entry.Hash)
		}
		mounted += m.total
	}
	return nil
}

// skillMount writes the files of one skill to its folder in root. It checks
// each file as a write to a skill folder is checked, since a source on
// another host is not trusted, and records the SHA-256 of what it wrote.
type skillMount struct {
	ctx    context.Context
	root   *os.Root
	name   string
	folder string
	// budget is what the attempt can still mount.
	budget int64
	total  int64
	files  []skill.File
	// written holds the paths of the folders and files that the mount wrote.
	written map[string]bool
}

// file writes the file rel of size bytes from content.
func (m *skillMount) file(rel string, size int64, content io.Reader) error {
	if err := m.admit(rel, size); err != nil {
		return fmt.Errorf("skill %q: %w", m.name, err)
	}
	sum, err := m.write(rel, size, content)
	if err != nil {
		return fmt.Errorf("skill %q: file %s: %w", m.name, rel, pathCause(err))
	}
	m.files = append(m.files, skill.File{Path: rel, Size: size, SHA256: sum})
	return nil
}

// admit checks the path and the size of a file against the layout and the
// limits of a skill, and of the attempt.
func (m *skillMount) admit(rel string, size int64) error {
	if _, err := skill.CheckPath(rel); err != nil {
		return fmt.Errorf("the path %q is not a path of a skill file", rel)
	}
	switch {
	case len(m.files) >= skill.MaxFiles:
		return fmt.Errorf("the skill has more than %d files", skill.MaxFiles)
	case size < 0 || size > skill.MaxFileBytes:
		return fmt.Errorf("the file %s is %d bytes; the limit is %d bytes", rel, size, skill.MaxFileBytes)
	case m.total+size > skill.MaxTotalBytes:
		return fmt.Errorf("the files of the skill are above the limit of %d bytes", skill.MaxTotalBytes)
	case m.total+size > m.budget:
		return fmt.Errorf("the skills of the step are above the limit of %d bytes", int64(maxMountBytes))
	}
	m.total += size
	return nil
}

// claim records the folders and the file of rel as the mount's. A name
// that the mount did not write and the destination has already is another
// spelling of one that it wrote, on a file system that ignores case or
// normalization, which would merge the two.
func (m *skillMount) claim(rel string) error {
	if m.written == nil {
		m.written = make(map[string]bool)
	}
	for i := 0; i <= len(rel); i++ {
		if i < len(rel) && rel[i] != '/' {
			continue
		}
		prefix := rel[:i]
		if m.written[prefix] {
			continue
		}
		_, err := m.root.Lstat(filepath.FromSlash(path.Join(m.folder, prefix)))
		switch {
		case err == nil:
			return fmt.Errorf("the path %s names a file or folder that the mount wrote under another spelling, which this file system does not tell apart", prefix)
		case !errors.Is(err, fs.ErrNotExist):
			return err
		}
		m.written[prefix] = true
	}
	return nil
}

// write copies size bytes of content to a new file at rel in the folder,
// and returns their SHA-256. A source that gives another size fails it.
func (m *skillMount) write(rel string, size int64, content io.Reader) (string, error) {
	if err := m.claim(rel); err != nil {
		return "", err
	}
	target := path.Join(m.folder, rel)
	if err := m.root.MkdirAll(filepath.FromSlash(path.Dir(target)), mountDirPerm); err != nil {
		return "", err
	}
	dst, err := m.root.OpenFile(filepath.FromSlash(target), os.O_WRONLY|os.O_CREATE|os.O_EXCL, mountFilePerm)
	if err != nil {
		return "", err
	}
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, sum), io.LimitReader(ctxReader{ctx: m.ctx, r: content}, size+1))
	err = errors.Join(err, dst.Close())
	switch {
	case err == nil && n < size:
		err = fmt.Errorf("the source gave %d of the %d bytes of the file", n, size)
	case err == nil && n > size:
		err = fmt.Errorf("the source gave more than the %d bytes of the file", size)
	}
	return hex.EncodeToString(sum.Sum(nil)), err
}

// dirSkillFiles gives the files of the skills of a skills directory.
type dirSkillFiles struct{ store *skill.Store }

func (d dirSkillFiles) ReadSkill(ctx context.Context, _, _ string, entry ir.SkillEntry, file func(rel string, size int64, content io.Reader) error) error {
	sk, err := d.store.ReadVersion(ctx, entry.Name, entry.Hash)
	if err != nil {
		return err
	}
	for _, f := range sk.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := passSkillFile(sk, f, file); err != nil {
			return err
		}
	}
	return nil
}

// passSkillFile passes the file f of sk, with the bytes that its hash
// covers, to file.
func passSkillFile(sk *skill.Skill, f skill.File, file func(rel string, size int64, content io.Reader) error) error {
	src, err := sk.Open(f.Path)
	if err != nil {
		return fmt.Errorf("skill %q: file %s: %w", sk.Name, f.Path, pathCause(err))
	}
	defer func() { _ = src.Close() }()
	return file(f.Path, f.Size, src)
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
	dir, remove, err := a.dialect.mountSkills(ctx, untrusted.FromContext(ctx), skillSource(ctx, a.step.Name), skills)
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

// skillSource returns the reader of the skills of the step stepName: the
// source of skill files of the run, or else its skills directory. On a
// worker, a run without a source gets a reader that refuses. It is nil when
// the run has neither.
func skillSource(ctx context.Context, stepName string) skillReader {
	rCtx, ok := runtime.LookupDAGContext(ctx)
	if !ok {
		return nil
	}
	files := rCtx.SkillFiles
	// A run on a worker that has no source is a child DAG in the process of
	// the worker, which the coordinator does not serve yet.
	if files == nil && rCtx.LogWriterFactory != nil {
		return func(context.Context, ir.SkillEntry, func(string, int64, io.Reader) error) error {
			return errChildSkillsOnWorker
		}
	}
	if files == nil && rCtx.SkillsDir != "" {
		files = dirSkillFiles{store: skill.NewStore(rCtx.SkillsDir)}
	}
	if files == nil {
		return nil
	}
	var dagName string
	if rCtx.DAG != nil {
		dagName = rCtx.DAG.Name
	}
	return readerOf(files, dagName, stepName)
}

// readerOf returns the reader of the skills that the step stepName of the
// DAG dagName names, from files.
func readerOf(files runtime.SkillFiles, dagName, stepName string) skillReader {
	return func(ctx context.Context, entry ir.SkillEntry, file func(rel string, size int64, content io.Reader) error) error {
		return files.ReadSkill(ctx, dagName, stepName, entry, file)
	}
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
