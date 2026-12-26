// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package image

import (
	"archive/tar"
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"slices"
	"strings"
)

// An image is written in the EROFS format that Linux defines in
// Documentation/filesystems/erofs.rst, without compression or extended
// attributes:
//
//	+--------------------+ 0
//	| superblock         | at byte 1024
//	+--------------------+ 1152
//	| inodes             | each of a directory or a symbolic link followed
//	|                    | by the last partial block of its data when that
//	|                    | fits in the inode's block
//	+--------------------+ block aligned
//	| directory and      | whole blocks
//	| link data          |
//	+--------------------+
//	| file content       | whole blocks, in the order of the layers' entries
//	+--------------------+
//
// Every inode is an extended inode, which holds 32-bit owners and a
// modification time, and its number is its offset in 32-byte slots. The
// content of a regular file fills whole blocks, because gVisor maps it into
// memory straight from the image.
const (
	erofsMagic       = 0xE0F5E1E2
	superblockOffset = 1024
	superblockSize   = 128
	inodeSize        = 64
	slotBits         = 5
	direntSize       = 12

	formatExtended = 1      // i_format bit of an extended inode
	formatInline   = 2 << 1 // i_format data layout with the last partial block after the inode
)

// direntTypes maps a file type to the type of an EROFS directory entry.
var direntTypes = map[uint16]uint8{modeReg: 1, modeDir: 2, modeChar: 3, modeBlock: 4, modeFIFO: 5, modeLink: 7}

// bufferSize is the size of the buffers that write an image.
const bufferSize = 1 << 20

// erofsImage is the layout of a tree as an EROFS image.
type erofsImage struct {
	blockSize int64
	// inodes are the files in the order of their inodes, the root first.
	inodes []*inode
	// entries holds the entries of each directory, sorted by name.
	entries map[*inode][]dirent
	// files are the regular files with content, in the order of their
	// entries in the layers, which is the order of their blocks.
	files []*inode
	// filesStart is the first block of the files' content.
	filesStart int64
	// blocks is the size of the image in blocks.
	blocks int64
}

type dirent struct {
	name  string
	inode *inode
}

// layOut places the files of t in an image of blocks of blockSize bytes.
// The image and its layers, which have layersSize bytes, may take at most
// maxSize bytes.
func layOut(t *tree, blockSize, layersSize, maxSize int64) (*erofsImage, error) {
	img := &erofsImage{blockSize: blockSize, entries: map[*inode][]dirent{}}

	// Breadth first, so the root comes first: the superblock holds its
	// number in 16 bits.
	type dir struct{ node, parent *node }
	queue := []dir{{t.root, t.root}}
	t.root.inode.nlink = 2
	img.inodes = append(img.inodes, t.root.inode)
	for len(queue) > 0 {
		d := queue[0]
		queue = queue[1:]
		entries := make([]dirent, 0, len(d.node.children)+2)
		entries = append(entries, dirent{".", d.node.inode}, dirent{"..", d.parent.inode})
		for name, child := range d.node.children {
			entries = append(entries, dirent{name, child.inode})
		}
		slices.SortFunc(entries, func(a, b dirent) int { return strings.Compare(a.name, b.name) })
		img.entries[d.node.inode] = entries
		d.node.inode.size = dirSize(entries, blockSize)

		for _, e := range entries {
			if e.name == "." || e.name == ".." {
				continue
			}
			child := d.node.children[e.name]
			if child.isDir() {
				child.inode.nlink = 2
				d.node.inode.nlink++
				img.inodes = append(img.inodes, child.inode)
				queue = append(queue, dir{child, d.node})
				continue
			}
			if child.inode.nlink == 0 {
				img.inodes = append(img.inodes, child.inode)
				if child.inode.mode&modeType == modeReg && child.inode.size > 0 {
					img.files = append(img.files, child.inode)
				}
			}
			child.inode.nlink++
		}
	}
	slices.SortFunc(img.files, func(a, b *inode) int {
		if a.layer != b.layer {
			return a.layer - b.layer
		}
		return a.entry - b.entry
	})

	// An inode and its inline data stay in one block.
	off := int64(superblockOffset + superblockSize)
	for _, ino := range img.inodes {
		need := inodeSize + img.tailLen(ino)
		if off%blockSize+need > blockSize {
			off = alignUp(off, blockSize)
		}
		ino.nid = uint64(off >> slotBits) //nolint:gosec // an offset in the image is not negative
		off = alignUp(off+need, 1<<slotBits)
	}

	maxBlocks := min((maxSize-layersSize)/blockSize, math.MaxUint32)
	block := alignUp(off, blockSize) / blockSize
	place := func(ino *inode) error {
		n := img.dataBlocks(ino)
		if n > maxBlocks-block {
			return fmt.Errorf("the layers and the image take more than %d bytes", maxSize)
		}
		if n > 0 {
			ino.blkaddr = uint32(block) //nolint:gosec // block stays below maxBlocks, which fits 32 bits
			block += n
		}
		return nil
	}
	for _, ino := range img.inodes {
		if ino.mode&modeType == modeReg {
			continue
		}
		if err := place(ino); err != nil {
			return nil, err
		}
	}
	img.filesStart = block
	for _, ino := range img.files {
		if err := place(ino); err != nil {
			return nil, err
		}
	}
	img.blocks = block
	return img, nil
}

// dirSize returns the size of the blocks that hold entries.
func dirSize(entries []dirent, blockSize int64) int64 {
	blocks := dirBlocks(entries, blockSize)
	last := blocks[len(blocks)-1]
	size := int64(direntSize * len(last))
	for _, e := range last {
		size += int64(len(e.name))
	}
	return int64(len(blocks)-1)*blockSize + size
}

// dirBlocks splits sorted entries into the blocks of a directory. A block
// holds its entries, then their names.
func dirBlocks(entries []dirent, blockSize int64) [][]dirent {
	var blocks [][]dirent
	start, used := 0, int64(0)
	for i, e := range entries {
		need := direntSize + int64(len(e.name))
		if used+need > blockSize {
			blocks = append(blocks, entries[start:i])
			start, used = i, 0
		}
		used += need
	}
	return append(blocks, entries[start:])
}

// putDirBlock writes a block of entries to b and returns its length.
func putDirBlock(b []byte, entries []dirent) int {
	nameOff := direntSize * len(entries)
	for i, e := range entries {
		d := b[i*direntSize:]
		binary.LittleEndian.PutUint64(d, e.inode.nid)
		binary.LittleEndian.PutUint16(d[8:], uint16(nameOff)) //nolint:gosec // a name starts in its block, of at most 64 KiB
		d[10] = direntTypes[e.inode.mode&modeType]
		d[11] = 0
		nameOff += copy(b[nameOff:], e.name)
	}
	return nameOff
}

// tailLen returns how many bytes at the end of the data of a directory or
// a symbolic link follow its inode, which saves a block for the part of the
// data that fills none.
func (img *erofsImage) tailLen(ino *inode) int64 {
	if ino.mode&modeType == modeReg {
		return 0
	}
	if tail := ino.size % img.blockSize; tail != 0 && inodeSize+tail <= img.blockSize {
		return tail
	}
	return 0
}

// dataBlocks returns how many blocks hold the data of an inode that does
// not follow it.
func (img *erofsImage) dataBlocks(ino *inode) int64 {
	size := ino.size - img.tailLen(ino)
	n := size / img.blockSize
	if size%img.blockSize != 0 {
		n++
	}
	return n
}

func (img *erofsImage) superblock() []byte {
	b := make([]byte, superblockSize)
	binary.LittleEndian.PutUint32(b[0:], erofsMagic)
	b[12] = uint8(bits.TrailingZeros64(uint64(img.blockSize)))       //nolint:gosec // the block size is a positive power of two
	binary.LittleEndian.PutUint16(b[14:], uint16(img.inodes[0].nid)) //nolint:gosec // the root is the first inode, in the first two blocks
	binary.LittleEndian.PutUint64(b[16:], uint64(len(img.inodes)))
	binary.LittleEndian.PutUint32(b[36:], uint32(img.blocks)) //nolint:gosec // layOut keeps the blocks within 32 bits
	return b
}

// putInode writes the extended inode of ino, the n'th, to b.
func (img *erofsImage) putInode(b []byte, ino *inode, n int) {
	format := uint16(formatExtended)
	if img.tailLen(ino) > 0 {
		format |= formatInline
	}
	addr := ino.blkaddr
	if t := ino.mode & modeType; t == modeChar || t == modeBlock {
		addr = ino.rdev
	}
	clear(b)
	binary.LittleEndian.PutUint16(b[0:], format)
	binary.LittleEndian.PutUint16(b[4:], ino.mode)
	binary.LittleEndian.PutUint64(b[8:], uint64(ino.size)) //nolint:gosec // a size is not negative
	binary.LittleEndian.PutUint32(b[16:], addr)
	binary.LittleEndian.PutUint32(b[20:], uint32(n)) //nolint:gosec // an image has at most maxNodes+1 inodes
	binary.LittleEndian.PutUint32(b[24:], ino.uid)
	binary.LittleEndian.PutUint32(b[28:], ino.gid)
	binary.LittleEndian.PutUint64(b[32:], uint64(ino.mtime)) //nolint:gosec // Linux reads the time as signed, so one before 1970 stays
	binary.LittleEndian.PutUint32(b[40:], ino.mtimeNsec)
	binary.LittleEndian.PutUint32(b[44:], ino.nlink)
}

// writeMetadata writes all of the image to f but the content of regular
// files: the superblock, the inodes, the entries of directories, and the
// targets of symbolic links.
func (img *erofsImage) writeMetadata(f io.WriterAt) error {
	w := newBlockWriter(f, 0)
	w.padTo(superblockOffset)
	w.put(img.superblock())
	inodeBuf := make([]byte, inodeSize)
	block := make([]byte, img.blockSize)
	for n, ino := range img.inodes {
		w.padTo(int64(ino.nid) << slotBits) //nolint:gosec // a nid is an offset in the image divided by 32
		img.putInode(inodeBuf, ino, n+1)
		w.put(inodeBuf)
		if img.tailLen(ino) == 0 {
			continue
		}
		if ino.mode&modeType == modeDir {
			blocks := dirBlocks(img.entries[ino], img.blockSize)
			w.put(block[:putDirBlock(block, blocks[len(blocks)-1])])
		} else {
			w.put([]byte(ino.target))
		}
	}
	w.padTo(alignUp(w.off, img.blockSize))
	for _, ino := range img.inodes {
		if ino.mode&modeType == modeReg || img.dataBlocks(ino) == 0 {
			continue
		}
		switch ino.mode & modeType {
		case modeDir:
			blocks := dirBlocks(img.entries[ino], img.blockSize)
			if img.tailLen(ino) > 0 {
				blocks = blocks[:len(blocks)-1]
			}
			for _, entries := range blocks {
				clear(block)
				putDirBlock(block, entries)
				w.put(block)
			}
		case modeLink:
			w.put([]byte(ino.target))
			w.padTo(alignUp(w.off, img.blockSize))
		}
	}
	return w.flush()
}

// contentWriter writes the content of regular files where the layout puts
// it, while the layers are read again in order.
type contentWriter struct {
	img *erofsImage
	w   *blockWriter
	// next is the index in img.files of the next file to write.
	next int
}

func (img *erofsImage) newContentWriter(f io.WriterAt) *contentWriter {
	return &contentWriter{img: img, w: newBlockWriter(f, img.filesStart*img.blockSize)}
}

// writeLayer writes the content of the files that r, the tar of the
// layer'th layer, holds.
func (c *contentWriter) writeLayer(layer int, r io.Reader) error {
	tr := tar.NewReader(r)
	for entry := 0; c.next < len(c.img.files) && c.img.files[c.next].layer == layer; entry++ {
		hdr, err := tr.Next()
		if err != nil && !errors.Is(err, tar.ErrInsecurePath) {
			return fmt.Errorf("read the layer again: %w", err)
		}
		ino := c.img.files[c.next]
		if ino.entry != entry {
			continue
		}
		c.next++
		if _, err := io.CopyN(c.w, tr, ino.size); err != nil {
			return fmt.Errorf("entry %q: %w", hdr.Name, err)
		}
		c.w.padTo(alignUp(c.w.off, c.img.blockSize))
	}
	return nil
}

func (c *contentWriter) flush() error {
	return c.w.flush()
}

// blockWriter writes in order from an offset of a file, and keeps the first
// error, which flush returns.
type blockWriter struct {
	w   *bufio.Writer
	off int64
	err error
}

func newBlockWriter(f io.WriterAt, off int64) *blockWriter {
	return &blockWriter{w: bufio.NewWriterSize(io.NewOffsetWriter(f, off), bufferSize), off: off}
}

func (w *blockWriter) put(p []byte) {
	if w.err == nil {
		var n int
		n, w.err = w.w.Write(p)
		w.off += int64(n)
	}
}

func (w *blockWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	off := w.off
	w.put(p)
	return int(w.off - off), w.err
}

var zeros [4096]byte

// padTo writes zeros up to the offset off.
func (w *blockWriter) padTo(off int64) {
	for w.err == nil && w.off < off {
		w.put(zeros[:min(off-w.off, int64(len(zeros)))])
	}
}

func (w *blockWriter) flush() error {
	if w.err != nil {
		return w.err
	}
	return w.w.Flush()
}

func alignUp(n, to int64) int64 {
	return (n + to - 1) / to * to
}
