// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package discovery reads and writes the discovery records of web servers:
// what a server writes about its address, process, and profile once it
// listens, in the data folder and in the runtime folder of Dagu Desktop.
package discovery

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/procutil"
)

const (
	// dirName names the folder of the records in the data folder and in the
	// runtime folder.
	dirName = "web-servers"
	// recordExt is the extension of a record, which its instance ID names.
	recordExt = ".json"
	// privateRecordMode is the mode of a private record: only its writer
	// reads it.
	privateRecordMode = 0o600
	// executeBits are the permission bits that a record, unlike its folder,
	// does not take.
	executeBits = 0o111
	// sharedRecordMaxAge is how long a shared record of another host stays
	// after its process started, since no server here can check that
	// process.
	sharedRecordMaxAge = 24 * time.Hour
)

// Record describes a server of this version: where it listens, its process,
// and its profile.
type Record struct {
	// InstanceID is a random ID, new each time the process starts.
	InstanceID string `json:"instanceId"`
	ProfileID  string `json:"profileId"`
	Version    string `json:"version"`
	// Host is the host name.
	Host string `json:"host"`
	PID  int    `json:"pid"`
	// StartedAt is when the process started, as the OS records it, which
	// tells a reused process ID apart. It is zero, and absent, when the OS
	// does not tell.
	StartedAt time.Time `json:"startedAt,omitzero"`
	// URL is the address a browser opens, with the base path, or nil
	// without a TCP listener.
	URL      *string `json:"url"`
	BasePath string  `json:"basePath"`
	APIPath  string  `json:"apiPath"`
	// LocalSocket reports whether the server serves the local socket.
	LocalSocket bool `json:"localSocket"`
	// Coordinator is the address of the coordinator the process runs, or
	// empty when it runs none.
	Coordinator string `json:"coordinator,omitempty"`
}

// Folder is a folder of records: the shared one in a data folder, or the
// private one in a runtime folder.
type Folder struct {
	dir     string
	private bool
}

// Shared returns the folder of the shared records of the data folder
// dataDir. Other accounts and hosts may write it, so its records are for
// information only.
func Shared(dataDir string) Folder {
	return Folder{dir: filepath.Join(dataDir, dirName)}
}

// Private returns the folder of the private records of the runtime folder
// runtimeDir, which only its user may use.
func Private(runtimeDir string) Folder {
	return Folder{dir: filepath.Join(runtimeDir, dirName), private: true}
}

// Write writes r as the record of its instance, creating the folder when it
// is missing.
func (f Folder) Write(r Record) error {
	mode, err := f.prepare()
	if err != nil {
		return err
	}
	return fileutil.WriteJSONAtomic(f.path(r.InstanceID), r, mode)
}

// prepare creates the folder when it is missing and returns the mode of its
// records. The private folder and its records are the user's only. The
// shared folder takes the permissions of the data folder, and its records
// the same without execute, so that the accounts that share the data folder
// share the records too.
func (f Folder) prepare() (os.FileMode, error) {
	if f.private {
		return privateRecordMode, fileutil.MkdirPrivate(f.dir)
	}
	dataDir, err := fileutil.Stat(filepath.Dir(f.dir))
	if err != nil {
		return 0, err
	}
	mode := dataDir.Mode().Perm()
	// Only the account that creates the folder sets its mode; the umask may
	// have narrowed it. Setgid keeps the records in the data folder's group.
	switch err := os.Mkdir(f.dir, mode); {
	case err == nil:
		if err := os.Chmod(f.dir, mode|dataDir.Mode()&os.ModeSetgid); err != nil {
			return 0, err
		}
	case !errors.Is(err, fs.ErrExist):
		return 0, err
	}
	return mode &^ executeBits, nil
}

// Remove removes the record of the instance instanceID. A missing record is
// no error.
func (f Folder) Remove(instanceID string) error {
	return removeRecord(f.path(instanceID))
}

// RemoveStale removes the records that name host and a process that no
// longer runs. The shared folder also loses the records of other hosts whose
// process started more than a day ago, or at a time they do not tell, so
// hosts that never return, such as pods on a shared volume, leave no record
// behind for good.
func (f Folder) RemoveStale(host string) error {
	records, err := f.read()
	cutoff := time.Now().Add(-sharedRecordMaxAge)
	var errs []error
	for path, r := range records {
		if f.stale(r, host, cutoff) {
			errs = append(errs, removeRecord(path))
		}
	}
	return errors.Join(append(errs, err)...)
}

// stale reports whether RemoveStale on host removes r, given the cutoff for
// shared records of other hosts. A private record of another host name
// stays: it names a process of this computer, which may still run after the
// computer was renamed.
func (f Folder) stale(r Record, host string, cutoff time.Time) bool {
	if r.Host == host {
		return !r.running()
	}
	return !f.private && r.StartedAt.Before(cutoff)
}

// Running returns the records of the profile profileID whose process runs.
// The process of each record is looked up on this computer, as the records
// of a runtime folder name processes of this computer only.
func (f Folder) Running(profileID string) ([]Record, error) {
	records, err := f.read()
	var running []Record
	for _, r := range records {
		if r.ProfileID == profileID && r.running() {
			running = append(running, r)
		}
	}
	return running, err
}

// RunningOn returns the records of host whose process runs.
func (f Folder) RunningOn(host string) ([]Record, error) {
	records, err := f.read()
	var running []Record
	for _, r := range records {
		if r.Host == host && r.running() {
			running = append(running, r)
		}
	}
	return running, err
}

// read returns the records of the folder by path. A missing folder holds
// none. A record that cannot be read or decoded is left out, and the error
// is returned with the records that could be read.
func (f Folder) read() (map[string]Record, error) {
	entries, err := fileutil.ReadDir(f.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	records := make(map[string]Record, len(entries))
	var errs []error
	for _, entry := range entries {
		// Only a regular file is read: a pipe would block the read.
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), recordExt) {
			continue
		}
		path := filepath.Join(f.dir, entry.Name())
		data, err := fileutil.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			// Its server removed it after the listing.
			continue
		}
		var r Record
		if err == nil {
			err = json.Unmarshal(data, &r)
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		records[path] = r
	}
	return records, errors.Join(errs...)
}

func (f Folder) path(instanceID string) string {
	return filepath.Join(f.dir, instanceID+recordExt)
}

// running reports whether the process of r runs: its process ID is alive
// and, when r and the OS both tell the start time of that process, it
// started when r says.
func (r Record) running() bool {
	if !procutil.IsAlive(r.PID) {
		return false
	}
	matched, _, ok := procutil.MatchesStartTime(r.PID, r.StartedAt.UnixMilli())
	return !ok || matched
}

func removeRecord(path string) error {
	if err := fileutil.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
