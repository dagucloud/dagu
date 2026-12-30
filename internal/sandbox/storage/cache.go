// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/opencontainers/go-digest"

	"github.com/dagucloud/dagu/v3/internal/agentcli"
	"github.com/dagucloud/dagu/v3/internal/sandbox/clicache"
	"github.com/dagucloud/dagu/v3/internal/sandbox/image"
)

// The cache of a host is the images and the builds of agent CLIs that Dagu
// downloaded for its sandboxes, which it downloads again when a sandbox
// needs one (Spec 117, "Disk space"). A person deletes from it under
// disk.lock, as Dagu does for age and for space, so that an image that a
// record names is never deleted.

// CacheKind tells an image from a build of an agent CLI.
type CacheKind string

const (
	// CacheImage is the kind of an image.
	CacheImage CacheKind = "image"
	// CacheCLI is the kind of a build of an agent CLI.
	CacheCLI CacheKind = "cli"
)

// ErrCacheInUse is the error of a deletion of an image that a sandbox
// needs, or of a build of an agent CLI that a step or a shell uses. The
// text of the error names the sandboxes.
var ErrCacheInUse = errors.New("in use")

// CacheItem is an image or a build of an agent CLI that a host keeps.
type CacheItem struct {
	// ID is the digest of the image, or of the file of the build, such as
	// sha256:….
	ID   string
	Kind CacheKind
	// Names are the tags of an image as people write them, such as
	// node:26, or else none, or the name of an agent CLI with the version
	// that this release of Dagu pins its build at, such as "claude 2.1.0",
	// or else the name alone.
	Names []string
	// Size is the space that the item takes on the disk, in bytes.
	Size int64
	// LastUsed is when a sandbox, a step, or a shell used the item last,
	// or else when Dagu downloaded it.
	LastUsed time.Time
	// NeededBy are the sandboxes made from an image, stopped or not, which
	// keep it from deletion; none for a build of an agent CLI.
	NeededBy []CacheNeed
}

// CacheNeed is a sandbox that needs an image.
type CacheNeed struct {
	Namespace Namespace
	// Name is the name of a named sandbox, or empty for the sandbox of a
	// run or of a sign-in.
	Name string
}

// ListCache returns the images and the builds of agent CLIs that host
// keeps, the images first, each kind by name and then by ID. It takes no
// lock and measures no sandbox, so that it answers at once while sandboxes
// run and an image downloads, and it leaves out an item that goes
// meanwhile. It makes no folder.
func ListCache(ctx context.Context, host Host) ([]CacheItem, error) {
	images, err := image.Read(host.Images())
	if err != nil {
		return nil, err
	}
	builds, err := clicache.Read(filepath.Join(host.Dir, clisDir))
	if err != nil {
		return nil, err
	}
	needs := map[digest.Digest][]CacheNeed{}
	err = eachSandbox(host.Dir, func(box hostSandbox) error {
		if box.digest != "" {
			needs[box.digest] = append(needs[box.digest], box.need)
		}
		return ctx.Err()
	})
	if err != nil {
		return nil, err
	}
	items := make([]CacheItem, 0, len(images)+len(builds))
	for _, img := range images {
		need := needs[img.Digest]
		slices.SortStableFunc(need, func(a, b CacheNeed) int {
			return cmp.Or(cmp.Compare(a.Namespace.Name, b.Namespace.Name), cmp.Compare(a.Name, b.Name))
		})
		items = append(items, CacheItem{ID: img.Digest.String(), Kind: CacheImage, Names: img.Names, Size: img.Size, LastUsed: img.LastUsed, NeededBy: need})
	}
	for _, b := range builds {
		items = append(items, CacheItem{
			ID: digest.NewDigestFromEncoded(digest.SHA256, b.SHA256).String(), Kind: CacheCLI,
			Names: []string{buildName(b)}, Size: b.Size, LastUsed: b.LastUsed,
		})
	}
	byName := func(a, b CacheItem) int { return cmp.Or(slices.Compare(a.Names, b.Names), cmp.Compare(a.ID, b.ID)) }
	slices.SortFunc(items[:len(images)], byName)
	slices.SortFunc(items[len(images):], byName)
	return items, nil
}

// buildName returns the name of the agent CLI of the build b, with the
// version that this release of Dagu pins b at, if it does.
func buildName(b clicache.Stored) string {
	r := agentcli.ReleaseOf(b.Program)
	if r != nil && slices.ContainsFunc(r.Builds, func(pinned agentcli.Build) bool { return pinned.SHA256 == b.SHA256 }) {
		return b.Program + " " + r.Version
	}
	return b.Program
}

// DeleteCache deletes the item of the cache of host whose ID is id, and
// returns it. It fails with ErrNotFound when host keeps no item of that ID,
// and with ErrCacheInUse, whose text names the sandboxes, while a sandbox
// needs the image, also a stopped one, or while a step or a shell uses the
// build.
func DeleteCache(ctx context.Context, host Host, id string) (CacheItem, error) {
	var deleted *CacheItem
	err := withCache(ctx, host, func(items []CacheItem) error {
		i := slices.IndexFunc(items, func(it CacheItem) bool { return it.ID == id })
		if i < 0 {
			return nil
		}
		deleted = &items[i]
		return deleteItem(ctx, host, *deleted)
	})
	switch {
	case err != nil:
		return CacheItem{}, err
	case deleted == nil:
		return CacheItem{}, notCached(id)
	}
	return *deleted, nil
}

// DeleteUnusedCache deletes each image of the cache of host that no
// sandbox needs, and each build of an agent CLI that no step or shell
// uses, and returns them. It also removes what downloads and deletions
// that did not finish left, but not the work of one that runs. An item
// that fails to go keeps none of the others from going: it returns what it
// deleted also with an error.
func DeleteUnusedCache(ctx context.Context, host Host) ([]CacheItem, error) {
	var deleted []CacheItem
	err := withCache(ctx, host, func(items []CacheItem) error {
		var errs []error
		for _, it := range items {
			err := deleteItem(ctx, host, it)
			switch {
			case errors.Is(err, ErrCacheInUse):
			case err != nil:
				errs = append(errs, fmt.Errorf("delete the %s: %w", it.describe(), err))
			default:
				deleted = append(deleted, it)
			}
		}
		return errors.Join(append(errs, sweepCache(host))...)
	})
	return deleted, err
}

// withCache runs fn with the items of the cache of host while the process
// holds disk.lock, so that each deletion rests on what fn gets. It does
// nothing on a host whose folder does not exist, which keeps nothing, and
// so makes no folder.
func withCache(ctx context.Context, host Host, fn func([]CacheItem) error) error {
	if _, err := os.Stat(host.Dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return WithDiskLock(ctx, host.Dir, func() error {
		items, err := ListCache(ctx, host)
		if err != nil {
			return err
		}
		return fn(items)
	})
}

// deleteItem deletes it from the cache of host unless a sandbox needs the
// image, or a step or a shell uses the build. The caller holds disk.lock.
func deleteItem(ctx context.Context, host Host, it CacheItem) error {
	if it.Kind == CacheCLI {
		gone, err := clicache.Remove(filepath.Join(host.Dir, clisDir), clicache.Stored{SHA256: digest.Digest(it.ID).Encoded(), LastUsed: it.LastUsed})
		if err == nil && !gone {
			return fmt.Errorf("%w by a step or a shell", ErrCacheInUse)
		}
		return err
	}
	if len(it.NeededBy) > 0 {
		return neededError(it.NeededBy)
	}
	images, err := openImages(host)
	if err != nil {
		return err
	}
	return images.Delete(ctx, digest.Digest(it.ID))
}

// sweepCache removes what downloads and deletions of images and builds of
// agent CLIs that did not finish left on host, but not the work of one that
// runs.
func sweepCache(host Host) error {
	images, err := openImages(host)
	if err != nil {
		return err
	}
	// Each List removes them before it reads.
	_, imagesErr := images.List()
	_, buildsErr := clicache.List(filepath.Join(host.Dir, clisDir))
	return errors.Join(imagesErr, buildsErr)
}

// openImages returns the image store of host for deletions, which pull
// nothing, so that no size limit applies.
func openImages(host Host) (*image.Store, error) {
	return image.Open(host.Images(), math.MaxInt64)
}

// neededError is the error of a deletion of an image that the sandboxes
// of needs need.
func neededError(needs []CacheNeed) error {
	var named []string
	runs := 0
	for _, n := range needs {
		if n.Name == "" {
			runs++
			continue
		}
		named = append(named, n.Name+" of namespace "+n.Namespace.Name)
	}
	var by []string
	switch len(named) {
	case 0:
	case 1:
		by = append(by, "the sandbox "+named[0])
	default:
		by = append(by, "the sandboxes "+strings.Join(named, ", "))
	}
	switch runs {
	case 0:
	case 1:
		by = append(by, "a sandbox of a run or a sign-in")
	default:
		by = append(by, fmt.Sprintf("%d sandboxes of runs or sign-ins", runs))
	}
	return fmt.Errorf("%w by %s", ErrCacheInUse, strings.Join(by, " and "))
}

// describe names it for a person: its kind, and its names or else its ID.
func (it CacheItem) describe() string {
	kind := "image"
	if it.Kind == CacheCLI {
		kind = "agent CLI"
	}
	if len(it.Names) == 0 {
		return kind + " " + it.ID
	}
	return kind + " " + strings.Join(it.Names, ", ")
}

// notCached is the error of a deletion of an ID that the cache does not
// hold, which is ErrNotFound.
type notCached string

func (id notCached) Error() string {
	return "this host keeps no image or agent CLI with the ID " + string(id)
}

func (notCached) Is(target error) bool { return target == ErrNotFound }
