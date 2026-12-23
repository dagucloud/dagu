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
	"strings"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A hostile image cannot make a pull take more than the store's size limit,
// in downloads, uncompressed layers, or the image it stores.
func TestLimits(t *testing.T) {
	const limit = 1 << 20
	many := make([]entry, 400)
	for i := range many {
		many[i] = file(fmt.Sprintf("f%d", i), "x")
	}
	tests := []struct {
		name  string
		image testImage
		err   string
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
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := newTestRegistry(t)
			reg.push("app", "1", tt.image)
			s, dir := openStore(t, limit)
			_, err := s.Get(context.Background(), reg.ref("app:1"), PullOptions{})
			require.ErrorContains(t, err, tt.err)
			assert.Zero(t, storedBytes(t, dir))
		})
	}
}

func TestTooManyFiles(t *testing.T) {
	tr := newTree()
	tr.made = maxNodes
	layer := layerOf(file("one-more", "")).tar(t)
	require.ErrorContains(t, tr.apply(0, bytes.NewReader(layer)), fmt.Sprintf("more than %d files", maxNodes))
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
