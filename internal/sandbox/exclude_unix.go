// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

// markers holds, for a folder that an entry of exclude names by its name
// alone, the file beside which a package manager makes such a folder for
// each package of a project. Excluded names that place also where the
// folder is missing yet, so that the first install there goes to the
// sandbox too. npm, pnpm, and Yarn install the packages of each
// package.json in the node_modules beside it. A Python virtual environment,
// such as .venv, has no file that is always beside it, so only those that
// exist and the one at the top are excluded.
var markers = map[string]string{"node_modules": "package.json"}

const (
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
)

// Excluded returns the folders of the working directory dir that the
// entries of exclude name (Spec 117, "Excluded Folders"), as clean paths
// relative to dir, and makes those that a sandbox needs and the host
// lacks:
//
//   - An entry with a slash, such as ./node_modules or web/node_modules,
//     names that folder.
//   - An entry without one, such as node_modules, names each folder of
//     that name below dir, the place of one at the top of dir, and the
//     place beside each file that markers gives for the name.
//
// A folder in another folder of the list is left out, since the sandbox
// has it with that one. dir follows the rule of OpenFile. Below it,
// Excluded follows no symbolic link, reads the names in each folder and no
// file, and does not look in an excluded folder or in .git. It leaves out
// a folder that disappears, or that the host does not let Dagu read or
// write, while it looks: no program can write there then. A place that it
// must make and that is a file or a symbolic link fails it.
func (f Folders) Excluded(ctx context.Context, dir string, exclude []string) ([]string, error) {
	names, paths := splitExclude(exclude)
	top, err := f.OpenFile(dir, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = top.Close() }()
	made := map[string]bool{}
	for _, p := range paths {
		switch err := makePath(int(top.Fd()), dir, p); {
		case err == nil:
			made[p] = true
		case !leftOut(err):
			return nil, err
		}
	}
	found := map[string]bool{}
	if len(names) > 0 {
		l := newLook(ctx, dir, names, made)
		if err := l.run(int(top.Fd())); err != nil {
			return nil, err
		}
		found = l.found
	}
	maps.Copy(found, made)
	return slices.Sorted(maps.Keys(found)), nil
}

// splitExclude returns the entries of exclude without a slash, and the clean
// paths of those with one, but for a path in a folder that another entry
// names.
func splitExclude(exclude []string) (names, paths []string) {
	var all []string
	for _, entry := range exclude {
		if strings.Contains(entry, "/") {
			all = append(all, path.Clean(entry))
		} else {
			names = append(names, entry)
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	for _, p := range all {
		within := false
		for dir := path.Dir(p); dir != "." && !within; dir = path.Dir(dir) {
			within = slices.Contains(all, dir) || slices.Contains(names, path.Base(dir))
		}
		if !within && !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	return names, paths
}

// look is one look through the folders of a working directory for the
// folders of names.
type look struct {
	ctx context.Context
	// dir is the working directory, for errors.
	dir   string
	names []string
	// marked maps the file of markers to the name of the folder beside it.
	marked map[string]string
	// skip holds the excluded paths of entries with a slash, in which the
	// look does not look.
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

func newLook(ctx context.Context, dir string, names []string, skip map[string]bool) *look {
	marked := map[string]string{}
	for _, name := range names {
		if marker, ok := markers[name]; ok {
			marked[marker] = name
		}
	}
	return &look{
		ctx:    ctx,
		dir:    dir,
		names:  names,
		marked: marked,
		skip:   skip,
		slots:  make(chan struct{}, lookers-1),
		found:  map[string]bool{},
	}
}

// run looks through the folder top, the working directory, and below it,
// and returns the first error.
func (l *look) run(top int) error {
	fd, err := unix.Openat(top, ".", folderFlags, 0)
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
		l.failUnlessLeftOut(fmt.Errorf("look for excluded folders in %s: %w", folder.Name(), err))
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
	// kinds holds the kind of each entry of names, and marked the names
	// whose marker is in the folder. Most folders have neither.
	var kinds map[string]os.FileMode
	var marked map[string]bool
	var below []string
	for _, e := range entries {
		name := e.Name()
		switch {
		case slices.Contains(l.names, name):
			if kinds == nil {
				kinds = map[string]os.FileMode{}
			}
			kinds[name] = e.Type()
		case e.IsDir():
			if name != gitDir && !l.skip[path.Join(rel, name)] {
				below = append(below, name)
			}
		case l.marked[name] != "":
			if marked == nil {
				marked = map[string]bool{}
			}
			marked[l.marked[name]] = true
		}
	}
	for _, name := range l.names {
		kind, ok := kinds[name]
		p := path.Join(rel, name)
		switch {
		case kind.IsDir():
			l.add(p)
		case rel != "" && !marked[name]:
			// No folder needs to be here.
		case ok:
			l.fail(notFolder(filepath.Join(l.dir, p), kind&os.ModeSymlink != 0))
		default:
			l.make(fd, p)
		}
	}
	for _, name := range below {
		if l.done() {
			return
		}
		abs := filepath.Join(l.dir, rel, name)
		child, err := unix.Openat(fd, name, folderFlags, 0)
		if err != nil {
			l.failUnlessLeftOut(fmt.Errorf("look for excluded folders in %s: %w", abs, err))
			continue
		}
		l.spawn(os.NewFile(uintptr(child), abs), path.Join(rel, name))
	}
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
	if err := makeFolder(fd, path.Base(p), filepath.Join(l.dir, p)); err != nil {
		l.failUnlessLeftOut(err)
		return
	}
	l.add(p)
}

func (l *look) add(p string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.found[p] = true
}

// failUnlessLeftOut stops the look with err, unless err tells of a folder
// that the look leaves out.
func (l *look) failUnlessLeftOut(err error) {
	if !leftOut(err) {
		l.fail(err)
	}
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

// makePath makes the folder at the clean path p below the folder top, the
// working directory dir, and each folder on the way that is missing,
// following no symbolic link.
func makePath(top int, dir, p string) error {
	fd := top
	defer func() {
		if fd != top {
			_ = unix.Close(fd)
		}
	}()
	walked := dir
	for name := range strings.SplitSeq(p, "/") {
		walked = filepath.Join(walked, name)
		if err := makeFolder(fd, name, walked); err != nil {
			return err
		}
		next, err := unix.Openat(fd, name, folderFlags, 0)
		if err != nil {
			return fmt.Errorf("make the excluded folder %s: %w", filepath.Join(dir, p), err)
		}
		if fd != top {
			_ = unix.Close(fd)
		}
		fd = next
	}
	return nil
}

// makeFolder makes the folder name, at the path abs, in the folder fd,
// unless it has one there.
func makeFolder(fd int, name, abs string) error {
	err := unix.Mkdirat(fd, name, excludedMode)
	if err == nil {
		return nil
	}
	if !errors.Is(err, unix.EEXIST) {
		return fmt.Errorf("make the excluded folder %s: %w", abs, err)
	}
	var st unix.Stat_t
	if err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fmt.Errorf("make the excluded folder %s: %w", abs, err)
	}
	if st.Mode&unix.S_IFMT == unix.S_IFDIR {
		return nil
	}
	return notFolder(abs, st.Mode&unix.S_IFMT == unix.S_IFLNK)
}

// notFolder tells that the excluded path abs is a file or a symbolic link.
func notFolder(abs string, link bool) error {
	kind := "a file"
	if link {
		kind = "a symbolic link"
	}
	return fmt.Errorf("the excluded path %s is %s, not a folder", abs, kind)
}

// leftOut reports whether err tells that a folder disappeared, or that the
// host does not let Dagu read it or write to it, so that the look leaves
// it out.
func leftOut(err error) bool {
	for _, errno := range []unix.Errno{unix.ENOENT, unix.ENOTDIR, unix.ELOOP, unix.EACCES, unix.EPERM, unix.EROFS} {
		if errors.Is(err, errno) {
			return true
		}
	}
	return false
}
