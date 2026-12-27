// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package storage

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
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/clicache"
	"github.com/dagucloud/dagu/v2/internal/sandbox/image"
	"github.com/dagucloud/dagu/v2/internal/sandbox/image/imagetest"
)

// Dagu deletes a named sandbox that no step and no shell used for
// keep_unused, then an image that no sandbox needs and none used for
// cacheExpiry, and a build of an agent CLI that none used for that long. It
// keeps a sandbox that is in use, every image that a sandbox needs, also
// one of a run, and a build that a step or a shell holds.
func TestCleanupExpires(t *testing.T) {
	host := tempDir(t)
	store := Host{Dir: host}.Images()
	old := time.Now().Add(-cacheExpiry - time.Hour)
	imgOld, imgCache, imgRun, imgNew := imagetest.Add(t, store, "old"), imagetest.Add(t, store, "cache"), imagetest.Add(t, store, "run"), imagetest.Add(t, store, "new")
	for _, d := range []digest.Digest{imgOld, imgRun} {
		imagetest.Age(t, store, d, old)
	}
	// An image unused for less than cacheExpiry stays.
	imagetest.Age(t, store, imgCache, time.Now().Add(-cacheExpiry+time.Hour))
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
	require.NoError(t, WithDiskLock(context.Background(), host, func() error { return s.Cleanup(context.Background()) }))

	assert.NoDirExists(t, unused)
	for _, dir := range []string{inUse, recent, run} {
		assert.DirExists(t, dir)
	}
	assert.ElementsMatch(t, []digest.Digest{imgCache, imgRun, imgNew}, imagetest.Digests(t, store))
	assert.ElementsMatch(t, []string{buildHeld, buildNew}, builds(t, host))
}

// Without keep_unused, Dagu deletes no named sandbox, however long no step
// used it.
func TestCleanupKeepsSandboxes(t *testing.T) {
	host := tempDir(t)
	store := Host{Dir: host}.Images()
	old := addBox(t, host, "old", imagetest.Add(t, store, "a"), mib, time.Now().Add(-10*cacheExpiry))
	lim := testLimits
	lim.KeepUnused = 0
	s := testSpace(t, host, lim)
	require.NoError(t, WithDiskLock(context.Background(), host, func() error { return s.Cleanup(context.Background()) }))
	assert.DirExists(t, old)
}

// Before Dagu makes a sandbox, it deletes images that no sandbox needs, in
// the order of their last use, until the space in use is below max_disk.
// It never deletes the image of the new sandbox, nor a sandbox.
func TestFit(t *testing.T) {
	host := tempDir(t)
	store := Host{Dir: host}.Images()
	now := time.Now()
	imgA, imgB, imgC, imgNew := imagetest.Add(t, store, "a"), imagetest.Add(t, store, "b"), imagetest.Add(t, store, "c"), imagetest.Add(t, store, "new")
	imagetest.Age(t, store, imgA, now.Add(-3*time.Minute))
	imagetest.Age(t, store, imgB, now.Add(-2*time.Minute))
	imagetest.Age(t, store, imgC, now.Add(-time.Minute))
	imagetest.Age(t, store, imgNew, now.Add(-4*time.Minute))
	stopped := addBox(t, host, "stopped", imgC, 10*mib, now.Add(-time.Hour))
	s := testSpace(t, host, testLimits)
	images := imagetest.Sizes(t, store)
	u, err := s.Usage(Box{})
	require.NoError(t, err)
	require.Equal(t, images[imgA]+images[imgB]+images[imgC]+images[imgNew]+10*mib, u.total)

	// Without imgA, the space in use is below.
	s.Limits.MaxDisk = images[imgB] + images[imgC] + images[imgNew] + 10*mib + 1
	require.NoError(t, s.Fit(context.Background(), u, imgNew))
	assert.ElementsMatch(t, []digest.Digest{imgB, imgC, imgNew}, imagetest.Digests(t, store))
	assert.Equal(t, s.Limits.MaxDisk-1, u.total)

	// The sandbox stays, and so does its image.
	s.Limits.MaxDisk = 10 * mib
	require.Error(t, s.Fit(context.Background(), u, imgNew))
	assert.ElementsMatch(t, []digest.Digest{imgC, imgNew}, imagetest.Digests(t, store))
	assert.DirExists(t, stopped)
}

// Images that no sandbox needs and builds of agent CLIs go together, in the
// order of their last use, and a build that a step or a shell holds stays.
func TestFitBuilds(t *testing.T) {
	host := tempDir(t)
	store := Host{Dir: host}.Images()
	now := time.Now()
	held := addBuild(t, host, "held", now.Add(-5*time.Minute))
	holdBuild(t, host, held, now.Add(-5*time.Minute))
	buildA := addBuild(t, host, "a", now.Add(-4*time.Minute))
	imgA := imagetest.Add(t, store, "a")
	imagetest.Age(t, store, imgA, now.Add(-3*time.Minute))
	buildB := addBuild(t, host, "b", now.Add(-2*time.Minute))
	imgB := imagetest.Add(t, store, "b")
	imagetest.Age(t, store, imgB, now.Add(-time.Minute))
	s := testSpace(t, host, testLimits)
	u, err := s.Usage(Box{})
	require.NoError(t, err)
	sizes := map[string]int64{}
	for _, b := range u.builds {
		sizes[b.SHA256] = b.Size
	}
	images := imagetest.Sizes(t, store)
	total := sizes[held] + sizes[buildA] + images[imgA] + sizes[buildB] + images[imgB]
	require.Equal(t, total, u.total)

	// Without the build and the image used the longest ago but for the held
	// build, the space in use is below.
	s.Limits.MaxDisk = total - sizes[buildA] - images[imgA] + 1
	require.NoError(t, s.Fit(context.Background(), u, ""))

	assert.Equal(t, []digest.Digest{imgB}, imagetest.Digests(t, store))
	assert.ElementsMatch(t, []string{held, buildB}, builds(t, host))
	assert.Equal(t, s.Limits.MaxDisk-1, u.total)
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
	store := Host{Dir: host}.Images()
	img, imgNew := imagetest.Add(t, store, "a"), imagetest.Add(t, store, "new")
	created := Namespace{ID: "7f3c2e10-9a4b-4c5d-8e6f-1a2b3c4d5e6f", Name: "payments"}
	deleted := Namespace{ID: "0b6d1a3e-5c1f-4e7a-9d0b-2f8c1e6a7b3d", Name: "payments"}
	small := addNamedBox(t, host, created, "small", img, 10*mib)
	large := addNamedBox(t, host, created, "large", img, 100*mib)
	busy := addNamedBox(t, host, created, "busy", img, 200*mib)
	serveState(t, busy, Status{State: StateRunning, Shells: 1})
	other := addNamedBox(t, host, deleted, "shell", img, 60*mib)
	lim := testLimits
	lim.MaxDisk = 50 * mib
	s := testSpace(t, host, lim)
	s.Namespace, s.Namespaces = created, true
	u, err := s.Usage(Box{})
	require.NoError(t, err)

	err = s.Fit(context.Background(), u, imgNew)
	require.ErrorContains(t, err, "and sandbox.max_disk is 50MiB: Dagu deleted each image that neither a sandbox nor the new sandbox needs and each build of an agent CLI that no step or shell uses, and never deletes a sandbox for space. "+
		"The named sandboxes of this namespace that no step or shell uses are large (100MiB), small (10MiB). "+
		`Delete one on the page Sandboxes of the UI, or with "dagu sandbox rm --namespace payments large". `+
		"Named sandboxes of other namespaces take 60MiB")
	assert.ElementsMatch(t, []digest.Digest{img, imgNew}, imagetest.Digests(t, store))

	s.Namespace = Namespace{ID: deleted.ID, Name: deleted.Name, Remote: true}
	err = s.Fit(context.Background(), u, imgNew)
	require.ErrorContains(t, err, `or with "dagu sandbox rm --namespace 0b6d1a3e-5c1f-4e7a-9d0b-2f8c1e6a7b3d shell"`)

	s.Namespace, s.Namespaces = Namespace{Name: "default"}, false
	err = s.Fit(context.Background(), u, img)
	require.ErrorContains(t, err, "and sandbox.max_disk is 50MiB: Dagu deleted each image that no sandbox needs and each build of an agent CLI that no step or shell uses, and never deletes a sandbox for space. "+
		"Named sandboxes of other namespaces take 370MiB")
	assert.NotContains(t, err.Error(), "dagu sandbox rm")
	for _, dir := range []string{small, large, busy, other} {
		assert.DirExists(t, dir)
	}
	assert.Equal(t, []digest.Digest{img}, imagetest.Digests(t, store))
}

// Before Dagu downloads a build of an agent CLI, it brings the space in
// use below max_disk, builds counted. The address of the build is not
// HTTPS here, so its download fails once the space is made.
func TestFetchCLI(t *testing.T) {
	host := tempDir(t)
	store := Host{Dir: host}.Images()
	addBuild(t, host, "old", time.Now().Add(-time.Minute))
	img := imagetest.Add(t, store, "a")
	lim := testLimits
	lim.MaxDisk = imagetest.Sizes(t, store)[img] + 1
	h := Host{Dir: host, Configured: configured(lim)}

	b := agentcli.Build{URL: "http://localhost/agent", SHA256: digest.FromString("new").Encoded()}
	_, err := FetchCLI(context.Background(), h, Namespace{Name: "default"}, "agent", "1.0", b, io.Discard)
	require.ErrorContains(t, err, "is not an HTTPS address")
	assert.Empty(t, builds(t, host))
	assert.Equal(t, []digest.Digest{img}, imagetest.Digests(t, store))
}

// A build that a step may not need takes no space from anything else on the
// host, also not from what Dagu deletes for one that the step needs.
func TestPrefetchCLI(t *testing.T) {
	host := tempDir(t)
	store := Host{Dir: host}.Images()
	old := addBuild(t, host, "old", time.Now().Add(-time.Minute))
	img, unused := imagetest.Add(t, store, "a"), imagetest.Add(t, store, "unused")
	stopped := addBox(t, host, "stopped", img, mib, time.Now())
	lim := testLimits
	lim.MaxDisk = mib
	h := Host{Dir: host, Configured: configured(lim)}

	b := agentcli.Build{URL: "http://localhost/agent", SHA256: digest.FromString("new").Encoded()}
	require.ErrorIs(t, PrefetchCLI(context.Background(), h, "agent", "1.0", b, io.Discard), errNoRoom)
	assert.Equal(t, []string{old}, builds(t, host))
	assert.ElementsMatch(t, []digest.Digest{img, unused}, imagetest.Digests(t, store))
	assert.DirExists(t, stopped)
}

// testSpace returns the space of host with lim.
func testSpace(t *testing.T, host string, lim Limits) Space {
	t.Helper()
	images, err := image.Open(filepath.Join(host, imagesDir), lim.MaxDisk)
	require.NoError(t, err)
	return Space{Host: host, Images: images, Limits: lim}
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
	box, err := Host{Dir: host}.Named(ns, name)
	require.NoError(t, err)
	writeBox(t, box.Dir, ns.Name, d, size, time.Now())
	return box.Dir
}

// serveState makes the sandbox in dir one whose owner lives, as its lock
// tells, with the state s, until the test ends.
func serveState(t *testing.T, dir string, s Status) {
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
	data, err := json.Marshal(Record{Image: set.Image, Digest: d, Settings: &set, Namespace: ns})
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
	lock := sandbox.NewLock(path)
	require.NoError(t, lock.Lock())
	t.Cleanup(func() { _ = lock.Close() })
}
