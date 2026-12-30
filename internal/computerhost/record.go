// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package computerhost keeps the state of computer steps that the server,
// CLI and executor share.
package computerhost

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v3/internal/agentsession/host"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
)

const (
	// AgentProvider identifies computer steps in agent sessions.
	AgentProvider = "computer"
	// DataDirName is the directory under the Dagu data directory that holds
	// computer step state.
	DataDirName = "computer"
)

const (
	recordsDirName = "sessions"
	recordFileExt  = ".json"
	recordFileMode = 0o600
	recordDirMode  = 0o700
)

// Step identifies a computer step, within its foreach item if any.
type Step struct {
	host.Run
	StepName    string `json:"stepName"`
	ForeachItem string `json:"foreachItem,omitempty"`
}

func (s Step) alias() (Step, bool) {
	alias, ok := s.AliasRun()
	s.Run = alias
	return s, ok
}

// Record describes a computer step that paused for input. It exists only
// while the step waits.
type Record struct {
	Step
	legacy bool
	// Older coordinators identify a waiting child by its root and child run ID.
	RootDAGName  string `json:"rootDagName,omitempty"`
	RootDAGRunID string `json:"rootDagRunId,omitempty"`
	// Generation is the agent-session generation that paused.
	Generation int `json:"generation"`
	// Deadline bounds how long the step waits to be resumed.
	Deadline time.Time `json:"deadline"`
	// Cursor is the index of the next operation a resumed step runs.
	Cursor int `json:"cursor"`
	// Outputs holds values extracted before the step paused.
	Outputs map[string]any `json:"outputs,omitempty"`
	// ReplayPending and ReplayUsed carry the step's replay cache changes
	// across the pause: the act operations it recorded or dropped, applied
	// only if the step succeeds, and the recordings it replayed, as they
	// were read.
	ReplayPending map[string]json.RawMessage `json:"replayPending,omitempty"`
	ReplayUsed    map[string]json.RawMessage `json:"replayUsed,omitempty"`
	// Screen marks a step that paused to be let use the screen, which
	// resumes at Cursor holding that leave, and Granted one a person let
	// use it before the pause. Act holds what the act at Cursor carried out
	// before it paused, which the resumed act neither repeats nor forgets.
	Screen  bool            `json:"screen,omitempty"`
	Granted bool            `json:"granted,omitempty"`
	Act     json.RawMessage `json:"act,omitempty"`
}

// Waiting reports whether the record still accepts a resume at now.
func (r Record) Waiting(now time.Time) bool {
	return now.Before(r.Deadline)
}

// recordFileName is the name used by computer watch and by pauses
// written before records were scoped to a run.
func recordFileName(dagRunID, stepName string) string {
	return host.RecordID(dagRunID, stepName) + recordFileExt
}

// Store persists records as private files.
type Store struct {
	dir string
}

// NewStore returns a store rooted under the computer data directory.
func NewStore(computerDataDir string) *Store {
	return &Store{dir: filepath.Join(computerDataDir, recordsDirName)}
}

// Save writes the record of its step, replacing any previous version, and
// removes records whose deadline passed.
func (s *Store) Save(record Record) error {
	if record.DAGRunID == "" || record.StepName == "" {
		return errors.New("computer session record needs a DAG run ID and a step name")
	}
	if err := os.MkdirAll(s.dir, recordDirMode); err != nil {
		return fmt.Errorf("create computer session directory: %w", err)
	}
	s.removeExpired(time.Now())
	return fileutil.WriteJSONAtomic(s.path(record.Step), record, recordFileMode)
}

// Load finds the pause of step. expiresAt is the expiry of its question,
// when known. A missing record reports os.ErrNotExist.
func (s *Store) Load(step Step, expiresAt string) (Record, error) {
	record, err := s.load(s.path(step))
	if errors.Is(err, os.ErrNotExist) {
		if alias, ok := step.alias(); ok {
			record, err = s.load(s.path(alias))
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		return s.loadLegacy(step, expiresAt, false)
	}
	return record, err
}

func (s *Store) loadLegacy(step Step, expiresAt string, clearing bool) (Record, error) {
	// Distinguish missing scope from an explicitly recorded default.
	var old struct {
		Record
		Namespace *string `json:"namespace"`
		Library   *bool   `json:"library"`
	}
	if err := readRecord(s.legacyPath(step), &old); err != nil {
		return Record{}, err
	}
	record := old.Record
	if record.DAGName != step.DAGName || record.DAGRunID != step.DAGRunID || record.StepName != step.StepName {
		return Record{}, os.ErrNotExist
	}
	if old.Namespace != nil {
		record.Namespace = *old.Namespace
	}
	if old.Library != nil {
		record.Library = *old.Library
	}
	// Old pauses shared a deadline with their question, down to the
	// nanosecond. A fresh start without that evidence leaves an unscoped
	// pause for expiry, since any namespace could have written it.
	unscoped := old.Namespace == nil && old.Library == nil && record.ForeachItem == ""
	if unscoped && (clearing || expiresAt != "") {
		if record.Deadline.UTC().Format(time.RFC3339Nano) != expiresAt {
			return Record{}, os.ErrNotExist
		}
	} else if record.Normalized() != step.Normalized() || record.ForeachItem != step.ForeachItem {
		return Record{}, os.ErrNotExist
	}
	record.legacy = true
	return record, nil
}

// WaitingChild finds a pause when an older coordinator omitted the child
// DAG name needed to compute its key.
func (s *Store) WaitingChild(root host.Run, childID, step string, now time.Time) (Record, error) {
	entries, err := fileutil.ReadDir(s.dir)
	if err != nil {
		return Record{}, err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), recordFileExt) {
			continue
		}
		path := filepath.Join(s.dir, entry.Name())
		record, err := s.load(path)
		if err != nil || record.DAGRunID != childID || record.StepName != step || record.ForeachItem != "" || !record.Waiting(now) {
			continue
		}
		record.legacy = path == s.legacyPath(record.Step)
		if (record.legacy || path == s.path(record.Step)) && root.OwnsChild(record.Run, record.RootDAGName, record.RootDAGRunID, record.legacy) {
			return record, nil
		}
	}
	return Record{}, os.ErrNotExist
}

// Delete removes the record from the file Load found it in.
func (s *Store) Delete(record Record) error {
	if record.legacy {
		return removeRecord(s.legacyPath(record.Step))
	}
	return removeRecord(s.path(record.Step))
}

// Clear removes pauses of earlier attempts of step.
func (s *Store) Clear(step Step, expiresAt string) error {
	if err := removeRecord(s.path(step)); err != nil {
		return err
	}
	if alias, ok := step.alias(); ok {
		if err := removeRecord(s.path(alias)); err != nil {
			return err
		}
	}
	record, err := s.loadLegacy(step, expiresAt, true)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.Delete(record)
}

func removeRecord(path string) error {
	if err := fileutil.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s *Store) load(path string) (Record, error) {
	var record Record
	err := readRecord(path, &record)
	return record, err
}

func readRecord(path string, record any) error {
	data, err := fileutil.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, record); err != nil {
		return fmt.Errorf("decode computer session record %s: %w", filepath.Base(path), err)
	}
	return nil
}

// removeExpired deletes records no step can resume any more.
func (s *Store) removeExpired(now time.Time) {
	entries, err := fileutil.ReadDir(s.dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), recordFileExt) {
			continue
		}
		path := filepath.Join(s.dir, entry.Name())
		if record, err := s.load(path); err == nil && !record.Waiting(now) {
			_ = fileutil.Remove(path)
		}
	}
}

func (s *Store) path(step Step) string {
	return filepath.Join(s.dir, host.RecordID(step.Key(), step.ForeachItem, step.StepName)+recordFileExt)
}

func (s *Store) legacyPath(step Step) string {
	return filepath.Join(s.dir, recordFileName(step.DAGRunID, step.StepName))
}
