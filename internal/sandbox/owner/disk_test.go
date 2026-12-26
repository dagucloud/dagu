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

// Dagu deletes a named sandbox that no step and no shell used for
// keep_unused, then an image that no sandbox needs and none used for
// cacheExpiry, and a build of an agent CLI that none used for that long. It
// keeps a sandbox that is in use, every image that a sandbox needs, also
// one of a run, and a build that a step or a shell holds.
func TestCleanupExpires(t *testing.T) {
	host := tempDir(t)
	old := time.Now().Add(-cacheExpiry - time.Hour)
	imgOld, imgCache, imgRun, imgNew := addImage(t, host, "old"), addImage(t, host, "cache"), addImage(t, host, "run"), addImage(t, host, "new")
	for _, d := range []digest.Digest{imgOld, imgRun} {
		ageImage(t, host, d, old)
	}
	// An image unused for less than cacheExpiry stays.
	ageImage(t, host, imgCache, time.Now().Add(-cacheExpiry+time.Hour))
	unused := addBox(t, host, "unused", imgOld, mib, time.Now().Add(-2*testLimits.KeepUnused))
	inUse := addBox(t, host, "busy", imgNew, mib, old)
	holdLock(t, filepath.Join(inUse, ownerLockFile))
	recent := addBox(t, host, "recent", imgNew, mib, time.Now())
	run := filepath.Join(host, runsDir, "run", "box")
	writeBox(t, run, "", imgRun, mib, old)
	addBuild(t, host, "old", old)
	buildHeld, buildNew := addBuild(t, host, "held", old), addBuild(t, host, "new", time.Now().Add(-testLimits.KeepUnused))
	holdBuild(t, host, buildHeld, old)

	s := testSpace(t, host, testLimits)
	require.NoError(t, withDiskLock(context.Background(), host, func() error { return s.cleanup(context.Background()) }))

	assert.NoDirExists(t, unused)
	for _, dir := range []string{inUse, recent, run} {
		assert.DirExists(t, dir)
	}
	assert.ElementsMatch(t, []digest.Digest{imgCache, imgRun, imgNew}, digests(t, s.images))
	assert.ElementsMatch(t, []string{buildHeld, buildNew}, builds(t, host))
}

// Without keep_unused, Dagu deletes no named sandbox, however long no step
// used it.
func TestCleanupKeepsSandboxes(t *testing.T) {
	host := tempDir(t)
	old := addBox(t, host, "old", addImage(t, host, "a"), mib, time.Now().Add(-10*cacheExpiry))
	lim := testLimits
	lim.KeepUnused = 0
	s := testSpace(t, host, lim)
	require.NoError(t, withDiskLock(context.Background(), host, func() error { return s.cleanup(context.Background()) }))
	assert.DirExists(t, old)
}

// Before Dagu makes a sandbox, it deletes images that no sandbox needs, in
// the order of their last use, until the space in use is below max_disk.
// It never deletes the image of the new sandbox, nor a sandbox.
func TestFit(t *testing.T) {
	host := tempDir(t)
	now := time.Now()
	imgA, imgB, imgC, imgNew := addImage(t, host, "a"), addImage(t, host, "b"), addImage(t, host, "c"), addImage(t, host, "new")
	ageImage(t, host, imgA, now.Add(-3*time.Minute))
	ageImage(t, host, imgB, now.Add(-2*time.Minute))
	ageImage(t, host, imgC, now.Add(-time.Minute))
	ageImage(t, host, imgNew, now.Add(-4*time.Minute))
	stopped := addBox(t, host, "stopped", imgC, 10*mib, now.Add(-time.Hour))
	s := testSpace(t, host, testLimits)
	images := imageSizes(t, s.images)
	u, err := s.usage("")
	require.NoError(t, err)
	require.Equal(t, images[imgA]+images[imgB]+images[imgC]+images[imgNew]+10*mib, u.total)

	// Without imgA, the space in use is below.
	s.limits.MaxDisk = images[imgB] + images[imgC] + images[imgNew] + 10*mib + 1
	require.NoError(t, s.fit(context.Background(), u, imgNew))
	assert.ElementsMatch(t, []digest.Digest{imgB, imgC, imgNew}, digests(t, s.images))
	assert.Equal(t, s.limits.MaxDisk-1, u.total)

	// The sandbox stays, and so does its image.
	s.limits.MaxDisk = 10 * mib
	require.Error(t, s.fit(context.Background(), u, imgNew))
	assert.ElementsMatch(t, []digest.Digest{imgC, imgNew}, digests(t, s.images))
	assert.DirExists(t, stopped)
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

// When the space in use stays over max_disk, the error names the limit,
// the sandboxes of the namespace that needs the space that no step or shell
// uses, the largest first, and how to delete one, and gives the space of
// those of other namespaces, also of a deleted namespace of the same name:
// its name would lead a person to the sandbox of the namespace created
// again under it. The command names a namespace of runs of a worker by its
// ID. The image of the new sandbox stays, and the error tells so when no
// sandbox needs it.
func TestFitFull(t *testing.T) {
	host := tempDir(t)
	img, imgNew := addImage(t, host, "a"), addImage(t, host, "new")
	created := Namespace{ID: "7f3c2e10-9a4b-4c5d-8e6f-1a2b3c4d5e6f", Name: "payments"}
	deleted := Namespace{ID: "0b6d1a3e-5c1f-4e7a-9d0b-2f8c1e6a7b3d", Name: "payments"}
	small := addNamedBox(t, host, created, "small", img, 10*mib)
	large := addNamedBox(t, host, created, "large", img, 100*mib)
	busy := addNamedBox(t, host, created, "busy", img, 200*mib)
	serveState(t, busy, status{State: StateRunning, Shells: 1})
	other := addNamedBox(t, host, deleted, "shell", img, 60*mib)
	lim := testLimits
	lim.MaxDisk = 50 * mib
	s := testSpace(t, host, lim)
	s.ns, s.namespaces = created, true
	u, err := s.usage("")
	require.NoError(t, err)

	err = s.fit(context.Background(), u, imgNew)
	require.ErrorContains(t, err, "and sandbox.max_disk is 50MiB: Dagu deleted each image that neither a sandbox nor the new sandbox needs and each build of an agent CLI that no step or shell uses, and never deletes a sandbox for space. "+
		"The named sandboxes of this namespace that no step or shell uses are large (100MiB), small (10MiB). "+
		`Delete one on the page Sandboxes of the UI, or with "dagu sandbox rm --namespace payments large". `+
		"Named sandboxes of other namespaces take 60MiB")
	assert.ElementsMatch(t, []digest.Digest{img, imgNew}, digests(t, s.images))

	s.ns = Namespace{ID: deleted.ID, Name: deleted.Name, Remote: true}
	err = s.fit(context.Background(), u, imgNew)
	require.ErrorContains(t, err, `or with "dagu sandbox rm --namespace 0b6d1a3e-5c1f-4e7a-9d0b-2f8c1e6a7b3d shell"`)

	s.ns, s.namespaces = Namespace{Name: "default"}, false
	err = s.fit(context.Background(), u, img)
	require.ErrorContains(t, err, "and sandbox.max_disk is 50MiB: Dagu deleted each image that no sandbox needs and each build of an agent CLI that no step or shell uses, and never deletes a sandbox for space. "+
		"Named sandboxes of other namespaces take 370MiB")
	assert.NotContains(t, err.Error(), "dagu sandbox rm")
	for _, dir := range []string{small, large, busy, other} {
		assert.DirExists(t, dir)
	}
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
	lim := testLimits
	// Room for the image of the step and the folder of its sandbox.
	lim.MaxDisk = imageSizes(t, testSpace(t, host, lim).images)[imgNew] + mib
	o := serveOwner(t, host, filepath.Join(host, namedDir, "default", "web"), lim, &fakeKind{})

	conn, err := askTestLease(o.cfg.Dir, imageSettings(imgNew), lim, io.Discard)
	require.NoError(t, err)
	require.NoError(t, conn.Close())
	assert.Equal(t, []digest.Digest{imgNew}, digests(t, testSpace(t, host, lim).images))
}

// When the space in use stays over max_disk, the step that makes a sandbox
// fails, and its error names the limit and the sandboxes that a person can
// delete.
func TestMakeFull(t *testing.T) {
	host := tempDir(t)
	img := addImage(t, host, "a")
	idle := addBox(t, host, "idle", img, 100*mib, time.Now())
	lim := testLimits
	lim.MaxDisk = 50 * mib
	o := serveOwner(t, host, filepath.Join(host, namedDir, "default", "web"), lim, &fakeKind{})

	_, err := askTestLease(o.cfg.Dir, imageSettings(img), lim, io.Discard)
	require.ErrorContains(t, err, "and sandbox.max_disk is 50MiB")
	require.ErrorContains(t, err, `The named sandboxes of this namespace that no step or shell uses are idle (100MiB). Delete one on the page Sandboxes of the UI, or with "dagu sandbox rm idle"`)
	assert.NoFileExists(t, filepath.Join(o.cfg.Dir, settingsFile), "no sandbox was made")
	assert.DirExists(t, idle)
}

// Before Dagu downloads a build of an agent CLI, it brings the space in
// use below max_disk, builds counted. The address of the build is not
// HTTPS here, so its download fails once the space is made.
func TestFetchCLI(t *testing.T) {
	host := tempDir(t)
	addBuild(t, host, "old", time.Now().Add(-time.Minute))
	img := addImage(t, host, "a")
	lim := testLimits
	lim.MaxDisk = imageSizes(t, testSpace(t, host, testLimits).images)[img] + 1
	h := Host{Dir: host, Configured: configured(lim)}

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
	lim := testLimits
	lim.MaxDisk = mib
	h := Host{Dir: host, Configured: configured(lim)}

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
func testSpace(t *testing.T, host string, lim Limits) space {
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

// addNamedBox adds the named sandbox name of ns to host, and returns its
// folder.
func addNamedBox(t *testing.T, host string, ns Namespace, name string, d digest.Digest, size int64) string {
	t.Helper()
	dir, err := namedPath(Host{Dir: host}, ns, name)
	require.NoError(t, err)
	writeBox(t, dir, ns.Name, d, size, time.Now())
	return dir
}

// serveState makes the sandbox in dir one whose owner lives, as its lock
// tells, with the state s, until the test ends.
func serveState(t *testing.T, dir string, s status) {
	t.Helper()
	data, err := json.Marshal(s)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, stateFile), data, fileMode))
	holdLock(t, filepath.Join(dir, ownerLockFile))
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
