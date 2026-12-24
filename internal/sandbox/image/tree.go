// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package image

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"strings"
)

// Linux file types and permission bits, as st_mode holds them and as EROFS
// stores them.
const (
	modeType  = 0o170000
	modeLink  = 0o120000
	modeReg   = 0o100000
	modeBlock = 0o060000
	modeDir   = 0o040000
	modeChar  = 0o020000
	modeFIFO  = 0o010000
	modePerm  = 0o7777 // permissions with the setuid, setgid, and sticky bits
)

// Bounds that Linux sets, which an image must keep to work in a sandbox.
const (
	maxNameLen  = 255  // bytes of a name in a directory
	maxPathLen  = 4096 // bytes of a path
	maxLinkLen  = 4095 // bytes of the target of a symbolic link
	maxLinkHops = 40   // symbolic links that one path can lead through
	maxDevMajor = 1<<12 - 1
	maxDevMinor = 1<<20 - 1
)

// Bounds of the tree that the layers of one image make in memory, which keep
// the memory that a hostile image takes in check: the files, and the bytes of
// their names and symbolic link targets.
const (
	maxNodes     = 1 << 20
	maxNameBytes = 64 << 20
)

// Names that mark what a layer removes from the layers below it.
const (
	whiteoutPrefix = ".wh."
	opaqueWhiteout = ".wh..wh..opq"
)

var (
	errNotFound = errors.New("no such file")
	errNotDir   = errors.New("not a directory")
)

// tree is the file system that the layers of an image make, applied in
// order. Layers apply to it in memory, so no entry of a layer, whatever its
// name or links, touches a file of the host.
type tree struct {
	root *node
	// nodes counts the nodes below the root, and held the bytes of their
	// names and link targets.
	nodes int
	held  int64
}

// node is a name in the tree. Hard links are nodes that share an inode.
type node struct {
	inode *inode
	// children is the content of a directory, and nil for other files.
	children map[string]*node
	// peak is the most entries that children has held, whose memory a Go
	// map keeps when entries leave it.
	peak int
	// layer is the last layer that wrote the node or a node below it. A
	// whiteout hides only what earlier layers wrote.
	layer int
	// hidden is the last layer whose whiteout removed what earlier layers
	// wrote below the directory. Another whiteout of that layer finds
	// nothing more to remove there.
	hidden int
}

// inode is a file of the tree.
type inode struct {
	mode      uint16
	uid, gid  uint32
	mtime     int64
	mtimeNsec uint32
	// size is the size of the file's data: a regular file's content, a
	// symbolic link's target, or a directory's entries.
	size   int64
	target string // of a symbolic link
	rdev   uint32 // of a device, as Linux encodes it
	// layer is the layer that described the file. entry locates the tar
	// entry in it that holds the content of a regular file.
	layer, entry int

	// The layout of the EROFS image sets these.
	nid     uint64
	blkaddr uint32
	nlink   uint32
}

func newTree() *tree {
	return &tree{root: newDir(0)}
}

// newDir returns a directory that no layer describes, as tar makes for an
// entry whose parent the layer lacks.
func newDir(layer int) *node {
	return &node{inode: &inode{mode: modeDir | 0o755, layer: layer}, children: map[string]*node{}, layer: layer}
}

func (n *node) isDir() bool { return n.children != nil }

// apply adds the entries of r, the tar of the layer'th layer of the image.
func (t *tree) apply(layer int, r io.Reader) error {
	tr := tar.NewReader(r)
	for entry := 0; ; entry++ {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		// The checks of add apply to every path, whatever GODEBUG
		// tarinsecurepath makes the reader report.
		if err != nil && !errors.Is(err, tar.ErrInsecurePath) {
			return err
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			// Records for the entries that follow, which container
			// runtimes ignore too.
			continue
		}
		if err := t.add(layer, entry, hdr); err != nil {
			return fmt.Errorf("entry %q: %w", hdr.Name, err)
		}
	}
}

// add applies one entry of a layer.
func (t *tree) add(layer, entry int, hdr *tar.Header) error {
	names, err := splitPath(hdr.Name)
	if err != nil {
		return err
	}
	if len(names) == 0 {
		if hdr.Typeflag != tar.TypeDir {
			return errors.New("the root of the image must be a directory")
		}
		ino, err := newInode(hdr, layer, entry)
		if err != nil {
			return err
		}
		t.root.inode, t.root.layer = ino, layer
		return nil
	}
	parents, name := names[:len(names)-1], names[len(names)-1]
	if strings.HasPrefix(name, whiteoutPrefix) {
		return t.whiteout(parents, name, layer)
	}

	path, err := t.walk(parents, layer)
	if err != nil {
		return err
	}
	dir := path[len(path)-1]
	var added *node
	switch hdr.Typeflag {
	case tar.TypeLink:
		target, err := t.linkTarget(hdr.Linkname)
		if err != nil {
			return err
		}
		added = &node{inode: target.inode, layer: layer}
	case tar.TypeDir:
		ino, err := newInode(hdr, layer, entry)
		if err != nil {
			return err
		}
		if old := dir.children[name]; old != nil && old.isDir() {
			// A directory that a layer describes again keeps what is in it.
			old.inode, old.layer = ino, layer
			break
		}
		added = &node{inode: ino, children: map[string]*node{}, layer: layer}
	default:
		ino, err := newInode(hdr, layer, entry)
		if err != nil {
			return err
		}
		added = &node{inode: ino, layer: layer}
	}
	if added != nil {
		if err := t.put(dir, name, added); err != nil {
			return err
		}
	}
	for _, n := range path {
		n.layer = layer
	}
	return nil
}

// put places n in dir under name, in place of what name names there, and
// counts it against the bounds of the tree. The tree keeps a copy of name,
// so that it does not keep the whole PAX header that the name may come from.
func (t *tree) put(dir *node, name string, n *node) error {
	if dir.children[name] != nil {
		t.remove(dir, name)
	}
	t.nodes++
	t.held += int64(len(name) + len(n.inode.target))
	if t.nodes > maxNodes {
		return fmt.Errorf("the image has more than %d files", maxNodes)
	}
	if t.held > maxNameBytes {
		return fmt.Errorf("the names and link targets of the image take more than %d bytes", maxNameBytes)
	}
	dir.children[strings.Clone(name)] = n
	dir.peak = max(dir.peak, len(dir.children))
	return nil
}

// remove takes what name names in dir, with all below it, out of the tree.
func (t *tree) remove(dir *node, name string) {
	t.uncount(name, dir.children[name])
	delete(dir.children, name)
}

// uncount takes n, which name names, and the nodes below it out of the
// counts of the tree.
func (t *tree) uncount(name string, n *node) {
	t.nodes--
	t.held -= int64(len(name) + len(n.inode.target))
	for child, c := range n.children {
		t.uncount(child, c)
	}
}

// whiteout applies a whiteout entry of the directory that parents lead to.
// The opaque marker removes everything in the directory, and another
// whiteout the file that it names, as far as earlier layers wrote them.
func (t *tree) whiteout(parents []string, name string, layer int) error {
	path, err := t.walk(parents, -1)
	if errors.Is(err, errNotFound) || errors.Is(err, errNotDir) {
		// Nothing is there to remove.
		return nil
	}
	if err != nil {
		return err
	}
	dir := path[len(path)-1]
	if name == opaqueWhiteout {
		t.hideBelow(dir, layer)
		return nil
	}
	hidden := strings.TrimPrefix(name, whiteoutPrefix)
	if hidden == "" {
		return errors.New("the whiteout names no file")
	}
	switch n := dir.children[hidden]; {
	case n == nil:
	case n.layer < layer:
		t.remove(dir, hidden)
		dir.shrink()
	case n.isDir():
		t.hide(n, layer)
	}
	return nil
}

// hide removes a directory that layers before layer wrote, but for what
// layer wrote below it, which stays in a directory that it implies.
func (t *tree) hide(dir *node, layer int) {
	if dir.inode.layer < layer {
		dir.inode = newDir(layer).inode
	}
	t.hideBelow(dir, layer)
}

// hideBelow removes what only layers before layer wrote below dir. Each
// directory is cleared once per layer, however many whiteouts name it.
func (t *tree) hideBelow(dir *node, layer int) {
	if dir.hidden == layer {
		return
	}
	dir.hidden = layer
	for name, n := range dir.children {
		switch {
		case n.layer < layer:
			t.remove(dir, name)
		case n.isDir():
			t.hide(n, layer)
		}
	}
	dir.shrink()
}

// shrink moves the entries of a directory to a new map once removals leave
// it with fewer than half of its peak, so that its memory follows the files
// that the tree counts. A move copies fewer entries than removals took out
// since the last move.
func (n *node) shrink() {
	if len(n.children) >= n.peak/2 {
		return
	}
	children := make(map[string]*node, len(n.children))
	maps.Copy(children, n.children)
	n.children, n.peak = children, len(children)
}

// linkTarget returns the file that a hard link names.
func (t *tree) linkTarget(name string) (*node, error) {
	names, err := splitPath(name)
	if err != nil {
		return nil, fmt.Errorf("hard link: %w", err)
	}
	if len(names) == 0 {
		return nil, errors.New("hard link to the root")
	}
	path, err := t.walk(names[:len(names)-1], -1)
	if err != nil {
		return nil, fmt.Errorf("hard link to %q: %w", name, err)
	}
	switch n := path[len(path)-1].children[names[len(names)-1]]; {
	case n == nil:
		return nil, fmt.Errorf("hard link to %q: %w", name, errNotFound)
	case n.isDir():
		return nil, fmt.Errorf("hard link to the directory %q", name)
	default:
		return n, nil
	}
}

// walk returns the directories from the root to the one that names lead
// to. It follows symbolic links as Linux would with the root of the image as
// the root of the system, so no path leads out of the image. When layer is
// not negative, it makes missing directories for that layer, as tar does;
// otherwise a missing one is errNotFound.
func (t *tree) walk(names []string, layer int) ([]*node, error) {
	path := []*node{t.root}
	pending := names
	hops := 0
	for len(pending) > 0 {
		name := pending[0]
		pending = pending[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			if len(path) > 1 {
				path = path[:len(path)-1]
			}
			continue
		}
		dir := path[len(path)-1]
		n := dir.children[name]
		if n == nil {
			if layer < 0 {
				return nil, errNotFound
			}
			// The names of a symbolic link's target are checked only here.
			if len(name) > maxNameLen {
				return nil, fmt.Errorf("a name is longer than %d bytes", maxNameLen)
			}
			n = newDir(layer)
			if err := t.put(dir, name, n); err != nil {
				return nil, err
			}
		}
		switch {
		case n.isDir():
			path = append(path, n)
		case n.inode.mode&modeType == modeLink:
			if hops++; hops > maxLinkHops {
				return nil, errors.New("too many levels of symbolic links")
			}
			if strings.HasPrefix(n.inode.target, "/") {
				path = path[:1]
			}
			pending = append(strings.Split(n.inode.target, "/"), pending...)
		default:
			return nil, fmt.Errorf("%q: %w", name, errNotDir)
		}
	}
	return path, nil
}

// splitPath returns the names of a path in a layer, which is relative to the
// root of the image.
func splitPath(p string) ([]string, error) {
	if len(p) > maxPathLen {
		return nil, fmt.Errorf("the path is longer than %d bytes", maxPathLen)
	}
	var names []string
	for name := range strings.SplitSeq(p, "/") {
		switch {
		case name == "" || name == ".":
		case name == "..":
			return nil, errors.New("the path leaves the image")
		case len(name) > maxNameLen:
			return nil, fmt.Errorf("a name is longer than %d bytes", maxNameLen)
		default:
			names = append(names, name)
		}
	}
	return names, nil
}

// newInode returns the file that a tar header describes. The content of a
// regular file stays in the layer, at the entry'th entry of the layer'th
// layer.
func newInode(hdr *tar.Header, layer, entry int) (*inode, error) {
	if hdr.Uid < 0 || int64(hdr.Uid) > math.MaxUint32 || hdr.Gid < 0 || int64(hdr.Gid) > math.MaxUint32 {
		return nil, fmt.Errorf("the owner %d:%d is out of range", hdr.Uid, hdr.Gid)
	}
	ino := &inode{
		mode:      uint16(hdr.Mode & modePerm),
		uid:       uint32(hdr.Uid),
		gid:       uint32(hdr.Gid),
		mtime:     hdr.ModTime.Unix(),
		mtimeNsec: uint32(hdr.ModTime.Nanosecond()), //nolint:gosec // nanoseconds are below one billion
		layer:     layer,
	}
	var err error
	switch hdr.Typeflag {
	case tar.TypeReg, tar.TypeCont, tar.TypeGNUSparse:
		ino.mode |= modeReg
		ino.size = hdr.Size
		ino.entry = entry
	case tar.TypeDir:
		ino.mode |= modeDir
	case tar.TypeSymlink:
		if hdr.Linkname == "" || len(hdr.Linkname) > maxLinkLen {
			return nil, fmt.Errorf("the symbolic link target %q is not valid", hdr.Linkname)
		}
		ino.mode |= modeLink
		// A copy, so that the inode does not keep the whole PAX header
		// that the target may come from.
		ino.target = strings.Clone(hdr.Linkname)
		ino.size = int64(len(hdr.Linkname))
	case tar.TypeChar:
		ino.mode |= modeChar
		ino.rdev, err = encodeDev(hdr.Devmajor, hdr.Devminor)
	case tar.TypeBlock:
		ino.mode |= modeBlock
		ino.rdev, err = encodeDev(hdr.Devmajor, hdr.Devminor)
	case tar.TypeFifo:
		ino.mode |= modeFIFO
	default:
		return nil, fmt.Errorf("the entry type %q is not supported", hdr.Typeflag)
	}
	if err != nil {
		return nil, err
	}
	return ino, nil
}

// encodeDev encodes a device number as Linux's new_encode_dev does.
func encodeDev(major, minor int64) (uint32, error) {
	if major < 0 || major > maxDevMajor || minor < 0 || minor > maxDevMinor {
		return 0, fmt.Errorf("the device %d:%d is out of range", major, minor)
	}
	return uint32(minor&0xff | major<<8 | (minor&^0xff)<<12), nil //nolint:gosec // the range check above keeps it in 32 bits
}
