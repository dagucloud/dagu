// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"github.com/opencontainers/go-digest"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/image"
)

// The space in use on a host is that of its images, as the store measures
// them, and of its sandboxes, as their size files tell (Spec 117, "Disk
// Space"). Owners measure a sandbox when it is saved or stops, and every
// measureInterval while it runs, so that what it writes counts and no step
// waits for a walk of its files. Deletions for age and for space run
// under disk.lock, which an owner also holds from the check that the image
// of a new sandbox is stored until its record names that image: an image
// that a record names is never deleted.

// space is the disk space of the sandboxes and the images of a host.
type space struct {
	host   string
	images *image.Store
	limits limits
}

// usage is what takes space on a host.
type usage struct {
	images []image.Image
	// named holds the named sandboxes that Dagu may delete.
	named []box
	// kept holds the named sandboxes that only a person deletes.
	kept []box
	// needs counts the sandboxes that need each image.
	needs map[digest.Digest]int
	total int64
}

// box is a sandbox on a host.
type box struct {
	dir string
	// name is <namespace>/<name> for a named sandbox.
	name   string
	digest digest.Digest
	size   int64
	used   time.Time
}

// diskFullError tells that the space in use stays at or over max_disk
// after the deletions.
type diskFullError struct {
	used, max int64
	kept      []box
}

func (e *diskFullError) Error() string {
	msg := fmt.Sprintf("the images and sandboxes of this host take %s, and sandbox.max_disk is %s: Dagu deleted every stopped named sandbox, and every image that neither a sandbox nor this step needs",
		formatBytes(e.used), formatBytes(e.max))
	if len(e.kept) == 0 {
		return msg
	}
	names := make([]string, len(e.kept))
	for i, b := range e.kept {
		names[i] = fmt.Sprintf("%s (%s)", b.name, formatBytes(b.size))
	}
	return msg + ". Only a person can delete the named sandboxes in which a person opened a shell: " + strings.Join(names, ", ")
}

// locked runs fn while the process holds disk.lock.
func (s space) locked(ctx context.Context, fn func() error) error {
	unlock, err := lockWait(ctx, newLock(filepath.Join(s.host, diskLockFile)))
	if err != nil {
		return err
	}
	defer unlock()
	return fn()
}

// cleanup deletes what keep_unused allows no longer, and what deletions
// that did not finish left behind. Deletions for space wait until Dagu
// makes a sandbox or adds an image. The caller holds disk.lock.
func (s space) cleanup(ctx context.Context) error {
	trash := filepath.Join(s.host, trashDir)
	if err := sandbox.RemoveAll(trash); err != nil {
		return err
	}
	u, err := s.usage("")
	if err != nil {
		return err
	}
	return s.expire(ctx, u, time.Now().Add(-s.limits.KeepUnused))
}

// usage returns what takes space on the host. The files of the sandbox in
// skip count not, but it still needs its image.
func (s space) usage(skip string) (*usage, error) {
	images, err := s.images.List()
	if err != nil {
		return nil, err
	}
	u := &usage{images: images, needs: map[digest.Digest]int{}}
	for _, img := range images {
		u.total += img.Size
	}
	named, err := boxesIn(filepath.Join(s.host, namedDir))
	if err != nil {
		return nil, err
	}
	runs, err := boxesIn(filepath.Join(s.host, runsDir))
	if err != nil {
		return nil, err
	}
	for i, dir := range slices.Concat(named, runs) {
		b, kept, err := readBox(dir)
		if err != nil {
			return nil, err
		}
		if b.digest != "" {
			u.needs[b.digest]++
		}
		if dir == skip {
			continue
		}
		u.total += b.size
		if i >= len(named) {
			// The end of its run deletes a sandbox of a run.
			continue
		}
		b.name = filepath.Base(filepath.Dir(dir)) + "/" + filepath.Base(dir)
		if kept {
			u.kept = append(u.kept, b)
		} else {
			u.named = append(u.named, b)
		}
	}
	slices.SortFunc(u.named, func(a, b box) int { return a.used.Compare(b.used) })
	slices.SortFunc(u.images, func(a, b image.Image) int { return a.LastUsed.Compare(b.LastUsed) })
	return u, nil
}

// boxesIn returns the folders two levels below dir, which hold the named
// sandboxes by namespace, or the sandboxes of runs by run.
func boxesIn(dir string) ([]string, error) {
	groups, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var boxes []string
	for _, g := range groups {
		if !g.IsDir() {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(dir, g.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.IsDir() {
				boxes = append(boxes, filepath.Join(dir, g.Name(), e.Name()))
			}
		}
	}
	return boxes, nil
}

// readBox returns the sandbox in dir, and whether a person opened a shell
// in it. A sandbox that was never measured is measured now.
func readBox(dir string) (box, bool, error) {
	b := box{dir: dir, used: lastUse(dir)}
	data, err := os.ReadFile(filepath.Join(dir, settingsFile)) //nolint:gosec // in the folder of the sandbox
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return box{}, false, err
	default:
		var r record
		if err := json.Unmarshal(data, &r); err != nil {
			return box{}, false, fmt.Errorf("read %s: %w", filepath.Join(dir, settingsFile), err)
		}
		b.digest = r.Digest
	}
	data, err = os.ReadFile(filepath.Join(dir, sizeFile)) //nolint:gosec // in the folder of the sandbox
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if b.size, err = sandbox.DiskUsage(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return box{}, false, err
		}
	case err != nil:
		return box{}, false, err
	default:
		if b.size, err = strconv.ParseInt(string(data), 10, 64); err != nil {
			return box{}, false, fmt.Errorf("read %s: %w", filepath.Join(dir, sizeFile), err)
		}
	}
	kept, err := isKept(dir)
	return b, kept, err
}

// expire deletes the stopped named sandboxes that no step used since
// before, and then the images that no sandbox needs and none used since
// before.
func (s space) expire(ctx context.Context, u *usage, before time.Time) error {
	for _, b := range slices.Clone(u.named) {
		if !b.used.Before(before) {
			break
		}
		if err := s.deleteBox(u, b); err != nil {
			return err
		}
	}
	for _, img := range slices.Clone(u.images) {
		if !img.LastUsed.Before(before) {
			break
		}
		if u.needs[img.Digest] == 0 {
			if err := s.deleteImage(ctx, u, img); err != nil {
				return err
			}
		}
	}
	return nil
}

// fit deletes images that no sandbox needs, and then stopped named
// sandboxes, each in the order of their last use, until the space in use is
// below max_disk. It never deletes the image keep.
func (s space) fit(ctx context.Context, u *usage, keep digest.Digest) error {
	for u.total >= s.limits.MaxDisk {
		i := slices.IndexFunc(u.images, func(img image.Image) bool {
			return u.needs[img.Digest] == 0 && img.Digest != keep
		})
		switch {
		case i >= 0:
			if err := s.deleteImage(ctx, u, u.images[i]); err != nil {
				return err
			}
		case len(u.named) > 0:
			if err := s.deleteBox(u, u.named[0]); err != nil {
				return err
			}
		default:
			return &diskFullError{used: u.total, max: s.limits.MaxDisk, kept: u.kept}
		}
	}
	return nil
}

func (s space) deleteImage(ctx context.Context, u *usage, img image.Image) error {
	if err := s.images.Delete(ctx, img.Digest); err != nil {
		return err
	}
	u.images = slices.DeleteFunc(u.images, func(i image.Image) bool { return i.Digest == img.Digest })
	u.total -= img.Size
	return nil
}

// deleteBox deletes the named sandbox b unless it runs or starts, or a
// person opened a shell in it meanwhile, and leaves it out of u.
func (s space) deleteBox(u *usage, b box) error {
	u.named = slices.DeleteFunc(u.named, func(n box) bool { return n.dir == b.dir })
	deleted, err := deleteIdle(s.host, b.dir)
	if err != nil || !deleted {
		return err
	}
	u.total -= b.size
	if b.digest != "" {
		u.needs[b.digest]--
	}
	return nil
}

// deleteIdle deletes the sandbox in dir if no owner runs or starts for it
// and no person opened a shell in it, and reports whether it did. The folder moves to trash/
// at once, while the process holds the locks of the sandbox, so that a
// process that waits for one sees that the folder moved.
func deleteIdle(host, dir string) (bool, error) {
	for _, name := range []string{startLockFile, ownerLockFile} {
		lock := flock.New(filepath.Join(dir, name), flock.SetFlag(os.O_RDWR))
		ok, err := lock.TryLock()
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// No process ever took it, and one that makes it now finds that
			// the folder moved.
			continue
		case err != nil || !ok:
			return false, err
		}
		defer func() { _ = lock.Close() }()
	}
	if kept, err := isKept(dir); err != nil || kept {
		return false, err
	}
	trash := filepath.Join(host, trashDir)
	if err := os.MkdirAll(trash, dirMode); err != nil {
		return false, err
	}
	gone := filepath.Join(trash, rand.Text())
	if err := os.Rename(dir, gone); err != nil {
		return false, err
	}
	return true, sandbox.RemoveAll(gone)
}

// measure records the bytes that the sandbox takes on the disk of the
// host, unless it took as many when it was last measured.
func (o *owner) measure() {
	n, err := sandbox.DiskUsage(o.cfg.Dir)
	if err != nil {
		o.log.Printf("measure the sandbox: %v", err)
		return
	}
	if o.machine != nil {
		n += o.machine.Scratch()
	}
	if n == o.size {
		return
	}
	if err := fileutil.WriteFileAtomic(filepath.Join(o.cfg.Dir, sizeFile), []byte(strconv.FormatInt(n, 10)), fileMode); err != nil {
		o.log.Printf("measure the sandbox: %v", err)
		return
	}
	o.size = n
}

// markUsed records that a step uses the sandbox and its image now.
func (o *owner) markUsed() {
	path := filepath.Join(o.cfg.Dir, usedFile)
	now := time.Now()
	err := os.Chtimes(path, now, now)
	if errors.Is(err, fs.ErrNotExist) {
		err = os.WriteFile(path, nil, fileMode)
	}
	if err == nil {
		err = o.images.Touch(o.img.Digest)
	}
	if err != nil {
		o.log.Printf("record the use of the sandbox: %v", err)
	}
}

// lastUse returns when a step last used the sandbox in dir, or the zero
// time if none did.
func lastUse(dir string) time.Time {
	info, err := os.Stat(filepath.Join(dir, usedFile))
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

// isKept reports whether a person opened a shell in the sandbox in dir.
func isKept(dir string) (bool, error) {
	_, err := os.Lstat(filepath.Join(dir, keptFile))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
