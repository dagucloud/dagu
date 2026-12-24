// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package owner

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox/image"
)

const mib = 1 << 20

// Dagu deletes a named sandbox that no step used for keep_unused, and then
// an image that no sandbox needs and none used for that long. It keeps a
// sandbox in which a person opened a shell, one that is in use, and every
// image that a sandbox needs, also one of a run.
func TestCleanupExpires(t *testing.T) {
	host := tempDir(t)
	old := time.Now().Add(-2 * time.Hour)
	imgOld, imgKept, imgRun, imgNew := addImage(t, host, "old"), addImage(t, host, "kept"), addImage(t, host, "run"), addImage(t, host, "new")
	for _, d := range []digest.Digest{imgOld, imgKept, imgRun} {
		ageImage(t, host, d, old)
	}
	unused := addBox(t, host, "unused", imgOld, mib, old)
	kept := addBox(t, host, "kept", imgKept, mib, old)
	require.NoError(t, os.WriteFile(filepath.Join(kept, keptFile), nil, fileMode))
	inUse := addBox(t, host, "busy", imgNew, mib, old)
	holdLock(t, filepath.Join(inUse, ownerLockFile))
	recent := addBox(t, host, "recent", imgNew, mib, time.Now())
	run := filepath.Join(host, runsDir, "run", "box")
	writeBox(t, run, imgRun, mib, old)

	s := testSpace(t, host, testLimits)
	require.NoError(t, s.locked(context.Background(), func() error { return s.cleanup(context.Background()) }))

	assert.NoDirExists(t, unused)
	for _, dir := range []string{kept, inUse, recent, run} {
		assert.DirExists(t, dir)
	}
	assert.ElementsMatch(t, []digest.Digest{imgKept, imgRun, imgNew}, digests(t, s.images))
}

// Before Dagu makes a sandbox, it deletes images that no sandbox needs,
// and then stopped named sandboxes, each in the order of their last use,
// until the space in use is below max_disk. It never deletes the image of
// the new sandbox.
func TestFit(t *testing.T) {
	host := tempDir(t)
	now := time.Now()
	imgA, imgB, imgNew := addImage(t, host, "a"), addImage(t, host, "b"), addImage(t, host, "new")
	ageImage(t, host, imgA, now.Add(-3*time.Minute))
	ageImage(t, host, imgB, now.Add(-2*time.Minute))
	ageImage(t, host, imgNew, now.Add(-4*time.Minute))
	older := addBox(t, host, "older", imgB, 10*mib, now.Add(-2*time.Minute))
	newer := addBox(t, host, "newer", imgB, 10*mib, now.Add(-time.Minute))
	s := testSpace(t, host, testLimits)
	images := imageSizes(t, s.images)
	u, err := s.usage("")
	require.NoError(t, err)
	require.Equal(t, images[imgA]+images[imgB]+images[imgNew]+20*mib, u.total)

	// Without imgA and the older sandbox, the space in use is below.
	s.limits.MaxDisk = images[imgB] + images[imgNew] + 10*mib + 1
	require.NoError(t, s.fit(context.Background(), u, imgNew))

	assert.ElementsMatch(t, []digest.Digest{imgB, imgNew}, digests(t, s.images))
	assert.NoDirExists(t, older)
	assert.DirExists(t, newer)
	assert.Equal(t, s.limits.MaxDisk-1, u.total)
}

// When the space in use stays over max_disk, the error names the limit and
// the sandboxes that only a person can delete.
func TestFitFull(t *testing.T) {
	host := tempDir(t)
	img := addImage(t, host, "a")
	kept := addBox(t, host, "shell", img, 100*mib, time.Now())
	require.NoError(t, os.WriteFile(filepath.Join(kept, keptFile), nil, fileMode))
	s := testSpace(t, host, limits{MaxRunning: 1, MaxDisk: 50 * mib, KeepUnused: time.Hour})
	u, err := s.usage("")
	require.NoError(t, err)

	err = s.fit(context.Background(), u, "")
	require.ErrorContains(t, err, "and sandbox.max_disk is 50.0 MiB: Dagu deleted every stopped named sandbox, and every image that neither a sandbox nor this step needs")
	require.ErrorContains(t, err, "Only a person can delete the named sandboxes in which a person opened a shell: default/shell (100.0 MiB)")
	assert.DirExists(t, kept)
	assert.Equal(t, []digest.Digest{img}, digests(t, s.images))
}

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
	lim.MaxDisk = imageSizes(t, testSpace(t, host, lim).images)[imgNew] + 1
	o := serveOwner(t, host, filepath.Join(host, namedDir, "default", "web"), lim, &fakeKind{})

	conn, err := askTestLease(o.cfg.Dir, imageSettings(imgNew), lim, io.Discard)
	require.NoError(t, err)
	require.NoError(t, conn.Close())
	assert.NoDirExists(t, idle)
	assert.Equal(t, []digest.Digest{imgNew}, digests(t, testSpace(t, host, lim).images))
}

// When the space in use stays over max_disk, the step that makes a sandbox
// fails, and its error names the limit and the sandboxes that only a person
// can delete.
func TestMakeFull(t *testing.T) {
	host := tempDir(t)
	img := addImage(t, host, "a")
	kept := addBox(t, host, "shell", img, 100*mib, time.Now())
	require.NoError(t, os.WriteFile(filepath.Join(kept, keptFile), nil, fileMode))
	lim := limits{MaxRunning: 1, MaxDisk: 50 * mib, KeepUnused: time.Hour}
	o := serveOwner(t, host, filepath.Join(host, namedDir, "default", "web"), lim, &fakeKind{})

	_, err := askTestLease(o.cfg.Dir, imageSettings(img), lim, io.Discard)
	require.ErrorContains(t, err, "and sandbox.max_disk is 50.0 MiB")
	require.ErrorContains(t, err, "default/shell (100.0 MiB)")
	assert.NoFileExists(t, filepath.Join(o.cfg.Dir, settingsFile), "no sandbox was made")
}

// An owner that starts deletes the named sandboxes unused for keep_unused,
// and none for space, since it makes no sandbox.
func TestCleanupAtStart(t *testing.T) {
	host := tempDir(t)
	img := addImage(t, host, "a")
	old := addBox(t, host, "old", img, mib, time.Now().Add(-2*time.Hour))
	recent := addBox(t, host, "recent", img, 100*mib, time.Now())
	lim := limits{MaxRunning: 1, MaxDisk: mib, KeepUnused: time.Hour}
	o := serveOwner(t, host, filepath.Join(host, namedDir, "default", "web"), lim, &fakeKind{})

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
	size := func() int64 {
		data, _ := os.ReadFile(filepath.Join(o.cfg.Dir, sizeFile))
		n, _ := strconv.ParseInt(string(data), 10, 64)
		return n
	}

	conn, err := askTestLease(o.cfg.Dir, testSettings(), testLimits, io.Discard)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return size() >= 100*mib }, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, conn.Close())
	stopped := make(chan struct{})
	o.do(func() {
		o.stop()
		close(stopped)
	})
	receive(t, stopped)
	assert.Less(t, size(), int64(100*mib))
}

// imageSettings returns the settings of a sandbox of the stored image d,
// which needs no pull.
func imageSettings(d digest.Digest) settings {
	set := testSettings()
	set.Image = "test@" + d.String()
	return set
}

// A step that starts the owner of a sandbox that Dagu deletes meanwhile
// starts it in a new folder.
func TestLockStartDeleted(t *testing.T) {
	host := tempDir(t)
	dir := filepath.Join(host, namedDir, "default", "web")
	unlock, err := lockStart(t.Context(), dir)
	require.NoError(t, err)
	locked := make(chan func(), 1)
	go func() {
		unlock, err := lockStart(context.Background(), dir)
		assert.NoError(t, err)
		locked <- unlock
	}()
	time.Sleep(2 * lockPoll)
	require.NoError(t, os.Rename(dir, filepath.Join(host, "gone")))
	unlock()

	unlock = receive(t, locked)
	defer unlock()
	ok, err := newLock(filepath.Join(dir, startLockFile)).TryLock()
	require.NoError(t, err)
	assert.False(t, ok, "the lock in the new folder is held")
}

// testSpace returns the space of host with lim.
func testSpace(t *testing.T, host string, lim limits) space {
	t.Helper()
	images, err := image.Open(filepath.Join(host, imagesDir), lim.MaxDisk)
	require.NoError(t, err)
	return space{host: host, images: images, limits: lim}
}

// addImage adds an image to the store of host, as a pull leaves it, and
// returns its digest.
func addImage(t *testing.T, host, name string) digest.Digest {
	t.Helper()
	d := digest.FromString(name)
	dir := filepath.Join(host, imagesDir, "images", d.Algorithm().String()+"-"+d.Encoded())
	require.NoError(t, os.MkdirAll(dir, dirMode))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "rootfs.erofs"), make([]byte, mib), fileMode))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "image.json"), []byte(`{"env":[]}`), fileMode))
	return d
}

// ageImage sets the last use of the image d of host.
func ageImage(t *testing.T, host string, d digest.Digest, used time.Time) {
	t.Helper()
	path := filepath.Join(host, imagesDir, "images", d.Algorithm().String()+"-"+d.Encoded(), "image.json")
	require.NoError(t, os.Chtimes(path, used, used))
}

// addBox adds the named sandbox name of the namespace default to host, and
// returns its folder.
func addBox(t *testing.T, host, name string, d digest.Digest, size int64, used time.Time) string {
	t.Helper()
	dir := filepath.Join(host, namedDir, "default", name)
	writeBox(t, dir, d, size, used)
	return dir
}

// writeBox writes a sandbox of the image d, which was size bytes when it
// was measured, and which a step used last at used.
func writeBox(t *testing.T, dir string, d digest.Digest, size int64, used time.Time) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, dirMode))
	data, err := json.Marshal(record{Settings: testSettings(), Digest: d})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, settingsFile), data, fileMode))
	require.NoError(t, os.WriteFile(filepath.Join(dir, sizeFile), []byte(strconv.FormatInt(size, 10)), fileMode))
	require.NoError(t, os.WriteFile(filepath.Join(dir, usedFile), nil, fileMode))
	require.NoError(t, os.Chtimes(filepath.Join(dir, usedFile), used, used))
}

// holdLock holds the lock of the file at path until the test ends, as the
// owner of a sandbox in use does.
func holdLock(t *testing.T, path string) {
	t.Helper()
	lock := newLock(path)
	require.NoError(t, lock.Lock())
	t.Cleanup(func() { _ = lock.Close() })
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
