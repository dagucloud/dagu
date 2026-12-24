// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package upgrade

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// installPrograms replaces the programs of sandboxes in the folder dst with
// those in the folder src (Spec 117, "Hosts"). It writes every new file
// under a temporary name beside its place before it renames any over the
// old one, and then removes the files that the new release lacks. It
// replaces the files of dst and never dst itself, whose files the
// sandboxes that run keep at their paths.
func installPrograms(src, dst string) error {
	var staged []stagedFile
	// renamed counts the staged files that took their place.
	renamed := 0
	defer func() {
		for _, f := range staged[renamed:] {
			_ = os.Remove(f.temp)
		}
	}()
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		f, err := stage(path, filepath.Join(dst, rel))
		if err != nil {
			return err
		}
		staged = append(staged, f)
		return nil
	})
	if err != nil {
		return fmt.Errorf("failed to stage the programs of sandboxes: %w", err)
	}
	for _, f := range staged {
		if err := os.Rename(f.temp, f.path); err != nil {
			return fmt.Errorf("failed to replace %s: %w", f.path, err)
		}
		renamed++
	}
	return removeOthers(src, dst)
}

// stagedFile is a new file under a temporary name beside the path that it
// replaces.
type stagedFile struct {
	temp, path string
}

// stage copies the file src to a temporary file beside path.
func stage(src, path string) (stagedFile, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // a folder of programs that every user runs
		return stagedFile{}, err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".new-*")
	if err != nil {
		return stagedFile{}, err
	}
	_ = temp.Close()
	if err := copyFile(src, temp.Name()); err != nil {
		_ = os.Remove(temp.Name())
		return stagedFile{}, err
	}
	info, err := os.Stat(src)
	if err == nil {
		// copyFile writes into the file that CreateTemp made private.
		err = os.Chmod(temp.Name(), info.Mode().Perm())
	}
	if err != nil {
		_ = os.Remove(temp.Name())
		return stagedFile{}, err
	}
	return stagedFile{temp: temp.Name(), path: path}, nil
}

// removeOthers removes the files of dst that src lacks.
func removeOthers(src, dst string) error {
	return filepath.WalkDir(dst, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dst, path)
		if err != nil {
			return err
		}
		if _, err := os.Lstat(filepath.Join(src, rel)); errors.Is(err, fs.ErrNotExist) {
			return os.Remove(path)
		} else if err != nil {
			return err
		}
		return nil
	})
}
