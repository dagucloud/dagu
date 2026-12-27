// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package owner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox/client"
	"github.com/dagucloud/dagu/v2/internal/sandbox/image/imagetest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/ownerwire"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

// While a new sandbox gets its image, each step that asks for the sandbox
// hears of the pull, and a person who stops the sandbox hears that steps
// wait for it.
func TestPullShared(t *testing.T) {
	host := tempDir(t)
	o := serveOwner(t, host, namedDir(t, host, "web"), testLimits, &fakeKind{})
	ref, release := serveImage(t, "x")
	set := testSettings()
	set.Image = ref

	logs := make([]syncBuffer, 2)
	leased := make(chan net.Conn, len(logs))
	for i := range logs {
		go func() {
			conn, err := askTestLease(o.cfg.Dir, set, testLimits, &logs[i])
			assert.NoError(t, err)
			leased <- conn
		}()
		require.Eventually(t, func() bool {
			return bytes.Contains(logs[i].Bytes(), []byte("Dagu pulls "+ref))
		}, 5*time.Second, 10*time.Millisecond)
	}
	err := StopAndWait(t.Context(), storage.Host{Dir: host}, storage.Namespace{Name: "default"}, "web")
	require.ErrorIs(t, err, client.ErrInUse)
	require.ErrorContains(t, err, "2 steps wait for it")

	release()
	for range logs {
		require.NoError(t, receive(t, leased).Close())
	}
}

// A step hears that Dagu makes a sandbox for it, and from which image, while
// the pull still runs. A step that uses the sandbox later does not.
func TestMakingTold(t *testing.T) {
	host := tempDir(t)
	o := serveOwner(t, host, namedDir(t, host, "web"), testLimits, &fakeKind{})
	ref, release := serveImage(t, "x")
	set := testSettings()
	set.Image = ref

	making, leased := make(chan string, 2), make(chan net.Conn, 1)
	lease := func() {
		conn, err := storage.Box{Dir: o.cfg.Dir}.Dial()
		if !assert.NoError(t, err) {
			return
		}
		ask := ownerwire.Request{Lease: &ownerwire.LeaseRequest{Build: "test", Settings: set, Configured: configured(testLimits), Defaults: testDefaults}}
		lease, err := leaseOf(t.Context(), conn, ask, io.Discard, func(image string) { making <- image })
		assert.NoError(t, err)
		leased <- lease
	}
	go lease()
	assert.Equal(t, ref, receive(t, making))
	assert.Empty(t, leased)
	release()
	require.NoError(t, receive(t, leased).Close())

	go lease()
	require.NoError(t, receive(t, leased).Close())
	assert.Empty(t, making)
}

// A run that ends during the pull of its sandbox, as one that a person
// stops, ends the pull, which leaves nothing of the image.
func TestPullEndsWithOwner(t *testing.T) {
	host := tempDir(t)
	o := serveOwner(t, host, namedDir(t, host, "web"), testLimits, &fakeKind{})
	ref, _ := serveImage(t, "x")
	set := testSettings()
	set.Image = ref
	var log syncBuffer
	ended := make(chan error, 1)
	go func() {
		_, err := askTestLease(o.cfg.Dir, set, testLimits, &log)
		ended <- err
	}()
	require.Eventually(t, func() bool { return bytes.Contains(log.Bytes(), []byte("Dagu pulls ")) }, 5*time.Second, 10*time.Millisecond)

	require.True(t, o.do(o.terminate))
	require.Error(t, receive(t, ended))
	// The owner ends once the pull ended.
	receive(t, o.ended)
	entries, err := os.ReadDir(filepath.Join(o.cfg.Images, "tmp"))
	require.NoError(t, err)
	assert.Empty(t, entries)
}

// Two sandboxes that need different new images download them one at a
// time. The step of the second hears at once that it waits, and gets its
// sandbox once the first image is in place.
func TestPullOneAtATime(t *testing.T) {
	host := tempDir(t)
	lim := testLimits
	lim.MaxMemory = 2 << 30
	// Mark both folders as recently used before starting either owner: the
	// cleanup at the first owner's start deletes a folder without a use.
	webDir := markBoxUsed(t, host, "web")
	apiDir := markBoxUsed(t, host, "api")
	first := serveOwner(t, host, webDir, lim, &fakeKind{})
	second := serveOwner(t, host, apiDir, lim, &fakeKind{})
	refA, releaseA := serveImage(t, "a")
	refB, releaseB := serveImage(t, "b")
	releaseB()

	var logA, logB syncBuffer
	leasedA := startLease(first, refA, lim, &logA)
	awaitLog(t, &logA, "Dagu pulls "+refA)
	leasedB := startLease(second, refB, lim, &logB)
	awaitLog(t, &logB, turnWait)
	assert.NotContains(t, string(logB.Bytes()), "Dagu pulls "+refB)

	releaseA()
	closeLeases(t, leasedA, leasedB)
	assert.Contains(t, string(logB.Bytes()), "Dagu pulls "+refB)
}

// The turn to download lasts until the sandbox that needs the image is
// made, so that the space check of the next download, which deletes images
// that no sandbox needs, keeps that image: with a tight max_disk, an unused
// image goes instead, although a step used it after the first download,
// and each image downloads once. The loop of the first owner is held once
// its pull began, as a slow disk holds the making of its sandbox.
func TestPullTurnUntilMade(t *testing.T) {
	host := tempDir(t)
	store := storage.Host{Dir: host}.Images()
	lim := testLimits
	lim.MaxMemory = 2 << 30
	unused := imagetest.Add(t, store, "unused")
	imagetest.Age(t, store, unused, time.Now().Add(time.Hour))
	// Mark both folders as recently used before starting either owner: the
	// cleanup at the first owner's start deletes a folder without a use.
	webDir := markBoxUsed(t, host, "web")
	apiDir := markBoxUsed(t, host, "api")
	first := serveOwner(t, host, webDir, lim, &fakeKind{})
	second := serveOwner(t, host, apiDir, lim, &fakeKind{})
	// The folders of the owners take what their size files say, and not
	// what the owners write in them meanwhile, so that the space in use
	// changes by the images alone.
	for _, o := range []*owner{first, second} {
		require.NoError(t, o.box.SetSize(0))
	}
	// The space in use leaves no room for an image beside the unused one,
	// which is larger than the two that download together.
	lim.MaxDisk = imagetest.Sizes(t, store)[unused] + 1
	refA, releaseA := serveImage(t, "a")
	refB, releaseB := serveImage(t, "b")
	releaseB()

	var logA, logB syncBuffer
	leasedA := startLease(first, refA, lim, &logA)
	awaitLog(t, &logA, "Dagu pulls "+refA)
	leasedB := startLease(second, refB, lim, &logB)
	awaitLog(t, &logB, turnWait)
	held, resume := make(chan struct{}), make(chan struct{})
	resumeA := sync.OnceFunc(func() { close(resume) })
	// Runs before the cleanup of the owner, which needs its loop.
	t.Cleanup(resumeA)
	go first.do(func() {
		close(held)
		<-resume
	})
	receive(t, held)
	releaseA()
	stored := func() int {
		entries, err := os.ReadDir(filepath.Join(store, "images"))
		assert.NoError(t, err)
		return len(entries)
	}
	require.Eventually(t, func() bool { return stored() == 2 }, 5*time.Second, 10*time.Millisecond)
	// A download that waits for its turn checks it every 100ms.
	assert.Never(t, func() bool { return bytes.Contains(logB.Bytes(), []byte("Dagu pulls "+refB)) },
		time.Second, 10*time.Millisecond, "the next download began before the sandbox was made")

	resumeA()
	closeLeases(t, leasedA, leasedB)
	assert.NotContains(t, imagetest.Digests(t, store), unused)
	assert.Equal(t, 2, stored())
	assert.Equal(t, 1, bytes.Count(logA.Bytes(), []byte("Dagu pulls "+refA)))
	assert.Equal(t, 1, bytes.Count(logB.Bytes(), []byte("Dagu pulls "+refB)))
}

// A step whose new image finds no room fails before the download, with the
// error of the space check as it is: whole, and not as a failed pull. While
// namespaces are on, the command that it names names the namespace.
func TestPullFull(t *testing.T) {
	host := tempDir(t)
	addBox(t, host, "shell", digest.FromString("gone"), 100*mib, time.Now())
	lim := testLimits
	lim.MaxDisk = 50 * mib
	o := serveOwner(t, host, namedDir(t, host, "web"), lim, &fakeKind{})
	ref, _ := serveImage(t, "x")
	set := testSettings()
	set.Image = ref

	ask := &ownerwire.LeaseRequest{Build: "test", Settings: set, Configured: configured(lim), Defaults: testDefaults, Namespaces: true}
	err := receive(t, askAsync(t.Context(), o, ask, io.Discard))
	require.Error(t, err)
	assert.True(t, strings.HasPrefix(err.Error(), "the images, builds of agent CLIs, and sandboxes of this host take"), err.Error())
	assert.Contains(t, err.Error(), `are shell (100MiB). Delete one on the page Sandboxes of the UI, or with "dagu sandbox rm --namespace default shell"`)
}

// turnWait is what a step hears whose download waits for its turn.
const turnWait = "Dagu downloads an image for another sandbox on this host, one image at a time. Dagu waits until that is done."

// markBoxUsed creates the folder of the named sandbox in the default namespace
// and records its use so that another owner's startup cleanup does not
// expire it before its own owner opens owner.lock.
func markBoxUsed(t *testing.T, host, name string) string {
	t.Helper()
	box := storage.Box{Dir: namedDir(t, host, name)}
	require.NoError(t, box.Make())
	require.NoError(t, box.MarkUsed())
	return box.Dir
}

// leased is how a request for a lease ended.
type leased struct {
	conn net.Conn
	err  error
}

// startLease asks the owner o for a lease of a sandbox of the image ref
// with lim in the background, and writes to log what its step hears.
func startLease(o *owner, ref string, lim storage.Limits, log io.Writer) <-chan leased {
	set := testSettings()
	set.Image = ref
	c := make(chan leased, 1)
	go func() {
		conn, err := askTestLease(o.cfg.Dir, set, lim, log)
		c <- leased{conn: conn, err: err}
	}()
	return c
}

// closeLeases waits until each lease is granted, and ends it.
func closeLeases(t *testing.T, leases ...<-chan leased) {
	t.Helper()
	for _, c := range leases {
		l := receive(t, c)
		require.NoError(t, l.err)
		require.NoError(t, l.conn.Close())
	}
}

// awaitLog waits until log has text.
func awaitLog(t *testing.T, log *syncBuffer, text string) {
	t.Helper()
	require.Eventually(t, func() bool { return bytes.Contains(log.Bytes(), []byte(text)) }, 5*time.Second, 10*time.Millisecond)
}

// serveImage serves an image with a file of content from a registry, and
// returns its reference. The registry holds back the end of the layer until
// release is called.
func serveImage(t *testing.T, content string) (ref string, release func()) {
	t.Helper()
	var files, layer bytes.Buffer
	w := tar.NewWriter(&files)
	require.NoError(t, w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "f", Mode: 0o644, Size: int64(len(content))}))
	_, err := io.WriteString(w, content)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	z := gzip.NewWriter(&layer)
	_, err = z.Write(files.Bytes())
	require.NoError(t, err)
	require.NoError(t, z.Close())

	blobs := map[string][]byte{}
	add := func(mediaType string, data []byte) ocispec.Descriptor {
		d := ocispec.Descriptor{MediaType: mediaType, Digest: digest.FromBytes(data), Size: int64(len(data))}
		blobs[d.Digest.String()] = data
		return d
	}
	encode := func(v any) []byte {
		data, err := json.Marshal(v)
		require.NoError(t, err)
		return data
	}
	layerDesc := add(ocispec.MediaTypeImageLayerGzip, layer.Bytes())
	config := add(ocispec.MediaTypeImageConfig, encode(ocispec.Image{
		Platform: ocispec.Platform{OS: "linux", Architecture: runtime.GOARCH},
		RootFS:   ocispec.RootFS{Type: "layers", DiffIDs: []digest.Digest{digest.FromBytes(files.Bytes())}},
	}))
	manifest := encode(ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageManifest,
		Config:    config,
		Layers:    []ocispec.Descriptor{layerDesc},
	})

	released, cancel := context.WithCancel(context.Background())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/manifests/") {
			w.Header().Set("Content-Type", ocispec.MediaTypeImageManifest)
			_, _ = w.Write(manifest)
			return
		}
		name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		if name == layerDesc.Digest.String() {
			select {
			case <-released.Done():
			case <-r.Context().Done():
				return
			}
		}
		_, _ = w.Write(blobs[name])
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(cancel)
	return srv.Listener.Addr().String() + "/app:1", cancel
}
