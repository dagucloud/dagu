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
//	locks/pull                  held by the pull that downloads an image, from
//	                            the check of the space until its caller has
//	                            recorded the use of the image, so that one
//	                            image downloads at a time
//	locks/refs                  held while a record of refs changes, and while
//	                            an image is deleted
//	tmp/<lock>                  the work of the holder of locks/<lock>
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

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/sandbox"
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
	// pullLock names the lock, and the work, of the pull that downloads.
	pullLock = "pull"

	dirMode  = 0o700
	fileMode = 0o600

	// lockPoll is how often a process checks whether a lock that another
	// one holds came free.
	lockPoll = 100 * time.Millisecond

	// maxDownloads is how many layers of an image download at once.
	maxDownloads = 4
)

// Store keeps images in a directory, once per digest. Processes can share a
// store, which downloads one image at a time over all of them.
type Store struct {
	dir       string
	maxSize   int64
	blockSize int64
	// transport reaches registries, and is http.DefaultTransport if nil.
	transport *http.Transport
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

// Tagged is a stored image with the references that name it.
type Tagged struct {
	Image
	// Names are the references that name the image, as people write them,
	// such as node:26, sorted. A reference names one image at a time, so
	// an image can have none.
	Names []string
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
	// Room, when set, makes space for the image once the pull has its turn
	// to download, before it downloads anything. Its error ends the pull.
	Room func(context.Context) error
	// OnPull, when set, is called when Get starts to download the image, and
	// when it waits for its turn while another Get downloads.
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
	// Waits tells that Get waits for its turn, and downloads nothing yet.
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
//
// One Get downloads at a time, also over processes: a Get that lacks its
// image waits for its turn while another one has it. The turn lasts after
// Get returns, until the caller calls endTurn, so that the caller can record
// its use of the image before the Room of the next download sees the image
// as unused. An image that the store has needs no turn. Once Get succeeds,
// the caller calls endTurn once.
func (s *Store) Get(ctx context.Context, ref string, opts PullOptions) (_ Image, endTurn func() error, _ error) {
	named, err := parseRef(ref)
	if err != nil {
		return Image{}, nil, err
	}
	img, err := s.find(named)
	switch {
	case err == nil:
		return img, noTurn, nil
	case !errors.Is(err, fs.ErrNotExist):
		return Image{}, nil, err
	}
	img, endTurn, err = s.pull(ctx, named, opts)
	if err != nil {
		return Image{}, nil, pullError{fmt.Errorf("pull %s: %w", named, err)}
	}
	return img, endTurn, nil
}

// noTurn ends the turn of a Get that took none.
func noTurn() error { return nil }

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
// named names it. It returns the end of its turn to download.
func (s *Store) pull(ctx context.Context, named reference.Named, opts PullOptions) (Image, func() error, error) {
	// Over HTTP/1.1, which the transport speaks, each layer that downloads
	// at once has a connection of its own. Over HTTP/2, they would share
	// one, which makes them together as slow as one of them where the
	// speed of a connection is limited.
	reg, err := connect(ctx, named, opts.Login, sandbox.BoundSilence(s.transport, s.silence))
	if err != nil {
		return Image{}, nil, err
	}
	remote, err := reg.resolve(ctx, named)
	if err != nil {
		return Image{}, nil, err
	}
	img, err := s.load(remote.digest)
	endTurn := noTurn
	if errors.Is(err, fs.ErrNotExist) {
		img, endTurn, err = s.storeInTurn(ctx, named, reg, remote, opts)
	}
	if err != nil {
		return Image{}, nil, err
	}
	if err := s.setRef(ctx, named, img.Digest); err != nil {
		return Image{}, nil, errors.Join(err, endTurn())
	}
	return img, endTurn, nil
}

// storeInTurn stores the image remote of named in its turn, unless the Get
// whose turn came before stored it, and returns the end of the turn. A
// failure ends the turn at once.
func (s *Store) storeInTurn(ctx context.Context, named reference.Named, reg *registry, remote *remoteImage, opts PullOptions) (_ Image, endTurn func() error, err error) {
	size := downloadSize(remote.layers)
	if size > s.maxSize {
		return Image{}, nil, fmt.Errorf("the layers have more than %d bytes", s.maxSize)
	}
	report := func(waits bool) {
		if opts.OnPull != nil {
			opts.OnPull(Pull{Reference: named.String(), Digest: remote.digest, Size: size, Waits: waits})
		}
	}
	unlock, err := lock(ctx, filepath.Join(s.dir, locksDir, pullLock), func() { report(true) })
	if err != nil {
		return Image{}, nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, unlock())
		}
	}()
	img, err := s.load(remote.digest)
	if !errors.Is(err, fs.ErrNotExist) {
		return img, unlock, err
	}
	if opts.Room != nil {
		if err := opts.Room(ctx); err != nil {
			return Image{}, nil, err
		}
	}
	report(false)
	progress := io.Discard
	if opts.OnProgress != nil {
		progress = sandbox.NewProgress(named.String(), size, opts.OnProgress)
	}
	img, err = s.store(ctx, reg, remote, progress)
	return img, unlock, err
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
// downloads. The caller holds the turn to download.
func (s *Store) store(ctx context.Context, reg *registry, remote *remoteImage, progress io.Writer) (_ Image, err error) {
	work := filepath.Join(s.dir, tmpDir, pullLock)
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
	// Read before the rename: once in place, the image can go at once by a
	// deletion, which its user, not the pull, then meets.
	img, err := s.read(remote.digest, work)
	if err != nil {
		return Image{}, err
	}
	dir := s.path(imagesDir, remote.digest)
	if err := os.Rename(work, dir); err != nil { //nolint:gosec // path is built from the store's own layout
		return Image{}, err
	}
	if err := fileutil.SyncDir(filepath.Dir(dir)); err != nil {
		return Image{}, err
	}
	return img, nil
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
	return s.read(d, s.path(imagesDir, d))
}

// read returns the image of d whose files are in dir, as the store has it
// once dir is in its place.
func (s *Store) read(d digest.Digest, dir string) (Image, error) {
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
	info, err := os.Stat(filepath.Join(dir, rootFSFile)) //nolint:gosec // path is built from the store's own layout
	if err != nil {
		return Image{}, err
	}
	return Image{
		Digest:   d,
		RootFS:   filepath.Join(s.path(imagesDir, d), rootFSFile),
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
	return s.images()
}

// Read returns the images of the store in dir, ordered by digest, with the
// references that name them. Unlike Open and List, it changes nothing in
// dir and waits for no lock, so that it answers while an image downloads.
// It leaves out an image that a deletion removes meanwhile. A store that
// does not exist holds no image.
func Read(dir string) ([]Tagged, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	s := &Store{dir: dir}
	images, err := s.images()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	names, err := s.names()
	if err != nil {
		return nil, err
	}
	tagged := make([]Tagged, len(images))
	for i, img := range images {
		tagged[i] = Tagged{Image: img, Names: names[img.Digest]}
	}
	return tagged, nil
}

// images returns the stored images, ordered by digest, and leaves out one
// that a deletion removes meanwhile.
func (s *Store) images() ([]Image, error) {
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

// names returns the references that name each image, as people write
// them, sorted.
func (s *Store) names() (map[digest.Digest][]string, error) {
	dir := filepath.Join(s.dir, refsDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	names := map[digest.Digest][]string{}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(dir, e.Name())) //nolint:gosec // path is built from the store's own layout
		if errors.Is(err, fs.ErrNotExist) {
			// Forgotten since ReadDir.
			continue
		}
		if err != nil {
			return nil, err
		}
		// A record that cannot be read names no image; Get reports it for
		// its reference.
		var rec refRecord
		if json.Unmarshal(data, &rec) != nil {
			continue
		}
		named, err := reference.ParseNormalizedNamed(rec.Reference)
		if err != nil {
			continue
		}
		names[rec.Digest] = append(names[rec.Digest], reference.FamiliarString(named))
	}
	for _, list := range names {
		slices.Sort(list)
	}
	return names, nil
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
// that named it. It never waits for a download. Deleting an image that the
// store lacks does nothing.
func (s *Store) Delete(ctx context.Context, d digest.Digest) (err error) {
	if err := d.Validate(); err != nil {
		return err
	}
	work, unlock, err := s.lockRefs(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	// The rename makes the image vanish at once, also when the removal stops
	// half way.
	if err := os.Rename(s.path(imagesDir, d), work); err != nil && !errors.Is(err, fs.ErrNotExist) { //nolint:gosec // path is built from the store's own layout
		return err
	}
	if err := os.RemoveAll(work); err != nil { //nolint:gosec // path is built from the store's own layout
		return err
	}
	return s.forget(d)
}

// setRef records that named names the image of digest d, unless a deletion
// removed the image meanwhile: it would have removed the record too. The
// record is written at the work path of the lock of refs and then moved in
// place, so that refs holds only whole records.
func (s *Store) setRef(ctx context.Context, named reference.Named, d digest.Digest) (err error) {
	rec, err := json.Marshal(refRecord{Reference: named.String(), Digest: d})
	if err != nil {
		return err
	}
	work, unlock, err := s.lockRefs(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	if _, err := os.Stat(s.path(imagesDir, d)); err != nil { //nolint:gosec // path is built from the store's own layout
		return ignoreNotExist(err)
	}
	defer func() { err = errors.Join(err, ignoreNotExist(os.Remove(work))) }() //nolint:gosec // path is built from the store's own layout
	if err := writeSynced(work, rec); err != nil {
		return err
	}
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

// forget removes the records of the references that name d. The caller
// holds the lock of refs, which keeps a pull from replacing a record between
// its read and its removal, which would remove the record of another image.
func (s *Store) forget(d digest.Digest) error {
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

// sweep removes the work of pulls, deletions, and records whose process
// ended before they finished.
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

// lockRefs takes the lock of refs, and returns the path of its work, which
// no longer exists.
func (s *Store) lockRefs(ctx context.Context) (work string, unlock func() error, err error) {
	unlock, err = lock(ctx, filepath.Join(s.dir, locksDir, refsDir), nil)
	if err != nil {
		return "", nil, err
	}
	work = filepath.Join(s.dir, tmpDir, refsDir)
	if err := os.RemoveAll(work); err != nil { //nolint:gosec // path is built from the store's own layout
		return "", nil, errors.Join(err, unlock())
	}
	return work, unlock, nil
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
