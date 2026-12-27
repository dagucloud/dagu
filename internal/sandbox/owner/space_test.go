// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package owner

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox/image/imagetest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

// A step that makes a sandbox first brings the space in use below
// max_disk. The stored image of the step stays, although no sandbox needs
// it and a step used it the longest ago.
func TestMakeFits(t *testing.T) {
	host := tempDir(t)
	store := storage.Host{Dir: host}.Images()
	imgOld, imgNew := imagetest.Add(t, store, "old"), imagetest.Add(t, store, "new")
	imagetest.Age(t, store, imgOld, time.Now().Add(-time.Minute))
	imagetest.Age(t, store, imgNew, time.Now().Add(-30*time.Minute))
	lim := testLimits
	// Room for the image of the step and the folder of its sandbox.
	lim.MaxDisk = imagetest.Sizes(t, store)[imgNew] + mib
	o := serveOwner(t, host, namedDir(t, host, "web"), lim, &fakeKind{})

	conn, err := askTestLease(o.cfg.Dir, imageSettings(imgNew), lim, io.Discard)
	require.NoError(t, err)
	require.NoError(t, conn.Close())
	assert.Equal(t, []digest.Digest{imgNew}, imagetest.Digests(t, store))
}

// When the space in use stays over max_disk, the step that makes a sandbox
// fails, and its error names the limit and the sandboxes that a person can
// delete.
func TestMakeFull(t *testing.T) {
	host := tempDir(t)
	img := imagetest.Add(t, storage.Host{Dir: host}.Images(), "a")
	idle := addBox(t, host, "idle", img, 100*mib, time.Now())
	lim := testLimits
	lim.MaxDisk = 50 * mib
	o := serveOwner(t, host, namedDir(t, host, "web"), lim, &fakeKind{})

	_, err := askTestLease(o.cfg.Dir, imageSettings(img), lim, io.Discard)
	require.ErrorContains(t, err, "and sandbox.max_disk is 50MiB")
	require.ErrorContains(t, err, `The named sandboxes of this namespace that no step or shell uses are idle (100MiB). Delete one on the page Sandboxes of the UI, or with "dagu sandbox rm --namespace default idle"`)
	require.ErrorIs(t, o.box.Exists(), storage.ErrNotFound, "no sandbox was made")
	assert.DirExists(t, idle)
}

// An owner that starts deletes the named sandboxes unused for keep_unused,
// and none for space, since it makes no sandbox.
func TestCleanupAtStart(t *testing.T) {
	host := tempDir(t)
	img := imagetest.Add(t, storage.Host{Dir: host}.Images(), "a")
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
	img := imagetest.Add(t, storage.Host{Dir: host}.Images(), "a")
	o := serveTestOwner(t, host, "web", img)
	o.kind.(*fakeKind).scratch = 100 * mib
	size := func() (int64, error) {
		data, err := os.ReadFile(filepath.Join(o.cfg.Dir, "size"))
		if err != nil {
			return 0, err
		}
		return strconv.ParseInt(string(data), 10, 64)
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
	require.NoError(t, box.SetRecord(&storage.Record{Image: set.Image, Digest: d, Settings: &set, Namespace: ns}))
	require.NoError(t, box.SetSize(size))
	useAt(t, box, used)
}

// useAt makes at the time at which a step last used the sandbox in box.
func useAt(t *testing.T, box storage.Box, at time.Time) {
	t.Helper()
	require.NoError(t, box.MarkUsed())
	require.NoError(t, os.Chtimes(filepath.Join(box.Dir, "used"), at, at))
	require.WithinDuration(t, at, box.LastUse(), time.Second)
}
