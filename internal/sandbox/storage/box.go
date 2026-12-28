// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/opencontainers/go-digest"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/sandbox"
)

// Box is the folder of a sandbox, named or of a DAG run, which layout.go
// shows.
type Box struct {
	Dir string
}

// Record is what settings.json holds: the image that made the files of the
// sandbox, the settings with which it started last, and the name of its
// namespace, which the list of the named sandboxes shows for a namespace
// other than the default one, and whether that is Namespace.Remote.
type Record struct {
	// Image is the reference of the image, and Digest its digest.
	Image  string        `json:"image"`
	Digest digest.Digest `json:"digest"`
	// Settings are those with which the sandbox started last, or nil
	// before its first start. A start writes them once the sandbox runs
	// with them, so that a start that fails leaves them as they were.
	Settings        *Settings `json:"settings,omitempty"`
	Namespace       string    `json:"namespace,omitempty"`
	RemoteNamespace bool      `json:"remoteNamespace,omitempty"`
}

// Settings are what a sandbox is made or restarted with. A sandbox keeps
// the image of its Image from when it was made. A lease leaves a size out
// with 0.
type Settings struct {
	Image string `json:"image"`
	// Network is the key network, sorted, or nil for the Internet.
	Network []string `json:"network"`
	// Deny is sandbox.deny_network of the host, sorted.
	Deny   []string `json:"deny"`
	CPUs   int      `json:"cpus"`
	Memory int64    `json:"memory"`
	Disk   int64    `json:"disk"`
}

// WithSizes returns s with the sizes of from where s leaves them out.
func (s Settings) WithSizes(from Settings) Settings {
	s.CPUs = cmp.Or(s.CPUs, from.CPUs)
	s.Memory = cmp.Or(s.Memory, from.Memory)
	s.Disk = cmp.Or(s.Disk, from.Disk)
	return s
}

// Equal reports whether s and o are the same settings.
func (s Settings) Equal(o Settings) bool {
	return s.Image == o.Image && (s.Network == nil) == (o.Network == nil) && slices.Equal(s.Network, o.Network) &&
		slices.Equal(s.Deny, o.Deny) && s.CPUs == o.CPUs && s.Memory == o.Memory && s.Disk == o.Disk
}

// Status is what state.json holds while the owner lives.
type Status struct {
	State State `json:"state"`
	Uses  []Use `json:"uses,omitempty"`
	// Shells counts the shells that are open in the sandbox, and Waiting
	// the steps and shells that wait for it.
	Shells  int `json:"shells,omitempty"`
	Waiting int `json:"waiting,omitempty"`
}

// Dial connects to the owner of the sandbox.
func (b Box) Dial() (net.Conn, error) {
	return sandbox.DialUnix(b.Dir, socketFile)
}

// Listen listens where Dial connects, for the owner of the sandbox.
func (b Box) Listen() (net.Listener, error) {
	return sandbox.ListenUnix(b.Dir, socketFile)
}

// LogFile returns the path of the log of the owner of the sandbox.
func (b Box) LogFile() string {
	return filepath.Join(b.Dir, logFile)
}

// OpenLog opens the log of the owner of the sandbox to append to it, and
// makes it if missing.
func (b Box) OpenLog() (*os.File, error) {
	return os.OpenFile(b.LogFile(), os.O_WRONLY|os.O_CREATE|os.O_APPEND, fileMode) //nolint:gosec // in the folder of the sandbox
}

// Files returns the folder of the files of the sandbox, which its kind
// keeps.
func (b Box) Files() string {
	return filepath.Join(b.Dir, sandboxDir)
}

// Make makes the folder of the sandbox, unless it exists.
func (b Box) Make() error {
	return os.MkdirAll(b.Dir, dirMode)
}

// Exists returns nil when the folder holds a sandbox, and ErrNotFound
// otherwise.
func (b Box) Exists() error {
	_, err := os.Stat(filepath.Join(b.Dir, settingsFile))
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNotFound
	}
	return err
}

// Record returns the record of the sandbox, or nil when the folder holds
// no sandbox.
func (b Box) Record() (*Record, error) {
	data, err := os.ReadFile(filepath.Join(b.Dir, settingsFile))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, err
	}
	r := &Record{}
	if err := json.Unmarshal(data, r); err != nil {
		return nil, fmt.Errorf("read %s: %w", settingsFile, err)
	}
	return r, nil
}

// SetRecord makes r the record of the sandbox.
func (b Box) SetRecord(r *Record) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return fileutil.WriteFileAtomic(filepath.Join(b.Dir, settingsFile), data, fileMode)
}

// SetStatus makes s what List shows of the sandbox while its owner lives.
func (b Box) SetStatus(s Status) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return fileutil.WriteFileAtomic(filepath.Join(b.Dir, stateFile), data, fileMode)
}

// ClearStatus removes what SetStatus wrote, as the owner of the sandbox
// ends.
func (b Box) ClearStatus() error {
	if err := os.Remove(filepath.Join(b.Dir, stateFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Unsaved returns why the kept files of the sandbox may lack changes that
// steps made. It fails with fs.ErrNotExist when they lack none.
func (b Box) Unsaved() (string, error) {
	why, err := os.ReadFile(filepath.Join(b.Dir, unsavedFile))
	return string(why), err
}

// SetUnsaved records why the kept files of the sandbox may lack changes
// that steps made.
func (b Box) SetUnsaved(why string) error {
	return fileutil.WriteFileAtomic(filepath.Join(b.Dir, unsavedFile), []byte(why), fileMode)
}

// ClearUnsaved records that the kept files of the sandbox lack no change.
func (b Box) ClearUnsaved() error {
	if err := os.Remove(filepath.Join(b.Dir, unsavedFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Excluded returns the set of the folders that SetExcluded recorded.
func (b Box) Excluded() (map[string]bool, error) {
	excluded := map[string]bool{}
	data, err := os.ReadFile(filepath.Join(b.Dir, excludedFile)) //nolint:gosec // in the folder of the sandbox
	if errors.Is(err, fs.ErrNotExist) {
		return excluded, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", excludedFile, err)
	}
	entries := strings.Split(string(data), "\x00")
	for _, dir := range entries[:len(entries)-1] {
		excluded[dir] = true
	}
	return excluded, nil
}

// SetExcluded records excluded, the set of the folders of the host that hold
// excluded folders of commands, in place of the set recorded before, at
// once, so that a failed write or a crash leaves that one whole.
func (b Box) SetExcluded(excluded map[string]bool) error {
	var data []byte
	for _, dir := range slices.Sorted(maps.Keys(excluded)) {
		data = append(append(data, dir...), 0)
	}
	return fileutil.WriteFileAtomic(filepath.Join(b.Dir, excludedFile), data, fileMode)
}

// SetSize records that the sandbox takes n bytes on the disk of the host.
func (b Box) SetSize(n int64) error {
	return fileutil.WriteFileAtomic(filepath.Join(b.Dir, sizeFile), []byte(strconv.FormatInt(n, 10)), fileMode)
}

// MarkUsed records that a step uses the sandbox now.
func (b Box) MarkUsed() error {
	path := filepath.Join(b.Dir, usedFile)
	now := time.Now()
	err := os.Chtimes(path, now, now)
	if errors.Is(err, fs.ErrNotExist) {
		err = os.WriteFile(path, nil, fileMode)
	}
	return err
}

// LastUse returns when a step last used the sandbox, or the zero time if
// none did.
func (b Box) LastUse() time.Time {
	info, err := os.Stat(filepath.Join(b.Dir, usedFile)) // #nosec G703 -- in the folder of a sandbox of the host
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}
