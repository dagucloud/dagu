// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

const (
	// volumesDir holds the mount points of the volumes of macOS.
	volumesDir = "/Volumes"
	// maxLinks bounds the symbolic links that lastFolder follows, as Linux
	// does.
	maxLinks = 40
)

// readExcluded reads the folders that excludedFile records. An entry that a
// crash cut short lacks its NUL, and is left out of the record, so that the
// next entry does not continue it.
func (o *owner) readExcluded() error {
	o.excluded = map[string]bool{}
	file := filepath.Join(o.cfg.Dir, excludedFile)
	data, err := os.ReadFile(file) //nolint:gosec // in the folder of the sandbox
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", excludedFile, err)
	}
	complete := strings.LastIndexByte(string(data), 0) + 1
	if complete < len(data) {
		if err := os.Truncate(file, int64(complete)); err != nil {
			return fmt.Errorf("remove the cut entry of %s: %w", excludedFile, err)
		}
	}
	entries := strings.Split(string(data[:complete]), "\x00")
	for _, dir := range entries[:len(entries)-1] {
		o.excluded[dir] = true
	}
	return nil
}

// recordExcluded records the folders of the host that hold the excluded
// folders of a command, at the absolute paths of excluded, before the
// sandbox keeps folders of its own for them.
func (o *owner) recordExcluded(excluded []string) error {
	for _, p := range excluded {
		if !path.IsAbs(p) || path.Clean(p) != p || strings.ContainsRune(p, 0) {
			return fmt.Errorf("the excluded folder %q is not an absolute, clean path", p)
		}
	}
	var dirs []string
	var added []byte
	for _, p := range excluded {
		dir := path.Dir(p)
		// The sandbox keeps a folder for dir again, which the record keeps.
		delete(o.forgotten, dir)
		if !o.excluded[dir] && !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
			added = append(append(added, dir...), 0)
		}
	}
	if len(added) == 0 {
		return nil
	}
	f, err := os.OpenFile(filepath.Join(o.cfg.Dir, excludedFile), os.O_WRONLY|os.O_APPEND|os.O_CREATE, fileMode)
	if err == nil {
		_, err = f.Write(added)
		err = errors.Join(err, f.Close())
	}
	if err != nil {
		// The next command records them again.
		o.log.Printf("record the folders that hold excluded folders: %v", err)
		return nil
	}
	for _, dir := range dirs {
		o.excluded[dir] = true
	}
	return nil
}

// forgetRemoved has the sandbox m, which just started, delete what it keeps
// for the recorded folders that are gone from the host, before a command
// starts: commands wait until forgetting is closed.
func (o *owner) forgetRemoved(m machine) {
	o.forgotten = map[string]bool{}
	if len(o.excluded) == 0 {
		return
	}
	dirs := slices.Sorted(maps.Keys(o.excluded))
	done, streams := make(chan struct{}), o.streams
	o.forgetting = done
	go func() {
		forgot, err := forgetGone(m, streams, dirs)
		if err != nil {
			o.log.Printf("delete what the sandbox keeps for removed folders: %v", err)
		}
		ran := o.do(func() {
			if o.forgetting == done {
				o.forgetting = nil
				for _, dir := range forgot {
					o.forgotten[dir] = true
				}
			}
			close(done)
		})
		if !ran {
			close(done)
		}
	}()
}

// dropForgotten removes the folders that the sandbox forgot from the
// record, once a save kept that.
func (o *owner) dropForgotten() {
	if len(o.forgotten) == 0 {
		return
	}
	for dir := range o.forgotten {
		delete(o.excluded, dir)
	}
	clear(o.forgotten)
	var data []byte
	for _, dir := range slices.Sorted(maps.Keys(o.excluded)) {
		data = append(append(data, dir...), 0)
	}
	if err := fileutil.WriteFileAtomic(filepath.Join(o.cfg.Dir, excludedFile), data, fileMode); err != nil {
		o.log.Printf("record the folders that hold excluded folders: %v", err)
	}
}

// forgetGone has init of m delete what the sandbox keeps for each folder of
// dirs that is gone from the host, on session streams of streams, and
// returns those for which the sandbox keeps nothing now. A sandbox that
// ended forgets nothing. The commands of the sandbox wait for it, also for a
// look at a network file system that does not answer, but no longer than
// streamTimeout in all.
func forgetGone(m machine, streams <-chan net.Conn, dirs []string) ([]string, error) {
	deadline := time.Now().Add(streamTimeout)
	timeout := time.After(time.Until(deadline))
	found := make(chan []string, 1)
	go func() { found <- slices.DeleteFunc(dirs, func(dir string) bool { return !isGone(dir) }) }()
	var gone []string
	select {
	case gone = <-found:
	case <-m.Done():
		return nil, nil
	case <-timeout:
		return nil, errors.New("the host did not tell in time which folders are gone")
	}
	var forgot []string
	for chunk := range slices.Chunk(gone, wire.MaxForget) {
		var stream net.Conn
		select {
		case stream = <-streams:
		case <-m.Done():
			return forgot, nil
		case <-timeout:
			return forgot, errors.New("init opened no session stream")
		}
		got, err := forget(stream, chunk, deadline)
		forgot = append(forgot, got...)
		if err != nil {
			return forgot, err
		}
	}
	return forgot, nil
}

// forget asks init on stream to forget dirs by deadline, and returns those
// of dirs that it forgot.
func forget(stream net.Conn, dirs []string, deadline time.Time) ([]string, error) {
	defer func() { _ = stream.Close() }()
	_ = stream.SetDeadline(deadline)
	if err := wire.NewWriter(stream).Write(wire.Forget{Dirs: dirs}); err != nil {
		return nil, err
	}
	m, err := wire.NewHostReader(stream).Read()
	if err != nil {
		return nil, err
	}
	answer, ok := m.(wire.Forgot)
	if !ok {
		return nil, fmt.Errorf("init answered Forget with %T", m)
	}
	return slices.DeleteFunc(answer.Dirs, func(dir string) bool { return !slices.Contains(dirs, dir) }), nil
}

// isGone reports whether the folder dir of the host is gone: no folder is at
// its path, and not because a volume is not mounted. On macOS, the path of
// a volume that is not mounted leads below /Volumes to a name that is not
// there. On Linux, it leads to a mount point that nothing is mounted at,
// which is an empty folder.
func isGone(dir string) bool {
	info, err := os.Stat(dir)
	switch {
	case err == nil:
		return !info.IsDir()
	case !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR):
		return false
	}
	above, err := lastFolder(dir)
	if err != nil {
		return false
	}
	if runtime.GOOS == "darwin" {
		// The folders of macOS are named in any case.
		return !strings.EqualFold(above, volumesDir)
	}
	f, err := os.Open(above)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	_, err = f.Readdirnames(1)
	return err == nil
}

// lastFolder returns the last folder that the path p of a folder that does
// not exist reaches, before a name that is missing or not a folder, with
// each symbolic link on the way replaced by its target, so that a link to
// a volume that is not mounted leads to its mount point.
func lastFolder(p string) (string, error) {
	folder, rest := "/", strings.Split(strings.TrimPrefix(p, "/"), "/")
	for links := 0; len(rest) > 0; {
		next := filepath.Join(folder, rest[0])
		info, err := os.Lstat(next)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return folder, nil
		case err != nil:
			return "", err
		case info.Mode()&fs.ModeSymlink != 0:
			if links++; links > maxLinks {
				return "", &fs.PathError{Op: "resolve", Path: p, Err: syscall.ELOOP}
			}
			target, err := os.Readlink(next)
			if err != nil {
				return "", err
			}
			if filepath.IsAbs(target) {
				folder = "/"
			}
			rest = append(strings.Split(target, "/"), rest[1:]...)
		case !info.IsDir():
			return folder, nil
		default:
			folder, rest = next, rest[1:]
		}
	}
	return "", &fs.PathError{Op: "resolve", Path: p, Err: fs.ErrExist}
}
