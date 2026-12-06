// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package untrusted

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// shareReadOnlyCopy copies the regular file at src to name inside the step's
// private directory, owned by the worker user with the restricted group and
// mode 0440 so the restricted user can read it without traversing src's
// parent directory and without modifying either file.
func (iso *isolation) shareReadOnlyCopy(name, src string) (string, error) {
	if iso == nil || iso.ended.Load() {
		return "", stepError(isoName(iso), "share the file", src, ErrRunAborted)
	}
	if !validPrivateFileName(name) {
		return "", stepError(iso.step, "share the file", src, fmt.Errorf("invalid private file name %q", name))
	}
	if iso.privateDir == "" {
		return "", stepError(iso.step, "share the file", src, ErrRunAborted)
	}

	srcFile, err := openRegularReadOnly(iso.workDir, src)
	if err != nil {
		return "", stepError(iso.step, "open the shared file", src, err)
	}
	defer func() { _ = srcFile.Close() }()

	dst := filepath.Join(iso.privateDir, name)
	dstFile, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600) // #nosec G304 -- dst is under the step's own privateDir with a validated single path element.
	if err != nil {
		return "", stepError(iso.step, "make the file", dst, err)
	}

	_, copyErr := io.Copy(dstFile, srcFile)
	// Set ownership and read-only mode on the descriptor before close so neither
	// a directory race nor restricted-user ownership can allow writes or chmod.
	chownErr := dstFile.Chown(iso.workerUID, int(iso.gid))
	chmodErr := dstFile.Chmod(0o440)
	closeErr := dstFile.Close()
	if err := errors.Join(copyErr, chownErr, chmodErr, closeErr); err != nil {
		_ = os.Remove(dst)
		return "", stepError(iso.step, "write the file", dst, err)
	}
	return dst, nil
}

func isoName(iso *isolation) string {
	if iso == nil {
		return ""
	}
	return iso.step
}

func validPrivateFileName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	return !strings.ContainsAny(name, `/\`) && filepath.Base(name) == name
}

// openRegularReadOnly opens path for reading without following a leaf symlink
// or blocking on special files such as FIFOs. Paths inside workDir use
// OpenWorkFile so intermediate symlinks planted under workDir are rejected too.
func openRegularReadOnly(workDir, path string) (*os.File, error) {
	if _, _, ok := workRelative(workDir, path); ok {
		return OpenWorkFile(workDir, path, os.O_RDONLY, 0)
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return regularWorkFile(fd, path)
}
