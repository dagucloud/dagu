// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package computerhost

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/procutil"
)

const workingDirName = "working"

// Working describes a computer step at work, so that others can watch the
// applications it works in. It exists from the step's first application
// until the step ends or pauses.
type Working struct {
	DAGName  string `json:"dagName"`
	DAGRunID string `json:"dagRunId"`
	StepName string `json:"stepName"`
	// Apps names the applications, in the order the step came to them.
	Apps []string `json:"apps"`
	// OwnerPID and OwnerStartedAt identify the process running the step, so
	// a record a crash left behind is told apart even after PID reuse.
	OwnerPID       int   `json:"ownerPid"`
	OwnerStartedAt int64 `json:"ownerStartedAt,omitempty"`
}

// WorkingStore persists the records of the steps at work as private files.
type WorkingStore struct {
	dir string
}

// NewWorkingStore returns a store rooted under the computer data directory.
func NewWorkingStore(computerDataDir string) *WorkingStore {
	return &WorkingStore{dir: filepath.Join(computerDataDir, workingDirName)}
}

// Save writes the record of its step as run by this process, replacing any
// previous version.
func (s *WorkingStore) Save(record Working) error {
	if record.DAGRunID == "" || record.StepName == "" {
		return errors.New("a record of a computer step needs a DAG run ID and a step name")
	}
	record.OwnerPID = os.Getpid()
	record.OwnerStartedAt, _ = procutil.StartTime(record.OwnerPID)
	if err := os.MkdirAll(s.dir, recordDirMode); err != nil {
		return fmt.Errorf("create the directory of computer steps at work: %w", err)
	}
	return fileutil.WriteJSONAtomic(s.path(record.DAGRunID, record.StepName), record, recordFileMode)
}

// Load returns the record of a step of a DAG run. A step that is not at work
// reports os.ErrNotExist, also when a crash left its record behind.
func (s *WorkingStore) Load(dagRunID, stepName string) (Working, error) {
	data, err := os.ReadFile(s.path(dagRunID, stepName))
	if err != nil {
		return Working{}, err
	}
	var record Working
	if err := json.Unmarshal(data, &record); err != nil {
		return Working{}, fmt.Errorf("decode the record of a computer step at work: %w", err)
	}
	if !procutil.IsAlive(record.OwnerPID) {
		return Working{}, os.ErrNotExist
	}
	// Without a start time to compare, a live PID is trusted.
	if matched, _, ok := procutil.MatchesStartTime(record.OwnerPID, record.OwnerStartedAt); ok && !matched {
		return Working{}, os.ErrNotExist
	}
	return record, nil
}

// Delete removes the record of a step of a DAG run. A missing record is not
// an error.
func (s *WorkingStore) Delete(dagRunID, stepName string) error {
	if err := os.Remove(s.path(dagRunID, stepName)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s *WorkingStore) path(dagRunID, stepName string) string {
	return filepath.Join(s.dir, recordFileName(dagRunID, stepName))
}
