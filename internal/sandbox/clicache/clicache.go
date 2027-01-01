// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package clicache keeps on a host the vendor builds of agent CLIs that Dagu
// adds to sandboxes that lack the CLI (Spec 117, "Agents"). Dagu downloads
// each build once for the host, and checks it against the digest that it
// pins before anything uses it. A build is never changed once it is in
// place, and sandboxes see it read-only. A step or a shell holds each build
// that it uses until it ends, and Remove takes away only a build that none
// holds or used since List returned it.
//
//	<dir>/<hex>/<name>   the program of a build, by the SHA-256 of the file
//	                     that Dagu downloads; the modification time of the
//	                     folder is the last use of the build, and each
//	                     holder of the build holds the lock of the folder
//	                     shared
//	<dir>/<hex>.lock     there while the build is downloaded
//	<dir>/<hex>.tmp-*    a download or a removal of the build that is not
//	                     done, or that a process that ended left
package clicache

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"github.com/dagucloud/dagu/v3/internal/agentcli"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/sandbox"
)

const (
	// dirMode is the mode of the folders of the cache, which sandboxes read
	// through the folder of a build.
	dirMode = 0o755
	// programMode is the mode of a program of the cache.
	programMode = 0o755
	// lockMode is the mode of the lock file of a download.
	lockMode = 0o600
	// lockPoll is how often a process checks whether another one has
	// finished the download of a build.
	lockPoll = 100 * time.Millisecond
	// maxBuild bounds what a download takes on the disk, well above the
	// largest build that Dagu pins.
	maxBuild = 1 << 30
	// lockSuffix follows the digest in the name of the lock file of a
	// download.
	lockSuffix = ".lock"
	// tmpSuffix follows the digest in the name of a folder of a download or
	// a removal.
	tmpSuffix = ".tmp-"
)

// transport reaches the servers of builds, and is http.DefaultTransport if
// nil. maxSilence is how long a server may send nothing before a download
// fails; a download that keeps coming is bound only by the context of its
// fetch.
var (
	transport  *http.Transport
	maxSilence = sandbox.MaxSilence
)

// Held is a build in place that a step or a shell uses. No removal takes it
// away until Release.
type Held struct {
	// Program is the path of the program of the build.
	Program string
	// lock holds the folder of the build shared.
	lock *flock.Flock
}

// Release ends the use of the build, and marks it used.
func (h *Held) Release() error {
	return errors.Join(markUsed(filepath.Dir(h.Program)), h.lock.Close())
}

// Stored is a build in a cache.
type Stored struct {
	// SHA256 is the digest in hex that names the build.
	SHA256 string
	// Program is the name of the program of the build.
	Program string
	// Size is the space that the build takes on the disk, in bytes.
	Size int64
	// LastUsed is when a step or a shell last used the build, or else when
	// it was downloaded.
	LastUsed time.Time
}

// Fetch returns b, a build of the CLI name at version, held until its
// Release: its program is name in the folder of b in dir. It downloads b
// the first time, checks its digest, and unpacks the program. room makes
// space for b: it runs before the download, and again once b is in place
// and held, so that b counts. When room then fails, Fetch removes b unless
// another step or shell holds it. log gets a line when the download
// starts, or waits for that of another process, and lines that tell how far
// it is.
func Fetch(ctx context.Context, dir, name, version string, b agentcli.Build, room func(context.Context) error, log io.Writer) (*Held, error) {
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return nil, err
	}
	if held, err := Find(dir, name, b); held != nil || err != nil {
		return held, err
	}
	folder := filepath.Join(dir, b.SHA256)
	unlock, err := lockDownload(ctx, folder, func() {
		_, _ = fmt.Fprintf(log, "Dagu already downloads %s %s for another step or shell. This one waits.\n", name, version)
	})
	if err != nil {
		return nil, err
	}
	held, err := fetchLocked(ctx, dir, folder, name, version, b, room, log)
	if unlockErr := unlock(); unlockErr != nil {
		if held != nil {
			unlockErr = errors.Join(unlockErr, held.Release())
		}
		return nil, errors.Join(err, unlockErr)
	}
	return held, err
}

// fetchLocked is Fetch once the process holds the lock of the download of
// b, whose folder is folder.
func fetchLocked(ctx context.Context, dir, folder, name, version string, b agentcli.Build, room func(context.Context) error, log io.Writer) (*Held, error) {
	// Another process may have put it in place while this one waited.
	if held, err := Find(dir, name, b); held != nil || err != nil {
		return held, err
	}
	if err := removeLeftovers(folder); err != nil {
		return nil, err
	}
	if err := room(ctx); err != nil {
		return nil, err
	}
	_, _ = fmt.Fprintf(log, "Dagu downloads %s %s for the sandbox, once for this host: %s\n", name, version, b.URL)
	held, err := download(ctx, dir, folder, name, version, b, log)
	if err != nil {
		return nil, fmt.Errorf("download %s from %s: %w", name, b.URL, err)
	}
	if err := room(ctx); err != nil {
		releaseErr := held.Release()
		_, removeErr := remove(folder, time.Now())
		return nil, errors.Join(err, releaseErr, removeErr)
	}
	return held, nil
}

// Find returns b, a build of the CLI name, held until its Release, when b
// is in place in dir, and marks b used. It returns nil when b is not in
// place, and downloads nothing.
func Find(dir, name string, b agentcli.Build) (*Held, error) {
	folder := filepath.Join(dir, b.SHA256)
	lock := flock.New(folder, flock.SetFlag(os.O_RDONLY))
	err := lock.RLock()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, err
	}
	// Remove moves the folder away while it holds the lock alone.
	placed, err := atPath(lock)
	if err == nil && placed {
		err = markUsed(folder)
	}
	if err != nil || !placed {
		return nil, errors.Join(err, lock.Close())
	}
	return &Held{Program: filepath.Join(folder, name), lock: lock}, nil
}

// List returns the builds in dir. It also removes what downloads and
// removals that ended before they were done left there, unless a download
// of the same build runs.
func List(dir string) ([]Stored, error) {
	builds, left, err := read(dir)
	if err != nil {
		return nil, err
	}
	for sum := range left {
		if err := sweep(filepath.Join(dir, sum)); err != nil {
			return nil, err
		}
	}
	return builds, nil
}

// Read returns the builds in dir, as List does, but removes nothing and
// takes no lock, so that it answers while a build downloads.
func Read(dir string) ([]Stored, error) {
	builds, _, err := read(dir)
	return builds, err
}

// read returns the builds in dir, and the digests of the builds whose
// downloads or removals left work there.
func read(dir string) (builds []Stored, left map[string]bool, err error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	left = map[string]bool{}
	for _, e := range entries {
		if sum, _, ok := strings.Cut(e.Name(), tmpSuffix); ok {
			left[sum] = true
			continue
		}
		if !e.IsDir() {
			continue
		}
		b, err := stat(filepath.Join(dir, e.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			// Removed since ReadDir.
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		builds = append(builds, b)
	}
	return builds, left, nil
}

// Remove deletes b, a build in dir as List returned it, unless a step or a
// shell holds it or used it since, and reports whether b is gone.
func Remove(dir string, b Stored) (bool, error) {
	return remove(filepath.Join(dir, b.SHA256), b.LastUsed)
}

// remove deletes the build in folder unless a step or a shell holds it or
// used it after lastUsed, and reports whether the build is gone.
func remove(folder string, lastUsed time.Time) (bool, error) {
	lock := flock.New(folder, flock.SetFlag(os.O_RDONLY))
	ok, err := lock.TryLock()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return true, nil
	case err != nil || !ok:
		return false, err
	}
	// While this lock is held alone, no step or shell takes the build or
	// marks it used, and no other removal moves it. Another removal can
	// have moved it before, and a download put the build in place again.
	locked, err := lock.Stat()
	if err != nil {
		return false, errors.Join(err, lock.Close())
	}
	current, err := os.Stat(folder)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return true, lock.Close()
	case err != nil:
		return false, errors.Join(err, lock.Close())
	case !os.SameFile(locked, current) || locked.ModTime().After(lastUsed):
		return false, lock.Close()
	}
	// The rename makes the build vanish at once, also when the removal
	// stops half way: List removes the rest.
	work := folder + tmpSuffix + rand.Text()
	if err := errors.Join(os.Rename(folder, work), lock.Close()); err != nil {
		return false, err
	}
	if err := os.RemoveAll(work); err != nil {
		return false, err
	}
	return true, nil
}

// stat returns the build in folder.
func stat(folder string) (Stored, error) {
	info, err := os.Stat(folder)
	if err != nil {
		return Stored{}, err
	}
	// The folder holds the program alone.
	entries, err := os.ReadDir(folder)
	if err != nil {
		return Stored{}, err
	}
	size, err := sandbox.DiskUsage(folder)
	if err != nil {
		return Stored{}, err
	}
	b := Stored{SHA256: filepath.Base(folder), Size: size, LastUsed: info.ModTime()}
	if len(entries) > 0 {
		b.Program = entries[0].Name()
	}
	return b, nil
}

// markUsed sets the modification time of the folder of a build to now.
func markUsed(folder string) error {
	now := time.Now()
	return os.Chtimes(folder, now, now)
}

// sweep removes what downloads and removals of the build in folder left,
// unless a download of the build runs.
func sweep(folder string) error {
	unlock, ok, err := tryLockDownload(folder)
	if err != nil || !ok {
		return err
	}
	return errors.Join(removeLeftovers(folder), unlock())
}

// removeLeftovers removes what downloads and removals of the build in
// folder left. The caller holds the lock of its download.
func removeLeftovers(folder string) error {
	left, err := filepath.Glob(folder + tmpSuffix + "*")
	if err != nil {
		return err
	}
	for _, work := range left {
		if err := os.RemoveAll(work); err != nil {
			return err
		}
	}
	return nil
}

// lockDownload takes the lock of the download of the build in folder, and
// waits while another process downloads the build, until ctx is done. It
// calls waiting once before it waits, and returns the unlock of
// tryLockDownload.
func lockDownload(ctx context.Context, folder string, waiting func()) (func() error, error) {
	ticker := time.NewTicker(lockPoll)
	defer ticker.Stop()
	for first := true; ; first = false {
		unlock, ok, err := tryLockDownload(folder)
		if err != nil || ok {
			return unlock, err
		}
		if first {
			waiting()
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

// tryLockDownload takes the lock of the download of the build in folder
// without waiting, and reports whether it did. unlock removes the lock file
// before it releases the lock, so a process that takes the lock of a file
// that is no longer at its path takes it again.
func tryLockDownload(folder string) (unlock func() error, ok bool, err error) {
	path := folder + lockSuffix
	for {
		lock := flock.New(path, flock.SetPermissions(lockMode))
		if ok, err := lock.TryLock(); err != nil || !ok {
			return nil, false, err
		}
		placed, err := atPath(lock)
		if err == nil && placed {
			return func() error { return errors.Join(os.Remove(path), lock.Close()) }, true, nil
		}
		if err := errors.Join(err, lock.Close()); err != nil {
			return nil, false, err
		}
	}
}

// atPath reports whether the file or folder whose lock lock holds is still
// at the path of lock.
func atPath(lock *flock.Flock) (bool, error) {
	held, err := lock.Stat()
	if err != nil {
		return false, err
	}
	current, err := os.Stat(lock.Path())
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	}
	return os.SameFile(held, current), nil
}

// download downloads b, the build of the CLI name at version, checks its
// digest, and puts its program at name in folder, a new folder of dir, which
// it holds.
func download(ctx context.Context, dir, folder, name, version string, b agentcli.Build, log io.Writer) (*Held, error) {
	work, err := os.MkdirTemp(dir, filepath.Base(folder)+tmpSuffix)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(work) }()
	file := filepath.Join(work, "download")
	if err := fetch(ctx, name+" "+version, b.URL, file, b.SHA256, log); err != nil {
		return nil, err
	}
	stage := filepath.Join(work, "build")
	if err := os.Mkdir(stage, dirMode); err != nil {
		return nil, err
	}
	target := filepath.Join(stage, name)
	if b.Program == "" {
		if err := os.Rename(file, target); err != nil {
			return nil, err
		}
	} else if err := unpack(file, b.Program, target); err != nil {
		return nil, err
	}
	// Fetch trusts a folder of a build that is in place, so its program
	// reaches the disk before the folder does.
	if err := fileutil.SyncDir(stage); err != nil {
		return nil, err
	}
	// The lock follows the folder, so that no removal takes the build
	// between its rename and its use.
	lock := flock.New(stage, flock.SetFlag(os.O_RDONLY))
	if err := lock.RLock(); err != nil {
		return nil, err
	}
	held := &Held{Program: filepath.Join(folder, name), lock: lock}
	if err := os.Rename(stage, folder); err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	if err := fileutil.SyncDir(dir); err != nil {
		return nil, errors.Join(err, held.Release())
	}
	return held, nil
}

// fetch writes the build what, which url serves, to the new file path,
// executable as it can be the program, and fails unless its SHA-256 is want,
// in hex. log gets lines that tell how far it is.
func fetch(ctx context.Context, what, url, path, want string, log io.Writer) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if req.URL.Scheme != "https" {
		return fmt.Errorf("%s is not an HTTPS address", url)
	}
	client := &http.Client{Transport: sandbox.BoundSilence(transport, maxSilence), CheckRedirect: httpsRedirect}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the server answered %s", resp.Status)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, programMode) //nolint:gosec // a file of a new folder of the cache
	if err != nil {
		return err
	}
	hash := sha256.New()
	progress := sandbox.NewProgress(what, resp.ContentLength, func(text string) { _, _ = fmt.Fprintln(log, text) })
	n, err := io.Copy(io.MultiWriter(f, hash, progress), io.LimitReader(resp.Body, maxBuild+1))
	if err = errors.Join(err, fileutil.Sync(f), f.Close()); err != nil {
		return err
	}
	if n > maxBuild {
		return fmt.Errorf("the build is larger than %d bytes", maxBuild)
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != want {
		return fmt.Errorf("its SHA-256 is %s, not %s", got, want)
	}
	return nil
}

// unpack writes the regular file at program in the gzipped tar archive to
// target, executable.
func unpack(archive, program, target string) error {
	f, err := os.Open(archive) //nolint:gosec // a file of a new folder of the cache
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	z, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	r := tar.NewReader(z)
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("the archive has no %s", program)
		}
		if err != nil {
			return err
		}
		if path.Clean(h.Name) != program {
			continue
		}
		if h.Typeflag != tar.TypeReg {
			return fmt.Errorf("%s in the archive is not a regular file", program)
		}
		if h.Size > maxBuild {
			return fmt.Errorf("%s in the archive is larger than %d bytes", program, maxBuild)
		}
		out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, programMode) //nolint:gosec // a file of a new folder of the cache
		if err != nil {
			return err
		}
		_, err = io.CopyN(out, r, h.Size)
		return errors.Join(err, fileutil.Sync(out), out.Close())
	}
}

// httpsRedirect refuses a redirect to an address that is not HTTPS.
func httpsRedirect(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme != "https" {
		return fmt.Errorf("a redirect to %s, which is not an HTTPS address", req.URL)
	}
	if len(via) >= 10 {
		return errors.New("more than 10 redirects")
	}
	return nil
}
