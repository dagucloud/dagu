// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package clicache keeps on a host the vendor builds of agent CLIs that Dagu
// adds to sandboxes that lack the CLI (Spec 117, "Agents"). Dagu downloads
// each build once for the host, and checks it against the digest that it
// pins before anything uses it. A build is never changed once it is in
// place, and sandboxes see it read-only.
//
//	<dir>/<hex>/<name>   the program of a build, by the SHA-256 of the file
//	                     that Dagu downloads; the modification time of the
//	                     folder is the last use of the build
//	<dir>/<hex>.lock     held while the build is downloaded
//	<dir>/<hex>.tmp-*    a download of the build that is not done, or that
//	                     a process that ended left
package clicache

import (
	"archive/tar"
	"compress/gzip"
	"context"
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
	"time"

	"github.com/gofrs/flock"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

const (
	// dirMode is the mode of the folders of the cache, which sandboxes read
	// through the folder of a build.
	dirMode = 0o755
	// programMode is the mode of a program of the cache.
	programMode = 0o755
	// lockPoll is how often a process checks whether another one has
	// finished the download of a build.
	lockPoll = 100 * time.Millisecond
	// maxBuild bounds what a download takes on the disk, well above the
	// largest build that Dagu pins.
	maxBuild = 1 << 30
	// tmpSuffix follows the digest in the name of a folder of a download.
	tmpSuffix = ".tmp-"
)

// client downloads builds. It has no timeout of its own: the context of a
// fetch bounds it.
var client = &http.Client{CheckRedirect: httpsRedirect}

// Fetch returns the path of the program of b, a build of the CLI name at
// version, on this host: name in the folder of b in dir. It downloads b the
// first time, checks its digest, and unpacks the program. log gets a line
// when the download starts.
func Fetch(ctx context.Context, dir, name, version string, b agentcli.Build, log io.Writer) (string, error) {
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return "", err
	}
	if program, err := Find(dir, name, b); program != "" || err != nil {
		return program, err
	}
	folder := filepath.Join(dir, b.SHA256)
	program := filepath.Join(folder, name)
	lock := flock.New(folder+".lock", flock.SetPermissions(0o600))
	ok, err := lock.TryLockContext(ctx, lockPoll)
	if err != nil || !ok {
		return "", errors.Join(err, ctx.Err())
	}
	defer func() { _ = lock.Unlock() }()
	// Another process may have put it in place while this one waited.
	if _, err := os.Stat(folder); err == nil {
		return program, nil
	}
	// A download of the build that a process left when it ended takes space
	// until another one fetches the build.
	left, err := filepath.Glob(folder + tmpSuffix + "*")
	if err != nil {
		return "", err
	}
	for _, work := range left {
		if err := os.RemoveAll(work); err != nil {
			return "", err
		}
	}
	_, _ = fmt.Fprintf(log, "Dagu downloads %s %s for the sandbox, once for this host: %s\n", name, version, b.URL)
	if err := download(ctx, dir, folder, name, b); err != nil {
		return "", fmt.Errorf("download %s from %s: %w", name, b.URL, err)
	}
	return program, nil
}

// Find returns the path of the program of b, a build of the CLI name, when
// b is in place in dir, and marks b used. It returns "" when b is not in
// place, and downloads nothing.
func Find(dir, name string, b agentcli.Build) (string, error) {
	folder := filepath.Join(dir, b.SHA256)
	err := markUsed(folder)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", nil
	case err != nil:
		return "", err
	}
	return filepath.Join(folder, name), nil
}

// markUsed sets the modification time of the folder of a build to now.
func markUsed(folder string) error {
	now := time.Now()
	return os.Chtimes(folder, now, now)
}

// download downloads b, checks its digest, and puts its program at name in
// folder, a new folder of dir.
func download(ctx context.Context, dir, folder, name string, b agentcli.Build) error {
	work, err := os.MkdirTemp(dir, filepath.Base(folder)+tmpSuffix)
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }()
	file := filepath.Join(work, "download")
	if err := fetch(ctx, b.URL, file, b.SHA256); err != nil {
		return err
	}
	stage := filepath.Join(work, "build")
	if err := os.Mkdir(stage, dirMode); err != nil {
		return err
	}
	target := filepath.Join(stage, name)
	if b.Program == "" {
		if err := os.Rename(file, target); err != nil {
			return err
		}
	} else if err := unpack(file, b.Program, target); err != nil {
		return err
	}
	// Fetch trusts a folder of a build that is in place, so its program
	// reaches the disk before the folder does.
	if err := fileutil.SyncDir(stage); err != nil {
		return err
	}
	if err := os.Rename(stage, folder); err != nil {
		return err
	}
	return fileutil.SyncDir(dir)
}

// fetch writes what url serves to the new file path, executable as it can
// be the program, and fails unless its SHA-256 is want, in hex.
func fetch(ctx context.Context, url, path, want string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if req.URL.Scheme != "https" {
		return fmt.Errorf("%s is not an HTTPS address", url)
	}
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
	n, err := io.Copy(io.MultiWriter(f, hash), io.LimitReader(resp.Body, maxBuild+1))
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
