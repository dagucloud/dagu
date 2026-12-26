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
	idle := addBox(t, host, "idle", imgOld, 10*mib, time.Now())
	lim := testLimits
	lim.MaxDisk = imagetest.Sizes(t, store)[imgNew] + 1
	o := serveOwner(t, host, namedDir(t, host, "web"), lim, &fakeKind{})

	conn, err := askTestLease(o.cfg.Dir, imageSettings(imgNew), lim, io.Discard)
	require.NoError(t, err)
	require.NoError(t, conn.Close())
	assert.NoDirExists(t, idle)
	assert.Equal(t, []digest.Digest{imgNew}, imagetest.Digests(t, store))
}

// When the space in use stays over max_disk, the step that makes a sandbox
// fails, and its error names the limit and the sandboxes that only a person
// can delete.
func TestMakeFull(t *testing.T) {
	host := tempDir(t)
	img := imagetest.Add(t, storage.Host{Dir: host}.Images(), "a")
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
