// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package gvisor

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Pin checks that each program is the one of this release, and keeps those
// files at their paths for the life of this process: a later upgrade that
// replaces the files in the folder changes neither what this process runs
// at those paths nor what runsc runs. A write into a file in place changes
// the pinned file too, which Verify then finds. It mounts over the folder,
// so the process needs a mount namespace of its own, as an owner has.
func (p Programs) Pin() error {
	programs, err := p.open()
	if err != nil {
		return err
	}
	defer closePrograms(programs)
	// The folder then holds only the files that were checked, each bound
	// at its path, which keeps the paths that AppArmor profiles name.
	const flags = unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC
	if err := unix.Mount("tmpfs", p.Dir, "tmpfs", flags, "mode=0755,size=1m"); err != nil {
		return fmt.Errorf("mount a file system in memory at %s: %w", p.Dir, err)
	}
	for _, prog := range programs {
		if err := bind(prog, filepath.Join(p.Dir, filepath.FromSlash(prog.path))); err != nil {
			// A later start finds the folder as it was.
			_ = unix.Unmount(p.Dir, unix.MNT_DETACH)
			return err
		}
	}
	return nil
}

// bind binds the opened file of prog at path in the folder in memory.
func bind(prog program, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // a folder of programs
		return err
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		return err
	}
	source := fmt.Sprintf("/proc/self/fd/%d", prog.file.Fd())
	if err := unix.Mount(source, path, "", unix.MS_BIND, ""); err != nil {
		return fmt.Errorf("bind %s at %s: %w", prog.file.Name(), path, err)
	}
	return nil
}
