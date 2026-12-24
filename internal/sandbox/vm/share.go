// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin

package vm

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// sharedFile is the name of the link of a shared file in its folder.
const sharedFile = "file"

// systemLinks are the symbolic links of macOS that lead to the same path
// below /private. Only the system can change them.
var systemLinks = []string{"/etc", "/tmp", "/var"}

// errEnded is the error of a request to the helper of a sandbox that ended.
var errEnded = errors.New("the sandbox ended")

// fileID names a file of the Mac while it exists.
type fileID struct {
	dev int32
	ino uint64
}

// Share makes the folder or file of the Mac at path appear in
// wire.ShareRoot, until the sandbox stops, and returns its name there. A
// path that shows the same file again gets the same share. A path at which
// init mounts no share is refused, as is one that passes through a symbolic
// link other than those of macOS, such as /tmp: a program in a sandbox can
// make links in a shared folder, and one of them must not lead a later share
// out to another folder of the Mac. A file is shared as a folder of the
// sandbox that holds a hard link of it, so it must be on the volume of the
// folder of the sandbox.
func (s *Sandbox) Share(path string) (wire.Share, error) {
	if err := wire.CheckSharePath(path); err != nil {
		return wire.Share{}, fmt.Errorf("share %q: %w", path, err)
	}
	mac := macPath(path)
	fd, err := unix.Open(mac, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW_ANY|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ELOOP) {
		return wire.Share{}, fmt.Errorf("share %s: %w", path, linkError(path))
	}
	if err != nil {
		return wire.Share{}, fmt.Errorf("share %s: %w", path, err)
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return wire.Share{}, fmt.Errorf("share %s: %w", path, err)
	}
	kind := st.Mode & unix.S_IFMT
	if kind != unix.S_IFDIR && kind != unix.S_IFREG {
		return wire.Share{}, fmt.Errorf("share %s: neither a folder nor a file", path)
	}
	id := fileID{dev: st.Dev, ino: st.Ino}

	s.mu.Lock()
	defer s.mu.Unlock()
	if name, ok := s.shared[id]; ok {
		return wire.Share{Name: name, Path: path}, nil
	}
	s.shares++
	folder, name := mac, strconv.Itoa(s.shares)
	if kind == unix.S_IFREG {
		if folder, err = s.linkFile(mac, name, id); err != nil {
			return wire.Share{}, fmt.Errorf("share %s: %w", path, err)
		}
	}
	if err := s.request(name, folder); err != nil {
		return wire.Share{}, fmt.Errorf("share %s: %w", path, err)
	}
	if kind == unix.S_IFREG {
		name += "/" + sharedFile
	}
	s.shared[id] = name
	return wire.Share{Name: name, Path: path}, nil
}

// macPath returns path with the symbolic links of macOS resolved, which
// the helper does not follow.
func macPath(path string) string {
	for _, link := range systemLinks {
		if path == link || strings.HasPrefix(path, link+"/") {
			return "/private" + path
		}
	}
	return path
}

// linkError names the symbolic link, other than those of macOS, through
// which path passes.
func linkError(path string) error {
	walked := "/"
	for name := range strings.SplitSeq(strings.TrimPrefix(path, "/"), "/") {
		walked = filepath.Join(walked, name)
		if slices.Contains(systemLinks, walked) {
			continue
		}
		if info, err := os.Lstat(walked); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symbolic link, and a shared path cannot pass through one", walked)
		}
	}
	// The link went away since the path was opened.
	return errors.New("the path passes through a symbolic link, and a shared path cannot pass through one")
}

// linkFile makes a folder of the sandbox for the file at path, the file id,
// with a hard link of it, and returns the folder.
func (s *Sandbox) linkFile(path, name string, id fileID) (string, error) {
	folder := filepath.Join(s.cfg.Dir, filesDir, name)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return "", err
	}
	link := filepath.Join(folder, sharedFile)
	err := unix.Linkat(unix.AT_FDCWD, path, unix.AT_FDCWD, link, 0)
	if errors.Is(err, unix.EXDEV) {
		return "", fmt.Errorf("the file is on another volume than the folder of the sandbox, %s", s.cfg.Dir)
	}
	if err != nil {
		return "", err
	}
	// The link follows the folders of the path as they are now, which a
	// program in a sandbox may have changed since the file was opened.
	var st unix.Stat_t
	if err := unix.Lstat(link, &st); err != nil {
		return "", err
	}
	if (fileID{dev: st.Dev, ino: st.Ino}) != id {
		_ = os.Remove(link)
		return "", errors.New("the path led to another file while Dagu shared it")
	}
	return folder, nil
}

// request asks the helper to share the folder at path under name. s.mu is
// held.
func (s *Sandbox) request(name, path string) error {
	line, err := json.Marshal(struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}{name, path})
	if err != nil {
		return err
	}
	if _, err := s.requests.Write(append(line, '\n')); err != nil {
		return errEnded
	}
	answer, err := s.replies.ReadBytes('\n')
	if err != nil {
		return errEnded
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
