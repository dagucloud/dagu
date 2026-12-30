// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package storage

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/agentcli"
	"github.com/dagucloud/dagu/v3/internal/sandbox"
	"github.com/dagucloud/dagu/v3/internal/sandbox/image/imagetest"
)

// The cache lists each image with its tags as people write them and the
// sandboxes that need it, a stopped named one and one of a run included,
// and each build of an agent CLI with the version that Dagu pins it at, or
// with its name alone. A tag names one image at a time.
func TestListCache(t *testing.T) {
	host := tempDir(t)
	store := Host{Dir: host}.Images()
	def := Namespace{Name: "default"}
	imgNode, imgRun, imgOld := imagetest.Add(t, store, "node"), imagetest.Add(t, store, "run"), imagetest.Add(t, store, "old")
	imagetest.Tag(t, store, "python:3.13", imgOld)
	imagetest.Tag(t, store, "python:3.13", imgRun)
	imagetest.Tag(t, store, "docker.io/library/node:26", imgNode)
	imagetest.Tag(t, store, "node:lts", imgNode)
	addBox(t, host, "dev", imgNode, mib, time.Now())
	writeBox(t, filepath.Join(host, runsDir, "run", "box"), "default", imgRun, mib, time.Now())
	pinned := agentcli.ReleaseOf("claude")
	claude := addProgram(t, host, pinned.Builds[0].SHA256, "claude")
	other := addBuild(t, host, "other", time.Now())

	items, err := ListCache(context.Background(), Host{Dir: host})
	require.NoError(t, err)
	for i := range items {
		assert.Positive(t, items[i].Size, items[i].ID)
		assert.False(t, items[i].LastUsed.IsZero(), items[i].ID)
		items[i].Size, items[i].LastUsed = 0, time.Time{}
	}
	assert.Equal(t, []CacheItem{
		{ID: imgOld.String(), Kind: CacheImage},
		{ID: imgNode.String(), Kind: CacheImage, Names: []string{"node:26", "node:lts"}, NeededBy: []CacheNeed{{Namespace: def, Name: "dev"}}},
		{ID: imgRun.String(), Kind: CacheImage, Names: []string{"python:3.13"}, NeededBy: []CacheNeed{{Namespace: def}}},
		{ID: "sha256:" + other, Kind: CacheCLI, Names: []string{"agent"}},
		{ID: "sha256:" + claude, Kind: CacheCLI, Names: []string{"claude " + pinned.Version}},
	}, items)
}

// A host that never ran a sandbox keeps nothing, and neither a list nor a
// deletion makes its folder.
func TestCacheWithoutFolder(t *testing.T) {
	host := Host{Dir: filepath.Join(tempDir(t), "sandboxes")}

	items, err := ListCache(context.Background(), host)
	require.NoError(t, err)
	assert.Empty(t, items)
	_, err = DeleteCache(context.Background(), host, digest.FromString("a").String())
	assert.ErrorIs(t, err, ErrNotFound)
	deleted, err := DeleteUnusedCache(context.Background(), host)
	require.NoError(t, err)
	assert.Empty(t, deleted)
	assert.NoDirExists(t, host.Dir)
}

// A person deletes an image that no sandbox needs, with its tags, and a
// build of an agent CLI that no step or shell uses, but no image that a
// stopped named sandbox or a sandbox of a run needs, nor a build in use.
// The error names the sandboxes.
func TestDeleteCache(t *testing.T) {
	host := tempDir(t)
	h := Host{Dir: host}
	store := h.Images()
	imgNamed, imgRun, imgFree := imagetest.Add(t, store, "named"), imagetest.Add(t, store, "run"), imagetest.Add(t, store, "free")
	imagetest.Tag(t, store, "node:26", imgFree)
	addBox(t, host, "dev", imgNamed, mib, time.Now())
	addBox(t, host, "web", imgNamed, mib, time.Now())
	writeBox(t, filepath.Join(host, runsDir, "run", "box"), "default", imgRun, mib, time.Now())
	held, free := addBuild(t, host, "held", time.Now()), addBuild(t, host, "free", time.Now())
	holdBuild(t, host, held, time.Now())

	_, err := DeleteCache(context.Background(), h, imgNamed.String())
	require.ErrorIs(t, err, ErrCacheInUse)
	assert.EqualError(t, err, "in use by the sandboxes dev of namespace default, web of namespace default")
	_, err = DeleteCache(context.Background(), h, imgRun.String())
	require.ErrorIs(t, err, ErrCacheInUse)
	assert.EqualError(t, err, "in use by a sandbox of a run or a sign-in")
	_, err = DeleteCache(context.Background(), h, "sha256:"+held)
	require.ErrorIs(t, err, ErrCacheInUse)
	assert.EqualError(t, err, "in use by a step or a shell")

	deleted, err := DeleteCache(context.Background(), h, imgFree.String())
	require.NoError(t, err)
	assert.Equal(t, []string{"node:26"}, deleted.Names)
	deleted, err = DeleteCache(context.Background(), h, "sha256:"+free)
	require.NoError(t, err)
	assert.Equal(t, CacheCLI, deleted.Kind)
	_, err = DeleteCache(context.Background(), h, imgFree.String())
	require.ErrorIs(t, err, ErrNotFound)
	assert.EqualError(t, err, "this host keeps no image or agent CLI with the ID "+imgFree.String())

	assert.ElementsMatch(t, []string{imgNamed.String(), imgRun.String(), "sha256:" + held}, cachedIDs(t, h))
}

// Deleting what nothing needs keeps each image that a sandbox needs and
// each build in use, and deletes the others.
func TestDeleteUnusedCache(t *testing.T) {
	host := tempDir(t)
	h := Host{Dir: host}
	store := h.Images()
	imgNamed, imgRun, imgFree := imagetest.Add(t, store, "named"), imagetest.Add(t, store, "run"), imagetest.Add(t, store, "free")
	addBox(t, host, "dev", imgNamed, mib, time.Now())
	writeBox(t, filepath.Join(host, runsDir, "run", "box"), "default", imgRun, mib, time.Now())
	held, free := addBuild(t, host, "held", time.Now()), addBuild(t, host, "free", time.Now())
	holdBuild(t, host, held, time.Now())

	deleted, err := DeleteUnusedCache(context.Background(), h)
	require.NoError(t, err)
	var ids []string
	for _, it := range deleted {
		ids = append(ids, it.ID)
	}
	assert.Equal(t, []string{imgFree.String(), "sha256:" + free}, ids)
	assert.ElementsMatch(t, []string{imgNamed.String(), imgRun.String(), "sha256:" + held}, cachedIDs(t, h))
}

// Deleting what nothing needs also removes, on a host that keeps nothing
// else, what a pull and a removal of a build that were killed left, but not
// the work of a download that runs.
func TestDeleteUnusedLeftovers(t *testing.T) {
	host := tempDir(t)
	h := Host{Dir: host}
	pull := imagetest.Leftover(t, h.Images())
	// The work of a removal and of a download of builds, as clicache names
	// it.
	clis := filepath.Join(host, clisDir)
	removal := filepath.Join(clis, digest.FromString("removed").Encoded()+".tmp-1")
	download := filepath.Join(clis, digest.FromString("downloads").Encoded())
	require.NoError(t, os.MkdirAll(removal, dirMode))
	require.NoError(t, os.MkdirAll(download+".tmp-1", dirMode))
	holdLock(t, download+".lock")

	deleted, err := DeleteUnusedCache(context.Background(), h)
	require.NoError(t, err)
	assert.Empty(t, deleted)
	assert.NoDirExists(t, pull)
	assert.NoDirExists(t, removal)
	assert.DirExists(t, download+".tmp-1")
}

// A deletion waits for disk.lock while an owner makes a sandbox from an
// image that no sandbox needed, and then keeps the image, which the record
// of the new sandbox names.
func TestDeleteCacheWaits(t *testing.T) {
	host := tempDir(t)
	h := Host{Dir: host}
	byID, unused := imagetest.Add(t, h.Images(), "by-id"), imagetest.Add(t, h.Images(), "unused")

	err := whileMaking(t, h, "dev", byID, func() error {
		_, err := DeleteCache(context.Background(), h, byID.String())
		return err
	})
	require.ErrorIs(t, err, ErrCacheInUse)
	var deleted []CacheItem
	err = whileMaking(t, h, "web", unused, func() (err error) {
		deleted, err = DeleteUnusedCache(context.Background(), h)
		return err
	})
	require.NoError(t, err)
	assert.Empty(t, deleted)
	assert.ElementsMatch(t, []string{byID.String(), unused.String()}, cachedIDs(t, h))
}

// whileMaking runs del while another process holds disk.lock of h and
// makes the named sandbox name from the image d, as an owner does, and
// returns the error of del, which waits for the lock.
func whileMaking(t *testing.T, h Host, name string, d digest.Digest, del func() error) error {
	t.Helper()
	lock := sandbox.NewLock(filepath.Join(h.Dir, diskLockFile))
	require.NoError(t, lock.Lock())
	done := make(chan error, 1)
	go func() { done <- del() }()
	select {
	case err := <-done:
		t.Fatalf("the deletion did not wait for disk.lock: %v", err)
	case <-time.After(4 * sandbox.LockPoll):
	}
	addBox(t, h.Dir, name, d, mib, time.Now())
	require.NoError(t, lock.Unlock())
	return receive(t, done)
}

// addProgram adds the build sum of the agent CLI program to host, as a
// download leaves it, and returns sum.
func addProgram(t *testing.T, host, sum, program string) string {
	t.Helper()
	dir := filepath.Join(host, clisDir, sum)
	require.NoError(t, os.MkdirAll(dir, dirMode))
	require.NoError(t, os.WriteFile(filepath.Join(dir, program), make([]byte, mib), fileMode))
	return sum
}

// cachedIDs returns the IDs of the items that host keeps.
func cachedIDs(t *testing.T, h Host) []string {
	t.Helper()
	items, err := ListCache(context.Background(), h)
	require.NoError(t, err)
	var ids []string
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	return ids
}
