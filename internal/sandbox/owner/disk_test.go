// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package owner

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox/image"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

// A step that makes a sandbox first brings the space in use below
// max_disk. The stored image of the step stays, although no sandbox needs
// it and a step used it the longest ago.
func TestMakeFits(t *testing.T) {
	host := tempDir(t)
	imgOld, imgNew := addImage(t, host, "old"), addImage(t, host, "new")
	ageImage(t, host, imgOld, time.Now().Add(-time.Minute))
	ageImage(t, host, imgNew, time.Now().Add(-30*time.Minute))
	idle := addBox(t, host, "idle", imgOld, 10*mib, time.Now())
	lim := testLimits
	lim.MaxDisk = imageSizes(t, testSpace(t, host, lim).Images)[imgNew] + 1
	o := serveOwner(t, host, namedDir(t, host, "web"), lim, &fakeKind{})

	conn, err := askTestLease(o.cfg.Dir, imageSettings(imgNew), lim, io.Discard)
	require.NoError(t, err)
	require.NoError(t, conn.Close())
	assert.NoDirExists(t, idle)
	assert.Equal(t, []digest.Digest{imgNew}, digests(t, testSpace(t, host, lim).Images))
}

// When the space in use stays over max_disk, the step that makes a sandbox
// fails, and its error names the limit and the sandboxes that only a person
// can delete.
func TestMakeFull(t *testing.T) {
	host := tempDir(t)
	img := addImage(t, host, "a")
	kept := addBox(t, host, "shell", img, 100*mib, time.Now())
	require.NoError(t, storage.Box{Dir: kept}.MarkKept())
	lim := testLimits
	lim.MaxDisk = 50 * mib
	o := serveOwner(t, host, namedDir(t, host, "web"), lim, &fakeKind{})

	_, err := askTestLease(o.cfg.Dir, imageSettings(img), lim, io.Discard)
	require.ErrorContains(t, err, "and sandbox.max_disk is 50.0 MiB")
	require.ErrorContains(t, err, "Only a person can delete the named sandboxes of this namespace in which a person opened a shell: shell (100.0 MiB)")
	r, err := storage.Box{Dir: o.cfg.Dir}.Record()
	require.NoError(t, err)
	assert.Nil(t, r, "no sandbox was made")
}

// An owner that starts deletes the named sandboxes unused for keep_unused,
// and none for space, since it makes no sandbox.
func TestCleanupAtStart(t *testing.T) {
	host := tempDir(t)
	img := addImage(t, host, "a")
	old := addBox(t, host, "old", img, mib, time.Now().Add(-2*time.Hour))
	recent := addBox(t, host, "recent", img, 100*mib, time.Now())
	lim := testLimits
	lim.MaxDisk = mib
	o := serveOwner(t, host, namedDir(t, host, "web"), lim, &fakeKind{})

	receive(t, o.cleaned)
	assert.NoDirExists(t, old)
	assert.DirExists(t, recent)
}

// The size of a running sandbox counts what it wrote beyond its folder, as
// gVisor writes to a file that it unlinked, and goes back once it stopped.
func TestMeasureRunning(t *testing.T) {
	interval := measureInterval
	t.Cleanup(func() { measureInterval = interval })
	measureInterval = 10 * time.Millisecond
	host := tempDir(t)
	img := addImage(t, host, "a")
	o := serveTestOwner(t, host, "web", img)
	o.kind.(*fakeKind).scratch = 100 * mib
	size := func() (int64, error) {
		infos, err := storage.List(t.Context(), storage.Host{Dir: host})
		for _, info := range infos {
			if info.Name == "web" {
				return info.Size, err
			}
		}
		return 0, err
	}

	conn, err := askTestLease(o.cfg.Dir, testSettings(), testLimits, io.Discard)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		n, err := size()
		return err == nil && n >= 100*mib
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, closeLease(conn))
	require.NoError(t, StopAndWait(t.Context(), storage.Host{Dir: host}, storage.Namespace{Name: "default"}, "web"))
	n, err := size()
	require.NoError(t, err)
	assert.Less(t, n, int64(100*mib))
}

// imageSettings returns the settings of a sandbox of the stored image d,
// which needs no pull.
func imageSettings(d digest.Digest) storage.Settings {
	set := testSettings()
	set.Image = "test@" + d.String()
	return set
}

const mib = 1 << 20

// testSpace returns the space of host with lim.
func testSpace(t *testing.T, host string, lim storage.Limits) storage.Space {
	t.Helper()
	images, err := image.Open(storage.Host{Dir: host}.Images(), lim.MaxDisk)
	require.NoError(t, err)
	return storage.Space{Dir: host, Images: images, Limits: lim}
}

// addImage adds an image to the store of host, as a pull leaves it, and
// returns its digest.
func addImage(t *testing.T, host, name string) digest.Digest {
	t.Helper()
	d := digest.FromString(name)
	dir := filepath.Join(storage.Host{Dir: host}.Images(), "images", d.Algorithm().String()+"-"+d.Encoded())
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "rootfs.erofs"), make([]byte, mib), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "image.json"), []byte(`{"env":[]}`), 0o600))
	return d
}

// ageImage sets the last use of the image d of host.
func ageImage(t *testing.T, host string, d digest.Digest, used time.Time) {
	t.Helper()
	path := filepath.Join(storage.Host{Dir: host}.Images(), "images", d.Algorithm().String()+"-"+d.Encoded(), "image.json")
	require.NoError(t, os.Chtimes(path, used, used))
}

// namedDir returns the folder of the sandbox name of the default namespace
// of host.
func namedDir(t *testing.T, host, name string) string {
	t.Helper()
	box, err := storage.Host{Dir: host}.Named(storage.Namespace{Name: "default"}, name)
	require.NoError(t, err)
	return box.Dir
}

// addBox adds the named sandbox name of the namespace default to host, and
// returns its folder.
func addBox(t *testing.T, host, name string, d digest.Digest, size int64, used time.Time) string {
	t.Helper()
	dir := namedDir(t, host, name)
	writeBox(t, dir, "default", d, size, used)
	return dir
}

// writeBox writes a sandbox of the namespace called ns, empty for a sandbox
// of a run, and of the image d, which was size bytes when it was measured,
// and which a step used last at used.
func writeBox(t *testing.T, dir, ns string, d digest.Digest, size int64, used time.Time) {
	t.Helper()
	box := storage.Box{Dir: dir}
	require.NoError(t, box.Make())
	set := testSettings()
	require.NoError(t, box.WriteRecord(storage.Record{Image: set.Image, Digest: d, Settings: &set, Namespace: ns}))
	require.NoError(t, box.SetSize(size))
	require.NoError(t, box.MarkUsed())
	// The last use of a sandbox is the time of the file that MarkUsed
	// touches.
	require.NoError(t, os.Chtimes(filepath.Join(dir, "used"), used, used))
}

func digests(t *testing.T, s *image.Store) []digest.Digest {
	t.Helper()
	var list []digest.Digest
	for d := range imageSizes(t, s) {
		list = append(list, d)
	}
	return list
}

func imageSizes(t *testing.T, s *image.Store) map[digest.Digest]int64 {
	t.Helper()
	images, err := s.List()
	require.NoError(t, err)
	sizes := map[digest.Digest]int64{}
	for _, img := range images {
		sizes[img.Digest] = img.Size
	}
	return sizes
}
