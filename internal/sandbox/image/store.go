// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package image keeps the images of sandboxes. It pulls an OCI image from
// its registry without a container runtime, and stores the image's files,
// with their owners and modes, as one read-only EROFS file. gVisor mounts the
// file as the root of a sandbox, and the Linux VM on a Mac as a disk.
//
// A store is a directory:
//
//	images/<algorithm>-<hex>/   an image, which appears complete by a rename
//	    rootfs.erofs            its files
//	    image.json              its environment; its time of change is the
//	                            last use of the image
//	refs/<hash>                 the digest that a reference named last
//	locks/<algorithm>-<hex>     held while a pull or a deletion of the digest runs
//	locks/refs                  held while a record of refs changes
//	tmp/<algorithm>-<hex>       the work of that pull or deletion
package image

import (
	"context"
	"crypto/sha256"
	_ "crypto/sha512" // registers the digest algorithms sha384 and sha512
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/distribution/reference"
	"github.com/gofrs/flock"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"golang.org/x/sync/errgroup"
)

const (
	imagesDir  = "images"
	refsDir    = "refs"
	locksDir   = "locks"
	tmpDir     = "tmp"
	rootFSFile = "rootfs.erofs"
	configFile = "image.json"

	dirMode  = 0o700
	fileMode = 0o600

	// lockPoll is how often a process checks whether another one has
	// finished with a digest.
	lockPoll = 100 * time.Millisecond

	// maxDownloads is how many layers of an image download at once.
	maxDownloads = 4
)

// Store keeps images in a directory, once per digest. Processes can share a
// store; one that needs an image that another is pulling waits for it.
type Store struct {
	dir       string
	maxSize   int64
	blockSize int64
	// transport reaches registries, and is registryTransport if nil.
	transport http.RoundTripper
	// silence is how long a registry may send nothing before a pull fails.
	silence time.Duration
}

// Image is an image in a store.
type Image struct {
	// Digest is the digest of the image's manifest for the host's platform.
	Digest digest.Digest
	// RootFS is the absolute path of the EROFS file that holds the image's
	// files, to mount read-only.
	RootFS string
	// Env holds the image's environment variables, as NAME=value.
	Env []string
	// Size is the space that the image takes in the store, in bytes.
	Size int64
	// LastUsed is when a sandbox last used the image, by Touch, or else
	// when it was stored.
	LastUsed time.Time
}

// Login is the credential for the registry of a reference.
type Login struct {
	Username string
	Password string
}

// PullOptions are what a pull needs beyond the reference.
type PullOptions struct {
	// Login authenticates to the registry. Without it, a pull is anonymous.
	Login Login
	// OnPull, when set, is called when Get starts to download the image, and
	// when it waits for another Get or Delete of the image to finish.
	OnPull func(Pull)
	// OnProgress, when set, gets a text now and then that tells how far the
	// download is. It is called before Get returns, one call at a time, but
	// from other goroutines.
	OnProgress func(text string)
}

// Pull describes a download of an image.
type Pull struct {
	// Reference is the reference in its full form, such as
	// docker.io/library/node:22.
	Reference string
	Digest    digest.Digest
	// Size is the size of the layers to download, in bytes.
	Size int64
	// Waits tells that Get waits, and does not download the image itself.
	Waits bool
}

// imageConfig is what image.json holds.
type imageConfig struct {
	Env []string `json:"env"`
}

// refRecord is what a file of refs holds.
type refRecord struct {
	Reference string        `json:"reference"`
	Digest    digest.Digest `json:"digest"`
}

// Open returns the store in dir, and makes the directory if it is missing.
// What a pull downloads and the file system of the image that it stores take
// at most maxSize bytes together, as both are in dir until the pull ends. The
// layers hold at most maxSize bytes uncompressed. Open fails on Windows,
// where sandboxes do not run.
func Open(dir string, maxSize int64) (*Store, error) {
	if runtime.GOOS == "windows" {
		// A store removes lock files that it holds open, which Windows
		// refuses.
		return nil, errors.New("the image store does not run on Windows")
	}
	if maxSize <= 0 {
		return nil, fmt.Errorf("the size limit %d is not positive", maxSize)
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	for _, sub := range []string{imagesDir, refsDir, locksDir, tmpDir} {
		if err := os.MkdirAll(filepath.Join(dir, sub), dirMode); err != nil {
			return nil, err
		}
	}
	return &Store{dir: dir, maxSize: maxSize, blockSize: blockSize(), silence: sandbox.MaxSilence}, nil
}

// blockSize returns the block size of the images. gVisor reads an image
// only when its blocks are a multiple of the host's pages, and Linux only
// when they are no larger than its own pages, so on Linux they are the
// host's pages. On a Mac, they are 4 KiB, the pages of the Linux VM that
// mounts the image.
func blockSize() int64 {
	if runtime.GOOS == "linux" {
		return int64(os.Getpagesize())
	}
	return 4096
}

// Get returns the image that ref names, for Linux on the host's CPU
// architecture. It pulls the image only when the store lacks the image that
// ref named when Get last pulled it, so a tag that moves in the registry
// changes nothing until that image is deleted.
func (s *Store) Get(ctx context.Context, ref string, opts PullOptions) (Image, error) {
	named, err := parseRef(ref)
	if err != nil {
		return Image{}, err
	}
	img, err := s.find(named)
	if !errors.Is(err, fs.ErrNotExist) {
		return img, err
	}
	img, err = s.pull(ctx, named, opts)
	if err != nil {
		return Image{}, pullError{fmt.Errorf("pull %s: %w", named, err)}
	}
	return img, nil
}

// Find returns the stored image that Get returns for ref, without a pull.
// Its error wraps fs.ErrNotExist when Get would pull.
func (s *Store) Find(ref string) (Image, error) {
	named, err := parseRef(ref)
	if err != nil {
		return Image{}, err
	}
	return s.find(named)
}

// parseRef returns the reference ref, with the tag latest if it names
// none.
func parseRef(ref string) (reference.Named, error) {
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return nil, fmt.Errorf("image reference %q: %w", ref, err)
	}
	return reference.TagNameOnly(named), nil
}

// maxMessage bounds the message of an error of a pull. The message can quote
// names, types, and URLs that an image or a registry chose, which can take
// megabytes. A path of an image fits whole.
const maxMessage = 8 << 10

// pullError is an error of a pull whose message keeps its start and its end
// within maxMessage bytes.
type pullError struct{ err error }

func (e pullError) Error() string {
	msg := e.err.Error()
	if len(msg) <= maxMessage {
		return msg
	}
	const gap = " ... "
	keep := (maxMessage - len(gap)) / 2
	// A cut can split a character, whose rest is dropped.
	return strings.ToValidUTF8(msg[:keep], "") + gap + strings.ToValidUTF8(msg[len(msg)-keep:], "")
}

func (e pullError) Unwrap() error { return e.err }

// find returns the stored image of named: the image of its digest, or the
// one that it named last.
func (s *Store) find(named reference.Named) (Image, error) {
	if d, ok := named.(reference.Digested); ok {
		if img, err := s.load(d.Digest()); !errors.Is(err, fs.ErrNotExist) {
			return img, err
		}
	}
	data, err := os.ReadFile(s.refPath(named)) //nolint:gosec // path is built from the store's own layout
	if err != nil {
		return Image{}, err
	}
	var rec refRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return Image{}, fmt.Errorf("read the record of %s: %w", named, err)
	}
	return s.load(rec.Digest)
}

// pull stores the image of named, unless the store has it, and records that
// named names it.
func (s *Store) pull(ctx context.Context, named reference.Named, opts PullOptions) (_ Image, err error) {
	transport := s.transport
	if transport == nil {
		transport = registryTransport()
	}
	reg, err := connect(ctx, named, opts.Login, sandbox.BoundSilence(transport, s.silence))
	if err != nil {
		return Image{}, err
	}
	remote, err := reg.resolve(ctx, named)
	if err != nil {
		return Image{}, err
	}
	size := downloadSize(remote.layers)
	report := func(waits bool) {
		if opts.OnPull != nil {
			opts.OnPull(Pull{Reference: named.String(), Digest: remote.digest, Size: size, Waits: waits})
		}
	}

	// The lock is held until the record is written, so that a deletion of
	// the image, which forgets the records that name it, runs before the
	// record is written or after.
	unlock, err := lock(ctx, s.path(locksDir, remote.digest), func() { report(true) })
	if err != nil {
		return Image{}, err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	img, err := s.load(remote.digest)
	if errors.Is(err, fs.ErrNotExist) {
		if size > s.maxSize {
			return Image{}, fmt.Errorf("the layers have more than %d bytes", s.maxSize)
		}
		report(false)
		progress := io.Discard
		if opts.OnProgress != nil {
			progress = sandbox.NewProgress(named.String(), size, opts.OnProgress)
		}
		img, err = s.store(ctx, reg, remote, progress)
	}
	if err != nil {
		return Image{}, err
	}
	if err := s.setRef(ctx, named, img.Digest); err != nil {
		return Image{}, err
	}
	return img, nil
}

// downloadSize returns the bytes of the layers, or math.MaxInt64 when they
// have more, as the sizes that a manifest declares can overflow a sum.
func downloadSize(layers []ocispec.Descriptor) int64 {
	var size int64
	for _, l := range layers {
		if l.Size > math.MaxInt64-size {
			return math.MaxInt64
		}
		size += l.Size
	}
	return size
}

// store downloads and stores an image, and writes to progress what it
// downloads. The caller holds the lock of its digest.
func (s *Store) store(ctx context.Context, reg *registry, remote *remoteImage, progress io.Writer) (_ Image, err error) {
	if err := s.sweep(); err != nil {
		return Image{}, err
	}
	work := s.path(tmpDir, remote.digest)
	if err := os.RemoveAll(work); err != nil { //nolint:gosec // path is built from the store's own layout
		return Image{}, err
	}
	if err := os.Mkdir(work, dirMode); err != nil { //nolint:gosec // path is built from the store's own layout
		return Image{}, err
	}
	// Once the image is in place, work no longer exists.
	defer func() { err = errors.Join(err, os.RemoveAll(work)) }() //nolint:gosec // path is built from the store's own layout

	layers := make([]layer, len(remote.layers))
	downloads, downloadCtx := errgroup.WithContext(ctx)
	downloads.SetLimit(maxDownloads)
	for i, d := range remote.layers {
		path := filepath.Join(work, fmt.Sprintf("layer-%d", i))
		layers[i] = layer{path: path, mediaType: d.MediaType, digest: d.Digest, diffID: remote.config.RootFS.DiffIDs[i]}
		downloads.Go(func() error {
			if err := download(downloadCtx, reg, d, path, progress); err != nil {
				return fmt.Errorf("layer %d (%s): %w", i+1, d.Digest, err)
			}
			return nil
		})
	}
	if err := downloads.Wait(); err != nil {
		return Image{}, err
	}
	if err := s.writeImage(ctx, work, layers, downloadSize(remote.layers), remote.config.Config.Env); err != nil {
		return Image{}, err
	}
	for _, l := range layers {
		if err := os.Remove(l.path); err != nil { //nolint:gosec // path is built from the store's own layout
			return Image{}, err
		}
	}
	dir := s.path(imagesDir, remote.digest)
	if err := os.Rename(work, dir); err != nil { //nolint:gosec // path is built from the store's own layout
		return Image{}, err
	}
	if err := fileutil.SyncDir(filepath.Dir(dir)); err != nil {
		return Image{}, err
	}
	return s.load(remote.digest)
}

// download writes the blob of d to the new file path, and to progress.
func download(ctx context.Context, reg *registry, d ocispec.Descriptor, path string, progress io.Writer) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode) //nolint:gosec // path is built from the store's own layout
	if err != nil {
		return err
	}
	return errors.Join(reg.blob(ctx, d, io.MultiWriter(f, progress)), f.Close())
}

// writeImage writes the files and the config of an image to dir, durably.
// Its layers have layersSize bytes.
func (s *Store) writeImage(ctx context.Context, dir string, layers []layer, layersSize int64, env []string) error {
	f, err := os.OpenFile(filepath.Join(dir, rootFSFile), os.O_RDWR|os.O_CREATE|os.O_EXCL, fileMode) //nolint:gosec // path is built from the store's own layout
	if err != nil {
		return err
	}
	err = writeRootFS(ctx, f, layers, s.blockSize, layersSize, s.maxSize)
	if err == nil {
		err = fileutil.Sync(f)
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	config, err := json.Marshal(imageConfig{Env: env})
	if err != nil {
		return err
	}
	return fileutil.WriteFileAtomic(filepath.Join(dir, configFile), config, fileMode)
}

// load returns the stored image of d, or an error that wraps
// fs.ErrNotExist when the store lacks it.
func (s *Store) load(d digest.Digest) (Image, error) {
	if err := d.Validate(); err != nil {
		return Image{}, err
	}
	dir := s.path(imagesDir, d)
	configPath := filepath.Join(dir, configFile)
	data, err := os.ReadFile(configPath) //nolint:gosec // path is built from the store's own layout
	if err != nil {
		return Image{}, err
	}
	var config imageConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return Image{}, fmt.Errorf("read the config of %s: %w", d, err)
	}
	configInfo, err := os.Stat(configPath) //nolint:gosec // path is built from the store's own layout
	if err != nil {
		return Image{}, err
	}
	rootfs := filepath.Join(dir, rootFSFile)
	info, err := os.Stat(rootfs) //nolint:gosec // path is built from the store's own layout
	if err != nil {
		return Image{}, err
	}
	return Image{
		Digest:   d,
		RootFS:   rootfs,
		Env:      config.Env,
		Size:     sandbox.Allocated(info) + sandbox.Allocated(configInfo),
		LastUsed: configInfo.ModTime(),
	}, nil
}

// Touch records that a sandbox uses the image of digest d now. Its error
// wraps fs.ErrNotExist when the store lacks the image.
func (s *Store) Touch(d digest.Digest) error {
	if err := d.Validate(); err != nil {
		return err
	}
	now := time.Now()
	if err := os.Chtimes(filepath.Join(s.path(imagesDir, d), configFile), now, now); err != nil {
		return fmt.Errorf("the image %s: %w", d, err)
	}
	return nil
}

// List returns the stored images, ordered by digest. It first removes what
// pulls and deletions that did not finish left behind.
func (s *Store) List() ([]Image, error) {
	if err := s.sweep(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(s.dir, imagesDir))
	if err != nil {
		return nil, err
	}
	var images []Image
	for _, e := range entries {
		d, ok := parseName(e.Name())
		if !ok {
			continue
		}
		img, err := s.load(d)
		if errors.Is(err, fs.ErrNotExist) {
			// Deleted since ReadDir.
			continue
		}
		if err != nil {
			return nil, err
		}
		images = append(images, img)
	}
	slices.SortFunc(images, func(a, b Image) int { return strings.Compare(string(a.Digest), string(b.Digest)) })
	return images, nil
}

// Image returns the stored image of digest d, without a pull. Its error
// wraps fs.ErrNotExist when the store lacks the image.
func (s *Store) Image(d digest.Digest) (Image, error) {
	img, err := s.load(d)
	if err != nil {
		return Image{}, fmt.Errorf("the image %s: %w", d, err)
	}
	return img, nil
}

// Delete removes the image of digest d, and the records of the references
// that named it. It waits while the image is being pulled. Deleting an
// image that the store lacks does nothing.
func (s *Store) Delete(ctx context.Context, d digest.Digest) (err error) {
	if err := d.Validate(); err != nil {
		return err
	}
	unlock, err := lock(ctx, s.path(locksDir, d), nil)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	work := s.path(tmpDir, d)
	if err := os.RemoveAll(work); err != nil { //nolint:gosec // path is built from the store's own layout
		return err
	}
	// The rename makes the image vanish at once, also when the removal stops
	// half way.
	if err := os.Rename(s.path(imagesDir, d), work); err != nil && !errors.Is(err, fs.ErrNotExist) { //nolint:gosec // path is built from the store's own layout
		return err
	}
	if err := os.RemoveAll(work); err != nil { //nolint:gosec // path is built from the store's own layout
		return err
	}
	return s.forget(ctx, d)
}

// setRef records that named names the image of digest d. The caller holds
// the lock of d, so the record is written at the work path of d and then
// moved in place: refs holds only whole records, and sweep removes the
// record of a pull that ended before the move.
func (s *Store) setRef(ctx context.Context, named reference.Named, d digest.Digest) (err error) {
	rec, err := json.Marshal(refRecord{Reference: named.String(), Digest: d})
	if err != nil {
		return err
	}
	work := s.path(tmpDir, d)
	if err := os.RemoveAll(work); err != nil { //nolint:gosec // path is built from the store's own layout
		return err
	}
	defer func() { err = errors.Join(err, ignoreNotExist(os.Remove(work))) }() //nolint:gosec // path is built from the store's own layout
	if err := writeSynced(work, rec); err != nil {
		return err
	}
	unlock, err := s.lockRefs(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	return fileutil.ReplaceFileDurable(work, s.refPath(named))
}

// writeSynced writes data to a new file at path, durably.
func writeSynced(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode) //nolint:gosec // path is built from the store's own layout
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = fileutil.Sync(f)
	}
	return errors.Join(err, f.Close())
}

// forget removes the records of the references that name d. The lock of the
// records keeps a pull from replacing a record between its read and its
// removal, which would remove the record of another image.
func (s *Store) forget(ctx context.Context, d digest.Digest) (err error) {
	unlock, err := s.lockRefs(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	dir := filepath.Join(s.dir, refsDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(path) //nolint:gosec // path is built from the store's own layout
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		// A record that cannot be read is not this image's to remove; Get
		// reports it for its reference.
		var rec refRecord
		if json.Unmarshal(data, &rec) != nil || rec.Digest != d {
			continue
		}
		if err := ignoreNotExist(os.Remove(path)); err != nil {
			return err
		}
	}
	return nil
}

// sweep removes the work of pulls and deletions whose process ended before
// they finished.
func (s *Store) sweep() error {
	entries, err := os.ReadDir(filepath.Join(s.dir, tmpDir))
	if err != nil {
		return err
	}
	for _, e := range entries {
		unlock, ok, err := tryLock(filepath.Join(s.dir, locksDir, e.Name()))
		if err != nil {
			return err
		}
		if !ok {
			// Its process still runs.
			continue
		}
		if err := errors.Join(os.RemoveAll(filepath.Join(s.dir, tmpDir, e.Name())), unlock()); err != nil { //nolint:gosec // path is built from the store's own layout
			return err
		}
	}
	return nil
}

// lockRefs takes the lock of the records of refs.
func (s *Store) lockRefs(ctx context.Context) (unlock func() error, err error) {
	return lock(ctx, filepath.Join(s.dir, locksDir, refsDir), nil)
}

// lock takes the lock file at path, and waits while another holder has it.
// It calls waiting, when set, once before it waits.
func lock(ctx context.Context, path string, waiting func()) (unlock func() error, err error) {
	ticker := time.NewTicker(lockPoll)
	defer ticker.Stop()
	for first := true; ; first = false {
		unlock, ok, err := tryLock(path)
		if err != nil || ok {
			return unlock, err
		}
		if first && waiting != nil {
			waiting()
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

// tryLock takes the lock of the lock file at path without waiting, and
// reports whether it did. The returned function removes the lock file and
// then releases the lock, so a lock taken on a file that is no longer at
// path is released and taken again.
func tryLock(path string) (unlock func() error, ok bool, err error) {
	for {
		l := flock.New(path, flock.SetPermissions(fileMode))
		if ok, err := l.TryLock(); err != nil || !ok {
			return nil, false, err
		}
		held, err := l.Stat()
		if err != nil {
			return nil, false, errors.Join(err, l.Close())
		}
		current, err := os.Stat(path) //nolint:gosec // path is built from the store's own layout
		if err == nil && os.SameFile(held, current) {
			return func() error { return errors.Join(os.Remove(path), l.Close()) }, true, nil //nolint:gosec // path is built from the store's own layout
		}
		if err := errors.Join(ignoreNotExist(err), l.Close()); err != nil {
			return nil, false, err
		}
	}
}

func ignoreNotExist(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func (s *Store) refPath(named reference.Named) string {
	sum := sha256.Sum256([]byte(named.String()))
	return filepath.Join(s.dir, refsDir, hex.EncodeToString(sum[:]))
}

// path returns the path of the entry of d in the subdirectory sub.
func (s *Store) path(sub string, d digest.Digest) string {
	return filepath.Join(s.dir, sub, d.Algorithm().String()+"-"+d.Encoded())
}

// parseName returns the digest of an entry of the images directory.
func parseName(name string) (digest.Digest, bool) {
	algorithm, encoded, ok := strings.Cut(name, "-")
	if !ok {
		return "", false
	}
	d := digest.NewDigestFromEncoded(digest.Algorithm(algorithm), encoded)
	return d, d.Validate() == nil
}
