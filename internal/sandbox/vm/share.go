// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin

package vm

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// sharedFile is the name of the link of a shared file in its folder.
const sharedFile = "file"

// errEnded is the error of a request to the helper of a sandbox that ended.
var errEnded = errors.New("the sandbox ended")

// fileID names a file of the Mac while it exists.
type fileID struct {
	dev int32
	ino uint64
}

// shareKey names a share: the file that it shows, and whether it is
// read-only.
type shareKey struct {
	file     fileID
	readOnly bool
}

// share is a folder of the helper, which holds the folder or the link of
// the file that the sandbox shares.
type share struct {
	// name is the name of the folder of the helper, and file is set when
	// the share is the link of a file in it.
	name string
	file bool
	// uses counts the callers of Share that have not released it.
	uses int
}

// wireName returns the name under which init finds the share.
func (sh *share) wireName() string {
	if sh.file {
		return sh.name + "/" + sharedFile
	}
	return sh.name
}

// Share makes the folder or file of the Mac that file holds appear in
// wire.ShareRoot, until release is called or the sandbox stops, and returns
// its name there, for the sandbox to see at path. File is opened at path
// under the rule of sandbox.Folders. A file that is shared again while it
// is shared gets the same share, which lasts until each of its callers
// released it. A path at which init mounts no share is refused. The helper
// refuses each write of the sandbox to a read-only share. Release is called
// once.
//
// A folder is shared by its identity, whatever path names it now. A file is
// shared as a folder of the sandbox that holds a hard link of it, so it
// must be on the volume of the folder of the sandbox. The folder is
// immutable while the file is shared: a program of the sandbox can write
// the file, but cannot add to the folder, which would take space outside of
// the disk of the sandbox, nor put another file in place of the shared one
// for a later command.
func (s *Sandbox) Share(path string, file *os.File, readOnly bool) (wire.Share, func(), error) {
	if err := wire.CheckSharePath(path); err != nil {
		return wire.Share{}, nil, fmt.Errorf("share %q: %w", path, err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &st); err != nil {
		return wire.Share{}, nil, fmt.Errorf("share %s: %w", path, err)
	}
	kind := st.Mode & unix.S_IFMT
	if kind != unix.S_IFDIR && kind != unix.S_IFREG {
		return wire.Share{}, nil, fmt.Errorf("share %s: neither a folder nor a file", path)
	}
	id := fileID{dev: st.Dev, ino: st.Ino}
	key := shareKey{file: id, readOnly: readOnly}

	s.mu.Lock()
	defer s.mu.Unlock()
	sh, ok := s.shared[key]
	switch {
	case ok && sh.file:
		if err := s.lookUpLink(sh.wireName(), id); err != nil {
			return wire.Share{}, nil, fmt.Errorf("share %s: %w", path, err)
		}
	case !ok:
		s.shares++
		sh = &share{name: strconv.Itoa(s.shares), file: kind == unix.S_IFREG}
		var folder string
		var err error
		if sh.file {
			folder, err = s.linkFile(path, sh.name, id)
		} else {
			folder, err = pin(id, path)
		}
		if err == nil {
			err = s.request(shareRequest{Name: sh.name, Path: folder, ReadOnly: readOnly})
		}
		if err != nil {
			s.removeLink(sh)
			return wire.Share{}, nil, fmt.Errorf("share %s: %w", path, err)
		}
		s.shared[key] = sh
	}
	sh.uses++
	return wire.Share{Name: sh.wireName(), Path: path}, func() { s.release(key, sh) }, nil
}

// release ends a use of the share sh of key, and the share with its last
// use.
func (s *Sandbox) release(key shareKey, sh *share) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sh.uses--; sh.uses > 0 {
		return
	}
	delete(s.shared, key)
	// The shares of a helper that ended ended with it.
	if err := s.request(unshareRequest{Unshare: sh.name}); err != nil && !errors.Is(err, errEnded) {
		_, _ = fmt.Fprintf(s.cfg.Log, "end the share %s: %v\n", sh.name, err)
	}
	s.removeLink(sh)
}

// removeLink removes the folder of the link of the shared file of sh, if
// any.
func (s *Sandbox) removeLink(sh *share) {
	if !sh.file {
		return
	}
	if err := sandbox.RemoveAll(filepath.Join(s.cfg.Dir, filesDir, sh.name)); err != nil {
		_, _ = fmt.Fprintf(s.cfg.Log, "remove the link of the shared file %s: %v\n", sh.name, err)
	}
}

// linkFile makes a folder of the sandbox for the file at path, the file id,
// with a hard link of it, makes the folder immutable, and returns its
// pinned path.
func (s *Sandbox) linkFile(path, name string, id fileID) (string, error) {
	folder := filepath.Join(s.cfg.Dir, filesDir, name)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return "", err
	}
	link := filepath.Join(folder, sharedFile)
	// The path can end in a link of the host, which sandbox.Folders followed.
	err := unix.Linkat(unix.AT_FDCWD, path, unix.AT_FDCWD, link, unix.AT_SYMLINK_FOLLOW)
	if errors.Is(err, unix.EXDEV) {
		return "", fmt.Errorf("the file is on another volume than the folder of the sandbox, %s", s.cfg.Dir)
	}
	if err != nil {
		return "", err
	}
	// The link follows the path as it is now, which a program in a sandbox
	// may have changed since the file was opened.
	if err := s.lookUpLink(name+"/"+sharedFile, id); err != nil {
		_ = os.Remove(link)
		return "", err
	}
	fd, err := unix.Open(folder, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return "", err
	}
	if err := unix.Fchflags(fd, unix.UF_IMMUTABLE); err != nil {
		return "", fmt.Errorf("make the folder of the shared file immutable: %w", err)
	}
	return pin(fileID{dev: st.Dev, ino: st.Ino}, folder)
}

// lookUpLink checks that the link of a shared file, at name in the folder
// of the shared files, is the file id. The lookup also names the file by
// its link: the VM opens a file of several links only while macOS names it
// by a link in a share, and macOS names it by the link of its last lookup,
// as by the path that Share opened.
func (s *Sandbox) lookUpLink(name string, id fileID) error {
	var st unix.Stat_t
	if err := unix.Lstat(filepath.Join(s.cfg.Dir, filesDir, name), &st); err != nil {
		return err
	}
	if (fileID{dev: st.Dev, ino: st.Ino}) != id {
		return errors.New("the path led to another file while Dagu shared it")
	}
	return nil
}

// pin returns the path that names the folder id wherever it moves,
// /.vol/<device>/<inode>, at which the helper shares the folder that Dagu
// checked, and not one that a program of a sandbox put at path since. Only
// a volume with lasting inode numbers, such as APFS, has its folders there.
func pin(id fileID, path string) (string, error) {
	pinned := fmt.Sprintf("/.vol/%d/%d", id.dev, id.ino)
	var st unix.Stat_t
	if err := unix.Stat(pinned, &st); err != nil || (fileID{dev: st.Dev, ino: st.Ino}) != id {
		return "", fmt.Errorf("the volume of %s cannot share a folder", path)
	}
	return pinned, nil
}

// shareRequest asks the helper to share the folder at Path under Name,
// read-only if ReadOnly is set.
type shareRequest struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	ReadOnly bool   `json:"readOnly"`
}

// unshareRequest asks the helper to end the share of the name Unshare.
type unshareRequest struct {
	Unshare string `json:"unshare"`
}

// request sends req, a shareRequest or an unshareRequest, to the helper,
// and returns its answer. s.mu is held.
func (s *Sandbox) request(req any) error {
	line, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if _, err := s.requests.Write(append(line, '\n')); err != nil {
		return requestError(err)
	}
	answer, err := s.replies.ReadBytes('\n')
	if err != nil {
		return requestError(err)
	}
	var reply struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(answer, &reply); err != nil {
		return fmt.Errorf("the helper answered %q: %w", answer, err)
	}
	if reply.Error != "" {
		return errors.New(reply.Error)
	}
	return nil
}

// requestError returns errEnded for err, the error of a request to the
// helper, once the helper ended, which closes its end of each pipe, and
// the sandbox then its own.
func requestError(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, syscall.EPIPE) || errors.Is(err, os.ErrClosed) {
		return errEnded
	}
	return fmt.Errorf("ask the helper of the VM: %w", err)
}
