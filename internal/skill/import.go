// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package skill

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// ImportFile is a regular file relative to the skill folder.
type ImportFile struct {
	Path    string
	Content []byte
}

// Import validates a complete skill and its precondition. A dry run returns
// the proposed version without publishing it. A replacement removes every
// file absent from the input and requires a filesystem that can exchange two
// directories. A failed replacement keeps the skill.
func (s *Store) Import(ctx context.Context, name string, files []ImportFile, pre Precondition, dryRun bool) (*Skill, error) {
	if !IsSafeFolderName(name) {
		return nil, ErrNotFound
	}
	if issues := CheckName(name, FileName); len(issues) != 0 {
		return nil, &InvalidError{Issues: issues}
	}
	if err := checkImportFiles(files); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(s.root, dirPerm); err != nil {
		return nil, err
	}
	root, err := openSkillDir(s.root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()

	// Keep the real name for the format check and the same filesystem for
	// publication. A read of the namespace never lists the hidden parent.
	stage, err := os.MkdirTemp(s.root, ".import-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = fileutil.RemoveAll(stage) }()
	dir := filepath.Join(stage, name)
	if err := stageImport(ctx, dir, files); err != nil {
		return nil, err
	}
	sk, err := ReadContext(ctx, dir)
	if err != nil {
		return nil, err
	}
	if issues := sk.Errors(); len(issues) > 0 {
		return nil, &InvalidError{Issues: issues}
	}
	if len(sk.Files) != len(files) {
		return nil, &InvalidError{Issues: []Issue{pathIssue("", "the files do not have distinct names on this filesystem")}}
	}
	result := *sk // ReadContext may share its result with other readers.
	if dryRun {
		if err := s.checkImportPrecondition(name, pre); err != nil {
			return nil, err
		}
		if !pre.MustNotExist {
			// Probe exchange support before the client commits any skill in a batch.
			empty := filepath.Join(stage, ".empty")
			if err := os.Mkdir(empty, dirPerm); err != nil {
				return nil, err
			}
			if err := replaceImport(dir, empty); err != nil {
				return nil, err
			}
		}
		result.Dir = ""
		return &result, nil
	}
	err = s.withLock(ctx, name, pre, func(held func() error) error {
		if err := s.checkImportPrecondition(name, pre); err != nil {
			return err
		}
		if err := held(); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !namesRoot(s.root, root) {
			return &ConflictError{Message: "the skills directory changed during import"}
		}
		target := s.Dir(name)
		if pre.MustNotExist {
			err := fileutil.RenameDirNoReplace(ctx, dir, target)
			if errors.Is(err, fs.ErrExist) {
				return &ConflictError{Message: fmt.Sprintf("the skill %q already exists", name)}
			}
			if err != nil {
				return err
			}
		} else if err := replaceImport(dir, target); err != nil {
			return err
		}
		return fileutil.SyncDir(s.root)
	})
	if err != nil {
		return nil, err
	}
	result.Dir = s.Dir(name)
	return &result, nil
}

func (s *Store) checkImportPrecondition(name string, pre Precondition) error {
	current, err := s.checkPrecondition(name, pre)
	if err != nil {
		return err
	}
	// An invalid folder can contain entries outside the hash.
	if current != nil && !current.Valid() {
		if hasRule(current.Issues, RuleFolderLink) || hasRule(current.Issues, RuleSymlink) {
			return &InvalidError{Issues: current.Errors()}
		}
		return &ConflictError{Message: "repair the existing skill before replacing it"}
	}
	return nil
}

func replaceImport(dir, target string) error {
	if err := exchangeSkillDirs(dir, target); err != nil {
		if conflict, ok := errors.AsType[*ConflictError](err); ok {
			return conflict
		}
		return &ConflictError{Message: "the filesystem could not replace the skill atomically"}
	}
	return nil
}

func checkImportFiles(files []ImportFile) error {
	if len(files) > MaxFiles {
		return &InvalidError{Issues: []Issue{{Severity: SeverityError, Rule: RuleTooManyFiles, Message: fmt.Sprintf("a skill holds at most %d files", MaxFiles)}}}
	}
	seen := make(map[string]bool, len(files))
	total := 0
	for _, file := range files {
		if _, err := CheckPath(file.Path); err != nil {
			return err
		}
		key := strings.ToLower(file.Path)
		if strings.Contains(file.Path, ":") {
			return &InvalidError{Issues: []Issue{pathIssue(file.Path, "file names cannot contain a colon")}}
		}
		if seen[key] {
			return &InvalidError{Issues: []Issue{pathIssue(file.Path, "duplicate file path")}}
		}
		seen[key] = true
		if len(file.Content) > MaxFileBytes {
			return &InvalidError{Issues: []Issue{{Severity: SeverityError, Rule: RuleFileTooLarge, File: file.Path, Message: fmt.Sprintf("a file holds at most %d bytes", MaxFileBytes)}}}
		}
		total += len(file.Content)
	}
	if total > MaxTotalBytes {
		return &InvalidError{Issues: []Issue{{Severity: SeverityError, Rule: RuleTotalTooLarge, Message: fmt.Sprintf("a skill holds at most %d bytes", MaxTotalBytes)}}}
	}
	for key := range seen {
		for parent := path.Dir(key); parent != "."; parent = path.Dir(parent) {
			if seen[parent] {
				return &InvalidError{Issues: []Issue{pathIssue(key, "a file cannot also be a directory")}}
			}
		}
	}
	return nil
}

func stageImport(ctx context.Context, dir string, files []ImportFile) error {
	if err := os.Mkdir(dir, dirPerm); err != nil {
		return err
	}
	root, err := openSkillDir(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := writeInRoot(root, file.Path, file.Content, ctx.Err); err != nil {
			return err
		}
	}
	return nil
}
