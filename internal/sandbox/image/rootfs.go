// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package image

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zstd"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// Media types of Docker's layers, which images have beside OCI's.
const (
	mediaTypeDockerLayer     = "application/vnd.docker.image.rootfs.diff.tar"
	mediaTypeDockerLayerGzip = "application/vnd.docker.image.rootfs.diff.tar.gzip"
	mediaTypeDockerLayerZstd = "application/vnd.docker.image.rootfs.diff.tar.zstd"
)

// maxZstdWindow bounds the memory that a zstd layer can make the decoder
// take. It is the default limit of the zstd command.
const maxZstdWindow = 1 << 27

// layer is a downloaded layer of an image.
type layer struct {
	path      string // the blob as the registry sent it
	mediaType string
	digest    digest.Digest // of the blob
	diffID    digest.Digest // of the uncompressed tar
}

// writeRootFS writes the file system that layers make, in order, to f as an
// EROFS image. It reads the layers twice: first to learn which files stay,
// then to copy their content, so it writes nothing that a later layer
// removes. The uncompressed layers may take at most maxSize bytes, and so
// may the image together with the layersSize bytes of the blobs. It stops
// when ctx ends.
func writeRootFS(ctx context.Context, f io.WriterAt, layers []layer, blockSize, layersSize, maxSize int64) error {
	t := newTree()
	if err := readLayers(ctx, layers, maxSize, t.apply); err != nil {
		return err
	}
	img, err := layOut(t, blockSize, layersSize, maxSize)
	if err != nil {
		return err
	}
	out := cancelWriter{ctx: ctx, w: f}
	if err := img.writeMetadata(out); err != nil {
		return err
	}
	content := img.newContentWriter(out)
	if err := readLayers(ctx, layers, maxSize, content.writeLayer); err != nil {
		return err
	}
	return content.flush()
}

// readLayers calls fn with the uncompressed tar of each layer in order, and
// checks each against its diff ID. The tar fails once ctx ends.
func readLayers(ctx context.Context, layers []layer, maxSize int64, fn func(i int, r io.Reader) error) error {
	budget := &byteBudget{left: maxSize, max: maxSize}
	for i, l := range layers {
		if err := l.read(ctx, budget, func(r io.Reader) error { return fn(i, r) }); err != nil {
			return fmt.Errorf("layer %d (%s): %w", i+1, l.digest, err)
		}
	}
	return nil
}

func (l layer) read(ctx context.Context, budget *byteBudget, fn func(io.Reader) error) error {
	f, err := os.Open(l.path) //nolint:gosec // path is built from the store's own layout
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	decompress, ok := decompressors[l.mediaType]
	if !ok {
		return fmt.Errorf("the layer type %q is not supported", l.mediaType)
	}
	r, err := decompress(bufio.NewReaderSize(f, bufferSize))
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()

	verifier := l.diffID.Verifier()
	in := io.TeeReader(cancelReader{ctx: ctx, r: budget.reader(r)}, verifier)
	if err := fn(in); err != nil {
		return err
	}
	// The diff ID covers what follows the end of the archive too.
	if _, err := io.Copy(io.Discard, in); err != nil {
		return err
	}
	if !verifier.Verified() {
		return errors.New("the layer does not match its diff ID")
	}
	return nil
}

// decompressors open the uncompressed tar of each type of layer that a pull
// accepts.
var decompressors = map[string]func(io.Reader) (io.ReadCloser, error){
	ocispec.MediaTypeImageLayer:     uncompressed,
	mediaTypeDockerLayer:            uncompressed,
	ocispec.MediaTypeImageLayerGzip: gunzip,
	mediaTypeDockerLayerGzip:        gunzip,
	ocispec.MediaTypeImageLayerZstd: unzstd,
	mediaTypeDockerLayerZstd:        unzstd,
}

func uncompressed(r io.Reader) (io.ReadCloser, error) { return io.NopCloser(r), nil }

func gunzip(r io.Reader) (io.ReadCloser, error) { return gzip.NewReader(r) }

func unzstd(r io.Reader) (io.ReadCloser, error) {
	d, err := zstd.NewReader(r, zstd.WithDecoderMaxWindow(maxZstdWindow))
	if err != nil {
		return nil, err
	}
	return d.IOReadCloser(), nil
}

// cancelReader fails once ctx ends. A pass reads each tar header and the
// stored content of each entry through it, so a cancel stops the pass
// within an entry, whatever work the entries of an image make, but for the
// zeros of a sparse file's holes, which cancelWriter stops.
type cancelReader struct {
	ctx context.Context
	r   io.Reader
}

func (c cancelReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// cancelWriter fails once ctx ends. The image is written through it, so a
// cancel also stops the copy of a sparse file's holes, whose zeros tar makes
// without a read of the layer.
type cancelWriter struct {
	ctx context.Context
	w   io.WriterAt
}

func (c cancelWriter) WriteAt(p []byte, off int64) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.w.WriteAt(p, off)
}

// byteBudget bounds the bytes that the layers of one pass hold uncompressed.
type byteBudget struct {
	left, max int64
}

// reader returns r, which fails once the readers of b read more than b.max
// bytes in all.
func (b *byteBudget) reader(r io.Reader) io.Reader {
	return &budgetReader{r: r, budget: b}
}

type budgetReader struct {
	r      io.Reader
	budget *byteBudget
}

func (br *budgetReader) Read(p []byte) (int, error) {
	n, err := br.r.Read(p)
	if br.budget.left -= int64(n); br.budget.left < 0 {
		return n, fmt.Errorf("the uncompressed layers hold more than %d bytes", br.budget.max)
	}
	return n, err
}
