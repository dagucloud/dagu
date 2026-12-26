// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

// The configuration of git that the host gives with a command (Spec 117,
// "Git") is in gitConfigFile. /etc/gitconfig, the system configuration of
// git, includes that file before its own values. So each value of a
// configuration of the sandbox wins over it, and git config --system reads
// and writes /etc/gitconfig as without it.
const (
	gitConfigFile   = "/.dagu/gitconfig"
	systemGitConfig = "/etc/gitconfig"
	// gitInclude starts /etc/gitconfig.
	gitInclude = "[include]\n\tpath = " + gitConfigFile + "\n"
	// gitConfigMode lets every user of the sandbox read a new file, as git
	// requires of each file of the system configuration.
	gitConfigMode = 0o644
	// maxGitConfig bounds a file of git configuration that init reads.
	maxGitConfig = 1 << 20
	// byteOrderMark can start a file of git configuration, and only there.
	byteOrderMark = "\ufeff"
)

// gitConfig keeps the configuration of git of the host in the sandbox.
type gitConfig struct {
	// root is the root folder of the sandbox.
	root string
	// mu keeps one change at a time.
	mu sync.Mutex
}

// keep writes text to gitConfigFile, and makes /etc/gitconfig include that
// file first. It follows no symbolic link, which a program can have made,
// and changes /etc/gitconfig as git does, through /etc/gitconfig.lock,
// which it leaves to a git that holds it.
func (g *gitConfig) keep(text string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	root, err := unix.Open(g.root, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: g.root, Err: err}
	}
	defer closeFD(root)
	if err := writeGitConfig(root, text); err != nil {
		return err
	}
	return includeGitConfig(root)
}

// writeGitConfig writes text to gitConfigFile below root, unless the file
// holds it.
func writeGitConfig(root int, text string) error {
	dir, _, err := walkDir(root, path.Dir(gitConfigFile), false)
	if err != nil {
		return err
	}
	defer closeFD(dir)
	if old, _, err := readGitConfig(dir, gitConfigFile); err == nil && string(old) == text {
		return nil
	}
	// A file of a write that ended early, as with init.
	tmp := gitConfigFile + ".new"
	if err := unix.Unlinkat(dir, path.Base(tmp), 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return &os.PathError{Op: "remove", Path: tmp, Err: err}
	}
	f, err := createAt(dir, tmp)
	if err != nil {
		return err
	}
	return commitAt(dir, f, gitConfigFile, []byte(text), gitConfigMode)
}

// includeGitConfig makes /etc/gitconfig below root start with gitInclude.
func includeGitConfig(root int) error {
	dir, _, err := walkDir(root, path.Dir(systemGitConfig), false)
	if err != nil {
		return err
	}
	defer closeFD(dir)
	if old, _, err := readGitConfig(dir, systemGitConfig); err != nil || included(old) {
		return err
	}
	lock, err := createAt(dir, systemGitConfig+".lock")
	if err != nil {
		return err
	}
	// Git reads the file again once it holds the lock, and so does init.
	old, mode, err := readGitConfig(dir, systemGitConfig)
	if err != nil || included(old) {
		discardAt(dir, lock)
		return err
	}
	text, bom := strings.CutPrefix(string(old), byteOrderMark)
	if bom {
		text = byteOrderMark + gitInclude + text
	} else {
		text = gitInclude + text
	}
	return commitAt(dir, lock, systemGitConfig, []byte(text), mode)
}

// included tells whether a system configuration of git starts with
// gitInclude.
func included(config []byte) bool {
	return strings.HasPrefix(strings.TrimPrefix(string(config), byteOrderMark), gitInclude)
}

// readGitConfig returns what the file p in the folder dir holds, and its
// mode. A missing file holds nothing, with the mode of a new one. It refuses
// a symbolic link, a file that is not regular, and one of more than
// maxGitConfig bytes.
func readGitConfig(dir int, p string) ([]byte, uint32, error) {
	fd, err := unix.Openat(dir, path.Base(p), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	switch {
	case errors.Is(err, unix.ENOENT):
		return nil, gitConfigMode, nil
	case errors.Is(err, unix.ELOOP):
		// O_NOFOLLOW refuses the link with the error of a loop of links.
		return nil, 0, fmt.Errorf("%s is a symbolic link", p)
	case err != nil:
		return nil, 0, &os.PathError{Op: "open", Path: p, Err: err}
	}
	f := os.NewFile(uintptr(fd), p)
	defer func() { _ = f.Close() }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, 0, &os.PathError{Op: "stat", Path: p, Err: err}
	}
	if fileType(st) != unix.S_IFREG {
		return nil, 0, fmt.Errorf("%s is not a regular file", p)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxGitConfig+1))
	if err != nil {
		return nil, 0, err
	}
	if len(data) > maxGitConfig {
		return nil, 0, fmt.Errorf("%s holds more than %d bytes", p, maxGitConfig)
	}
	return data, st.Mode & 0o7777, nil
}

// createAt creates the new file p in the folder dir, to write.
func createAt(dir int, p string) (*os.File, error) {
	fd, err := unix.Openat(dir, path.Base(p), unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, gitConfigMode)
	if err != nil {
		return nil, &os.PathError{Op: "create", Path: p, Err: err}
	}
	return os.NewFile(uintptr(fd), p), nil
}

// commitAt writes data with mode to f, a new file of the folder dir, and
// renames f to p, so that a reader finds the file at p before or after the
// change, and never in between. It removes f when it fails.
func commitAt(dir int, f *os.File, p string, data []byte, mode uint32) error {
	_, err := f.Write(data)
	if err == nil {
		// The mode does not depend on the umask of init.
		err = unix.Fchmod(int(f.Fd()), mode)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = unix.Renameat(dir, path.Base(f.Name()), dir, path.Base(p))
	}
	if err != nil {
		_ = unix.Unlinkat(dir, path.Base(f.Name()), 0)
		return fmt.Errorf("write %s: %w", p, err)
	}
	return nil
}

// discardAt closes and removes f, a new file of the folder dir.
func discardAt(dir int, f *os.File) {
	_ = f.Close()
	_ = unix.Unlinkat(dir, path.Base(f.Name()), 0)
}
