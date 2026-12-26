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
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// While a new sandbox gets its image, each step that asks for the sandbox
// hears of the pull, and a person who stops the sandbox hears that steps
// wait for it.
func TestPullShared(t *testing.T) {
	host := tempDir(t)
	o := serveOwner(t, host, filepath.Join(host, namedDir, "default", "web"), testLimits, &fakeKind{})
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
	err := Stop(t.Context(), Host{Dir: host}, Namespace{Name: "default"}, "web")
	require.ErrorIs(t, err, ErrInUse)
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
	o := serveOwner(t, host, filepath.Join(host, namedDir, "default", "web"), testLimits, &fakeKind{})
	ref, release := serveImage(t, "x")
	set := testSettings()
	set.Image = ref

	making, leased := make(chan string, 2), make(chan *Sandbox, 1)
	lease := func() {
		conn, err := dial(o.cfg.Dir)
		if !assert.NoError(t, err) {
			return
		}
		ask := request{Lease: &leaseRequest{Build: "test", Settings: set, Limits: testLimits}}
		box, err := askLease(t.Context(), conn, ask, io.Discard, func(image string) { making <- image })
		assert.NoError(t, err)
		leased <- box
	}
	go lease()
	assert.Equal(t, ref, receive(t, making))
	assert.Empty(t, leased)
	release()
	require.NoError(t, receive(t, leased).lease.Close())

	go lease()
	require.NoError(t, receive(t, leased).lease.Close())
	assert.Empty(t, making)
}

// A run that ends during the pull of its sandbox, as one that a person
// stops, ends the pull, which leaves nothing of the image.
func TestPullEndsWithOwner(t *testing.T) {
	host := tempDir(t)
	o := serveOwner(t, host, filepath.Join(host, namedDir, "default", "web"), testLimits, &fakeKind{})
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
	<-o.pulling.done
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
	lim.MaxRunning = 2
	first := serveOwner(t, host, filepath.Join(host, namedDir, "default", "web"), lim, &fakeKind{})
	second := serveOwner(t, host, filepath.Join(host, namedDir, "default", "api"), lim, &fakeKind{})
	refA, releaseA := serveImage(t, "a")
	refB, releaseB := serveImage(t, "b")
	releaseB()

	logs := make([]syncBuffer, 2)
	leased := make(chan net.Conn, len(logs))
	for i, o := range []*owner{first, second} {
		set := testSettings()
		set.Image = []string{refA, refB}[i]
		go func() {
			conn, err := askTestLease(o.cfg.Dir, set, lim, &logs[i])
			assert.NoError(t, err)
			leased <- conn
		}()
	}
	waits := "Dagu downloads an image for another sandbox on this host, one image at a time. Dagu waits until that is done."
	require.Eventually(t, func() bool {
		return bytes.Contains(logs[0].Bytes(), []byte("Dagu pulls "+refA)) && bytes.Contains(logs[1].Bytes(), []byte(waits))
	}, 5*time.Second, 10*time.Millisecond)
	assert.NotContains(t, string(logs[1].Bytes()), "Dagu pulls "+refB)

	releaseA()
	for range logs {
		require.NoError(t, receive(t, leased).Close())
	}
	assert.Contains(t, string(logs[1].Bytes()), "Dagu pulls "+refB)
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
