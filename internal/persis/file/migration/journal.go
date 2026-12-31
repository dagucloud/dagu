// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
)

const (
	planFileName       = "plan.json"
	movedFileName      = "moved.log"
	installingFileName = "installing.log"
	statusFileName     = "status.json"
	filePerm           = 0o600
)

// journal keeps the plan, the moves made so far, and the progress in one
// directory, so a killed migration resumes with the plan it started.
type journal struct {
	dir string
}

// planFile is what plan.json holds.
type planFile struct {
	// Version is the planVersion of the release that made the plan.
	Version int    `json:"version"`
	Moves   []move `json:"moves"`
	// FromV2 records, in the plan of the default namespace's state, whether
	// the data directory held v2 state when the plan was made.
	FromV2 *bool `json:"fromV2,omitempty"`
}

// statusFile is what status.json holds.
type statusFile struct {
	Progress
	// Version is the last plan version whose moves are all made.
	Version int `json:"version,omitempty"`
	// FromV2 reports that the data directory held v2 state when the moves
	// of the default namespace's state were planned.
	// It is nil when a release that did not record it planned those moves.
	FromV2 *bool `json:"fromV2,omitempty"`
	// UndoneAt is when dagu migrate undo gave the data back to v2, in UTC.
	// The undo writes it with the phase undone.
	UndoneAt time.Time `json:"undoneAt,omitzero"`
}

// done reports whether the migration is finished, up to the moves that this
// release plans.
func (s statusFile) done() bool {
	return s.Phase == phaseDone && s.Version >= planVersion
}

// readStatus returns the status last written, and false when none was.
// An unreadable status is an error rather than "not done": migrating again
// after a finished migration could undo moves that later processes built on.
func (j journal) readStatus() (statusFile, bool, error) {
	var status statusFile
	found, err := j.readJSON(statusFileName, &status)
	if err != nil || !found {
		return statusFile{}, found, err
	}
	if status.Phase == "" {
		return statusFile{}, false, fmt.Errorf("read %s: no phase", j.path(statusFileName))
	}
	return status, true, nil
}

func (j journal) writeStatus(status statusFile) error {
	return j.writeJSON(statusFileName, status)
}

// readPlan returns the recorded plan, and false when none was recorded.
func (j journal) readPlan() (planFile, bool, error) {
	var plan planFile
	found, err := j.readJSON(planFileName, &plan)
	return plan, found, err
}

func (j journal) writePlan(plan planFile) error {
	return j.writeJSON(planFileName, plan)
}

// reset removes a finished plan and the records of its moves, so the next
// migration plans again. The records go first: a crash before the plan goes
// replays the finished plan, whose sources are gone, so it moves nothing.
func (j journal) reset() error {
	for _, name := range []string{movedFileName, installingFileName, planFileName} {
		if err := fileutil.Remove(j.path(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", j.path(name), err)
		}
	}
	return nil
}

// readMoved returns the indexes below total that the journal records as
// moved. A line that a crash cut short is skipped; its move runs again and
// finds itself done.
func (j journal) readMoved(total int) (map[int]struct{}, error) {
	return j.readIndexes(movedFileName, total)
}

func (j journal) markMoved(index int) error {
	if err := fileutil.AppendLines(j.path(movedFileName), filePerm, []byte(strconv.Itoa(index))); err != nil {
		return fmt.Errorf("record move %d in %s: %w", index, j.path(movedFileName), err)
	}
	return nil
}

// readInstalling returns the indexes below total whose copy the journal
// records as about to take its destination's name.
func (j journal) readInstalling(total int) (map[int]struct{}, error) {
	return j.readIndexes(installingFileName, total)
}

// markInstalling records that the copy of the move at index is about to take
// its destination's name. The record is durable once it returns, so no
// installed copy outlasts a crash without it.
func (j journal) markInstalling(index int) error {
	path := j.path(installingFileName)
	if err := fileutil.AppendLines(path, filePerm, []byte(strconv.Itoa(index))); err != nil {
		return fmt.Errorf("record the copy of move %d in %s: %w", index, path, err)
	}
	if err := syncFile(path); err != nil {
		return fmt.Errorf("sync %s: %w", path, err)
	}
	return fileutil.SyncDir(j.dir)
}

func (j journal) readIndexes(name string, total int) (map[int]struct{}, error) {
	indexes := make(map[int]struct{})
	data, err := fileutil.ReadFile(j.path(name))
	if errors.Is(err, fs.ErrNotExist) {
		return indexes, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", j.path(name), err)
	}
	for line := range bytes.Lines(data) {
		index, err := strconv.Atoi(string(bytes.TrimSpace(line)))
		if err == nil && index >= 0 && index < total {
			indexes[index] = struct{}{}
		}
	}
	return indexes, nil
}

func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0) //nolint:gosec // path lies in the journal directory
	if err != nil {
		return err
	}
	if err := fileutil.Sync(f); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func (j journal) readJSON(name string, v any) (bool, error) {
	data, err := fileutil.ReadFile(j.path(name))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", j.path(name), err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		return false, fmt.Errorf("read %s: %w", j.path(name), err)
	}
	return true, nil
}

func (j journal) writeJSON(name string, v any) error {
	if err := fileutil.MkdirAll(j.dir, dirPerm); err != nil {
		return fmt.Errorf("create %s: %w", j.dir, err)
	}
	if err := fileutil.WriteJSONAtomic(j.path(name), v, filePerm); err != nil {
		return fmt.Errorf("write %s: %w", j.path(name), err)
	}
	return nil
}

func (j journal) path(name string) string {
	return filepath.Join(j.dir, name)
}
