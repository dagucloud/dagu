// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package image

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"math"
	"net/http"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A hostile image or registry cannot make a pull take more than its bounds:
// the store's size limit in downloads, uncompressed layers, and the image it
// stores, and fixed bounds on what the pull reads of each response and on
// the message of its error. A pull stops reading a response at its bound, so
// a registry that sends more fails the pull at once.
func TestLimits(t *testing.T) {
	const limit = 1 << 20
	many := make([]entry, 400)
	for i := range many {
		many[i] = file(fmt.Sprintf("f%d", i), "x")
	}
	small := testImage{layers: []testLayer{layerOf(file("f", "f"))}}
	tests := []struct {
		name  string
		image testImage
		// intercept, when set, answers requests instead of the registry. It
		// gets the descriptor of the image that the registry serves.
		intercept func(reg *testRegistry, image ocispec.Descriptor) func(http.ResponseWriter, *http.Request) bool
		err       string
	}{
		{
			name:  "download",
			image: testImage{layers: []testLayer{layerOf(file("random", string(randomBytes(t, limit))))}},
			err:   fmt.Sprintf("the layers have more than %d bytes", limit),
		},
		{
			// The sizes add up to more than an int64 holds.
			name: "layer sizes",
			image: testImage{
				layers: []testLayer{layerOf(file("a", "a")), layerOf(file("b", "b"))},
				editManifest: func(m *ocispec.Manifest) {
					for i := range m.Layers {
						m.Layers[i].Size = 1 << 62
					}
				},
			},
			err: fmt.Sprintf("the layers have more than %d bytes", limit),
		},
		{
			name:  "uncompressed layer",
			image: testImage{layers: []testLayer{layerOf(file("zeros", strings.Repeat("\x00", 8*limit)))}},
			err:   fmt.Sprintf("the uncompressed layers hold more than %d bytes", limit),
		},
		{
			// Each layer holds less than the limit, and both more. The
			// second replaces the file of the first, so the image stays
			// within the limit.
			name: "uncompressed layers",
			image: testImage{layers: []testLayer{
				layerOf(file("f", strings.Repeat("a", limit*3/5))),
				layerOf(file("f", strings.Repeat("b", limit*3/5))),
			}},
			err: fmt.Sprintf("the uncompressed layers hold more than %d bytes", limit),
		},
		{
			name: "zstd window",
			image: testImage{layers: []testLayer{
				// A window of 256 MiB, twice maxZstdWindow.
				{mediaType: ocispec.MediaTypeImageLayerZstd, entries: []entry{file("f", "f")}, zstdWindowLog: 28},
			}},
			err: "window size exceeded",
		},
		{
			// Each small file takes a block of the image, but few bytes of
			// the layer.
			name:  "image",
			image: testImage{layers: []testLayer{layerOf(many...)}},
			err:   fmt.Sprintf("the layers and the image take more than %d bytes", limit),
		},
		{
			// The layer and the image each take less than the limit, and
			// both more. A pull has both on the disk at once.
			name:  "layers and image",
			image: testImage{layers: []testLayer{layerOf(file("random", string(randomBytes(t, limit*3/5))))}},
			err:   fmt.Sprintf("the layers and the image take more than %d bytes", limit),
		},
		{
			name:  "sparse file",
			image: testImage{layers: []testLayer{{raw: sparseLayer("huge", math.MaxInt64)}}},
			err:   fmt.Sprintf("the layers and the image take more than %d bytes", limit),
		},
		{
			// The error quotes the name, which tar allows to be about 1 MiB.
			name:  "error",
			image: testImage{layers: []testLayer{layerOf(file(strings.Repeat("n", 512<<10), ""))}},
			err:   "the path is longer than 4096 bytes",
		},
		{
			name:  "manifest",
			image: small,
			intercept: func(*testRegistry, ocispec.Descriptor) func(http.ResponseWriter, *http.Request) bool {
				return overflow("/manifests/", http.StatusOK, maxManifestSize)
			},
			err: fmt.Sprintf("the manifest has more than %d bytes", maxManifestSize),
		},
		{
			name: "config",
			image: testImage{
				layers:       small.layers,
				editManifest: func(m *ocispec.Manifest) { m.Config.Size = maxConfigSize + 1 },
			},
			err: fmt.Sprintf("the config has %d bytes, more than %d", maxConfigSize+1, maxConfigSize),
		},
		{
			name:  "token",
			image: small,
			intercept: func(reg *testRegistry, _ ocispec.Descriptor) func(http.ResponseWriter, *http.Request) bool {
				token := overflow("/token", http.StatusOK, maxTokenSize)
				return func(w http.ResponseWriter, r *http.Request) bool {
					if token(w, r) {
						return true
					}
					w.Header().Set("WWW-Authenticate", `Bearer realm="`+reg.server.URL+`/token"`)
					w.WriteHeader(http.StatusUnauthorized)
					return true
				}
			},
			err: fmt.Sprintf("the token service sent more than %d bytes", maxTokenSize),
		},
		{
			name:  "error body",
			image: small,
			intercept: func(*testRegistry, ocispec.Descriptor) func(http.ResponseWriter, *http.Request) bool {
				return overflow("/manifests/", http.StatusNotFound, maxErrorSize)
			},
			err: "404 Not Found",
		},
		{
			// The layer has more bytes than its descriptor declares, which
			// the pull would write to disk.
			name:  "layer body",
			image: small,
			intercept: func(reg *testRegistry, image ocispec.Descriptor) func(http.ResponseWriter, *http.Request) bool {
				l := reg.layers(image)[0]
				return overflow(l.Digest.String(), http.StatusOK, l.Size)
			},
			err: "the registry sent",
		},
		{
			name:  "redirects",
			image: small,
			intercept: func(*testRegistry, ocispec.Descriptor) func(http.ResponseWriter, *http.Request) bool {
				var redirects atomic.Int32
				return func(w http.ResponseWriter, r *http.Request) bool {
					// The registry sends a request back to itself, but stops
					// after 100 times, so that a pull without the bound ends.
					if redirects.Add(1) > 100 {
						return false
					}
					http.Redirect(w, r, r.URL.Path, http.StatusTemporaryRedirect)
					return true
				}
			},
			err: fmt.Sprintf("stopped after %d redirects", maxRedirects),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := newTestRegistry(t)
			image := reg.push("app", "1", tt.image)
			if tt.intercept != nil {
				reg.setIntercept(tt.intercept(reg, image))
			}
			s, dir := openStore(t, limit)
			// A pull that reads a response past its bound waits for the
			// rest until this deadline.
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_, _, err := s.Get(ctx, reg.ref("app:1"), PullOptions{})
			require.ErrorContains(t, err, tt.err)
			require.NoError(t, ctx.Err(), "the pull waited for the registry")
			assert.LessOrEqual(t, len(err.Error()), maxMessage)
			assert.Zero(t, storedBytes(t, dir))
		})
	}
}

// overflow returns an intercept that answers requests for paths that
// contain part with status and bound+1 bytes, and then holds the response
// open until the client goes away. It also sends the bytes that discard
// drains of a response that a pull drops, so that only a read past a bound
// waits for more.
func overflow(part string, status int, bound int64) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.Contains(r.URL.Path, part) {
			return false
		}
		w.WriteHeader(status)
		_, _ = w.Write(bytes.Repeat([]byte(" "), int(bound)+1+maxErrorSize))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		return true
	}
}

// The tree of an image's layers holds at most maxNodes files, and at most
// maxNameBytes of their names and link targets. A file that a layer writes
// again counts once, and what a layer replaces or removes no longer counts.
// Each case starts the tree near a bound, which real layers reach only with
// a million entries.
func TestTreeLimits(t *testing.T) {
	files := fmt.Sprintf("the image has more than %d files", maxNodes)
	names := fmt.Sprintf("take more than %d bytes", maxNameBytes)
	tests := []struct {
		name   string
		start  func(*tree)
		layers []testLayer
		err    string // empty when the layers fit
	}{
		{
			name:   "files",
			start:  func(tr *tree) { tr.nodes = maxNodes },
			layers: []testLayer{layerOf(file("one-more", ""))},
			err:    files,
		},
		{
			// As a layer of chown -R or chmod -R does.
			name:   "file written again",
			start:  func(tr *tree) { tr.nodes = maxNodes - 1 },
			layers: []testLayer{layerOf(file("f", "")), layerOf(file("f", ""))},
		},
		{
			name:   "replaced directory",
			start:  func(tr *tree) { tr.nodes = maxNodes - 2 },
			layers: []testLayer{layerOf(file("d/f", "")), layerOf(file("d", ""), file("e", ""))},
		},
		{
			name:   "removed directory",
			start:  func(tr *tree) { tr.nodes = maxNodes - 2 },
			layers: []testLayer{layerOf(file("d/f", "")), layerOf(file(".wh.d", ""), file("e/f", ""))},
		},
		{
			name:   "opaque directory",
			start:  func(tr *tree) { tr.nodes = maxNodes - 2 },
			layers: []testLayer{layerOf(file("d/f", "")), layerOf(file("d/"+opaqueWhiteout, ""), file("d/g", ""))},
		},
		{
			// A removal frees only the files that it removes.
			name:  "removed directory and one more",
			start: func(tr *tree) { tr.nodes = maxNodes - 2 },
			layers: []testLayer{
				layerOf(file("d/f", "")),
				layerOf(file(".wh.d", ""), file("e/f", ""), file("g", "")),
			},
			err: files,
		},
		{
			name:   "names",
			start:  func(tr *tree) { tr.held = maxNameBytes - 1 },
			layers: []testLayer{layerOf(file("ab", ""))},
			err:    names,
		},
		{
			name:   "link targets",
			start:  func(tr *tree) { tr.held = maxNameBytes - 2 },
			layers: []testLayer{layerOf(symlink("l", "abc"))},
			err:    names,
		},
		{
			name:   "link written again",
			start:  func(tr *tree) { tr.held = maxNameBytes - int64(len("l")+len("abc")) },
			layers: []testLayer{layerOf(symlink("l", "abc")), layerOf(symlink("l", "abc"))},
		},
		{
			// The directory that the link's target names, which the path
			// through the link implies, takes more than the bytes left.
			name:   "implied directories",
			start:  func(tr *tree) { tr.held = maxNameBytes - int64(len("l")+len("ddddd")+3) },
			layers: []testLayer{layerOf(symlink("l", "ddddd"), file("l/f", ""))},
			err:    names,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTree()
			tt.start(tr)
			var err error
			for i, l := range tt.layers {
				if err = tr.apply(i, bytes.NewReader(l.tar(t))); err != nil {
					break
				}
			}
			if tt.err == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.err)
			}
		})
	}
}

// The tree keeps only the bytes of a name or a link target, not the whole
// PAX header that holds it.
func TestPAXNames(t *testing.T) {
	const entries, comment = 40, 512 << 10
	long := strings.Repeat("n", 200) // too long for a USTAR header
	var layer []entry
	for i := range entries {
		e := symlink(fmt.Sprintf("%s%d", long, i), long)
		e.hdr.PAXRecords = map[string]string{"comment": strings.Repeat("c", comment)}
		layer = append(layer, e)
	}
	raw := layerOf(layer...).tar(t)
	tr := newTree()
	before := heapAlloc()
	require.NoError(t, tr.apply(0, bytes.NewReader(raw)))
	kept := heapAlloc() - before
	runtime.KeepAlive(raw)
	runtime.KeepAlive(tr)
	assert.Less(t, kept, int64(entries*comment/4))
}

// The memory of the tree follows the files that it holds, not the files that
// its layers ever wrote. Each layer fills a directory and removes the files
// of the directory that the layer before it filled, all of them or all but
// one, so the tree holds about as many files after the last layer as after
// the first.
func TestTreeMemory(t *testing.T) {
	const files, layers = 1 << 13, 8
	tests := []struct {
		name string
		// remove returns the entries that remove the files of dir.
		remove func(dir string) []entry
	}{
		{
			name:   "opaque",
			remove: func(dir string) []entry { return []entry{file(dir+"/"+opaqueWhiteout, "")} },
		},
		{
			// The first file stays, so that the case needs a directory
			// left with few entries, not only an empty one, to give back
			// the memory of its map.
			name: "whiteouts",
			remove: func(dir string) []entry {
				var entries []entry
				for i := 1; i < files; i++ {
					entries = append(entries, file(fmt.Sprintf("%s/%sf%d", dir, whiteoutPrefix, i), ""))
				}
				return entries
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTree()
			apply := func(layer int) {
				var entries []entry
				if layer > 0 {
					entries = tt.remove(fmt.Sprintf("d%d", layer-1))
				}
				for i := range files {
					entries = append(entries, file(fmt.Sprintf("d%d/f%d", layer, i), ""))
				}
				require.NoError(t, tr.apply(layer, bytes.NewReader(layerOf(entries...).tar(t))))
			}
			before := heapAlloc()
			apply(0)
			first := heapAlloc() - before
			for layer := 1; layer < layers; layer++ {
				apply(layer)
			}
			last := heapAlloc() - before
			runtime.KeepAlive(tr)
			assert.Less(t, last, first*3/2)
		})
	}
}

// heapAlloc returns the bytes of the heap's live objects.
func heapAlloc() int64 {
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return int64(stats.HeapAlloc)
}

func randomBytes(t *testing.T, n int) []byte {
	b := make([]byte, n)
	_, err := rand.Read(b)
	require.NoError(t, err)
	return b
}

// sparseLayer returns a layer with a sparse file of size bytes that are all
// a hole, in the PAX format of GNU tar 1.0, which archive/tar does not
// write.
func sparseLayer(name string, size int64) []byte {
	records := paxRecords(
		"GNU.sparse.major", "1",
		"GNU.sparse.minor", "0",
		"GNU.sparse.name", name,
		"GNU.sparse.realsize", fmt.Sprint(size),
	)
	sparseMap := padBlock([]byte("0\n"))
	var b []byte
	b = append(b, rawHeader('x', "PaxHeaders/"+name, len(records))...)
	b = append(b, padBlock(records)...)
	b = append(b, rawHeader('0', "GNUSparseFile.0/"+name, len(sparseMap))...)
	b = append(b, sparseMap...)
	return append(b, make([]byte, 1024)...)
}

// rawHeader returns a USTAR header block, for entries that archive/tar does
// not write.
func rawHeader(typeflag byte, name string, size int) []byte {
	b := make([]byte, 512)
	copy(b, name)
	copy(b[100:], "0000644\x00")
	copy(b[108:], "0000000\x00")
	copy(b[116:], "0000000\x00")
	copy(b[124:], fmt.Sprintf("%011o\x00", size))
	copy(b[136:], "00000000000\x00")
	b[156] = typeflag
	copy(b[257:], "ustar\x0000")
	copy(b[148:], "        ")
	sum := 0
	for _, c := range b {
		sum += int(c)
	}
	copy(b[148:], fmt.Sprintf("%06o\x00 ", sum))
	return b
}

// padBlock pads b to a whole number of tar blocks.
func padBlock(b []byte) []byte {
	return append(b, make([]byte, (512-len(b)%512)%512)...)
}

// paxRecords encodes the records of a PAX extended header.
func paxRecords(kv ...string) []byte {
	var b []byte
	for i := 0; i < len(kv); i += 2 {
		rec := " " + kv[i] + "=" + kv[i+1] + "\n"
		n := len(rec) + 1
		for len(fmt.Sprint(n))+len(rec) != n {
			n++
		}
		b = append(b, fmt.Sprintf("%d%s", n, rec)...)
	}
	return b
}
