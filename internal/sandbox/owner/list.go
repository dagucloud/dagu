// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/opencontainers/go-digest"

	"github.com/dagucloud/dagu/v2/internal/namespace"
)

// State tells whether a sandbox runs.
type State string

const (
	// StateRunning is the state of a sandbox that runs, in use or idle.
	StateRunning State = "running"
	// StateStopping is the state of a sandbox that saves its files and
	// stops, as its owner ends.
	StateStopping State = "stopping"
	// StateStopped is the state of a sandbox that keeps its files and runs
	// no process.
	StateStopped State = "stopped"
)

// Info describes a named sandbox.
type Info struct {
	Namespace Namespace
	Name      string
	State     State
	// Image is the reference that the sandbox was made from, and Digest
	// the digest of that image.
	Image  string
	Digest digest.Digest
	// CPUs, Memory, and Disk are the sizes with which the sandbox started
	// last, memory and disk in bytes, or 0 before its first start.
	CPUs   int
	Memory int64
	Disk   int64
	// Size is the size of the sandbox in bytes as Dagu measured it last, or
	// 0 before the first measure.
	Size int64
	// LastUsed is when a step used the sandbox last, or zero before the
	// first use.
	LastUsed time.Time
	// Kept tells that a person opened a shell in the sandbox, which Dagu
	// then never deletes by itself.
	Kept bool
	// Uses are the steps that use the sandbox now.
	Uses []Use
	// Unsaved tells in one line why the kept files of a stopped sandbox
	// may lack changes that steps made, as when its last save failed, or
	// is empty. The step that starts the sandbox next hears it in full,
	// and the log of the owner has it too.
	Unsaved string
}

// List returns the named sandboxes of every namespace on the host, by the
// folder of their namespace and by name. Each has the name of its
// namespace: default for the default namespace, and for another the name
// that the sandbox keeps, with whether it is Namespace.Remote. It reads the
// folders of the named sandboxes alone, and asks no owner.
func List(ctx context.Context, host Host) ([]Info, error) {
	root := filepath.Join(host.Dir, namedDir)
	folders, err := readDirs(root)
	if err != nil {
		return nil, err
	}
	var infos []Info
	for _, folder := range folders {
		id, ok := folderID(folder)
		if !ok {
			return nil, fmt.Errorf("the folder %s holds no sandboxes of a namespace: its name is neither %s nor the ID of a namespace",
				filepath.Join(root, folder), namespace.DefaultName)
		}
		names, err := readDirs(filepath.Join(root, folder))
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			info, err := readInfo(filepath.Join(root, folder, name))
			switch {
			case errors.Is(err, fs.ErrNotExist):
				// The folder holds no sandbox: one that is made or deleted.
				continue
			case err != nil:
				return nil, fmt.Errorf("read the sandbox in %s: %w", filepath.Join(root, folder, name), err)
			}
			info.Namespace.ID, info.Name = id, name
			if id == "" {
				info.Namespace.Name = namespace.DefaultName
			}
			infos = append(infos, info)
		}
	}
	return infos, nil
}

// readDirs returns the names of the folders in dir, sorted, or none when
// dir does not exist.
func readDirs(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

// readInfo reads the sandbox in dir, with the name of its namespace. It
// fails with fs.ErrNotExist when the folder holds no sandbox.
func readInfo(dir string) (Info, error) {
	data, err := os.ReadFile(filepath.Join(dir, settingsFile)) //nolint:gosec // in the folder of a sandbox
	if err != nil {
		return Info{}, err
	}
	var r record
	if err := json.Unmarshal(data, &r); err != nil {
		return Info{}, fmt.Errorf("read %s: %w", settingsFile, err)
	}
	info := Info{Namespace: Namespace{Name: r.Namespace, Remote: r.RemoteNamespace}, State: StateStopped, Image: r.Image, Digest: r.Digest}
	if r.Settings != nil {
		info.CPUs, info.Memory, info.Disk = r.Settings.CPUs, r.Settings.Memory, r.Settings.Disk
	}
	if info.Kept, err = present(filepath.Join(dir, keptFile)); err != nil {
		return Info{}, err
	}
	switch info.Size, err = readSize(filepath.Join(dir, sizeFile)); {
	case errors.Is(err, fs.ErrNotExist):
		// Dagu has not measured the sandbox yet.
	case err != nil:
		return Info{}, err
	}
	used, err := os.Stat(filepath.Join(dir, usedFile))
	switch {
	case err == nil:
		info.LastUsed = used.ModTime()
	case !errors.Is(err, fs.ErrNotExist):
		return Info{}, err
	}
	// The state of an owner that ended, also by a kill, is stale.
	lives, err := ownerLives(dir)
	if err != nil {
		return Info{}, err
	}
	if lives {
		data, err = os.ReadFile(filepath.Join(dir, stateFile)) //nolint:gosec // in the folder of a sandbox
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// The owner has not written it yet.
		case err != nil:
			return Info{}, err
		default:
			var s status
			if err := json.Unmarshal(data, &s); err != nil {
				return Info{}, fmt.Errorf("read %s: %w", stateFile, err)
			}
			info.State, info.Uses = s.State, s.Uses
		}
	}
	if info.State != StateStopped {
		// A sandbox that runs may lack changes until it saved them.
		return info, nil
	}
	why, err := os.ReadFile(filepath.Join(dir, unsavedFile)) //nolint:gosec // in the folder of a sandbox
	switch {
	case err == nil:
		// The error of a sandbox that ended quotes what it printed last.
		info.Unsaved, _, _ = strings.Cut(strings.TrimSpace(string(why)), "\n")
	case !errors.Is(err, fs.ErrNotExist):
		return Info{}, err
	}
	return info, nil
}

// present reports whether the file at path exists.
func present(path string) (bool, error) {
	_, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// readSize reads the size in bytes in the file at path.
func readSize(path string) (int64, error) {
	data, err := os.ReadFile(path) //nolint:gosec // in the folder of a sandbox
	if err != nil {
		return 0, err
	}
	size, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", sizeFile, err)
	}
	return size, nil
}
