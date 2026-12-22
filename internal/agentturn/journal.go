// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package agentturn places the files of a conversation in the folders of an
// agent CLI for one turn, and removes them when the turn ends, also when the
// turn ended with its process or its host (RFC 040 "Turns").
package agentturn

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/procutil"
)

// The journal holds an entry for each turn that has files in the folders of
// a CLI:
//
//	Begin ─▶ entry on disk ─▶ files placed ─▶ CLI runs ─▶ End ─▶ files, then entry removed
//	              │
//	              └─ the process or the host dies ─▶ Sweep ─▶ files, then entry removed
//
// The process of a turn holds the lock of its entry until the turn ends. The
// operating system releases the lock when the process dies, so an entry
// whose lock is free belongs to a dead turn, whatever the process ID, the
// container, or the restart. Each change of the entries happens under the
// lock of the journal, so no process takes an entry between its creation and
// its lock, or between its release and its removal.

const (
	journalDirName  = "agent-turns"
	journalLockFile = "journal.lock"
	entryExt        = ".json"
	journalFileMode = 0o600
	journalDirMode  = 0o700
	turnDirMode     = 0o700
	// lockInterval is how often a turn tries again to lock the journal.
	lockInterval = 20 * time.Millisecond
	// endLockTimeout bounds how long the end of a turn waits for the lock
	// of the journal. The next sweep drops an entry that stays.
	endLockTimeout = 10 * time.Second
)

// errNoDataDir fails a turn of a process with no data directory.
var errNoDataDir = errors.New("no data directory to record the files of the turn in")

// Journal records the turns that have files in the folders of a CLI. Every
// process that shares the data directory shares the journal.
type Journal struct {
	dir string
}

// NewJournal returns the journal in the data directory dataDir.
func NewJournal(dataDir string) Journal {
	if dataDir == "" {
		return Journal{}
	}
	return Journal{dir: filepath.Join(dataDir, journalDirName)}
}

// Turn is a turn whose files the journal records.
type Turn struct {
	journal Journal
	path    string
	lock    *fileutil.FileLock
	files   Files
}

// entry is what a turn records before it places a file.
type entry struct {
	// Host is the host of the turn. Hosts can share a data directory and
	// not the folders of the CLI.
	Host  string `json:"host"`
	Files Files  `json:"files"`
}

// cliProcess is the process of the CLI of a turn, which the entry holds after
// the CLI started.
type cliProcess struct {
	PID       int   `json:"pid"`
	StartedAt int64 `json:"startedAt"`
}

// Begin removes the files of the dead turns of the journal, records files on
// stable storage, and makes files.Dir with no file of the conversation in it.
// The caller ends the turn with End.
func (j Journal) Begin(ctx context.Context, files Files) (*Turn, error) {
	turn, err := j.record(ctx, files)
	if err != nil {
		return nil, fmt.Errorf("record the files of the turn: %w", err)
	}
	if err = fileutil.MkdirAll(turn.files.Dir, turnDirMode); err == nil {
		// A turn that a sweep left alone, or one of a release with no
		// journal, may have left files of the conversation.
		_, err = turn.files.removeConversation()
	}
	if err != nil {
		return nil, errors.Join(err, turn.End(ctx))
	}
	return turn, nil
}

// record sweeps the journal and adds the locked entry of files.
func (j Journal) record(ctx context.Context, files Files) (_ *Turn, err error) {
	if j.dir == "" {
		return nil, errNoDataDir
	}
	if err := fileutil.MkdirAllDurable(j.dir, journalDirMode); err != nil {
		return nil, err
	}
	if err := fileutil.RestrictToOwner(j.dir); err != nil {
		return nil, err
	}
	unlock, err := j.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := j.sweep(ctx); err != nil {
		logger.Warn(ctx, "Files of ended agent turns stay", tag.Error(err))
	}
	// The folders are resolved after the sweep, which can remove some.
	if files, err = files.resolved(); err != nil {
		return nil, err
	}
	host, err := os.Hostname()
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(entry{Host: host, Files: files})
	if err != nil {
		return nil, err
	}
	path := filepath.Join(j.dir, files.key()+"-"+uuid.NewString()+entryExt)
	lock, err := fileutil.TryLockFile(ctx, path, journalFileMode)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(lock.Append(append(data, '\n')), lock.Sync(), fileutil.SyncDir(j.dir)); err != nil {
		return nil, errors.Join(err, drop(path, lock))
	}
	return &Turn{journal: j, path: path, lock: lock, files: files}, nil
}

// Started records the process pid of the CLI, so that no sweep removes the
// files while that process outlives the process of the turn.
func (t *Turn) Started(pid int) error {
	startedAt, ok := procutil.StartTime(pid)
	if !ok {
		// The process has ended.
		return nil
	}
	data, err := json.Marshal(cliProcess{PID: pid, StartedAt: startedAt})
	if err != nil {
		return err
	}
	// The process does not outlive its host, so the record need not reach
	// stable storage.
	return t.lock.Append(append(data, '\n'))
}

// End removes the files of the turn, also after ctx ended. When some stay,
// their entry stays for the next sweep of the journal.
func (t *Turn) End(ctx context.Context) error {
	if _, err := t.files.remove(); err != nil {
		return errors.Join(err, t.lock.Unlock())
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endLockTimeout)
	defer cancel()
	unlock, err := t.journal.lock(ctx)
	if err != nil {
		return errors.Join(fmt.Errorf("lock the journal of the turns: %w", err), t.lock.Unlock())
	}
	defer unlock()
	return drop(t.path, t.lock)
}

// Sweep removes the files that dead turns left on this host. It does nothing
// while another process sweeps the journal. The files of a live turn, and of
// a turn whose CLI still runs, stay.
func (j Journal) Sweep(ctx context.Context) error {
	if j.dir == "" {
		return nil
	}
	names, err := j.entries()
	if err != nil || len(names) == 0 {
		return err
	}
	lock, err := fileutil.TryLockFile(ctx, filepath.Join(j.dir, journalLockFile), journalFileMode)
	if errors.Is(err, fileutil.ErrLocked) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = lock.Unlock() }()
	return j.sweep(ctx)
}

// lock waits until ctx ends for the lock of the journal and returns its
// release.
func (j Journal) lock(ctx context.Context) (func(), error) {
	for {
		lock, err := fileutil.TryLockFile(ctx, filepath.Join(j.dir, journalLockFile), journalFileMode)
		if err == nil {
			return func() { _ = lock.Unlock() }, nil
		}
		if !errors.Is(err, fileutil.ErrLocked) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(lockInterval):
		}
	}
}

// entries returns the names of the entries of the journal.
func (j Journal) entries() ([]string, error) {
	listed, err := fileutil.ReadDir(j.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, file := range listed {
		if strings.HasSuffix(file.Name(), entryExt) {
			names = append(names, file.Name())
		}
	}
	return names, nil
}

// sweep removes the files and the entry of each dead turn. The caller holds
// the lock of the journal.
func (j Journal) sweep(ctx context.Context) error {
	names, err := j.entries()
	if err != nil {
		return err
	}
	var errs []error
	live, dead := map[string]bool{}, map[string]*fileutil.FileLock{}
	for _, name := range names {
		lock, err := fileutil.TryLockFile(ctx, filepath.Join(j.dir, name), journalFileMode)
		switch {
		case errors.Is(err, fileutil.ErrLocked):
			live[entryKey(name)] = true
		case err != nil:
			errs = append(errs, err)
		default:
			dead[name] = lock
		}
	}
	for name, lock := range dead {
		// A live turn of the same conversation in the same folder has files
		// of the same names.
		if live[entryKey(name)] {
			errs = append(errs, lock.Unlock())
			continue
		}
		ended, err := removeDead(lock)
		if err != nil || !ended {
			errs = append(errs, err, lock.Unlock())
			continue
		}
		errs = append(errs, drop(filepath.Join(j.dir, name), lock))
	}
	return errors.Join(errs...)
}

// removeDead removes the files of the dead turn whose entry lock holds, and
// reports whether the entry has served its purpose.
func removeDead(lock *fileutil.FileLock) (bool, error) {
	data, err := lock.Contents()
	if err != nil {
		return false, err
	}
	var e entry
	first, rest, _ := strings.Cut(string(data), "\n")
	if json.Unmarshal([]byte(first), &e) != nil {
		// The host stopped before the entry was on stable storage, and so
		// before the turn placed a file.
		return true, nil
	}
	host, err := os.Hostname()
	if err != nil {
		return false, err
	}
	var cli cliProcess
	if e.Host == host && json.Unmarshal([]byte(rest), &cli) == nil && cli.alive() {
		return false, nil
	}
	found, err := e.Files.remove()
	if err != nil {
		return false, err
	}
	// Another host that shares the data directory may hold the files in
	// folders that this host does not see.
	return found || e.Host == host, nil
}

// alive reports whether p still runs.
func (p cliProcess) alive() bool {
	if !procutil.IsAlive(p.PID) {
		return false
	}
	matched, _, ok := procutil.MatchesStartTime(p.PID, p.StartedAt)
	return !ok || matched
}

// drop releases the lock of the entry at path and removes the entry. Windows
// removes no file that is open. The caller holds the lock of the journal.
func drop(path string, lock *fileutil.FileLock) error {
	return errors.Join(lock.Unlock(), fileutil.Remove(path))
}

// key returns the start of the name of an entry of f, which entries of the
// same conversation in the same folder share.
func (f Files) key() string {
	sum := sha256.Sum256([]byte(f.CLI + "\x00" + f.Dir + "\x00" + f.Conversation))
	return hex.EncodeToString(sum[:16])
}

// entryKey returns Files.key of the entry called name.
func entryKey(name string) string {
	key, _, _ := strings.Cut(name, "-")
	return key
}
