// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package fileutil

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"
)

const (
	// claimSuffix ends the name of the file that claims the right to create
	// another one.
	claimSuffix = ".tmp.claim"
	// claimWait is how long a caller waits for another one's claim, which is
	// held only for a check and a rename.
	claimWait = 2 * time.Second
	claimPoll = 10 * time.Millisecond
)

// The ways to move a file without replacing another that a file system may
// lack; tests replace them to act as one that does.
var (
	linkFileOp        = os.Link
	renameNoReplaceOp = renameNoReplace
)

func replaceFile(source, target string) error {
	return os.Rename(source, target)
}

// installFileNoReplace moves source to target, and fails with an error
// satisfying fs.ErrExist when target exists. Of several callers at once, one
// succeeds, and target is complete from the start.
//
// No single way to do that works everywhere. FAT and SMB shares, such as Azure
// Files, have no hard links, NFS has no rename that keeps an existing target,
// and some FUSE mounts have neither. File systems report a missing way with
// different errors, so any failure but an existing target tries the next one.
func installFileNoReplace(source, target string) error {
	err := linkFileOp(source, target)
	if err == nil {
		return os.Remove(source)
	}
	if errors.Is(err, fs.ErrExist) {
		return err
	}
	if err = renameNoReplaceOp(source, target); err == nil || errors.Is(err, fs.ErrExist) {
		return err
	}
	return installClaimedFile(source, target)
}

// installClaimedFile is installFileNoReplace for a file system that can create
// a file exclusively, but not move one so. Only the caller that created the
// claim beside target renames source, once it has seen that target is missing.
//
// A process that dies in between leaves its claim, and later calls fail until
// it is deleted. They do not take it over: two of them could do so at once, and
// both would succeed.
func installClaimedFile(source, target string) error {
	claim := target + claimSuffix
	for deadline := time.Now().Add(claimWait); ; time.Sleep(claimPoll) {
		if err := checkMissing(target); err != nil {
			return err
		}
		file, err := os.OpenFile(claim, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // beside the caller's target
		if err == nil {
			_ = file.Close()
			break
		}
		if !errors.Is(err, fs.ErrExist) {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("another process is creating %s; if none is, delete %s", target, claim)
		}
	}
	defer func() { _ = os.Remove(claim) }()
	// The claim's last holder may have created target since the check above.
	if err := checkMissing(target); err != nil {
		return err
	}
	return os.Rename(source, target)
}

// checkMissing fails with an error satisfying fs.ErrExist when path exists.
func checkMissing(path string) error {
	_, err := os.Lstat(path)
	if err == nil {
		return &os.PathError{Op: "create", Path: path, Err: fs.ErrExist}
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func syncDir(path string) error {
	dir, err := os.Open(path) //nolint:gosec // path is an existing destination directory
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return dir.Sync()
}

// clearReadOnlyDir clears nothing here: a directory's permission bits are
// not changed to remove it.
func clearReadOnlyDir(string) bool {
	return false
}
