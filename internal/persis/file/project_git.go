// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-git/go-git/v5"
)

const (
	// gitDirName marks a git checkout.
	gitDirName = ".git"
	// bareHeadName is the file at the top of a bare repository.
	bareHeadName = "HEAD"
)

// trackingCheckout returns the work tree of a git checkout that tracks a
// file in dir, which lies in the checkout, of a checkout or bare
// repository that dir is or holds, whatever it tracks, or "" when dir does
// not exist or holds none and no checkout above it tracks a file in it. A
// checkout above dir counts through a symbolic link too.
func trackingCheckout(dir string) (string, error) {
	// A link that leads nowhere is still an entry a checkout may track.
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, fs.ErrNotExist) {
		resolved = filepath.Clean(dir)
	} else if err != nil {
		return "", err
	}
	for _, start := range []string{filepath.Clean(dir), resolved} {
		for root := start; ; {
			if _, err := os.Lstat(filepath.Join(root, gitDirName)); err == nil {
				// A checkout at dir goes with it, history and all.
				if root == start {
					return root, nil
				}
				rel, err := filepath.Rel(root, start)
				if err != nil {
					return "", err
				}
				if tracksUnder(root, filepath.ToSlash(rel)) {
					return root, nil
				}
			}
			parent := filepath.Dir(root)
			if parent == root {
				break
			}
			root = parent
		}
	}
	var found string
	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Name() == bareHeadName && !entry.IsDir() && isBareRepository(filepath.Dir(path)) {
			found = filepath.Dir(path)
			return fs.SkipAll
		}
		if entry.Name() != gitDirName {
			return nil
		}
		// A checkout inside dir goes with it, history and all, whatever
		// it tracks. The checkout at dir itself was read on the way up.
		found = filepath.Dir(path)
		return fs.SkipAll
	})
	return found, err
}

// tracksUnder reports whether the checkout whose work tree is root tracks
// rel, a slash-separated path below root, or a file under it. A
// worktree or submodule, whose .git is a file, a bare repository, and a
// checkout whose index cannot be read count as tracking, since nothing
// tells that they do not. Names compare without regard to case, as they
// may on the file system.
func tracksUnder(root, rel string) bool {
	info, err := os.Lstat(filepath.Join(root, gitDirName))
	if err != nil || !info.IsDir() {
		return true
	}
	repo, err := git.PlainOpen(root)
	if err != nil {
		return true
	}
	cfg, err := repo.Config()
	if err != nil || cfg.Core.IsBare {
		return true
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		return true
	}
	for _, entry := range idx.Entries {
		if strings.EqualFold(entry.Name, rel) || hasPrefixFold(entry.Name, rel+"/") {
			return true
		}
	}
	return false
}

// isBareRepository reports whether dir holds a bare repository: beside its
// HEAD file, the objects and refs directories that git looks for.
func isBareRepository(dir string) bool {
	for _, name := range []string{"objects", "refs"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}
