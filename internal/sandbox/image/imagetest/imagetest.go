// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package imagetest helps test code that uses a store of package image: it
// adds images to a store as a pull leaves them, without a registry.
package imagetest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/distribution/reference"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/sandbox/image"
)

// Add adds an image to the store in dir, as a pull leaves it, and returns
// its digest, which name decides. Its file system takes 1 MiB.
func Add(t testing.TB, dir, name string) digest.Digest {
	t.Helper()
	d := digest.FromString(name)
	entry := entryOf(dir, d)
	require.NoError(t, os.MkdirAll(entry, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(entry, "rootfs.erofs"), make([]byte, 1<<20), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(entry, "image.json"), []byte(`{"env":[]}`), 0o600))
	return d
}

// Tag records that the reference ref names the image d of the store in
// dir, as a pull of ref leaves it, in place of the image that ref named
// before.
func Tag(t testing.TB, dir, ref string, d digest.Digest) {
	t.Helper()
	named, err := reference.ParseNormalizedNamed(ref)
	require.NoError(t, err)
	full := reference.TagNameOnly(named).String()
	record, err := json.Marshal(map[string]string{"reference": full, "digest": d.String()})
	require.NoError(t, err)
	sum := sha256.Sum256([]byte(full))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "refs"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "refs", hex.EncodeToString(sum[:])), record, 0o600))
}

// Leftover leaves in the store in dir what a pull that was killed leaves,
// and returns its folder.
func Leftover(t testing.TB, dir string) string {
	t.Helper()
	work := filepath.Join(dir, "tmp", "pull")
	require.NoError(t, os.MkdirAll(work, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(work, "layer-0"), make([]byte, 1<<20), 0o600))
	return work
}

// Age makes used the last use of the image d of the store in dir.
func Age(t testing.TB, dir string, d digest.Digest, used time.Time) {
	t.Helper()
	require.NoError(t, os.Chtimes(filepath.Join(entryOf(dir, d), "image.json"), used, used))
}

// Sizes returns the size of each image of the store in dir.
func Sizes(t testing.TB, dir string) map[digest.Digest]int64 {
	t.Helper()
	sizes := map[digest.Digest]int64{}
	for _, img := range list(t, dir) {
		sizes[img.Digest] = img.Size
	}
	return sizes
}

// Digests returns the digests of the images of the store in dir, in their
// order.
func Digests(t testing.TB, dir string) []digest.Digest {
	t.Helper()
	var digests []digest.Digest
	for _, img := range list(t, dir) {
		digests = append(digests, img.Digest)
	}
	return digests
}

// list returns the images of the store in dir.
func list(t testing.TB, dir string) []image.Image {
	t.Helper()
	// A list reads no limit of a pull.
	store, err := image.Open(dir, math.MaxInt64)
	require.NoError(t, err)
	images, err := store.List()
	require.NoError(t, err)
	return images
}

// entryOf returns the folder of the image d in the store in dir.
func entryOf(dir string, d digest.Digest) string {
	return filepath.Join(dir, "images", d.Algorithm().String()+"-"+d.Encoded())
}
