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
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/cmn/procutil"
)

// The journal holds an entry for each turn that has files in the folders of
// a CLI:
//
//	Begin ─▶ entry on disk ─▶ files placed ─▶ CLI runs ─▶ End ─▶ files, then entry removed
//	              │
//	              └─ the process or the host dies ─▶ Sweep ─▶ files, then entry removed
//
// The process of a turn holds the lock of its entry until the turn ends. The
// operating system releases the lock when the process dies, so an entry of
// this host whose lock is free belongs to a dead turn, whatever the process
// ID or the restart. Some shared file systems keep a lock on one host, so a
// free lock tells nothing about an entry of another host. Each change of the
// entries happens under the lock of the journal, so no process takes an entry
// between its creation and its lock, or between its release and its removal.

const (
	journalDirName  = "agent-turns"
	journalLockFile = "journal.lock"
	entryExt        = ".json"
	journalFileMode = 0o600
	journalDirMode  = 0o700
	turnDirMode     = 0o700
	// lockInterval is how often a turn tries again to lock the journal.
	lockInterval = 20 * time.Millisecond
	// startTimeSlack is how far two readings of the start time of one process
	// can differ in milliseconds: some containers derive it from a clock in
	// seconds.
	startTimeSlack = 2000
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

// NewJournal returns the journal in the data directory dataDir, which is that
// of the host and not of a test case.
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
	// Host names the host of the turn for a person who reads the entry.
	Host  string `json:"host"`
	Files Files  `json:"files"`
}

// cliProcess is the process of the CLI of a turn, which the entry holds after
// the CLI started.
type cliProcess struct {
	PID int `json:"pid"`
	// StartedAt is 0 when the host could not tell it.
	StartedAt int64 `json:"startedAt"`
}

// Begin removes the files of the dead turns of the journal, records files on
// stable storage, and makes files.Dir with no file of the conversation in it.
// The caller ends the turn with End.
func (j Journal) Begin(ctx context.Context, files Files) (*Turn, error) {
	turn, err := j.record(ctx, files)
	if err != nil {
		err = fmt.Errorf("record the files of the turn: %w", err)
		if turn != nil {
			err = errors.Join(err, turn.End(ctx))
		}
		return nil, err
	}
	return turn, nil
}

// record sweeps the journal, adds the locked entry of files, and makes
// files.Dir, all under the lock of the journal: a turn that ends removes
// folders under it. A turn that it returns with an error is recorded, and the
// caller ends it.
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
	name := files.key() + "-" + shortHash(host) + files.dirMark() + uuid.NewString() + entryExt
	path := filepath.Join(j.dir, name)
	lock, err := fileutil.TryLockFile(ctx, path, journalFileMode)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(lock.Append(append(data, '\n')), lock.Sync(), fileutil.SyncDir(j.dir)); err != nil {
		return nil, errors.Join(err, drop(path, lock))
	}
	turn := &Turn{journal: j, path: path, lock: lock, files: files}
	if err := fileutil.MkdirAll(files.Dir, turnDirMode); err != nil {
		return turn, err
	}
	// A turn that a sweep left alone, or one of a release with no journal, may
	// have left files of the conversation.
	return turn, files.removeConversation(j.shared(name, files))
}

// Started records the process pid of the CLI, so that no sweep removes the
// files while that process outlives the process of the turn.
func (t *Turn) Started(pid int) error {
	// Without a start time, a live process with this ID counts as the CLI.
	startedAt, _ := procutil.StartTime(pid)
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
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endLockTimeout)
	defer cancel()
	// The lock keeps a turn that begins from resolving a folder that this one
	// removes. Without the lock, the files go, and the folders and the entry
	// stay.
	unlock, lockErr := t.journal.lock(ctx)
	if lockErr == nil {
		defer unlock()
	} else {
		lockErr = fmt.Errorf("lock the journal of the turns: %w", lockErr)
	}
	shared := lockErr != nil || t.journal.shared(filepath.Base(t.path), t.files)
	if err := errors.Join(t.files.remove(shared), lockErr); err != nil {
		return errors.Join(err, t.lock.Unlock())
	}
	return drop(t.path, t.lock)
}

// Sweep removes the files that dead turns left on this host. The files of a
// live turn, and of a turn whose CLI still runs, stay. While another process
// holds the lock of the journal, Sweep waits for up to wait, and does nothing
// when wait is 0.
func (j Journal) Sweep(ctx context.Context, wait time.Duration) error {
	if j.dir == "" {
		return nil
	}
	names, err := j.entries()
	if err != nil || len(names) == 0 {
		return err
	}
	lockCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	unlock, err := j.lock(lockCtx)
	if wait == 0 && errors.Is(err, context.DeadlineExceeded) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("lock the journal of the turns: %w", err)
	}
	defer unlock()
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

// sweep removes the files and the entry of each dead turn of this host. The
// caller holds the lock of the journal.
func (j Journal) sweep(ctx context.Context) error {
	names, err := j.entries()
	if err != nil {
		return err
	}
	host, err := os.Hostname()
	if err != nil {
		return err
	}
	var errs []error
	live, dead := map[string]bool{}, map[string]deadTurn{}
	for _, name := range names {
		key, rest, _ := strings.Cut(name, "-")
		if !strings.HasPrefix(rest, shortHash(host)+"-") {
			// The turn of another host may run.
			live[key] = true
			continue
		}
		lock, err := fileutil.TryLockFile(ctx, filepath.Join(j.dir, name), journalFileMode)
		switch {
		case errors.Is(err, fileutil.ErrLocked):
			live[key] = true
		case err != nil:
			errs = append(errs, err)
		default:
			files, cliRuns, err := readEntry(lock)
			if err != nil || cliRuns {
				// An entry that cannot be read may name a CLI that runs.
				live[key] = true
				errs = append(errs, err, lock.Unlock())
				continue
			}
			dead[name] = deadTurn{lock: lock, files: files}
		}
	}
	for name, turn := range dead {
		// A live turn of the same conversation has files of the same names.
		if key, _, _ := strings.Cut(name, "-"); live[key] {
			errs = append(errs, turn.lock.Unlock())
			continue
		}
		if turn.files != nil {
			if err := turn.files.remove(j.shared(name, *turn.files)); err != nil {
				errs = append(errs, err, turn.lock.Unlock())
				continue
			}
		}
		errs = append(errs, drop(filepath.Join(j.dir, name), turn.lock))
	}
	return errors.Join(errs...)
}

// deadTurn is a turn that ended with its process and whose CLI ended too.
type deadTurn struct {
	lock *fileutil.FileLock
	// files is nil for a turn that placed none.
	files *Files
}

// readEntry returns the files of the dead turn whose entry lock holds, nil
// when it placed none, and whether the CLI of the turn still runs.
func readEntry(lock *fileutil.FileLock) (files *Files, cliRuns bool, err error) {
	data, err := lock.Contents()
	if err != nil {
		return nil, false, err
	}
	var e entry
	first, rest, _ := strings.Cut(string(data), "\n")
	if json.Unmarshal([]byte(first), &e) != nil {
		// The host stopped before the entry was on stable storage, and so
		// before the turn placed a file.
		return nil, false, nil
	}
	var cli cliProcess
	cliRuns = json.Unmarshal([]byte(rest), &cli) == nil && cli.alive()
	return &e.Files, cliRuns, nil
}

// alive reports whether p still runs.
func (p cliProcess) alive() bool {
	if !procutil.IsAlive(p.PID) {
		return false
	}
	startedAt, ok := procutil.StartTime(p.PID)
	return !ok || p.StartedAt == 0 || max(startedAt-p.StartedAt, p.StartedAt-startedAt) <= startTimeSlack
}

// drop releases the lock of the entry at path and removes the entry. Windows
// removes no file that is open. The caller holds the lock of the journal.
func drop(path string, lock *fileutil.FileLock) error {
	return errors.Join(lock.Unlock(), fileutil.Remove(path))
}

// shared reports whether the journal has an entry of another turn in the folder
// of files, whose own entry is name. That turn may not have placed a file yet,
// so its folder can be empty. The caller holds the lock of the journal.
func (j Journal) shared(name string, files Files) bool {
	names, err := j.entries()
	return err != nil || slices.ContainsFunc(names, func(other string) bool {
		return other != name && strings.Contains(other, files.dirMark())
	})
}

// dirMark returns the part of the name of an entry of f that every entry in the
// same folder shares.
func (f Files) dirMark() string {
	return "-" + shortHash(f.Dir) + "-"
}

// key returns the start of the name of an entry of f, which every entry of
// the same conversation shares. The files and the state of a conversation
// have the names of its ID in whatever folder a turn runs.
func (f Files) key() string {
	if f.Conversation == "" {
		return shortHash(f.CLI + "\x00" + f.Dir)
	}
	return shortHash(f.CLI + "\x00" + f.Conversation)
}

// shortHash returns a hash of text as a part of the name of an entry.
func shortHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:16])
}
