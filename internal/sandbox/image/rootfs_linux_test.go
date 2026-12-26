// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package image

import (
	"archive/tar"
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	gerofs "gvisor.dev/gvisor/pkg/erofs"
)

// The image of a pull keeps owners, modes, links, devices, and content of
// every size, from layers of each compression.
func TestGet(t *testing.T) {
	reg := newTestRegistry(t)
	big := strings.Repeat("0123456789", 1000)
	block := strings.Repeat("b", 4096)
	desc := reg.push("app", "1", testImage{
		env: []string{"PATH=/usr/bin", "LANG=C.UTF-8"},
		layers: []testLayer{
			layerOf(
				entry{hdr: tar.Header{Typeflag: tar.TypeDir, Name: "var/lib/postgresql/", Mode: 0o700, Uid: 70, Gid: 70}},
				entry{hdr: tar.Header{Typeflag: tar.TypeReg, Name: "usr/bin/su", Mode: 0o4755}, body: "su"},
				entry{hdr: tar.Header{Typeflag: tar.TypeReg, Name: "home/user/notes", Mode: 0o600, Uid: 100000, Gid: 100000}, body: "mine"},
				file("big", big),
				file("block", block),
				file("empty", ""),
			),
			{mediaType: ocispec.MediaTypeImageLayerZstd, entries: []entry{
				symlink("bin", "usr/bin"),
				hardlink("usr/bin/su2", "usr/bin/su"),
				entry{hdr: tar.Header{Typeflag: tar.TypeChar, Name: "dev/null", Mode: 0o666, Devmajor: 1, Devminor: 3}},
				entry{hdr: tar.Header{Typeflag: tar.TypeBlock, Name: "dev/sda", Mode: 0o660, Gid: 6, Devmajor: 8, Devminor: 300}},
				entry{hdr: tar.Header{Typeflag: tar.TypeFifo, Name: "run/pipe", Mode: 0o600}},
			}},
			{mediaType: ocispec.MediaTypeImageLayer, entries: []entry{
				entry{hdr: tar.Header{Typeflag: tar.TypeDir, Name: "tmp/", Mode: 0o1777}},
			}},
		},
	})
	s, dir := openStore(t, 1<<30)

	var pulls []Pull
	img, endTurn, err := s.Get(context.Background(), reg.ref("app:1"), PullOptions{OnPull: func(p Pull) { pulls = append(pulls, p) }})
	require.NoError(t, err)
	require.NoError(t, endTurn())

	assert.Equal(t, desc.Digest, img.Digest)
	assert.Equal(t, []string{"PATH=/usr/bin", "LANG=C.UTF-8"}, img.Env)
	assert.Equal(t, storedBytes(t, filepath.Join(dir, imagesDir)), img.Size)
	require.Len(t, pulls, 1)
	assert.Equal(t, reg.ref("app:1"), pulls[0].Reference)
	assert.Equal(t, desc.Digest, pulls[0].Digest)
	assert.Equal(t, reg.layerSize(desc), pulls[0].Size)

	assert.Equal(t, map[string]string{
		"/":                   "dir 0755 0:0",
		"/var":                "dir 0755 0:0",
		"/var/lib":            "dir 0755 0:0",
		"/var/lib/postgresql": "dir 0700 70:70",
		"/usr":                "dir 0755 0:0",
		"/usr/bin":            "dir 0755 0:0",
		"/usr/bin/su":         `file 4755 0:0 "su"`,
		"/usr/bin/su2":        `file 4755 0:0 "su"`,
		"/home":               "dir 0755 0:0",
		"/home/user":          "dir 0755 0:0",
		"/home/user/notes":    `file 0600 100000:100000 "mine"`,
		"/big":                `file 0644 0:0 "` + big + `"`,
		"/block":              `file 0644 0:0 "` + block + `"`,
		"/empty":              `file 0644 0:0 ""`,
		"/bin":                "link 0777 0:0 -> usr/bin",
		"/dev":                "dir 0755 0:0",
		"/dev/null":           "char 0666 0:0 1:3",
		"/dev/sda":            "block 0660 0:6 8:300",
		"/run":                "dir 0755 0:0",
		"/run/pipe":           "fifo 0600 0:0",
		"/tmp":                "dir 1777 0:0",
	}, listing(t, img.RootFS))

	files := readImage(t, img.RootFS)
	assert.Equal(t, files["/usr/bin/su"].nid, files["/usr/bin/su2"].nid, "a hard link shares the file")
	assert.Equal(t, uint32(2), files["/usr/bin/su"].nlink)
	assert.Equal(t, uint32(8), files["/"].nlink, "a directory's links count its subdirectories")
	assert.Equal(t, uint64(1700000000), files["/big"].mtime)
}

func hardlink(name, target string) entry {
	return entry{hdr: tar.Header{Typeflag: tar.TypeLink, Name: name, Linkname: target}}
}

// layerSize returns the bytes of the layers of an image that push made.
func (r *testRegistry) layerSize(image ocispec.Descriptor) int64 {
	var n int64
	for _, l := range r.layers(image) {
		n += l.Size
	}
	return n
}

// Layers apply as the OCI image spec defines, and an entry that would
// reach outside the image, or that Linux cannot hold, fails the pull.
func TestLayers(t *testing.T) {
	const root = "dir 0755 0:0"
	owned := func(e entry, mode int64, uid, gid int) entry {
		e.hdr.Mode, e.hdr.Uid, e.hdr.Gid = mode, uid, gid
		return e
	}
	tests := []struct {
		name   string
		layers [][]entry
		want   map[string]string
		err    string
	}{
		{
			name:   "implied parents",
			layers: [][]entry{{file("a/b/c", "x")}},
			want:   map[string]string{"/": root, "/a": root, "/a/b": root, "/a/b/c": `file 0644 0:0 "x"`},
		},
		{
			name:   "root entry",
			layers: [][]entry{{owned(dir("./"), 0o700, 5, 6)}},
			want:   map[string]string{"/": "dir 0700 5:6"},
		},
		{
			name: "modes",
			layers: [][]entry{{
				owned(file("setid", ""), 0o6755, 0, 0),
				owned(dir("sticky"), 0o1777, 0, 0),
				owned(file("typed", ""), 0o100640, 0, 0),
			}},
			want: map[string]string{
				"/": root, "/setid": `file 6755 0:0 ""`, "/sticky": "dir 1777 0:0", "/typed": `file 0640 0:0 ""`,
			},
		},
		{
			name:   "whiteout of a file",
			layers: [][]entry{{file("a", "a"), file("b", "b")}, {file(".wh.a", "")}},
			want:   map[string]string{"/": root, "/b": `file 0644 0:0 "b"`},
		},
		{
			name:   "whiteout of a directory",
			layers: [][]entry{{file("d/x", "x"), file("d/e/y", "y")}, {file(".wh.d", "")}},
			want:   map[string]string{"/": root},
		},
		{
			name:   "whiteout in its own layer",
			layers: [][]entry{{file("a", "a"), file(".wh.a", "")}},
			want:   map[string]string{"/": root, "/a": `file 0644 0:0 "a"`},
		},
		{
			name:   "whiteout of a missing file",
			layers: [][]entry{{file(".wh.a", ""), file("x/.wh.y", "")}},
			want:   map[string]string{"/": root},
		},
		{
			// The directory that the layer keeps is the one its entry implies.
			name:   "whiteout of a directory after its own entries",
			layers: [][]entry{{owned(dir("d"), 0o700, 7, 7), file("d/x", "x")}, {file("d/y", "y"), file(".wh.d", "")}},
			want:   map[string]string{"/": root, "/d": root, "/d/y": `file 0644 0:0 "y"`},
		},
		{
			name: "opaque directory",
			layers: [][]entry{
				{owned(dir("d"), 0o700, 7, 7), file("d/x", "x"), file("d/e/y", "y")},
				{file("d/.wh..wh..opq", ""), file("d/z", "z")},
			},
			want: map[string]string{"/": root, "/d": "dir 0700 7:7", "/d/z": `file 0644 0:0 "z"`},
		},
		{
			// The second marker finds nothing more to remove, and keeps what
			// the layer wrote between the two.
			name: "opaque directory twice",
			layers: [][]entry{
				{file("d/x", "x"), file("d/e/y", "y")},
				{file("d/.wh..wh..opq", ""), file("d/z", "z"), file("d/e/w", "w"), file("d/.wh..wh..opq", "")},
			},
			want: map[string]string{"/": root, "/d": root, "/d/z": `file 0644 0:0 "z"`, "/d/e": root, "/d/e/w": `file 0644 0:0 "w"`},
		},
		{
			name: "opaque directory after its own entries",
			layers: [][]entry{
				{file("d/x", "x"), file("d/e/y", "y")},
				{file("d/z", "z"), file("d/e/w", "w"), file("d/.wh..wh..opq", "")},
			},
			want: map[string]string{"/": root, "/d": root, "/d/z": `file 0644 0:0 "z"`, "/d/e": root, "/d/e/w": `file 0644 0:0 "w"`},
		},
		{
			name:   "file over a directory",
			layers: [][]entry{{file("d/x", "x")}, {file("d", "f")}},
			want:   map[string]string{"/": root, "/d": `file 0644 0:0 "f"`},
		},
		{
			name:   "directory over a directory",
			layers: [][]entry{{file("d/x", "x")}, {owned(dir("d"), 0o700, 3, 3)}},
			want:   map[string]string{"/": root, "/d": "dir 0700 3:3", "/d/x": `file 0644 0:0 "x"`},
		},
		{
			name:   "hard link outlives its first name",
			layers: [][]entry{{owned(file("a", "old"), 0o600, 9, 9), hardlink("b", "a")}, {file("a", "new")}},
			want:   map[string]string{"/": root, "/a": `file 0644 0:0 "new"`, "/b": `file 0600 9:9 "old"`},
		},
		{
			name:   "symbolic link in a path",
			layers: [][]entry{{symlink("lib", "usr/lib"), file("lib/x", "x")}},
			want: map[string]string{
				"/": root, "/lib": "link 0777 0:0 -> usr/lib", "/usr": root, "/usr/lib": root, "/usr/lib/x": `file 0644 0:0 "x"`,
			},
		},
		{
			name:   "absolute symbolic link in a path",
			layers: [][]entry{{symlink("etc", "/real/etc"), file("etc/passwd", "p")}},
			want: map[string]string{
				"/": root, "/etc": "link 0777 0:0 -> /real/etc", "/real": root, "/real/etc": root, "/real/etc/passwd": `file 0644 0:0 "p"`,
			},
		},
		{
			name:   "symbolic link out of the image in a path",
			layers: [][]entry{{symlink("a/up", "../../../../outside"), file("a/up/x", "x")}},
			want: map[string]string{
				"/": root, "/a": root, "/a/up": "link 0777 0:0 -> ../../../../outside", "/outside": root, "/outside/x": `file 0644 0:0 "x"`,
			},
		},
		{
			name: "devices and a pipe",
			layers: [][]entry{{
				{hdr: tar.Header{Typeflag: tar.TypeChar, Name: "null", Mode: 0o666, Devmajor: 1, Devminor: 3}},
				{hdr: tar.Header{Typeflag: tar.TypeBlock, Name: "disk", Mode: 0o660, Gid: 6, Devmajor: 4095, Devminor: 1<<20 - 1}},
				{hdr: tar.Header{Typeflag: tar.TypeFifo, Name: "pipe", Mode: 0o600}},
			}},
			want: map[string]string{
				"/": root, "/null": "char 0666 0:0 1:3", "/disk": "block 0660 0:6 4095:1048575", "/pipe": "fifo 0600 0:0",
			},
		},
		{
			name: "PAX global header",
			layers: [][]entry{{
				{hdr: tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": "c"}}},
				file("a", "a"),
			}},
			want: map[string]string{"/": root, "/a": `file 0644 0:0 "a"`},
		},
		{name: "path out of the image", layers: [][]entry{{file("../x", "x")}}, err: "the path leaves the image"},
		{name: "hard link out of the image", layers: [][]entry{{hardlink("x", "../etc/passwd")}}, err: "the path leaves the image"},
		{name: "hard link to the root", layers: [][]entry{{hardlink("x", ".")}}, err: "hard link to the root"},
		{name: "hard link to a missing file", layers: [][]entry{{hardlink("x", "y")}}, err: "no such file"},
		{name: "hard link to a directory", layers: [][]entry{{dir("d"), hardlink("x", "d")}}, err: "hard link to the directory"},
		{name: "symbolic link loop", layers: [][]entry{{symlink("a", "b"), symlink("b", "a"), file("a/x", "x")}}, err: "too many levels of symbolic links"},
		{name: "file as a parent", layers: [][]entry{{file("f", "f"), file("f/x", "x")}}, err: "not a directory"},
		{name: "long name", layers: [][]entry{{file(strings.Repeat("n", 256), "")}}, err: "longer than 255 bytes"},
		{name: "long path", layers: [][]entry{{file(strings.Repeat("d/", 2048)+"f", "")}}, err: "the path is longer than 4096 bytes"},
		{name: "empty link target", layers: [][]entry{{symlink("l", "")}}, err: "is not valid"},
		{name: "long link target", layers: [][]entry{{symlink("l", strings.Repeat("t", 4096))}}, err: "is not valid"},
		{
			name:   "long name in a link target",
			layers: [][]entry{{symlink("l", strings.Repeat("n", 256)), file("l/x", "x")}},
			err:    "longer than 255 bytes",
		},
		{name: "root that is not a directory", layers: [][]entry{{file(".", "")}}, err: "the root of the image must be a directory"},
		{
			name:   "owner out of range",
			layers: [][]entry{{owned(file("f", ""), 0o644, 1<<32, 0)}},
			err:    "the owner 4294967296:0 is out of range",
		},
		{
			name:   "device major out of range",
			layers: [][]entry{{{hdr: tar.Header{Typeflag: tar.TypeChar, Name: "c", Devmajor: 4096}}}},
			err:    "the device 4096:0 is out of range",
		},
		{
			name:   "device minor out of range",
			layers: [][]entry{{{hdr: tar.Header{Typeflag: tar.TypeChar, Name: "c", Devminor: 1 << 20}}}},
			err:    "the device 0:1048576 is out of range",
		},
		{name: "unknown type", layers: [][]entry{{{hdr: tar.Header{Typeflag: 'Z', Name: "z"}}}}, err: "is not supported"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			img := testImage{}
			for _, entries := range tt.layers {
				img.layers = append(img.layers, layerOf(entries...))
			}
			reg := newTestRegistry(t)
			reg.push("app", "1", img)
			s, dir := openStore(t, 1<<30)
			got, endTurn, err := s.Get(context.Background(), reg.ref("app:1"), PullOptions{})
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
				assert.Zero(t, storedBytes(t, dir))
				return
			}
			require.NoError(t, err)
			require.NoError(t, endTurn())
			assert.Equal(t, tt.want, listing(t, got.RootFS))
		})
	}
}

// Directories of several blocks, the longest link target, and more inodes
// than a block holds read back, in order and by name.
func TestBlocks(t *testing.T) {
	const root = "dir 0755 0:0"
	s, _ := openStore(t, 1<<30)
	// An entry with a name of four bytes takes 16 bytes of a directory block,
	// and "." and ".." take 27 bytes of the first block, so the first block
	// holds perBlock-2 such entries and each other block perBlock.
	perBlock := int(s.blockSize / 16)
	dirs := []struct {
		name    string
		entries int
	}{
		{"full", 2*perBlock - 2},    // two full blocks
		{"partial", 2*perBlock - 3}, // a last block too full to follow the inode
		{"tail", 2*perBlock - 1},    // two full blocks, and one entry after the inode
		{"inline", perBlock - 6},    // nearly a block after the inode, which must start a block
	}
	// With blocks of 4 KiB, the target does not fit after its inode.
	target := strings.Repeat("d/", maxLinkLen/2) + "x"
	entries := []entry{
		symlink("link", target),
		// Names that sort before and after "." and "..".
		file("sorted/-x", ""), file("sorted/.x", ""), file("sorted/x", ""),
	}
	want := map[string]string{
		"/":          root,
		"/link":      "link 0777 0:0 -> " + target,
		"/sorted":    root,
		"/sorted/-x": `file 0644 0:0 ""`,
		"/sorted/.x": `file 0644 0:0 ""`,
		"/sorted/x":  `file 0644 0:0 ""`,
	}
	for _, d := range dirs {
		want["/"+d.name] = root
		for i := range d.entries {
			path := fmt.Sprintf("%s/%04x", d.name, i)
			entries = append(entries, file(path, ""))
			want["/"+path] = `file 0644 0:0 ""`
		}
	}
	reg := newTestRegistry(t)
	reg.push("app", "1", testImage{layers: []testLayer{layerOf(entries...)}})

	assert.Equal(t, want, listing(t, get(t, s, reg.ref("app:1")).RootFS))
}

// testFile is what a test checks of a file of an image.
type testFile struct {
	mode     uint16
	uid, gid uint32
	nlink    uint32
	nid      uint64
	mtime    uint64
	// data is the content of a regular file or the target of a symbolic
	// link.
	data string
	// rdev is the device number of a device.
	rdev uint32
}

// readImage reads the files of an EROFS image with gVisor's reader, which
// is how a sandbox reads it on Linux. It checks the entries "." and ".."
// and the types in the entries of each directory, and that a lookup of each
// name, which searches the sorted entries, finds it.
func readImage(t *testing.T, path string) map[string]testFile {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	img, err := gerofs.OpenImage(f)
	require.NoError(t, err)
	t.Cleanup(img.Close)

	sb := img.SuperBlock()
	blockSize := uint64(img.BlockSize())
	files := map[string]testFile{}
	read := func(nid uint64) (gerofs.Inode, testFile) {
		ino, err := img.Inode(nid)
		require.NoError(t, err)
		// Linux, which mounts the image in the VM on a Mac, refuses data
		// after an inode that leaves the inode's block. gVisor reads it.
		if ino.DataLayout() == gerofs.InodeDataLayoutFlatInline {
			end := sb.NidToOffset(nid)%blockSize + inodeSize + ino.Size()%blockSize
			require.LessOrEqual(t, end, blockSize, "the data after inode %d stays in its block", nid)
		}
		tf := testFile{mode: ino.Mode(), uid: ino.UID(), gid: ino.GID(), nlink: ino.Nlink(), nid: nid, mtime: ino.Mtime()}
		switch {
		case ino.IsRegular():
			data, err := ino.Data()
			require.NoError(t, err)
			var b []byte
			for ; !data.IsEmpty(); data = data.Tail() {
				b = append(b, data.Head().ToSlice()...)
			}
			tf.data = string(b)
		case ino.IsSymlink():
			tf.data, err = ino.Readlink()
			require.NoError(t, err)
		case ino.IsCharDev() || ino.IsBlockDev():
			sb := img.SuperBlock()
			raw, err := img.BytesAt(sb.NidToOffset(nid)+16, 4)
			require.NoError(t, err)
			tf.rdev = binary.LittleEndian.Uint32(raw)
		}
		return ino, tf
	}
	var walk func(path string, nid, parent uint64)
	walk = func(path string, nid, parent uint64) {
		ino, tf := read(nid)
		files[path] = tf
		if !ino.IsDir() {
			return
		}
		dots := 0
		require.NoError(t, ino.IterDirents(func(name string, typ uint8, child uint64) error {
			found, err := ino.Lookup(name)
			require.NoError(t, err, "look up %s/%s", path, name)
			require.Equal(t, child, found, "look up %s/%s", path, name)
			switch name {
			case ".":
				require.Equal(t, nid, child, "%s/.", path)
				dots++
				return nil
			case "..":
				require.Equal(t, parent, child, "%s/..", path)
				dots++
				return nil
			}
			_, c := read(child)
			require.Equal(t, direntTypes[c.mode&modeType], typ, "type of %s/%s", path, name)
			walk(strings.TrimSuffix(path, "/")+"/"+name, child, nid)
			return nil
		}))
		require.Equal(t, 2, dots, "%s has the entries . and ..", path)
	}
	walk("/", img.RootNid(), img.RootNid())
	return files
}

// listing describes each file of an image in a line, by path.
func listing(t *testing.T, path string) map[string]string {
	t.Helper()
	files := map[string]string{}
	for p, f := range readImage(t, path) {
		perm := fmt.Sprintf("%04o %d:%d", f.mode&modePerm, f.uid, f.gid)
		major, minor := f.rdev>>8&0xfff, f.rdev&0xff|f.rdev>>12&0xfff00
		switch f.mode & modeType {
		case modeDir:
			files[p] = "dir " + perm
		case modeReg:
			files[p] = fmt.Sprintf("file %s %q", perm, f.data)
		case modeLink:
			files[p] = fmt.Sprintf("link %s -> %s", perm, f.data)
		case modeChar:
			files[p] = fmt.Sprintf("char %s %d:%d", perm, major, minor)
		case modeBlock:
			files[p] = fmt.Sprintf("block %s %d:%d", perm, major, minor)
		case modeFIFO:
			files[p] = "fifo " + perm
		default:
			t.Fatalf("%s has the mode %o", p, f.mode)
		}
	}
	return files
}
