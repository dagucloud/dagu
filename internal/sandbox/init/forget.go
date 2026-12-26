// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path"

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// trashName is the folder of keep in which forget puts what it deletes. It is
// no name of keptName.
const trashName = "trash"

// forget answers req, closes conn, and deletes what it forgot.
func (s *server) forget(conn net.Conn, req wire.Forget) {
	forgot, err := s.shares.forget(req.Dirs)
	if err != nil {
		log.Printf("forget excluded folders: %v", err)
	}
	if err := wire.NewWriter(conn).Write(wire.Forgot{Dirs: forgot}); err != nil {
		log.Printf("answer Forget: %v", err)
	}
	_ = conn.Close()
	if err := s.shares.emptyTrash(); err != nil {
		log.Printf("delete forgotten excluded folders: %v", err)
	}
}

// forget moves what the sandbox keeps for the excluded paths in each folder
// of dirs to the trash, and returns those folders. The host asks before any
// command starts, so that no view shows what forget moves.
func (s *shares) forget(dirs []string) ([]string, error) {
	keep, err := openDir(s.keep, true)
	if err != nil {
		return nil, err
	}
	defer closeFD(keep)
	if err := unix.Mkdirat(keep, trashName, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
		return nil, fmt.Errorf("make the trash: %w", err)
	}
	trash, _, err := walkDir(keep, trashName, false)
	if err != nil {
		return nil, err
	}
	defer closeFD(trash)
	var forgot []string
	var errs []error
	for _, dir := range dirs {
		// A folder of the same name in the trash, which a deletion that a
		// stop cut short left, keeps this one for the next forget.
		switch err := unix.Renameat(keep, keptName(dir), trash, keptName(dir)); {
		case err == nil, errors.Is(err, unix.ENOENT):
			forgot = append(forgot, dir)
		default:
			errs = append(errs, fmt.Errorf("move what the sandbox keeps for %s to the trash: %w", dir, err))
		}
	}
	return forgot, errors.Join(errs...)
}

// emptyTrash deletes what the trash of keep holds. It follows no symbolic
// link, which a program of the sandbox could have put there.
func (s *shares) emptyTrash() error {
	s.trashMu.Lock()
	defer s.trashMu.Unlock()
	trash, err := openDir(path.Join(s.keep, trashName), false)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return err
	}
	defer closeFD(trash)
	names, err := readNames(trash)
	if err != nil {
		return err
	}
	var errs []error
	for _, name := range names {
		errs = append(errs, os.RemoveAll(fdPath(trash)+"/"+name))
	}
	return errors.Join(errs...)
}
