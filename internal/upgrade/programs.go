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

// The modes of the programs of sandboxes and of their folders, which every
// user that runs dagu reads, whatever the umask of the upgrade.
const (
	programMode    os.FileMode = 0o755
	programDirMode os.FileMode = 0o755
	dataFileMode   os.FileMode = 0o644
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
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return makeDir(target)
		}
		f, err := stage(path, target)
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

// makeDir makes the folder path unless it exists.
func makeDir(path string) error {
	err := os.Mkdir(path, programDirMode)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	// Mkdir applies the umask.
	return os.Chmod(path, programDirMode)
}

// stage copies the file src to a temporary file beside path, as a program
// if src is executable, and else as a file that every user reads.
func stage(src, path string) (stagedFile, error) {
	info, err := os.Stat(src)
	if err != nil {
		return stagedFile{}, err
	}
	mode := dataFileMode
	if info.Mode()&0o111 != 0 {
		mode = programMode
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
	if err := os.Chmod(temp.Name(), mode); err != nil {
		_ = os.Remove(temp.Name())
		return stagedFile{}, err
	}
	return stagedFile{temp: temp.Name(), path: path}, nil
}

// removeOthers removes the files of dst that src lacks.
func removeOthers(src, dst string) error {
	srcRoot, err := os.OpenRoot(src)
	if err != nil {
		return err
	}
	defer func() { _ = srcRoot.Close() }()
	dstRoot, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer func() { _ = dstRoot.Close() }()
	return fs.WalkDir(dstRoot.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if _, err := srcRoot.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			return dstRoot.Remove(path)
		} else if err != nil {
			return err
		}
		return nil
	})
}
