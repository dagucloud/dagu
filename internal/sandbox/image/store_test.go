// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package image

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An image that the store has is used without the registry, also after its
// tag moves, until the image is deleted. Another reference to it downloads
// nothing, whatever the store's limit is now.
func TestGetStored(t *testing.T) {
	reg := newTestRegistry(t)
	first := reg.push("app", "1", testImage{layers: []testLayer{layerOf(file("v", "1"))}})
	s, dir := openStore(t, 1<<30)
	get(t, s, reg.ref("app:1"))
	requests := reg.count("/")

	second := reg.push("app", "1", testImage{layers: []testLayer{layerOf(file("v", "2"))}})
	// A limit below the layers of the image.
	reopened, err := Open(dir, 1)
	require.NoError(t, err)
	assert.Equal(t, first.Digest, get(t, reopened, reg.ref("app:1")).Digest)
	assert.Equal(t, first.Digest, get(t, reopened, reg.ref("app@"+first.Digest.String())).Digest)
	assert.Equal(t, requests, reg.count("/"), "no request reaches the registry")

	reg.addManifest("app", "copy", ocispec.MediaTypeImageManifest, reg.manifestBody(first))
	layer := reg.layers(first)[0].Digest.String()
	downloads := reg.count(layer)
	assert.Equal(t, first.Digest, get(t, reopened, reg.ref("app:copy")).Digest)
	assert.Equal(t, downloads, reg.count(layer), "no download of the layer")

	require.NoError(t, s.Delete(context.Background(), first.Digest))
	assert.Equal(t, second.Digest, get(t, s, reg.ref("app:1")).Digest)
}

func TestList(t *testing.T) {
	reg := newTestRegistry(t)
	a := reg.push("a", "1", testImage{env: []string{"A=1"}, layers: []testLayer{layerOf(file("a", "a"))}})
	b := reg.push("b", "1", testImage{layers: []testLayer{layerOf(file("b", "b"))}})
	s, _ := openStore(t, 1<<30)
	images, err := s.List()
	require.NoError(t, err)
	assert.Empty(t, images)

	imgA, imgB := get(t, s, reg.ref("a:1")), get(t, s, reg.ref("b:1"))
	images, err = s.List()
	require.NoError(t, err)
	want := []Image{imgA, imgB}
	if b.Digest < a.Digest {
		want = []Image{imgB, imgA}
	}
	assert.Equal(t, want, images)
}

// Touch moves the last use of an image, which it keeps, as List and Image
// show it.
func TestTouch(t *testing.T) {
	reg := newTestRegistry(t)
	a := reg.push("a", "1", testImage{layers: []testLayer{layerOf(file("a", "a"))}})
	s, dir := openStore(t, 1<<30)
	img := get(t, s, reg.ref("a:1"))
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	require.NoError(t, os.Chtimes(filepath.Join(dir, imagesDir, "sha256-"+a.Digest.Encoded(), configFile), old, old))
	stored, err := s.Image(img.Digest)
	require.NoError(t, err)
	require.Equal(t, old, stored.LastUsed)

	before := time.Now()
	require.NoError(t, s.Touch(img.Digest))
	images, err := s.List()
	require.NoError(t, err)
	require.Len(t, images, 1)
	assert.False(t, images[0].LastUsed.Before(before.Truncate(time.Second)), images[0].LastUsed)
	assert.Equal(t, img.Size, images[0].Size)

	require.NoError(t, s.Delete(context.Background(), img.Digest))
	assert.ErrorIs(t, s.Touch(img.Digest), fs.ErrNotExist)
}

// The file of an image has an absolute path, which runsc needs, also in a
// store opened by a relative path.
func TestRelativeDir(t *testing.T) {
	reg := newTestRegistry(t)
	reg.push("app", "1", testImage{layers: []testLayer{layerOf(file("f", "f"))}})
	t.Chdir(t.TempDir())
	s, err := Open("store", 1<<30)
	require.NoError(t, err)
	img := get(t, s, reg.ref("app:1"))
	assert.True(t, filepath.IsAbs(img.RootFS), img.RootFS)
	assert.FileExists(t, img.RootFS)
}

// Deleting an image frees its space and forgets the references that named
// it, so that they pull again.
func TestDelete(t *testing.T) {
	reg := newTestRegistry(t)
	a := reg.push("a", "1", testImage{layers: []testLayer{layerOf(file("a", strings.Repeat("a", 10000)))}})
	reg.push("b", "1", testImage{layers: []testLayer{layerOf(file("b", "b"))}})
	s, dir := openStore(t, 1<<30)
	get(t, s, reg.ref("a:1"))
	get(t, s, reg.ref("a@"+a.Digest.String()))
	imgB := get(t, s, reg.ref("b:1"))

	require.NoError(t, s.Delete(context.Background(), a.Digest))
	images, err := s.List()
	require.NoError(t, err)
	assert.Equal(t, []Image{imgB}, images)
	stored, err := s.Image(imgB.Digest)
	require.NoError(t, err)
	assert.Equal(t, imgB, stored)
	_, err = s.Image(a.Digest)
	assert.ErrorIs(t, err, fs.ErrNotExist)
	assert.Equal(t, imgB.Size, storedBytes(t, filepath.Join(dir, imagesDir))+storedBytes(t, filepath.Join(dir, tmpDir)))

	require.NoError(t, s.Delete(context.Background(), a.Digest), "deleting a missing image does nothing")
	manifests := reg.count("/manifests/")
	assert.Equal(t, a.Digest, get(t, s, reg.ref("a:1")).Digest)
	assert.Greater(t, reg.count("/manifests/"), manifests, "the reference pulls again")
}

// Delete refuses a digest that is not valid, which could name a path out of
// the store.
func TestDeleteInvalid(t *testing.T) {
	parent := t.TempDir()
	s, err := Open(filepath.Join(parent, "store"), 1<<30)
	require.NoError(t, err)
	outside := filepath.Join(parent, "outside")
	require.NoError(t, os.WriteFile(outside, []byte("kept"), 0o600))

	err = s.Delete(context.Background(), "sha256:../../../../outside")
	assert.ErrorContains(t, err, "invalid checksum digest")
	assert.FileExists(t, outside)
}

// Two stores on one directory, as two processes would have, download an
// image once when they pull it at the same time. One reports the pull, and the
// other that it waits.
func TestGetConcurrent(t *testing.T) {
	reg := newTestRegistry(t)
	desc := reg.push("app", "1", testImage{layers: []testLayer{layerOf(file("f", "content"))}})
	layer := reg.layers(desc)[0].Digest.String()
	var pulls, waits atomic.Int32
	reg.setIntercept(func(_ http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, layer) {
			// Hold the download until the other Get reports that it waits
			// for it.
			assert.Eventually(t, func() bool { return waits.Load() == 1 }, 10*time.Second, 10*time.Millisecond)
		}
		return false
	})
	_, dir := openStore(t, 1<<30)

	var wg sync.WaitGroup
	images := make([]Image, 2)
	for i := range images {
		s, err := Open(dir, 1<<30)
		require.NoError(t, err)
		wg.Go(func() {
			img, endTurn, err := s.Get(context.Background(), reg.ref("app:1"), PullOptions{OnPull: func(p Pull) {
				if p.Waits {
					waits.Add(1)
				} else {
					pulls.Add(1)
				}
			}})
			if assert.NoError(t, err) {
				assert.NoError(t, endTurn())
			}
			images[i] = img
		})
	}
	wg.Wait()

	assert.Equal(t, images[0], images[1])
	assert.Equal(t, desc.Digest, images[0].Digest)
	assert.Equal(t, 1, reg.count(layer), "one download of the layer")
	assert.Equal(t, int32(1), pulls.Load())
	assert.Equal(t, int32(1), waits.Load())
}

// The layers of an image download at once, each over a connection of its own
// although the registry offers HTTP/2, also when it asks each request for a
// new token.
func TestGetLayersAtOnce(t *testing.T) {
	reg := startRegistry(t, func(h http.Handler) *httptest.Server {
		s := httptest.NewUnstartedServer(h)
		s.EnableHTTP2 = true
		s.StartTLS()
		return s
	})
	layers := make([]testLayer, maxDownloads)
	for i := range layers {
		layers[i] = layerOf(file(fmt.Sprintf("f%d", i), "content"))
	}
	desc := reg.push("app", "1", testImage{layers: layers})
	blobs := map[string]bool{}
	for _, l := range reg.layers(desc) {
		blobs["/v2/app/blobs/"+l.Digest.String()] = true
	}
	var tokens, open atomic.Int32
	var connections sync.Map
	reg.setIntercept(func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/token" {
			_, _ = fmt.Fprintf(w, `{"token":"%d"}`, tokens.Add(1))
			return true
		}
		if !blobs[r.URL.Path] {
			return false
		}
		if r.Header.Get("Authorization") == "" {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="https://%s/token"`, r.Host))
			w.WriteHeader(http.StatusUnauthorized)
			return true
		}
		_, shared := connections.LoadOrStore(r.RemoteAddr, true)
		assert.False(t, shared, "two layers use one connection")
		open.Add(1)
		assert.Eventually(t, func() bool { return open.Load() == maxDownloads }, 10*time.Second, 10*time.Millisecond)
		return false
	})
	s, _ := openStore(t, 1<<30)
	transport := registryTransport().(*http.Transport).Clone()
	transport.TLSClientConfig.RootCAs = reg.server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	s.transport = transport

	img, endTurn, err := s.Get(context.Background(), reg.ref("app:1"), PullOptions{})
	require.NoError(t, err)
	require.NoError(t, endTurn())
	assert.Equal(t, desc.Digest, img.Digest)
}

// A layer that fails ends the downloads of the others, and the pull leaves
// nothing behind.
func TestGetLayerFails(t *testing.T) {
	reg := newTestRegistry(t)
	layers := make([]testLayer, maxDownloads+1)
	for i := range layers {
		layers[i] = layerOf(file(fmt.Sprintf("f%d", i), "content"))
	}
	pushed := reg.layers(reg.push("app", "1", testImage{layers: layers}))
	var open atomic.Int32
	reg.setIntercept(func(w http.ResponseWriter, r *http.Request) bool {
		i := slices.IndexFunc(pushed, func(l ocispec.Descriptor) bool { return strings.HasSuffix(r.URL.Path, l.Digest.String()) })
		if i < 0 {
			return false
		}
		open.Add(1)
		if i != 2 {
			<-r.Context().Done()
			return true
		}
		assert.Eventually(t, func() bool { return open.Load() == maxDownloads }, 10*time.Second, 10*time.Millisecond)
		http.Error(w, "broken", http.StatusInternalServerError)
		return true
	})
	s, dir := openStore(t, 1<<30)

	_, _, err := s.Get(context.Background(), reg.ref("app:1"), PullOptions{})
	require.ErrorContains(t, err, "layer 3 ("+pushed[2].Digest.String()+")")
	for _, name := range []string{imagesDir, locksDir, tmpDir} {
		entries, err := os.ReadDir(filepath.Join(dir, name))
		require.NoError(t, err)
		assert.Empty(t, entries, name)
	}
}

// While a pull downloads, another process can list the store, which leaves
// the work of the pull alone, and delete images without a wait for the
// download: a deletion of the image that it downloads does nothing, as the
// store does not have it yet.
func TestRunningPull(t *testing.T) {
	reg := newTestRegistry(t)
	desc := reg.push("app", "1", testImage{layers: []testLayer{layerOf(file("f", string(randomBytes(t, 100000))))}})
	layer := reg.layers(desc)[0].Digest
	blob := reg.blob(layer)
	held, release := make(chan struct{}), make(chan struct{})
	reg.setIntercept(func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, layer.String()) {
			return false
		}
		_, _ = w.Write(blob[:1000])
		w.(http.Flusher).Flush()
		close(held)
		<-release
		_, _ = w.Write(blob[1000:])
		return true
	})
	// Runs before the registry's cleanup, which waits for the held download.
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	s, dir := openStore(t, 1<<30)
	pulled := startGet(context.Background(), s, reg.ref("app:1"), PullOptions{})
	select {
	case <-held:
	case got := <-pulled:
		t.Fatalf("the pull ended before its download: %v", got.err)
	}

	other, err := Open(dir, 1<<30)
	require.NoError(t, err)
	images, err := other.List()
	require.NoError(t, err)
	assert.Empty(t, images)
	assert.DirExists(t, filepath.Join(dir, tmpDir, pullLock))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, other.Delete(ctx, desc.Digest))

	close(release)
	got := await(t, pulled)
	require.NoError(t, got.err)
	require.NoError(t, got.endTurn())
	images, err = other.List()
	require.NoError(t, err)
	assert.Len(t, images, 1)
}

// Stores that share a directory, as processes do, download one image at a
// time. A Get of another image waits for its turn and says so. The turn of
// the Get before it lasts after that Get returned, until its caller ends
// it; the Room of the next Get then runs and counts the image before it. A
// Get of an image that the store has, also by another reference, needs no
// turn.
func TestDownloadTurn(t *testing.T) {
	reg := newTestRegistry(t)
	b := reg.push("b", "1", testImage{layers: []testLayer{layerOf(file("b", "b"))}})
	c := reg.push("c", "1", testImage{layers: []testLayer{layerOf(file("c", "c"))}})
	reg.addManifest("c", "copy", ocispec.MediaTypeImageManifest, reg.manifestBody(c))
	s, dir := openStore(t, 1<<30)
	get(t, s, reg.ref("c:1"))
	a, release, pulledA := holdTurn(t, reg, dir)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	copied, endTurn, err := s.Get(ctx, reg.ref("c:copy"), PullOptions{})
	require.NoError(t, err)
	require.NoError(t, endTurn())
	assert.Equal(t, c.Digest, copied.Digest)
	waits, roomed := make(chan Pull, 1), make(chan struct{})
	var counted []Image
	pulledB := startGet(context.Background(), s, reg.ref("b:1"), PullOptions{
		OnPull: func(p Pull) {
			if p.Waits {
				waits <- p
			}
		},
		Room: func(context.Context) (err error) {
			close(roomed)
			counted, err = s.List()
			return err
		},
	})
	assert.Equal(t, b.Digest, await(t, waits).Digest)
	layerB := reg.layers(b)[0].Digest.String()
	assert.Zero(t, reg.count(layerB), "downloads while the Get waits")

	release()
	gotA := await(t, pulledA)
	require.NoError(t, gotA.err)
	// A Get that waits checks the turn every lockPoll.
	assert.Never(t, func() bool {
		select {
		case <-roomed:
			return true
		default:
			return false
		}
	}, 3*lockPoll, lockPoll/10, "the next download begins before the turn ends")
	require.NoError(t, gotA.endTurn())
	gotB := await(t, pulledB)
	require.NoError(t, gotB.err)
	require.NoError(t, gotB.endTurn())
	var stored []digest.Digest
	for _, img := range counted {
		stored = append(stored, img.Digest)
	}
	assert.ElementsMatch(t, []digest.Digest{a, c.Digest}, stored)
	assert.Equal(t, 1, reg.count(layerB))
}

// A Get that waits for its turn ends as soon as its context does, and
// downloads nothing.
func TestDownloadTurnCancel(t *testing.T) {
	reg := newTestRegistry(t)
	b := reg.push("b", "1", testImage{layers: []testLayer{layerOf(file("b", "b"))}})
	s, dir := openStore(t, 1<<30)
	_, release, pulledA := holdTurn(t, reg, dir)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pulledB := startGet(ctx, s, reg.ref("b:1"), PullOptions{OnPull: func(p Pull) {
		if p.Waits {
			cancel()
		}
	}})
	require.ErrorIs(t, await(t, pulledB).err, context.Canceled)
	assert.Zero(t, reg.count(reg.layers(b)[0].Digest.String()))

	release()
	gotA := await(t, pulledA)
	require.NoError(t, gotA.err)
	require.NoError(t, gotA.endTurn())
}

// holdTurn starts a Get of a new image of reg into a store in dir, whose
// layer reg holds back until release, so that the Get holds the turn to
// download at least until then. It returns the digest of the image, and
// pulled, which tells how the Get ended.
func holdTurn(t *testing.T, reg *testRegistry, dir string) (d digest.Digest, release func(), pulled <-chan gotten) {
	t.Helper()
	desc := reg.push("held", "1", testImage{layers: []testLayer{layerOf(file("a", "a"))}})
	layer := reg.layers(desc)[0].Digest.String()
	held, released := make(chan struct{}), make(chan struct{})
	reg.setIntercept(func(_ http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, layer) {
			close(held)
			<-released
		}
		return false
	})
	release = sync.OnceFunc(func() { close(released) })
	// Runs before the registry's cleanup, which waits for the held download.
	t.Cleanup(release)
	s, err := Open(dir, 1<<30)
	require.NoError(t, err)
	pulled = startGet(context.Background(), s, reg.ref("held:1"), PullOptions{})
	await(t, held)
	return desc.Digest, release, pulled
}

// One holder at a time holds a lock, also while each holder removes the lock
// file as it lets go, and others open the file that it removes.
func TestLockExclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	var holders, overlaps atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for held := 0; held < 100; {
				unlock, ok, err := tryLock(path)
				if !assert.NoError(t, err) {
					return
				}
				if !ok {
					continue
				}
				held++
				if holders.Add(1) > 1 {
					overlaps.Add(1)
				}
				time.Sleep(50 * time.Microsecond)
				holders.Add(-1)
				assert.NoError(t, unlock())
			}
		})
	}
	wg.Wait()
	assert.Zero(t, overlaps.Load(), "times that two held the lock")
}

// A cancelled pull stores nothing and leaves nothing behind.
func TestGetCancelled(t *testing.T) {
	reg := newTestRegistry(t)
	desc := reg.push("app", "1", testImage{layers: []testLayer{layerOf(file("f", string(randomBytes(t, 100000))))}})
	ctx, cancel := context.WithCancel(context.Background())
	reg.setIntercept(stallLayer(reg.layers(desc)[0].Digest, cancel))
	s, dir := openStore(t, 1<<30)

	_, _, err := s.Get(ctx, reg.ref("app:1"), PullOptions{})
	require.ErrorIs(t, err, context.Canceled)
	images, err := s.List()
	require.NoError(t, err)
	assert.Empty(t, images)
	assert.Zero(t, storedBytes(t, dir))
}

// A cancel stops a pull also while it unpacks the layers, whose work an
// image controls, and leaves nothing behind.
func TestCancelUnpack(t *testing.T) {
	reg := newTestRegistry(t)
	reg.push("app", "1", testImage{layers: []testLayer{slowLayer()}})
	s, dir := openStore(t, 1<<30)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := startGet(ctx, s, reg.ref("app:1"), PullOptions{})

	// The pull makes the file of the image once it has downloaded the
	// layers, and the layer takes seconds to unpack.
	require.Eventually(t, func() bool {
		found, err := filepath.Glob(filepath.Join(dir, tmpDir, "*", rootFSFile))
		return err == nil && len(found) > 0
	}, 10*time.Second, time.Millisecond)
	cancel()
	require.ErrorIs(t, (<-done).err, context.Canceled)
	assert.Zero(t, storedBytes(t, dir))
}

// A cancel stops the copy of a sparse file, whose holes tar fills with
// zeros without a read of the layer: nothing more of the image is written.
func TestCancelSparse(t *testing.T) {
	raw := sparseLayer("huge", 1<<30)
	path := filepath.Join(t.TempDir(), "layer")
	require.NoError(t, os.WriteFile(path, raw, 0o600))
	l := layer{path: path, mediaType: ocispec.MediaTypeImageLayer, digest: digest.FromBytes(raw), diffID: digest.FromBytes(raw)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := &cancelFile{cancelAt: 8 << 20, cancel: cancel}

	require.ErrorIs(t, writeRootFS(ctx, f, []layer{l}, 4096, 0, 2<<30), context.Canceled)
	assert.Zero(t, f.late, "bytes written after the cancel")
}

// cancelFile is an image file that drops what is written to it. It cancels
// the pull once cancelAt bytes are written, and counts the bytes written
// after that.
type cancelFile struct {
	cancelAt int64
	cancel   func()
	written  int64
	late     int64
}

func (f *cancelFile) WriteAt(p []byte, _ int64) (int, error) {
	if f.written >= f.cancelAt {
		f.late += int64(len(p))
	}
	f.written += int64(len(p))
	if f.written >= f.cancelAt {
		f.cancel()
	}
	return len(p), nil
}

// slowLayer returns a layer whose whiteouts each follow a chain of
// maxLinkHops symbolic links, whose targets are as long as a link allows.
func slowLayer() testLayer {
	padding := strings.Repeat("./", (maxLinkLen-10)/2)
	entries := []entry{dir("d")}
	for i := range maxLinkHops {
		next := fmt.Sprintf("l%d", i+1)
		if i == maxLinkHops-1 {
			next = "d"
		}
		entries = append(entries, symlink(fmt.Sprintf("l%d", i), padding+next))
	}
	for i := range 20000 {
		entries = append(entries, file(fmt.Sprintf("l0/.wh.%d", i), ""))
	}
	return layerOf(entries...)
}

// A pull whose process is killed leaves no image, frees the turn to
// download, and the store removes what it left behind.
func TestGetKilled(t *testing.T) {
	if dir := os.Getenv("DAGU_TEST_IMAGE_STORE"); dir != "" {
		ref := os.Getenv("DAGU_TEST_IMAGE_REF")
		s, err := Open(dir, 1<<30)
		require.NoError(t, err)
		_, _, err = s.Get(context.Background(), ref, PullOptions{})
		t.Fatalf("the pull ended: %v", err)
	}

	reg := newTestRegistry(t)
	desc := reg.push("app", "1", testImage{layers: []testLayer{layerOf(file("f", string(randomBytes(t, 100000))))}})
	reg.setIntercept(stallLayer(reg.layers(desc)[0].Digest, func() {}))
	s, dir := openStore(t, 1<<30)

	cmd := exec.Command(os.Args[0], "-test.run=^TestGetKilled$")
	cmd.Env = append(os.Environ(), "DAGU_TEST_IMAGE_STORE="+dir, "DAGU_TEST_IMAGE_REF="+reg.ref("app:1"))
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(out.String())
		}
	})
	require.NoError(t, cmd.Start())
	// Runs before the registry's cleanup, which waits for the stalled
	// request of the process.
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	require.Eventually(t, func() bool { return storedBytes(t, dir) > 0 }, 5*time.Second, 10*time.Millisecond, "the pull writes part of the layer")
	require.NoError(t, cmd.Process.Kill())
	_ = cmd.Wait()

	images, err := s.List()
	require.NoError(t, err)
	assert.Empty(t, images)
	assert.Zero(t, storedBytes(t, dir))

	reg.setIntercept(nil)
	assert.Equal(t, desc.Digest, get(t, s, reg.ref("app:1")).Digest)
}

// stallLayer returns an intercept that sends part of the blob d, calls
// stalled, and sends nothing more until the client goes away.
func stallLayer(d digest.Digest, stalled func()) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, d.String()) {
			return false
		}
		_, _ = w.Write(make([]byte, 1000))
		w.(http.Flusher).Flush()
		stalled()
		<-r.Context().Done()
		return true
	}
}
