// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package gvisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// manifestFile lists the files of a save with their checksums. Runsc does
// not notice every damage of a save: a page of file data that changed
// restores without an error.
const manifestFile = "manifest.json"

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// manifest is what manifestFile holds.
type manifest struct {
	Files []savedFile `json:"files"`
}

type savedFile struct {
	// Name is the path of the file in the save, with slashes.
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	CRC32C uint32 `json:"crc32c"`
}

// finalSave is the save that ends the sandbox.
type finalSave struct {
	// err is how the save ended, set before done is closed.
	err  error
	done chan struct{}
}

// save saves the files of the sandbox in a new save, which replaces the
// last one once it is complete, and ends the sandbox after it unless
// leaveRunning. Once a save that ends the sandbox began, save waits for it
// instead, and returns how it ended.
//
// Runsc writes one save at a time, with the sandbox paused, under saving.
// The manifest of the save and the link to it follow under publishing,
// which the save takes before it releases saving. So the next save can
// begin meanwhile, and saves replace each other in the order in which
// runsc wrote them:
//
//	save 1  [runsc][manifest, link]
//	save 2         [runsc]         [manifest, link]
func (s *Sandbox) save(ctx context.Context, leaveRunning bool) error {
	s.saving.Lock()
	if final := s.final; final != nil {
		s.saving.Unlock()
		<-final.done
		return final.err
	}
	var final *finalSave
	if !leaveRunning {
		final = &finalSave{done: make(chan struct{})}
		s.final = final
		s.mu.Lock()
		s.stopping = true
		s.mu.Unlock()
	}
	work, err := s.capture(ctx, leaveRunning)
	if err != nil && final != nil {
		// The sandbox ends also when runsc did not save it.
		_ = s.runsc.Process.Kill()
	}
	s.publishing.Lock()
	s.saving.Unlock()
	if err == nil {
		err = s.publish(work)
	}
	s.publishing.Unlock()
	if err != nil {
		err = fmt.Errorf("save the files of the sandbox: %w", err)
	}
	if final != nil {
		final.err = err
		close(final.done)
	}
	return err
}

// capture has runsc write what the sandbox wrote to its files in a new
// folder of saves, and returns the folder. Unless leaveRunning, the
// sandbox ends after it.
func (s *Sandbox) capture(ctx context.Context, leaveRunning bool) (string, error) {
	work, err := os.MkdirTemp(s.paths.saves, "save-")
	if err != nil {
		return "", err
	}
	args := []string{"fscheckpoint", "--image-path", work}
	if leaveRunning {
		args = append(args, "--leave-running")
	}
	if _, err := s.run(ctx, append(args, containerID)...); err != nil {
		return "", errors.Join(err, os.RemoveAll(work))
	}
	return work, nil
}

// publish makes the save in work the last save, and then removes the save
// that it replaced. Only that one goes: the next save may be in the folder
// of saves already.
func (s *Sandbox) publish(work string) error {
	replaced, err := linkSave(s.paths, work)
	if err != nil {
		return errors.Join(err, os.RemoveAll(work))
	}
	if err := fileutil.SyncDir(s.paths.dir); err != nil {
		return err
	}
	// The save is in place. The one that it replaced only takes space until
	// the next start removes it.
	if replaced != "" {
		if err := os.RemoveAll(filepath.Join(s.paths.dir, replaced)); err != nil {
			_, _ = fmt.Fprintf(s.cfg.Log, "remove the save before the last one: %v\n", err)
		}
	}
	return nil
}

// linkSave writes the manifest of the save in work, and points the link to
// the last save at it. It returns the target that the link had, or "". The
// link changes by a rename, so that it names the old save or the new one,
// also after a crash.
func linkSave(p paths, work string) (string, error) {
	replaced, err := os.Readlink(p.saved)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if err := writeManifest(work); err != nil {
		return "", err
	}
	if err := fileutil.SyncDir(p.saves); err != nil {
		return "", err
	}
	next := p.saved + ".next"
	if err := os.Remove(next); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	rel, err := filepath.Rel(p.dir, work)
	if err != nil {
		return "", err
	}
	if err := os.Symlink(rel, next); err != nil {
		return "", err
	}
	if err := os.Rename(next, p.saved); err != nil {
		return "", err
	}
	return replaced, nil
}

// writeManifest syncs each file of the save in dir, and writes their
// manifest.
func writeManifest(dir string) error {
	var m manifest
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		f, err := checksum(path, true)
		if err != nil {
			return err
		}
		f.Name = filepath.ToSlash(rel)
		m.Files = append(m.Files, f)
		return nil
	})
	if err != nil {
		return err
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, manifestFile), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // in a save
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	err = errors.Join(err, fileutil.Sync(f), f.Close())
	if err != nil {
		return err
	}
	return fileutil.SyncDir(dir)
}

// checksum reads the file at path, and syncs it if sync is set.
func checksum(path string, sync bool) (savedFile, error) {
	f, err := os.Open(path) //nolint:gosec // in a save
	if err != nil {
		return savedFile{}, err
	}
	defer func() { _ = f.Close() }()
	h := crc32.New(castagnoli)
	n, err := io.Copy(h, f)
	if err != nil {
		return savedFile{}, err
	}
	if sync {
		if err := fileutil.Sync(f); err != nil {
			return savedFile{}, err
		}
	}
	return savedFile{Size: n, CRC32C: h.Sum32()}, nil
}

// lastSave returns the folder of the last save, or "" when there is none.
// A save that is not as it was saved is returned as discarded, and is no
// longer of use. An error that stops the save from being read is err, and
// the save may be intact.
func lastSave(p paths) (dir string, discarded, err error) {
	target, err := os.Readlink(p.saved)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	dir = filepath.Join(p.dir, target)
	damage, err := checkSave(dir)
	switch {
	case err != nil:
		return "", nil, err
	case damage != nil:
		return "", fmt.Errorf("its files are not as they were saved: %w", damage), nil
	}
	return dir, nil, nil
}

// checkSave reads each file of the save in dir, and compares it with the
// manifest. It returns how the save differs from what was saved, or err
// when it could not read the save. A save is complete before the link to
// it is made, so a file that is missing is a damage.
func checkSave(dir string) (damage, err error) {
	data, err := os.ReadFile(filepath.Join(dir, manifestFile)) //nolint:gosec // in a save
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s is missing", manifestFile), nil
	}
	if err != nil {
		return nil, err
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("read %s: %w", manifestFile, err), nil
	}
	if len(m.Files) == 0 {
		return fmt.Errorf("%s lists no file", manifestFile), nil
	}
	for _, want := range m.Files {
		if !filepath.IsLocal(want.Name) {
			return fmt.Errorf("%s names %q", manifestFile, want.Name), nil
		}
		got, err := checksum(filepath.Join(dir, filepath.FromSlash(want.Name)), false)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return fmt.Errorf("%s is missing", want.Name), nil
		case err != nil:
			return nil, err
		case got.Size != want.Size || got.CRC32C != want.CRC32C:
			return fmt.Errorf("%s changed", want.Name), nil
		}
	}
	return nil, nil
}

// removeSaves removes the saves that no start reads again: each one but
// the last, and the last one too if it was discarded. The sandbox runs
// without them, so what it cannot remove only goes to log, and a discarded
// save that stays is discarded again by the next start.
func removeSaves(p paths, discarded bool, log io.Writer) {
	if discarded {
		if err := os.Remove(p.saved); err != nil && !errors.Is(err, fs.ErrNotExist) {
			_, _ = fmt.Fprintf(log, "remove the link to the discarded save: %v\n", err)
		}
	}
	target, err := os.Readlink(p.saved)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		_, _ = fmt.Fprintf(log, "read the link to the last save: %v\n", err)
		return
	}
	entries, err := os.ReadDir(p.saves)
	if err != nil {
		_, _ = fmt.Fprintf(log, "read the folder of saves: %v\n", err)
		return
	}
	for _, e := range entries {
		if e.Name() == filepath.Base(target) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(p.saves, e.Name())); err != nil {
			_, _ = fmt.Fprintf(log, "remove an old save: %v\n", err)
		}
	}
}
