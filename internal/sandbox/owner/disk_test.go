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

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/sandbox/clicache"
	"github.com/dagucloud/dagu/v2/internal/sandbox/image"
)

const mib = 1 << 20

// Dagu deletes a named sandbox that no step used for keep_unused, then an
// image that no sandbox needs and none used for that long, and a build of
// an agent CLI that none used for that long. It keeps a sandbox in which a
// person opened a shell, one that is in use, every image that a sandbox
// needs, also one of a run, and a build that a step or a shell holds.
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
	writeBox(t, run, "", imgRun, mib, old)
	addBuild(t, host, "old", old)
	buildHeld, buildNew := addBuild(t, host, "held", old), addBuild(t, host, "new", time.Now())
	holdBuild(t, host, buildHeld, old)

	s := testSpace(t, host, testLimits)
	require.NoError(t, withDiskLock(context.Background(), host, func() error { return s.cleanup(context.Background()) }))

	assert.NoDirExists(t, unused)
	for _, dir := range []string{kept, inUse, recent, run} {
		assert.DirExists(t, dir)
	}
	assert.ElementsMatch(t, []digest.Digest{imgKept, imgRun, imgNew}, digests(t, s.images))
	assert.ElementsMatch(t, []string{buildHeld, buildNew}, builds(t, host))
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

// Images that no sandbox needs and builds of agent CLIs go together, in the
// order of their last use, and a build that a step or a shell holds stays.
func TestFitBuilds(t *testing.T) {
	host := tempDir(t)
	now := time.Now()
	held := addBuild(t, host, "held", now.Add(-5*time.Minute))
	holdBuild(t, host, held, now.Add(-5*time.Minute))
	buildA := addBuild(t, host, "a", now.Add(-4*time.Minute))
	imgA := addImage(t, host, "a")
	ageImage(t, host, imgA, now.Add(-3*time.Minute))
	buildB := addBuild(t, host, "b", now.Add(-2*time.Minute))
	imgB := addImage(t, host, "b")
	ageImage(t, host, imgB, now.Add(-time.Minute))
	s := testSpace(t, host, testLimits)
	u, err := s.usage("")
	require.NoError(t, err)
	sizes := map[string]int64{}
	for _, b := range u.builds {
		sizes[b.SHA256] = b.Size
	}
	images := imageSizes(t, s.images)
	total := sizes[held] + sizes[buildA] + images[imgA] + sizes[buildB] + images[imgB]
	require.Equal(t, total, u.total)

	// Without the build and the image used the longest ago but for the held
	// build, the space in use is below.
	s.limits.MaxDisk = total - sizes[buildA] - images[imgA] + 1
	require.NoError(t, s.fit(context.Background(), u, ""))

	assert.Equal(t, []digest.Digest{imgB}, digests(t, s.images))
	assert.ElementsMatch(t, []string{held, buildB}, builds(t, host))
	assert.Equal(t, s.limits.MaxDisk-1, u.total)
}

// When the space in use stays over max_disk, the error names the limit and
// the sandboxes that only a person can delete of the namespace that needs
// the space, and gives the space of those of other namespaces, also of a
// deleted namespace of the same name: its name would lead a person to the
// sandbox of the namespace created again under it. The image of the new
// sandbox stays, and the error tells so when no sandbox needs it.
func TestFitFull(t *testing.T) {
	host := tempDir(t)
	img, imgNew := addImage(t, host, "a"), addImage(t, host, "new")
	created := Namespace{ID: "7f3c2e10-9a4b-4c5d-8e6f-1a2b3c4d5e6f", Name: "payments"}
	deleted := Namespace{ID: "0b6d1a3e-5c1f-4e7a-9d0b-2f8c1e6a7b3d", Name: "payments"}
	ownKept := addKeptBox(t, host, created, "shell", img, 100*mib)
	otherKept := addKeptBox(t, host, deleted, "shell", img, 60*mib)
	lim := testLimits
	lim.MaxDisk = 50 * mib
	s := testSpace(t, host, lim)
	s.ns = created
	u, err := s.usage("")
	require.NoError(t, err)

	err = s.fit(context.Background(), u, imgNew)
	require.ErrorContains(t, err, "and sandbox.max_disk is 50.0 MiB: Dagu deleted each image that neither a sandbox nor the new sandbox needs, each build of an agent CLI that no step or shell uses, and each stopped named sandbox in which no person opened a shell. "+
		"Only a person can delete the named sandboxes of this namespace in which a person opened a shell: shell (100.0 MiB). "+
		"Named sandboxes of other namespaces in which a person opened a shell, which only a person can delete, take 60.0 MiB")
	assert.ElementsMatch(t, []digest.Digest{img, imgNew}, digests(t, s.images))

	s.ns = Namespace{Name: "default"}
	err = s.fit(context.Background(), u, img)
	require.ErrorContains(t, err, "and sandbox.max_disk is 50.0 MiB: Dagu deleted each image that no sandbox needs, each build of an agent CLI that no step or shell uses, and each stopped named sandbox in which no person opened a shell. "+
		"Named sandboxes of other namespaces in which a person opened a shell, which only a person can delete, take 160.0 MiB")
	assert.NotContains(t, err.Error(), "shell (")
	assert.DirExists(t, ownKept)
	assert.DirExists(t, otherKept)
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
	lim := testLimits
	lim.MaxDisk = 50 * mib
	o := serveOwner(t, host, filepath.Join(host, namedDir, "default", "web"), lim, &fakeKind{})

	_, err := askTestLease(o.cfg.Dir, imageSettings(img), lim, io.Discard)
	require.ErrorContains(t, err, "and sandbox.max_disk is 50.0 MiB")
	require.ErrorContains(t, err, "Only a person can delete the named sandboxes of this namespace in which a person opened a shell: shell (100.0 MiB)")
	assert.NoFileExists(t, filepath.Join(o.cfg.Dir, settingsFile), "no sandbox was made")
}

// Before Dagu downloads a build of an agent CLI, it brings the space in
// use below max_disk, builds counted. The address of the build is not
// HTTPS here, so its download fails once the space is made.
func TestFetchCLI(t *testing.T) {
	host := tempDir(t)
	addBuild(t, host, "old", time.Now().Add(-time.Minute))
	img := addImage(t, host, "a")
	h := Host{Dir: host, MaxRunning: 1, MaxMemory: 1 << 30, KeepUnused: time.Hour}
	h.MaxDisk = imageSizes(t, testSpace(t, host, testLimits).images)[img] + 1

	b := agentcli.Build{URL: "http://localhost/agent", SHA256: digest.FromString("new").Encoded()}
	_, err := FetchCLI(context.Background(), h, Namespace{Name: "default"}, "agent", "1.0", b, io.Discard)
	require.ErrorContains(t, err, "is not an HTTPS address")
	assert.Empty(t, builds(t, host))
	assert.Equal(t, []digest.Digest{img}, digests(t, testSpace(t, host, testLimits).images))
}

// A build that a step may not need takes no space from anything else on the
// host, also not from what Dagu deletes for one that the step needs.
func TestPrefetchCLI(t *testing.T) {
	host := tempDir(t)
	old := addBuild(t, host, "old", time.Now().Add(-time.Minute))
	img, unused := addImage(t, host, "a"), addImage(t, host, "unused")
	stopped := addBox(t, host, "stopped", img, mib, time.Now())
	h := Host{Dir: host, MaxRunning: 1, MaxMemory: 1 << 30, MaxDisk: mib, KeepUnused: time.Hour}

	b := agentcli.Build{URL: "http://localhost/agent", SHA256: digest.FromString("new").Encoded()}
	require.ErrorIs(t, PrefetchCLI(context.Background(), h, "agent", "1.0", b, io.Discard), errNoRoom)
	assert.Equal(t, []string{old}, builds(t, host))
	assert.ElementsMatch(t, []digest.Digest{img, unused}, digests(t, testSpace(t, host, testLimits).images))
	assert.DirExists(t, stopped)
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
	size := func() (int64, error) { return readSize(filepath.Join(o.cfg.Dir, sizeFile)) }

	conn, err := askTestLease(o.cfg.Dir, testSettings(), testLimits, io.Discard)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		n, err := size()
		return err == nil && n >= 100*mib
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, (&Sandbox{lease: conn}).Close())
	require.NoError(t, StopAndWait(t.Context(), Host{Dir: host}, Namespace{Name: "default"}, "web"))
	n, err := size()
	require.NoError(t, err)
	assert.Less(t, n, int64(100*mib))
}

// imageSettings returns the settings of a sandbox of the stored image d,
// which needs no pull.
func imageSettings(d digest.Digest) settings {
	set := testSettings()
	set.Image = "test@" + d.String()
	return set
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
	writeBox(t, dir, "default", d, size, used)
	return dir
}

// addKeptBox adds the named sandbox name of ns to host, in which a person
// opened a shell, and returns its folder.
func addKeptBox(t *testing.T, host string, ns Namespace, name string, d digest.Digest, size int64) string {
	t.Helper()
	dir, err := namedPath(Host{Dir: host}, ns, name)
	require.NoError(t, err)
	writeBox(t, dir, ns.Name, d, size, time.Now())
	require.NoError(t, os.WriteFile(filepath.Join(dir, keptFile), nil, fileMode))
	return dir
}

// writeBox writes a sandbox of the namespace called ns, empty for a sandbox
// of a run, and of the image d, which was size bytes when it was measured,
// and which a step used last at used.
func writeBox(t *testing.T, dir, ns string, d digest.Digest, size int64, used time.Time) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, dirMode))
	set := testSettings()
	data, err := json.Marshal(record{Image: set.Image, Digest: d, Settings: &set, Namespace: ns})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, settingsFile), data, fileMode))
	require.NoError(t, os.WriteFile(filepath.Join(dir, sizeFile), []byte(strconv.FormatInt(size, 10)), fileMode))
	require.NoError(t, os.WriteFile(filepath.Join(dir, usedFile), nil, fileMode))
	require.NoError(t, os.Chtimes(filepath.Join(dir, usedFile), used, used))
}

// addBuild adds a build of an agent CLI to host, as a download leaves it,
// which a step used last at used, and returns its digest.
func addBuild(t *testing.T, host, name string, used time.Time) string {
	t.Helper()
	sum := digest.FromString(name).Encoded()
	dir := filepath.Join(host, clisDir, sum)
	require.NoError(t, os.MkdirAll(dir, dirMode))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "agent"), make([]byte, mib), fileMode))
	require.NoError(t, os.Chtimes(dir, used, used))
	return sum
}

// holdBuild holds the build sum of host until the test ends, as a step that
// took it at used and still runs does.
func holdBuild(t *testing.T, host, sum string, used time.Time) {
	t.Helper()
	held, err := clicache.Find(filepath.Join(host, clisDir), "agent", agentcli.Build{SHA256: sum})
	require.NoError(t, err)
	require.NotNil(t, held)
	t.Cleanup(func() { _ = held.Release() })
	require.NoError(t, os.Chtimes(filepath.Join(host, clisDir, sum), used, used))
}

// builds returns the digests of the builds of agent CLIs of host.
func builds(t *testing.T, host string) []string {
	t.Helper()
	stored, err := clicache.List(filepath.Join(host, clisDir))
	require.NoError(t, err)
	var sums []string
	for _, b := range stored {
		sums = append(sums, b.SHA256)
	}
	return sums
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
