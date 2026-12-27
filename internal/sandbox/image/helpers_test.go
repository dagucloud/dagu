// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package image

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zstd"
	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// testRegistry is an OCI registry in memory, served on the loopback
// interface.
type testRegistry struct {
	t      *testing.T
	server *httptest.Server

	mu        sync.Mutex
	manifests map[string]served // by repository and tag or digest
	blobs     map[digest.Digest][]byte
	// images holds the manifests that push made, by digest.
	images map[digest.Digest]ocispec.Manifest
	// requests counts the requests for each path.
	requests map[string]int
	// intercept answers a request instead of the registry when it returns
	// true.
	intercept func(w http.ResponseWriter, r *http.Request) bool
}

type served struct {
	mediaType string
	body      []byte
}

// newTestRegistry returns a registry served over plain HTTP.
func newTestRegistry(t *testing.T) *testRegistry {
	return startRegistry(t, httptest.NewServer)
}

// newTLSRegistry returns a registry served over HTTPS, with the certificate
// that the transport of its server trusts.
func newTLSRegistry(t *testing.T) *testRegistry {
	return startRegistry(t, httptest.NewTLSServer)
}

func startRegistry(t *testing.T, start func(http.Handler) *httptest.Server) *testRegistry {
	r := &testRegistry{
		t:         t,
		manifests: map[string]served{},
		blobs:     map[digest.Digest][]byte{},
		images:    map[digest.Digest]ocispec.Manifest{},
		requests:  map[string]int{},
	}
	r.server = start(http.HandlerFunc(r.serve))
	t.Cleanup(r.server.Close)
	return r
}

// ref returns the reference of repo:tag in the registry.
func (r *testRegistry) ref(repoTag string) string {
	return r.server.Listener.Addr().String() + "/" + repoTag
}

func (r *testRegistry) setIntercept(fn func(w http.ResponseWriter, req *http.Request) bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.intercept = fn
}

// count returns how many requests the registry had for paths that contain
// part.
func (r *testRegistry) count(part string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for path, c := range r.requests {
		if strings.Contains(path, part) {
			n += c
		}
	}
	return n
}

func (r *testRegistry) serve(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	r.requests[req.URL.Path]++
	intercept := r.intercept
	r.mu.Unlock()
	if intercept != nil && intercept(w, req) {
		return
	}
	path := strings.TrimPrefix(req.URL.Path, "/v2/")
	if i := strings.LastIndex(path, "/manifests/"); i >= 0 {
		repo, ref := path[:i], path[i+len("/manifests/"):]
		sep := ":"
		if strings.Contains(ref, ":") {
			sep = "@"
		}
		r.mu.Lock()
		m, ok := r.manifests[repo+sep+ref]
		r.mu.Unlock()
		if !ok {
			http.Error(w, `{"errors":[{"code":"MANIFEST_UNKNOWN","message":"manifest unknown"}]}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", m.mediaType)
		_, _ = w.Write(m.body)
		return
	}
	if i := strings.LastIndex(path, "/blobs/"); i >= 0 {
		r.mu.Lock()
		blob, ok := r.blobs[digest.Digest(path[i+len("/blobs/"):])]
		r.mu.Unlock()
		if !ok {
			http.Error(w, `{"errors":[{"code":"BLOB_UNKNOWN","message":"blob unknown"}]}`, http.StatusNotFound)
			return
		}
		_, _ = w.Write(blob)
		return
	}
	http.NotFound(w, req)
}

func (r *testRegistry) addBlob(mediaType string, blob []byte) ocispec.Descriptor {
	d := digest.FromBytes(blob)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.blobs[d] = blob
	return ocispec.Descriptor{MediaType: mediaType, Digest: d, Size: int64(len(blob))}
}

// addManifest serves a manifest under repo:tag, unless tag is empty, and
// under its digest.
func (r *testRegistry) addManifest(repo, tag, mediaType string, body []byte) ocispec.Descriptor {
	d := digest.FromBytes(body)
	r.mu.Lock()
	defer r.mu.Unlock()
	if tag != "" {
		r.manifests[repo+":"+tag] = served{mediaType, body}
	}
	r.manifests[repo+"@"+d.String()] = served{mediaType, body}
	return ocispec.Descriptor{MediaType: mediaType, Digest: d, Size: int64(len(body))}
}

// testImage is an image to push to a testRegistry.
type testImage struct {
	// platform defaults to the host's.
	platform *ocispec.Platform
	env      []string
	layers   []testLayer
	// editConfig and editManifest, when set, change the config and the
	// manifest before they are pushed.
	editConfig   func(*ocispec.Image)
	editManifest func(*ocispec.Manifest)
}

type testLayer struct {
	mediaType string // gzip when empty
	entries   []entry
	// raw, when set, is the tar of the layer instead of entries.
	raw []byte
	// zstdWindowLog, when set, makes a zstd layer declare a window of
	// 1<<zstdWindowLog bytes.
	zstdWindowLog int
}

// entry is an entry of a layer: a header, and the content of a regular
// file.
type entry struct {
	hdr  tar.Header
	body string
}

func file(name, body string) entry {
	return entry{hdr: tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644}, body: body}
}

func dir(name string) entry {
	return entry{hdr: tar.Header{Typeflag: tar.TypeDir, Name: name, Mode: 0o755}}
}

func symlink(name, target string) entry {
	return entry{hdr: tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: target, Mode: 0o777}}
}

func layerOf(entries ...entry) testLayer {
	return testLayer{entries: entries}
}

func (l testLayer) tar(t *testing.T) []byte {
	if l.raw != nil {
		return l.raw
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range l.entries {
		hdr := e.hdr
		hdr.Size = int64(len(e.body))
		if hdr.ModTime.IsZero() && hdr.Typeflag != tar.TypeXGlobalHeader {
			hdr.ModTime = time.Unix(1700000000, 0)
		}
		require.NoError(t, tw.WriteHeader(&hdr))
		_, err := tw.Write([]byte(e.body))
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	return buf.Bytes()
}

// push serves img under repo:tag and returns the descriptor of its
// manifest.
func (r *testRegistry) push(repo, tag string, img testImage) ocispec.Descriptor {
	t := r.t
	platform := hostPlatform()
	if img.platform != nil {
		platform = *img.platform
	}
	config := ocispec.Image{
		Platform: platform,
		Config:   ocispec.ImageConfig{Env: img.env},
		RootFS:   ocispec.RootFS{Type: "layers"},
	}
	var layers []ocispec.Descriptor
	for _, l := range img.layers {
		raw := l.tar(t)
		config.RootFS.DiffIDs = append(config.RootFS.DiffIDs, digest.FromBytes(raw))
		layers = append(layers, r.addBlob(compress(t, l, raw)))
	}
	if img.editConfig != nil {
		img.editConfig(&config)
	}
	configJSON, err := json.Marshal(config)
	require.NoError(t, err)
	m := ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageManifest,
		Config:    r.addBlob(ocispec.MediaTypeImageConfig, configJSON),
		Layers:    layers,
	}
	if img.editManifest != nil {
		img.editManifest(&m)
	}
	body, err := json.Marshal(m)
	require.NoError(t, err)
	desc := r.addManifest(repo, tag, ocispec.MediaTypeImageManifest, body)
	desc.Platform = &platform
	r.mu.Lock()
	r.images[desc.Digest] = m
	r.mu.Unlock()
	return desc
}

// manifest returns the manifest of an image that push made.
func (r *testRegistry) manifest(image ocispec.Descriptor) ocispec.Manifest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.images[image.Digest]
}

// manifestBody returns the manifest that the registry serves for desc.
func (r *testRegistry) manifestBody(desc ocispec.Descriptor) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, m := range r.manifests {
		if strings.HasSuffix(key, "@"+desc.Digest.String()) {
			return m.body
		}
	}
	r.t.Fatalf("the registry has no manifest %s", desc.Digest)
	return nil
}

// serveManifest serves body as the image manifest of repo@d.
func (r *testRegistry) serveManifest(repo string, d digest.Digest, body []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.manifests[repo+"@"+d.String()] = served{ocispec.MediaTypeImageManifest, body}
}

func (r *testRegistry) blob(d digest.Digest) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.blobs[d])
}

// serveBlob serves b as the blob d.
func (r *testRegistry) serveBlob(d digest.Digest, b []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.blobs[d] = b
}

// layers returns the layers of an image that push made.
func (r *testRegistry) layers(image ocispec.Descriptor) []ocispec.Descriptor {
	return r.manifest(image).Layers
}

// pushIndex serves an index of manifests under repo:tag.
func (r *testRegistry) pushIndex(repo, tag string, manifests ...ocispec.Descriptor) ocispec.Descriptor {
	index, err := json.Marshal(ocispec.Index{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageIndex,
		Manifests: manifests,
	})
	require.NoError(r.t, err)
	return r.addManifest(repo, tag, ocispec.MediaTypeImageIndex, index)
}

// compress returns the tar raw of l as a blob of l's media type, gzip by
// default, with the media type.
func compress(t *testing.T, l testLayer, raw []byte) (string, []byte) {
	var buf bytes.Buffer
	switch l.mediaType {
	case "", ocispec.MediaTypeImageLayerGzip, mediaTypeDockerLayerGzip:
		w := gzip.NewWriter(&buf)
		_, err := w.Write(raw)
		require.NoError(t, err)
		require.NoError(t, w.Close())
		return cmp.Or(l.mediaType, ocispec.MediaTypeImageLayerGzip), buf.Bytes()
	case ocispec.MediaTypeImageLayerZstd, mediaTypeDockerLayerZstd:
		if l.zstdWindowLog != 0 {
			return l.mediaType, zstdFrame(t, l.zstdWindowLog, raw)
		}
		w, err := zstd.NewWriter(&buf)
		require.NoError(t, err)
		_, err = w.Write(raw)
		require.NoError(t, err)
		require.NoError(t, w.Close())
		return l.mediaType, buf.Bytes()
	default:
		return l.mediaType, raw
	}
}

// zstdFrame returns raw as a zstd frame of one uncompressed block, which
// declares a window of 1<<windowLog bytes. An encoder shrinks the window of
// a frame to its content.
func zstdFrame(t *testing.T, windowLog int, raw []byte) []byte {
	require.Less(t, len(raw), 1<<17, "a block holds at most 128 KiB")
	block := len(raw)<<3 | 1 // the size, and the flag of the last block
	frame := []byte{0x28, 0xb5, 0x2f, 0xfd, 0, byte(windowLog-10) << 3, byte(block), byte(block >> 8), byte(block >> 16)}
	return append(frame, raw...)
}

// await returns what c gives, and fails the test when nothing comes soon.
func await[T any](t *testing.T, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(10 * time.Second):
		t.Fatal("nothing came")
		panic("unreachable")
	}
}

// openStore opens a store in a new directory.
func openStore(t *testing.T, maxSize int64) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(dir, maxSize)
	require.NoError(t, err)
	return s, dir
}

// get pulls ref into s and fails the test on an error.
func get(t *testing.T, s *Store, ref string) Image {
	t.Helper()
	img, endTurn, err := s.Get(context.Background(), ref, PullOptions{})
	require.NoError(t, err)
	require.NoError(t, endTurn())
	return img
}

// gotten is how a Get ended: its error, or else the end of its turn.
type gotten struct {
	endTurn func() error
	err     error
}

// startGet starts a Get of ref into s with opts, and returns where it tells
// how the Get ended.
func startGet(ctx context.Context, s *Store, ref string, opts PullOptions) <-chan gotten {
	c := make(chan gotten, 1)
	go func() {
		_, endTurn, err := s.Get(ctx, ref, opts)
		c <- gotten{endTurn: endTurn, err: err}
	}()
	return c
}

// storedBytes returns the bytes of the blocks that the files in dir have.
func storedBytes(t *testing.T, dir string) int64 {
	t.Helper()
	var n int64
	require.NoError(t, filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		n += sandbox.Allocated(info)
		return nil
	}))
	return n
}
