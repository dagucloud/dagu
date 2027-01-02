// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package browserhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v3/internal/agentsession/host"
	"github.com/dagucloud/dagu/v3/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
)

const (
	// AgentProvider identifies browser steps in agent sessions.
	AgentProvider = "browser"
	// DataDirName is the directory under the Dagu data directory that holds
	// browser state.
	DataDirName = "browser"
)

// State describes who currently holds a browser session.
type State string

const (
	// StateRunning means a step execution, or a browser session command, is
	// driving the browser.
	StateRunning State = "running"
	// StateDetached means the browser waits for a step to resume it.
	StateDetached State = "detached"
	// StateInteractive means a browser session's browser waits for the
	// session's next command.
	StateInteractive State = "interactive"
	// StateEnded means a browser session's browser is closed. Its record
	// keeps the session's history until its deadline.
	StateEnded State = "ended"
)

const (
	recordsDirName     = "sessions"
	interactiveDirName = "interactive"
	recordFileExt      = ".json"
	recordFileMode     = 0o600
	recordDirMode      = 0o700
	sessionLockSuffix  = ".lock"
	sharedRecordPrefix = "share-"
)

// SessionRetention is how long a browser session's history is kept after
// its browser closed on its own.
const SessionRetention = 24 * time.Hour

// Record is the durable description of one browser session kept by a step.
type Record struct {
	ID       string `json:"id"`
	DAGName  string `json:"dagName"`
	DAGRunID string `json:"dagRunId"`
	StepName string `json:"stepName"`
	// RootDAGName and RootDAGRunID name the root of the DAG run, under which
	// a sub DAG-run is stored. A root run may name itself, and a record of an
	// earlier release names none.
	RootDAGName  string `json:"rootDagName,omitempty"`
	RootDAGRunID string `json:"rootDagRunId,omitempty"`
	// Namespace names the DAG run's namespace, so a sweep reads the run's
	// status from that namespace's runs. Its key keeps the name that earlier
	// releases stored.
	Namespace string `json:"project,omitempty"`
	// Library reports that the run is a run of a library DAG, which the
	// namespace keeps apart from its own runs.
	Library bool `json:"library,omitempty"`
	// Generation is the agent-session generation that owns the browser.
	Generation int   `json:"generation"`
	State      State `json:"state"`
	// Deadline bounds how long a detached browser waits to be resumed.
	Deadline time.Time `json:"deadline,omitzero"`

	CDPURL          string `json:"cdpUrl"`
	ExtensionID     string `json:"extensionId,omitempty"`
	ExtensionDir    string `json:"extensionDir,omitempty"`
	UserDataDir     string `json:"userDataDir,omitempty"`
	OwnsUserDataDir bool   `json:"ownsUserDataDir,omitempty"`
	Profile         string `json:"profile,omitempty"`
	DownloadsDir    string `json:"downloadsDir,omitempty"`

	// BrowserPID and BrowserStartedAt identify the browser process, so it can
	// be ended when it no longer answers on its DevTools address.
	BrowserPID       int   `json:"browserPid,omitempty"`
	BrowserStartedAt int64 `json:"browserStartedAt,omitempty"`

	// CertProxyURL locates the proxy presenting the browser's client
	// certificates, which runs while the browser does; CertProxyPID and
	// CertProxyStartedAt identify its process, so it can be ended with the
	// browser.
	CertProxyURL       string `json:"certProxyUrl,omitempty"`
	CertProxyPID       int    `json:"certProxyPid,omitempty"`
	CertProxyStartedAt int64  `json:"certProxyStartedAt,omitempty"`

	// WriteGateURL locates the gate deciding the browser's writes;
	// WriteGatePID and WriteGateStartedAt identify its process. A browser
	// whose gate is gone sends writes nothing decides, so it is closed.
	// WriteGateSeq is the last of the gate's events reported.
	WriteGateURL       string `json:"writeGateUrl,omitempty"`
	WriteGatePID       int    `json:"writeGatePid,omitempty"`
	WriteGateStartedAt int64  `json:"writeGateStartedAt,omitempty"`
	WriteGateSeq       int64  `json:"writeGateSeq,omitempty"`

	// OwnerPID and OwnerStartedAt identify the process driving a running
	// browser, so a crashed owner can be detected even after PID reuse.
	OwnerPID       int   `json:"ownerPid,omitempty"`
	OwnerStartedAt int64 `json:"ownerStartedAt,omitempty"`

	// Cursor is the index of the next operation a resumed step runs.
	Cursor int `json:"cursor"`
	// Outputs holds values extracted before the step detached.
	Outputs map[string]any `json:"outputs,omitempty"`
	// Downloads holds the absolute paths of the files saved before the step
	// detached, in the order they finished.
	Downloads []string `json:"downloads,omitempty"`
	// ReplayPending and ReplayUsed carry the step's replay cache changes
	// across the wait: the act operations it recorded or dropped, applied
	// only if the step succeeds, and the recordings it replayed, as they
	// were read.
	ReplayPending map[string]json.RawMessage `json:"replayPending,omitempty"`
	ReplayUsed    map[string]json.RawMessage `json:"replayUsed,omitempty"`

	// WorkDir holds the files a browser session owns, such as its
	// screenshots and downloads. It is removed with the browser.
	WorkDir string `json:"workDir,omitempty"`
	// Interactive is a browser session's own state, which the browser
	// runtime defines.
	Interactive json.RawMessage `json:"interactive,omitempty"`
}

// Waiting reports whether the step can still resume the detached browser.
func (r Record) Waiting(now time.Time) bool {
	return r.State == StateDetached && now.Before(r.Deadline)
}

// HoldsProfile reports whether a browser session's record holds the
// session's profile: the session has one, and its browser is open on it.
func (r Record) HoldsProfile() bool {
	return r.Profile != "" && (r.State == StateInteractive || r.State == StateRunning)
}

// RunsOn reports whether the record's browser runs on the directory dir,
// also when a symbolic link spells one of the two paths another way.
func (r Record) RunsOn(dir string) bool {
	own, err := os.Stat(r.UserDataDir)
	if err != nil {
		return false
	}
	other, err := os.Stat(dir)
	return err == nil && os.SameFile(own, other)
}

// profilesDirName is the directory of a namespace's browser profiles in its
// browser data.
const profilesDirName = "profiles"

// ProfileDir returns the directory of the browser profile called name of the
// namespace whose data directory is namespaceDataDir.
func ProfileDir(namespaceDataDir, name string) string {
	return filepath.Join(namespaceDataDir, DataDirName, profilesDirName, name)
}

// Key names a step's browser or a shared browser, including its name
// before records were scoped to a run.
type Key struct {
	ID       string
	legacyID string
	aliasID  string
	run      host.Run
	step     string
}

// StepKey identifies the browser of one step, within its foreach item if any.
func StepKey(run host.Run, item, step string) Key {
	k := Key{
		ID:       host.RecordID(run.Key(), item, step),
		legacyID: host.RecordID(run.DAGRunID, item, step),
		run:      run, step: step,
	}
	if alias, ok := run.AliasRun(); ok {
		k.aliasID = host.RecordID(alias.Key(), item, step)
	}
	return k
}

// SharedKey identifies the browser the steps of one run share under name.
// Any of those steps may have used it last.
func SharedKey(run host.Run, name string) Key {
	k := Key{
		ID:       sharedRecordPrefix + host.RecordID(run.Key(), name),
		legacyID: sharedRecordPrefix + host.RecordID(run.DAGRunID, name),
		run:      run,
	}
	if alias, ok := run.AliasRun(); ok {
		k.aliasID = sharedRecordPrefix + host.RecordID(alias.Key(), name)
	}
	return k
}

// Load checks the named scope, the worker's earlier ID-based scope, then
// the original unscoped path. expiresAt is the expiry of the question, if known.
func (k Key) Load(store *Store, expiresAt string) (Record, error) {
	record, err := store.Load(k.ID)
	if errors.Is(err, os.ErrNotExist) {
		record, err = k.loadAlias(store)
	}
	if errors.Is(err, os.ErrNotExist) {
		return k.loadOwned(store, k.legacyID, k.run, expiresAt)
	}
	return record, err
}

func (r Record) owner() host.Run {
	return host.Run{Namespace: r.Namespace, Library: r.Library, DAGName: r.DAGName, DAGRunID: r.DAGRunID}
}

func (k Key) loadAlias(store *Store) (Record, error) {
	alias, ok := k.run.AliasRun()
	if !ok {
		return Record{}, os.ErrNotExist
	}
	return k.loadOwned(store, k.aliasID, alias, "")
}

func (k Key) loadOwned(store *Store, id string, run host.Run, expiresAt string) (Record, error) {
	record, err := store.Load(id)
	if err != nil {
		return Record{}, err
	}
	if record.ID != id || k.step != "" && record.StepName != k.step {
		return Record{}, os.ErrNotExist
	}
	if record.owner().Normalized() == run.Normalized() {
		return record, nil
	}
	// Older workers omitted the scope but saved the exact deadline of the ask.
	if expiresAt != "" && record.Namespace == "" && !record.Library &&
		record.DAGName == run.DAGName && record.DAGRunID == run.DAGRunID &&
		!record.Deadline.IsZero() && record.Deadline.UTC().Format(time.RFC3339Nano) == expiresAt {
		return record, nil
	}
	return Record{}, os.ErrNotExist
}

// Release closes browsers left by a previous attempt of this run.
func (k Key) Release(ctx context.Context, store *Store) error {
	if record, err := store.Load(k.ID); err == nil {
		if err := Release(ctx, store, record); err != nil {
			return err
		}
	}
	if record, err := k.loadAlias(store); err == nil {
		if err := Release(ctx, store, record); err != nil {
			return err
		}
	}
	if record, err := k.loadOwned(store, k.legacyID, k.run, ""); err == nil {
		return Release(ctx, store, record)
	}
	return nil
}

// Store persists browser session records as private files.
type Store struct {
	dir string
}

// NewStore returns the store of the browsers steps keep, rooted under the
// browser data directory.
func NewStore(browserDataDir string) *Store {
	return &Store{dir: filepath.Join(browserDataDir, recordsDirName)}
}

// NewInteractiveStore returns the store of browser sessions, rooted under
// the browser data directory. It is kept apart from the steps' store, whose
// sweeps release records in states they do not know.
func NewInteractiveStore(browserDataDir string) *Store {
	return &Store{dir: filepath.Join(browserDataDir, interactiveDirName)}
}

// WorkDir returns the directory for the files the session id owns.
func (s *Store) WorkDir(id string) string {
	return filepath.Join(s.dir, id)
}

// SessionLock returns the lock held by whatever uses the browser of the
// session id: one of its commands, or a sweep closing it.
func (s *Store) SessionLock(id string) dirlock.DirLock {
	return dirlock.New(s.lockDir(id), nil)
}

// Purge removes the record of id with its work and lock directories.
func (s *Store) Purge(id string) error {
	return errors.Join(os.RemoveAll(s.WorkDir(id)), os.RemoveAll(s.lockDir(id)), s.Delete(id))
}

func (s *Store) lockDir(id string) string {
	return filepath.Join(s.dir, id+sessionLockSuffix)
}

// Save writes the record, replacing any previous version.
func (s *Store) Save(record Record) error {
	if record.ID == "" {
		return errors.New("browser session record id is required")
	}
	if err := os.MkdirAll(s.dir, recordDirMode); err != nil {
		return fmt.Errorf("create browser session directory: %w", err)
	}
	return fileutil.WriteJSONAtomic(s.path(record.ID), record, recordFileMode)
}

// Load returns the record with id. A missing record reports os.ErrNotExist.
func (s *Store) Load(id string) (Record, error) {
	data, err := fileutil.ReadFile(s.path(id))
	if err != nil {
		return Record{}, err
	}
	var record Record
	if err := json.Unmarshal(data, &record); err != nil {
		return Record{}, fmt.Errorf("decode browser session record %s: %w", id, err)
	}
	return record, nil
}

// WaitingChild finds a detached step when an older coordinator omitted
// the child DAG name needed to compute its key.
func (s *Store) WaitingChild(root host.Run, childID, step string, now time.Time) (Record, error) {
	entries, err := fileutil.ReadDir(s.dir)
	if err != nil {
		return Record{}, err
	}
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), recordFileExt)
		if !ok || entry.IsDir() || strings.HasPrefix(id, sharedRecordPrefix) {
			continue
		}
		record, err := s.Load(id)
		if err != nil || record.ID != id || record.DAGRunID != childID || record.StepName != step || !record.Waiting(now) {
			continue
		}
		owner := record.owner()
		key := StepKey(owner, "", step)
		legacy := id == key.legacyID
		if (legacy || id == key.ID) && root.OwnsChild(owner, record.RootDAGName, record.RootDAGRunID, legacy) {
			return record, nil
		}
	}
	return Record{}, os.ErrNotExist
}

// Delete removes the record with id. A missing record is not an error.
func (s *Store) Delete(id string) error {
	if err := fileutil.Remove(s.path(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// List returns every readable record.
func (s *Store) List() ([]Record, error) {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	records := make([]Record, 0, len(entries))
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), recordFileExt)
		if entry.IsDir() || !ok {
			continue
		}
		record, err := s.Load(id)
		if err != nil {
			// A record being replaced or removed concurrently is skipped.
			continue
		}
		records = append(records, record)
	}
	return records, nil
}

func (s *Store) path(id string) string {
	return filepath.Join(s.dir, id+recordFileExt)
}
