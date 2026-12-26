// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

const (
	// nodeModules is the folder in which the package managers of Node.js,
	// such as npm, pnpm, Yarn, and Bun, install the packages of a project,
	// of the root of a workspace, and of each package of a workspace. Of
	// the names of exclude, it alone also names such a place where the
	// folder is missing yet, so that the first install there goes to the
	// sandbox too. A Python virtual environment, such as .venv, has no file
	// that is always beside it.
	nodeModules = "node_modules"
	packageJSON = "package.json"
	// pnpmWorkspace marks the root of a pnpm workspace, whose node_modules
	// holds the packages of every package of the workspace, also where no
	// package.json beside it declares any.
	pnpmWorkspace = "pnpm-workspace.yaml"
	// maxPackageJSON bounds the package.json that Excluded reads. One that
	// is larger is taken to declare packages.
	maxPackageJSON = 1 << 20
	// excludedMode is the mode of a folder that Excluded makes.
	excludedMode = 0o750
	// gitDir is the folder of a git repository, which holds no package.
	gitDir = ".git"
	// lookers bounds the folders that Excluded reads at once. A look waits
	// on the file system more than on the CPU, the more so on a network
	// file system, so a few folders at once take a fraction of the time.
	lookers = 8
	// folderFlags open a folder to read its names, and not a symbolic link.
	folderFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	// walkFlags open a folder only to reach the names in it, which needs no
	// right to read it, and not a symbolic link.
	walkFlags = dirFlags | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
)

// Excluded returns the folders of the working directory dir that the
// entries of exclude name (Spec 117, "Excluded Folders"), as clean paths
// relative to dir, and makes those that a sandbox needs and the host
// lacks:
//
//   - An entry with a slash, such as ./node_modules or web/build, names
//     that folder, which Excluded makes with the folders on the way to it.
//   - An entry without one, such as node_modules, names each folder of
//     that name below dir, and the place at the top of dir, which Excluded
//     makes. node_modules also names each place where an install of
//     Node.js puts one, which Excluded makes too: beside a
//     pnpm-workspace.yaml, and beside a package.json that declares
//     dependencies or workspaces.
//
// A folder below another folder of the list is left out, since the sandbox
// has it with that one. dir follows the rule of OpenFile. Below it,
// Excluded follows no symbolic link. It reads the names in each folder, and
// a package.json only where no node_modules folder is beside it. It does
// not look in an excluded folder, in .git, or in a folder that Dagu may not
// read. It leaves out a folder that disappears while it looks, and one that
// the host does not let Dagu make. It fails at a place that it must make
// and that is a file or a symbolic link, and at a path whose folder it may
// not reach.
func (f Folders) Excluded(ctx context.Context, dir string, exclude []string) ([]string, error) {
	names, paths := splitExclude(exclude)
	top, err := f.OpenFile(dir, dirFlags|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = top.Close() }()
	excluded := map[string]bool{}
	if len(names) > 0 {
		l := newLook(ctx, dir, names, paths)
		if err := l.run(int(top.Fd())); err != nil {
			return nil, err
		}
		excluded = l.found
	}
	// A folder sorts before the paths below it, so that a path below one
	// that the loop adds is left out too.
	for _, p := range paths {
		if excluded[p] || within(excluded, p) {
			continue
		}
		switch made, err := makePath(int(top.Fd()), dir, p); {
		case err != nil:
			return nil, err
		case made:
			excluded[p] = true
		}
	}
	return slices.Sorted(maps.Keys(excluded)), nil
}

// splitExclude returns the entries of exclude without a slash, and the clean
// paths of those with one, each sorted and once.
func splitExclude(exclude []string) (names, paths []string) {
	for _, entry := range exclude {
		if strings.Contains(entry, "/") {
			paths = append(paths, path.Clean(entry))
		} else {
			names = append(names, entry)
		}
	}
	slices.Sort(names)
	slices.Sort(paths)
	return slices.Compact(names), slices.Compact(paths)
}

// within reports whether a folder above the clean path p is in excluded.
func within(excluded map[string]bool, p string) bool {
	for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
		if excluded[dir] {
			return true
		}
	}
	return false
}

// look is one look through the folders of a working directory for the
// folders of names.
type look struct {
	ctx context.Context
	// dir is the working directory, for errors.
	dir   string
	names []string
	// skip holds the paths of the entries with a slash, in which the look
	// does not look.
	skip map[string]bool
	// slots holds a token for each folder that a goroutine of its own
	// reads, besides the caller of run.
	slots chan struct{}
	wg    sync.WaitGroup

	// mu guards found, the paths of the folders that the look found or
	// made, and err, its first error.
	mu    sync.Mutex
	found map[string]bool
	err   error
}

func newLook(ctx context.Context, dir string, names, paths []string) *look {
	skip := make(map[string]bool, len(paths))
	for _, p := range paths {
		skip[p] = true
	}
	return &look{
		ctx:   ctx,
		dir:   dir,
		names: names,
		skip:  skip,
		slots: make(chan struct{}, lookers-1),
		found: map[string]bool{},
	}
}

// run looks through the folder top, the working directory, and below it,
// and returns the first error.
func (l *look) run(top int) error {
	fd, err := openat(top, ".", folderFlags)
	if err != nil {
		return fmt.Errorf("look for excluded folders in %s: %w", l.dir, err)
	}
	folder := os.NewFile(uintptr(fd), l.dir)
	entries, err := folder.ReadDir(-1)
	if err != nil {
		_ = folder.Close()
		return fmt.Errorf("look for excluded folders in %s: %w", l.dir, err)
	}
	l.visit(folder, "", entries)
	l.wg.Wait()
	return l.err
}

// read looks through the folder at the path rel, which it closes.
func (l *look) read(folder *os.File, rel string) {
	if l.done() {
		_ = folder.Close()
		return
	}
	entries, err := folder.ReadDir(-1)
	if err != nil {
		_ = folder.Close()
		if !skipped(err) {
			l.fail(fmt.Errorf("look for excluded folders in %s: %w", folder.Name(), err))
		}
		return
	}
	l.visit(folder, rel, entries)
}

// visit adds the folders of names among entries, the names in the folder
// at the path rel, makes those that must be there, and reads each other
// folder. It closes folder.
func (l *look) visit(folder *os.File, rel string, entries []os.DirEntry) {
	defer func() { _ = folder.Close() }()
	fd := int(folder.Fd())
	// named holds the entries with a name of names, which most folders lack.
	var named []os.DirEntry
	var below []string
	// manifest and workspace tell whether the folder holds a package.json
	// and a pnpm-workspace.yaml.
	manifest, workspace := false, false
	for _, e := range entries {
		switch name := e.Name(); {
		case slices.Contains(l.names, name):
			named = append(named, e)
		case e.IsDir():
			if name != gitDir && !l.skip[path.Join(rel, name)] {
				below = append(below, name)
			}
		case name == packageJSON:
			manifest = e.Type().IsRegular()
		case name == pnpmWorkspace:
			workspace = true
		}
	}
	for _, name := range l.names {
		p := path.Join(rel, name)
		i := slices.IndexFunc(named, func(e os.DirEntry) bool { return e.Name() == name })
		if i >= 0 && named[i].IsDir() {
			l.add(p)
			continue
		}
		needed, err := l.needed(fd, rel, name, manifest, workspace)
		switch {
		case err != nil:
			l.fail(err)
		case !needed:
			// A file or a link of the name is shared as other files are.
		case i >= 0:
			l.fail(notFolder(filepath.Join(l.dir, p), named[i].Type()&os.ModeSymlink != 0))
		default:
			l.make(fd, p)
		}
	}
	for _, name := range below {
		if l.done() {
			return
		}
		abs := filepath.Join(l.dir, rel, name)
		child, err := openat(fd, name, folderFlags)
		if err != nil {
			if !skipped(err) {
				l.fail(fmt.Errorf("look for excluded folders in %s: %w", abs, err))
			}
			continue
		}
		l.spawn(os.NewFile(uintptr(child), abs), path.Join(rel, name))
	}
}

// needed reports whether the folder name must be in the folder fd, at the
// path rel, which holds a package.json if manifest is true and a
// pnpm-workspace.yaml if workspace is: a name at the top, and node_modules
// where an install of Node.js puts one.
func (l *look) needed(fd int, rel, name string, manifest, workspace bool) (bool, error) {
	switch {
	case rel == "":
		return true, nil
	case name != nodeModules:
		return false, nil
	case workspace:
		return true, nil
	case !manifest:
		return false, nil
	}
	return declaresPackages(fd, filepath.Join(l.dir, rel, packageJSON))
}

// spawn reads folder on a goroutine of its own while a slot is free, and
// on the calling one otherwise.
func (l *look) spawn(folder *os.File, rel string) {
	select {
	case l.slots <- struct{}{}:
		l.wg.Go(func() {
			defer func() { <-l.slots }()
			l.read(folder, rel)
		})
	default:
		l.read(folder, rel)
	}
}

// make makes the folder at the path p, whose last name is in the folder fd.
func (l *look) make(fd int, p string) {
	made, err := makeFolder(fd, path.Base(p), filepath.Join(l.dir, p))
	switch {
	case err != nil:
		l.fail(err)
	case made:
		l.add(p)
	}
}

func (l *look) add(p string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.found[p] = true
}

func (l *look) fail(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err == nil {
		l.err = err
	}
}

// done reports whether the look stops: it failed, or its context ended.
func (l *look) done() bool {
	if err := l.ctx.Err(); err != nil {
		l.fail(err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err != nil
}

// skipped reports whether err, of an open or a read of a folder, tells that
// the folder is gone, is no longer a folder, or may not be read by Dagu, so
// that the look does not look in it.
func skipped(err error) bool {
	return isErrno(err, unix.ENOENT, unix.ENOTDIR, unix.ELOOP, unix.EACCES, unix.EPERM)
}

// packageManifest holds the fields of a package.json that declare the
// packages that an install puts in the node_modules beside it: its
// dependencies, and for the root of a workspace of npm, Yarn, or Bun, the
// packages of the workspace, which the install links there.
type packageManifest struct {
	Dependencies         map[string]json.RawMessage `json:"dependencies"`
	DevDependencies      map[string]json.RawMessage `json:"devDependencies"`
	OptionalDependencies map[string]json.RawMessage `json:"optionalDependencies"`
	PeerDependencies     map[string]json.RawMessage `json:"peerDependencies"`
	// Workspaces is a list of patterns, or for Yarn an object that holds
	// one.
	Workspaces any `json:"workspaces"`
}

// declaresPackages reports whether the package.json in the folder fd, at
// the path abs, declares packages to install. One that is no longer a file
// declares none. One that Dagu may not read, or that is larger than
// maxPackageJSON, is taken to declare some, and so is one that it cannot
// decode as JSON, which a package manager can still read: npm skips a byte
// order mark, and Bun allows comments and trailing commas.
func declaresPackages(fd int, abs string) (bool, error) {
	// O_NONBLOCK keeps a named pipe that took the place of the file from
	// blocking the open.
	file, err := openat(fd, packageJSON, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC)
	switch {
	case isErrno(err, unix.ENOENT, unix.ELOOP):
		return false, nil
	case isErrno(err, unix.EACCES, unix.EPERM):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("read %s: %w", abs, err)
	}
	f := os.NewFile(uintptr(file), abs)
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	switch {
	case err != nil:
		return false, err
	case !info.Mode().IsRegular():
		return false, nil
	case info.Size() > maxPackageJSON:
		return true, nil
	}
	data, err := io.ReadAll(io.LimitReader(f, maxPackageJSON))
	if err != nil {
		return false, err
	}
	var manifest packageManifest
	if json.Unmarshal(data, &manifest) != nil {
		return true, nil
	}
	return manifest.Workspaces != nil || len(manifest.Dependencies)+len(manifest.DevDependencies)+
		len(manifest.OptionalDependencies)+len(manifest.PeerDependencies) > 0, nil
}

// makePath makes the folder at the clean path p below the folder top, the
// working directory dir, and each folder on the way that is missing,
// following no symbolic link. It reports false when a folder on the way
// disappears, or when the host does not let Dagu make one that is missing.
func makePath(top int, dir, p string) (bool, error) {
	fd, walked := top, dir
	defer func() {
		if fd != top {
			_ = unix.Close(fd)
		}
	}()
	for rest := p; ; {
		name, after, more := strings.Cut(rest, "/")
		walked = filepath.Join(walked, name)
		if made, err := makeFolder(fd, name, walked); !made || err != nil {
			return false, err
		}
		if !more {
			return true, nil
		}
		next, err := openat(fd, name, walkFlags)
		switch {
		case errors.Is(err, unix.ENOENT):
			return false, nil
		case err != nil:
			return false, fmt.Errorf("reach the excluded folder %s: %w", filepath.Join(dir, p), err)
		}
		if fd != top {
			_ = unix.Close(fd)
		}
		fd, rest = next, after
	}
}

// makeFolder makes the folder name, at the path abs, in the folder fd,
// unless it has one there. It reports false, with no error, when nothing is
// there and the host does not let Dagu make the folder, or when the folder
// that would hold it is gone.
func makeFolder(fd int, name, abs string) (bool, error) {
	err := ignoringEINTR(func() error { return unix.Mkdirat(fd, name, excludedMode) })
	if err == nil {
		return true, nil
	}
	var st unix.Stat_t
	statErr := ignoringEINTR(func() error { return unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW) })
	switch {
	case statErr == nil && st.Mode&unix.S_IFMT == unix.S_IFDIR:
		return true, nil
	case statErr == nil:
		return false, notFolder(abs, st.Mode&unix.S_IFMT == unix.S_IFLNK)
	case !errors.Is(statErr, unix.ENOENT):
		return false, fmt.Errorf("reach the excluded folder %s: %w", abs, statErr)
	case isErrno(err, unix.EACCES, unix.EPERM, unix.EROFS, unix.ENOENT, unix.EEXIST):
		// The host lets Dagu write nothing there, or the folder that would
		// hold it, or what was there, disappeared.
		return false, nil
	}
	return false, fmt.Errorf("make the excluded folder %s: %w", abs, err)
}

// notFolder tells that the excluded path abs is a file or a symbolic link.
func notFolder(abs string, link bool) error {
	kind := "a file"
	if link {
		kind = "a symbolic link"
	}
	return fmt.Errorf("the excluded path %s is %s, not a folder", abs, kind)
}

// openat opens name in the folder fd with flags, as openat does.
func openat(fd int, name string, flags int) (int, error) {
	var opened int
	err := ignoringEINTR(func() (err error) {
		opened, err = unix.Openat(fd, name, flags, 0)
		return err
	})
	return opened, err
}

// ignoringEINTR calls fn again while it fails with EINTR. Go restarts the
// calls that a signal interrupts, but some file systems, such as FUSE, fail
// them instead.
func ignoringEINTR(fn func() error) error {
	for {
		if err := fn(); !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

// isErrno reports whether err is one of errnos.
func isErrno(err error, errnos ...unix.Errno) bool {
	return slices.ContainsFunc(errnos, func(errno unix.Errno) bool { return errors.Is(err, errno) })
}
