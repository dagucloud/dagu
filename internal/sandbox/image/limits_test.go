// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package image

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A hostile image or registry cannot make a pull take more than its bounds:
// the store's size limit in downloads, uncompressed layers, and the image it
// stores, and fixed bounds on what the pull reads into memory and on the
// message of its error.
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
		// intercept, when set, answers requests instead of the registry.
		intercept func(reg *testRegistry) func(http.ResponseWriter, *http.Request) bool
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
			name:  "uncompressed layers",
			image: testImage{layers: []testLayer{layerOf(file("zeros", strings.Repeat("\x00", 8*limit)))}},
			err:   fmt.Sprintf("the uncompressed layers hold more than %d bytes", limit),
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
			err:   fmt.Sprintf("the image takes more than %d bytes", limit),
		},
		{
			name:  "sparse file",
			image: testImage{layers: []testLayer{{raw: sparseLayer("huge", math.MaxInt64)}}},
			err:   fmt.Sprintf("the image takes more than %d bytes", limit),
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
			intercept: func(*testRegistry) func(http.ResponseWriter, *http.Request) bool {
				return func(w http.ResponseWriter, r *http.Request) bool {
					if !strings.Contains(r.URL.Path, "/manifests/") {
						return false
					}
					w.Header().Set("Content-Type", ocispec.MediaTypeImageManifest)
					_, _ = w.Write(bytes.Repeat([]byte(" "), maxManifestSize+1))
					return true
				}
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
			intercept: func(reg *testRegistry) func(http.ResponseWriter, *http.Request) bool {
				return func(w http.ResponseWriter, r *http.Request) bool {
					if r.URL.Path == "/token" {
						_ = json.NewEncoder(w).Encode(map[string]string{"token": strings.Repeat("t", maxTokenSize)})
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
			name:  "redirects",
			image: small,
			intercept: func(*testRegistry) func(http.ResponseWriter, *http.Request) bool {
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
			reg.push("app", "1", tt.image)
			if tt.intercept != nil {
				reg.setIntercept(tt.intercept(reg))
			}
			s, dir := openStore(t, limit)
			_, err := s.Get(context.Background(), reg.ref("app:1"), PullOptions{})
			require.ErrorContains(t, err, tt.err)
			assert.LessOrEqual(t, len(err.Error()), maxMessage)
			assert.Zero(t, storedBytes(t, dir))
		})
	}
}

// The tree of an image's layers holds at most maxNodes files, and at most
// maxNameBytes of their names and link targets. Each case starts the tree
// near a bound, which a real layer reaches only with a million entries.
func TestTreeLimits(t *testing.T) {
	tests := []struct {
		name  string
		start func(*tree)
		layer testLayer
		err   string
	}{
		{
			name:  "files",
			start: func(tr *tree) { tr.made = maxNodes },
			layer: layerOf(file("one-more", "")),
			err:   fmt.Sprintf("the image has more than %d files", maxNodes),
		},
		{
			name:  "names",
			start: func(tr *tree) { tr.held = maxNameBytes - 1 },
			layer: layerOf(file("ab", "")),
			err:   fmt.Sprintf("take more than %d bytes", maxNameBytes),
		},
		{
			name:  "link targets",
			start: func(tr *tree) { tr.held = maxNameBytes - 2 },
			layer: layerOf(symlink("l", "abc")),
			err:   fmt.Sprintf("take more than %d bytes", maxNameBytes),
		},
		{
			// The directory that the link's target names, which the path
			// through the link implies, takes more than the bytes left.
			name:  "implied directories",
			start: func(tr *tree) { tr.held = maxNameBytes - int64(len("l")+len("ddddd")+3) },
			layer: layerOf(symlink("l", "ddddd"), file("l/f", "")),
			err:   fmt.Sprintf("take more than %d bytes", maxNameBytes),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTree()
			tt.start(tr)
			require.ErrorContains(t, tr.apply(0, bytes.NewReader(tt.layer.tar(t))), tt.err)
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
