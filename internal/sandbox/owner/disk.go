// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/opencontainers/go-digest"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/clicache"
	"github.com/dagucloud/dagu/v2/internal/sandbox/image"
)

// The space in use on a host is that of its images, as the store measures
// them, and of its sandboxes, as their size files tell (Spec 117, "Disk
// Space"). Owners measure a sandbox when it is saved or stops, and every
// measureInterval while it runs, so that what it writes counts and no step
// waits for a walk of its files. Deletions for age and for space, and
// those of a person, run under disk.lock, which an owner also holds from
// the check that the image of a new sandbox is stored until its record
// names that image: an image that a record names is never deleted. One
// image downloads at a time on a host, in the turn of the image store. The
// space for it is made once its turn begins, so that it counts the images
// of the downloads before it, and the turn ends once the record of the new
// sandbox names the image, so that the next one does not delete it.
// disk.lock stays free while an image downloads. The builds of agent CLIs
// in clis/ take space too, and none is deleted while a step or a shell
// holds it.

// errNoRoom tells that the space in use is not below max_disk.
var errNoRoom = errors.New("the space in use on this host is not below sandbox.max_disk")

// cacheExpiry is how long Dagu keeps an image or a build of an agent CLI
// that no sandbox used. Both are caches, which Dagu downloads again.
const cacheExpiry = 14 * 24 * time.Hour

// space is the disk space of the sandboxes and the images of a host.
type space struct {
	host   string
	images *image.Store
	limits Limits
	// ns is the namespace of the step or the shell that needs the space,
	// and namespaces tells that namespaces are on, so that the command
	// that an error names names it.
	ns         Namespace
	namespaces bool
}

// usage is what takes space on a host.
type usage struct {
	images []image.Image
	builds []clicache.Stored
	// named holds the named sandboxes, the one that a step used the
	// longest ago first.
	named []box
	// needs counts the sandboxes that need each image.
	needs map[digest.Digest]int
	total int64
}

// box is a sandbox on a host.
type box struct {
	dir    string
	digest digest.Digest
	size   int64
	used   time.Time
}

// diskFullError tells that the space in use stays at or over max_disk
// after the deletions, which never delete a sandbox.
type diskFullError struct {
	used, max int64
	// newImage tells that the image of the new sandbox stayed, which no
	// sandbox needs.
	newImage bool
	// free holds the named sandboxes of the namespace that needs the space
	// that no step or shell uses, the largest first, and others is the
	// space of those of other namespaces. The error names only the former:
	// a deleted namespace has the name of one created again under its name.
	free   []box
	others int64
	// rm is the command that deletes a sandbox of the namespace, but its
	// name.
	rm string
}

func (e *diskFullError) Error() string {
	images := "each image that no sandbox needs"
	if e.newImage {
		images = "each image that neither a sandbox nor the new sandbox needs"
	}
	msg := fmt.Sprintf("the images, builds of agent CLIs, and sandboxes of this host take %s, and %s is %s: Dagu deleted %s and each build of an agent CLI that no step or shell uses, and never deletes a sandbox for space",
		sandbox.FormatSize(e.used), config.SandboxMaxDiskKey, sandbox.FormatSize(e.max), images)
	if len(e.free) > 0 {
		names := make([]string, len(e.free))
		for i, b := range e.free {
			names[i] = fmt.Sprintf("%s (%s)", filepath.Base(b.dir), sandbox.FormatSize(b.size))
		}
		msg += fmt.Sprintf(". The named sandboxes of this namespace that no step or shell uses are %s. Delete one on the page Sandboxes of the UI, or with %q",
			strings.Join(names, ", "), e.rm+" "+filepath.Base(e.free[0].dir))
	}
	if e.others > 0 {
		msg += ". Named sandboxes of other namespaces take " + sandbox.FormatSize(e.others)
	}
	return msg
}

// withDiskLock runs fn while the process holds disk.lock of host.
func withDiskLock(ctx context.Context, host string, fn func() error) error {
	unlock, err := lockWait(ctx, newLock(filepath.Join(host, diskLockFile)))
	if err != nil {
		return err
	}
	defer unlock()
	return fn()
}

// cleanup deletes the named sandboxes that no step and no shell used for
// keep_unused, if a person set it, the images and builds of agent CLIs
// that no sandbox used for cacheExpiry, and what deletions that did not
// finish left in trash/. Deletions for space wait until Dagu makes a
// sandbox or adds an image. The caller holds disk.lock.
func (s space) cleanup(ctx context.Context) error {
	trash := filepath.Join(s.host, trashDir)
	if err := sandbox.RemoveAll(trash); err != nil {
		return err
	}
	u, err := s.usage("")
	if err != nil {
		return err
	}
	now := time.Now()
	if s.limits.KeepUnused > 0 {
		if err := s.expireBoxes(u, now.Add(-s.limits.KeepUnused)); err != nil {
			return err
		}
	}
	return s.expireCaches(ctx, u, now.Add(-cacheExpiry))
}

// usage returns what takes space on the host. The files of the sandbox in
// skip count not, but it still needs its image.
func (s space) usage(skip string) (*usage, error) {
	images, err := s.images.List()
	if err != nil {
		return nil, err
	}
	builds, err := clicache.List(filepath.Join(s.host, clisDir))
	if err != nil {
		return nil, err
	}
	u := &usage{images: images, builds: builds, needs: map[digest.Digest]int{}}
	for _, img := range images {
		u.total += img.Size
	}
	for _, b := range builds {
		u.total += b.Size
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
		b, err := readBox(dir)
		if err != nil {
			return nil, fmt.Errorf("read the sandbox in %s: %w", dir, err)
		}
		if b.digest != "" {
			u.needs[b.digest]++
		}
		if dir == skip {
			continue
		}
		u.total += b.size
		if i < len(named) {
			// The end of its run deletes a sandbox of a run.
			u.named = append(u.named, b)
		}
	}
	slices.SortFunc(u.named, func(a, b box) int { return a.used.Compare(b.used) })
	slices.SortFunc(u.images, func(a, b image.Image) int { return a.LastUsed.Compare(b.LastUsed) })
	slices.SortFunc(u.builds, func(a, b clicache.Stored) int { return a.LastUsed.Compare(b.LastUsed) })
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

// readBox returns the sandbox in dir. A sandbox that was never measured is
// measured now.
func readBox(dir string) (box, error) {
	b := box{dir: dir, used: lastUse(dir)}
	data, err := os.ReadFile(filepath.Join(dir, settingsFile)) //nolint:gosec // in the folder of the sandbox
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return box{}, err
	default:
		var r record
		if err := json.Unmarshal(data, &r); err != nil {
			return box{}, fmt.Errorf("read %s: %w", settingsFile, err)
		}
		b.digest = r.Digest
	}
	b.size, err = readSize(filepath.Join(dir, sizeFile))
	if errors.Is(err, fs.ErrNotExist) {
		b.size, err = sandbox.DiskUsage(dir)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return box{}, err
	}
	return b, nil
}

// boxInUse reports whether a step or a shell uses the sandbox in dir, or
// waits for it, as its owner, if one lives, last recorded.
func boxInUse(dir string) (bool, error) {
	lives, err := ownerLives(dir)
	if err != nil || !lives {
		return false, err
	}
	data, err := os.ReadFile(filepath.Join(dir, stateFile)) //nolint:gosec // in the folder of the sandbox
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var s status
	if err := json.Unmarshal(data, &s); err != nil {
		return false, fmt.Errorf("read %s: %w", stateFile, err)
	}
	return len(s.Uses) > 0 || s.Shells > 0 || s.Waiting > 0, nil
}

// expireBoxes deletes the stopped named sandboxes that no step and no
// shell used since before.
func (s space) expireBoxes(u *usage, before time.Time) error {
	for _, b := range slices.Clone(u.named) {
		if !b.used.Before(before) {
			break
		}
		if err := s.deleteBox(u, b); err != nil {
			return err
		}
	}
	return nil
}

// expireCaches deletes the images that no sandbox needs and none used since
// before, and the builds of agent CLIs that no step or shell holds and none
// used since before.
func (s space) expireCaches(ctx context.Context, u *usage, before time.Time) error {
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
	for _, b := range slices.Clone(u.builds) {
		if !b.LastUsed.Before(before) {
			break
		}
		if err := s.deleteBuild(u, b); err != nil {
			return err
		}
	}
	return nil
}

// fit deletes images that no sandbox needs and builds of agent CLIs that no
// step or shell holds, in the order of their last use, until the space in
// use is below max_disk. It never deletes a sandbox, nor keep, the image of
// the new sandbox, or "" for none.
func (s space) fit(ctx context.Context, u *usage, keep digest.Digest) error {
	for u.total >= s.limits.MaxDisk {
		i := slices.IndexFunc(u.images, func(img image.Image) bool {
			return u.needs[img.Digest] == 0 && img.Digest != keep
		})
		switch {
		case len(u.builds) > 0 && (i < 0 || u.builds[0].LastUsed.Before(u.images[i].LastUsed)):
			if err := s.deleteBuild(u, u.builds[0]); err != nil {
				return err
			}
		case i >= 0:
			if err := s.deleteImage(ctx, u, u.images[i]); err != nil {
				return err
			}
		default:
			return s.fullError(u, keep)
		}
	}
	return nil
}

// fullError is the error of fit when the space in use stays at or over
// max_disk with u, and keep is the image of the new sandbox.
func (s space) fullError(u *usage, keep digest.Digest) error {
	e := &diskFullError{used: u.total, max: s.limits.MaxDisk, newImage: keep != "" && u.needs[keep] == 0, rm: "dagu sandbox rm"}
	if s.namespaces {
		e.rm += " --namespace " + s.ns.Name
	}
	for _, b := range u.named {
		if !s.ns.holds(s.host, b.dir) {
			e.others += b.size
			continue
		}
		inUse, err := boxInUse(b.dir)
		if err != nil {
			return fmt.Errorf("read the sandbox in %s: %w", b.dir, err)
		}
		if !inUse {
			e.free = append(e.free, b)
		}
	}
	slices.SortStableFunc(e.free, func(a, b box) int { return cmp.Compare(b.size, a.size) })
	return e
}

func (s space) deleteImage(ctx context.Context, u *usage, img image.Image) error {
	if err := s.images.Delete(ctx, img.Digest); err != nil {
		return err
	}
	u.images = slices.DeleteFunc(u.images, func(i image.Image) bool { return i.Digest == img.Digest })
	u.total -= img.Size
	return nil
}

// deleteBuild deletes the build b of an agent CLI unless a step or a shell
// holds it or used it since u was read, and leaves it out of u.
func (s space) deleteBuild(u *usage, b clicache.Stored) error {
	u.builds = slices.DeleteFunc(u.builds, func(n clicache.Stored) bool { return n.SHA256 == b.SHA256 })
	gone, err := clicache.Remove(filepath.Join(s.host, clisDir), b)
	if err != nil {
		return err
	}
	if gone {
		u.total -= b.Size
	}
	return nil
}

// deleteBox deletes the named sandbox b unless an owner runs, starts, or
// ends in it, and leaves it out of u.
func (s space) deleteBox(u *usage, b box) error {
	u.named = slices.DeleteFunc(u.named, func(n box) bool { return n.dir == b.dir })
	removed, err := removeFolder(s.host, b.dir)
	switch {
	case errors.Is(err, errFolderGone):
		// Something besides Dagu removed it, and it takes no space either.
	case err != nil:
		return err
	case removed == nil:
		return nil
	}
	u.total -= b.size
	if b.digest != "" {
		u.needs[b.digest]--
	}
	return nil
}

// FetchCLI returns b, a build of the agent CLI name at version, for a step,
// a shell, or a sign-in of the namespace ns that is about to use it, as
// clicache.Fetch does in the folder of the builds of host. When it downloads
// b, it brings the space in use on host below sandbox.max_disk before, and
// again with b, which it removes when it does not fit.
func FetchCLI(ctx context.Context, host Host, ns Namespace, name, version string, b agentcli.Build, log io.Writer) (*clicache.Held, error) {
	return clicache.Fetch(ctx, filepath.Join(host.Dir, clisDir), name, version, b, func(ctx context.Context) error {
		return makeRoom(ctx, host, ns)
	}, log)
}

// PrefetchCLI downloads b, a build of the agent CLI name at version, to host
// for a step that may need it soon. Since the step may not, b takes no space
// from anything else: PrefetchCLI deletes nothing for it, and fails when the
// space in use with b is not below sandbox.max_disk. It does not hold b, so b
// goes before a sandbox does when Dagu needs space.
func PrefetchCLI(ctx context.Context, host Host, name, version string, b agentcli.Build, log io.Writer) error {
	held, err := clicache.Fetch(ctx, filepath.Join(host.Dir, clisDir), name, version, b, func(ctx context.Context) error {
		return checkRoom(ctx, host)
	}, log)
	if err != nil {
		return err
	}
	return held.Release()
}

// FindCLI returns b, a build of the agent CLI name, as clicache.Find does in
// the folder of the builds of host.
func FindCLI(host Host, name string, b agentcli.Build) (*clicache.Held, error) {
	return clicache.Find(filepath.Join(host.Dir, clisDir), name, b)
}

// makeRoom brings the space in use on host below sandbox.max_disk, as Dagu
// adds a build of an agent CLI for a step, a shell, or a sign-in of the
// namespace ns.
func makeRoom(ctx context.Context, host Host, ns Namespace) error {
	return withUsage(ctx, host, ns, func(disk space, u *usage) error {
		return disk.fit(ctx, u, "")
	})
}

// checkRoom fails unless the space in use on host is below sandbox.max_disk.
func checkRoom(ctx context.Context, host Host) error {
	return withUsage(ctx, host, Namespace{}, func(disk space, u *usage) error {
		if u.total >= disk.limits.MaxDisk {
			return errNoRoom
		}
		return nil
	})
}

// withUsage runs fn with what takes space on host, for a step or a shell of
// the namespace ns, while the process holds disk.lock.
func withUsage(ctx context.Context, host Host, ns Namespace, fn func(space, *usage) error) error {
	lim, err := host.Limits()
	if err != nil {
		return err
	}
	images, err := image.Open(filepath.Join(host.Dir, imagesDir), lim.MaxDisk)
	if err != nil {
		return err
	}
	disk := space{host: host.Dir, images: images, limits: lim, ns: ns, namespaces: host.Namespaces}
	return withDiskLock(ctx, host.Dir, func() error {
		u, err := disk.usage("")
		if err != nil {
			return err
		}
		return fn(disk, u)
	})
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
	info, err := os.Stat(filepath.Join(dir, usedFile)) // #nosec G703 -- in the folder of a sandbox of the host
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}
