// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v3/internal/a2apub"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/skill"
	"github.com/dagucloud/dagu/v3/internal/workspace"
)

// SyncStatus represents the synchronization status of a tracked item.
type SyncStatus string

const (
	// StatusSynced indicates the item is in sync with remote.
	StatusSynced SyncStatus = "synced"

	// StatusModified indicates the item has local modifications.
	StatusModified SyncStatus = "modified"

	// StatusUntracked indicates the item exists only locally.
	StatusUntracked SyncStatus = "untracked"

	// StatusConflict indicates a conflict between local and remote versions.
	StatusConflict SyncStatus = "conflict"

	// StatusMissing indicates a previously tracked file is no longer on disk.
	StatusMissing SyncStatus = "missing"
)

const (
	wikiDir       = "wiki"
	legacyDocsDir = "docs"
	baseConfigID  = "base"
	// calendarsDir is the repository folder of business calendar files.
	calendarsDir = "calendars"
	// a2aDir is the repository folder of A2A publishing files.
	a2aDir = "a2a"
	// skillsDir is the repository folder of skills.
	skillsDir = "skills"

	// wikiPageAssetsDirName is the reserved subtree holding page attachments.
	wikiPageAssetsDirName = ".attachments"
)

// SyncItemKind identifies a supported Git Sync item type.
type SyncItemKind string

const (
	SyncItemKindDAG      SyncItemKind = "dag"
	SyncItemKindWikiPage SyncItemKind = "doc"
	SyncItemKindFile     SyncItemKind = "file"
	// SyncItemKindWikiPageAsset is a binary page attachment. Its ID keeps the
	// file extension so names inside one attachment
	// directory differ only by extension.
	SyncItemKindWikiPageAsset SyncItemKind = "doc-asset"
	// SyncItemKindCalendar is a business calendar file. Its ID is the
	// calendar name in the calendars folder.
	SyncItemKindCalendar SyncItemKind = "calendar"
	// SyncItemKindA2APublishing is an A2A publishing file. Its ID is the
	// agent ID in the a2a folder.
	SyncItemKindA2APublishing SyncItemKind = "a2a-publishing"
	// SyncItemKindSkill is a file of a skill in the skills folder. Like a
	// supporting file, its ID is its path and it keeps its execute bit.
	SyncItemKindSkill SyncItemKind = "skill"
	// SyncItemKindBaseConfig is the base config of a namespace, the file
	// base.yaml at the top of its DAG directory. Its ID is always base.
	// Only a service WithBaseConfig has it.
	SyncItemKindBaseConfig SyncItemKind = "base-config"
)

// SyncItemKindForID derives the item type from its normalized ID.
func SyncItemKindForID(id string) SyncItemKind {
	id = normalizeDAGIDSeparators(id)
	if hasWikiPrefix(id, wikiPageAssetsDirName+"/") {
		return SyncItemKindWikiPageAsset
	}
	if hasWikiPrefix(id, "") {
		return SyncItemKindWikiPage
	}
	if isSkillItemID(id) {
		return SyncItemKindSkill
	}
	if isCalendarItemID(id) {
		return SyncItemKindCalendar
	}
	if isA2AItemID(id) {
		return SyncItemKindA2APublishing
	}
	if id == baseConfigID {
		return SyncItemKindBaseConfig
	}
	return SyncItemKindDAG
}

// isSkillItemID reports whether an item ID names a file that a skill in the
// skills folder can hold.
func isSkillItemID(id string) bool {
	rest, ok := strings.CutPrefix(id, skillsDir+"/")
	if !ok {
		return false
	}
	name, rel, ok := strings.Cut(rest, "/")
	if !ok || !skill.IsSafeFolderName(name) {
		return false
	}
	_, err := skill.CheckPath(rel)
	return err == nil
}

// isFileKind reports whether items of kind are files named by their path that
// keep their execute bit: supporting files and the files of skills.
func isFileKind(kind SyncItemKind) bool {
	return kind == SyncItemKindFile || kind == SyncItemKindSkill
}

// isCalendarItemID reports whether an item ID names a calendar file: a
// valid calendar name directly in the calendars folder.
func isCalendarItemID(id string) bool {
	name, ok := strings.CutPrefix(normalizeDAGIDSeparators(id), calendarsDir+"/")
	return ok && ir.ValidateCalendarName(name) == nil
}

// isA2AItemID reports whether an item ID names a publishing file: a valid
// agent ID directly in the a2a folder.
func isA2AItemID(id string) bool {
	name, ok := strings.CutPrefix(normalizeDAGIDSeparators(id), a2aDir+"/")
	return ok && a2apub.ValidateID(name) == nil
}

func hasWikiPrefix(id, suffix string) bool {
	return strings.HasPrefix(id, wikiDir+"/"+suffix) ||
		strings.HasPrefix(id, legacyDocsDir+"/"+suffix)
}

func isWikiPageFile(id string) bool {
	return SyncItemKindForID(id) == SyncItemKindWikiPage
}

func isWikiPageAssetFile(id string) bool {
	return SyncItemKindForID(id) == SyncItemKindWikiPageAsset
}

func wikiRepoDirForID(id string) string {
	id = normalizeDAGIDSeparators(id)
	if strings.HasPrefix(id, legacyDocsDir+"/") {
		return legacyDocsDir
	}
	return wikiDir
}

func isBaseConfigID(id string) bool {
	id = normalizeDAGIDSeparators(id)
	if id == baseConfigID {
		return true
	}
	_, ok := workspaceBaseConfigNameFromID(id)
	return ok
}

func workspaceBaseConfigNameFromID(id string) (string, bool) {
	parts := strings.Split(normalizeDAGIDSeparators(id), "/")
	if len(parts) != 3 {
		return "", false
	}
	if parts[0] != workspace.BaseConfigDirName || parts[2] != workspace.BaseConfigStem() {
		return "", false
	}
	if err := workspace.ValidateName(parts[1]); err != nil {
		return "", false
	}
	return parts[1], true
}

func normalizeDAGIDSeparators(id string) string {
	return strings.ReplaceAll(id, "\\", "/")
}

// State represents the overall sync state.
type State struct {
	// Version is the state file format version.
	Version int `json:"version"`

	// Repository is the repository URL.
	Repository string `json:"repository"`

	// Branch is the branch being synced.
	Branch string `json:"branch"`

	// Path is the path in the repository that the last pull synced.
	Path string `json:"path,omitempty"`

	// LastSyncAt is the timestamp of the last successful sync.
	LastSyncAt *time.Time `json:"lastSyncAt,omitempty"`

	// LastSyncCommit is the commit hash of the last sync.
	LastSyncCommit string `json:"lastSyncCommit,omitempty"`

	// LastSyncStatus is the status of the last sync operation.
	LastSyncStatus string `json:"lastSyncStatus,omitempty"`

	// LastError is the error message from the last failed sync.
	LastError *string `json:"lastError,omitempty"`

	// Items contains sync state keyed by normalized item ID.
	Items map[string]*SyncItemState `json:"dags"`
}

// SyncItemState represents the sync state for a single item.
type SyncItemState struct {
	// Status is the current sync status.
	Status SyncStatus `json:"status"`

	// Kind identifies the tracked item type.
	Kind SyncItemKind `json:"kind,omitempty"`

	// FileExtension is the extension used by the tracked file.
	FileExtension string `json:"fileExtension,omitempty"`

	// BaseCommit is the commit hash when the item was last synced.
	BaseCommit string `json:"baseCommit,omitempty"`

	// LastSyncedHash is the content hash when the item was last synced.
	LastSyncedHash string `json:"lastSyncedHash,omitempty"`

	// LastSyncedAt is when the item was last synced.
	LastSyncedAt *time.Time `json:"lastSyncedAt,omitempty"`

	// ModifiedAt is when the item was last modified locally.
	ModifiedAt *time.Time `json:"modifiedAt,omitempty"`

	// LocalHash is the current local content hash.
	LocalHash string `json:"localHash,omitempty"`

	// RemoteCommit is the commit hash of the conflicting remote version.
	RemoteCommit string `json:"remoteCommit,omitempty"`

	// RemoteAuthor is the author of the conflicting remote commit.
	RemoteAuthor string `json:"remoteAuthor,omitempty"`

	// RemoteMessage is the commit message of the conflicting remote commit.
	RemoteMessage string `json:"remoteMessage,omitempty"`

	// LastSyncedExecutable is the executable bit at the last successful sync.
	LastSyncedExecutable bool `json:"lastSyncedExecutable,omitempty"`

	// LocalExecutable is the current local executable bit.
	LocalExecutable bool `json:"localExecutable,omitempty"`

	// RemoteExecutable is the executable bit of a conflicting remote file.
	RemoteExecutable bool `json:"remoteExecutable,omitempty"`

	// RemoteDeleted indicates that a conflicting remote file was deleted.
	RemoteDeleted bool `json:"remoteDeleted,omitempty"`

	// ConflictDetectedAt is when the conflict was detected.
	ConflictDetectedAt *time.Time `json:"conflictDetectedAt,omitempty"`

	// PreviousStatus is the status before transitioning to missing.
	PreviousStatus string `json:"previousStatus,omitempty"`

	// MissingAt is when the file was first detected as missing.
	MissingAt *time.Time `json:"missingAt,omitempty"`

	// LastStatModTime is the file modification time used for stat-before-hash optimization.
	LastStatModTime *time.Time `json:"lastStatModTime,omitempty"`

	// LastStatSize is the file size used for stat-before-hash optimization.
	LastStatSize *int64 `json:"lastStatSize,omitempty"`

	// HandedOff marks an item whose path another sync took over while its
	// local file could not be removed yet.
	HandedOff bool `json:"handedOff,omitempty"`
}

// inConflict reports whether the item conflicts with a remote change, also
// after its file was deleted here.
func (s *SyncItemState) inConflict() bool {
	return s.Status == StatusConflict || (s.Status == StatusMissing && s.PreviousStatus == string(StatusConflict))
}

// neverSynced reports whether the item has never been in sync with the
// remote, so that the two share no version of it. A nil record is of a file
// that Git Sync does not know yet.
func (s *SyncItemState) neverSynced() bool {
	return s == nil || s.Status == StatusUntracked || s.LastSyncedAt == nil
}

// syncedVersion reports whether a file with the content hash and execute bit
// given is the version of the item last synced.
func (s *SyncItemState) syncedVersion(hash string, executable bool) bool {
	return !s.neverSynced() && s.LastSyncedHash == hash && (!isFileKind(s.Kind) || s.LastSyncedExecutable == executable)
}

// endConflict records that the remote holds the last synced version again. What
// is left of a conflict is the local edit or deletion.
func (s *SyncItemState) endConflict() {
	if !s.inConflict() {
		return
	}
	if s.Status == StatusMissing {
		s.PreviousStatus = string(StatusModified)
	} else {
		s.Status = StatusModified
		s.ModifiedAt = new(time.Now())
	}
	s.RemoteCommit, s.RemoteAuthor, s.RemoteMessage = "", "", ""
	s.RemoteExecutable, s.RemoteDeleted, s.ConflictDetectedAt = false, false, nil
}

// StateManager manages the sync state persistence.
type StateManager struct {
	statePath string
	mu        sync.Mutex
	state     *State
	// savedHash is the hash of the state file that state was read from or
	// saved to, or "" when there was no file.
	savedHash string
}

// NewStateManager creates a new state manager.
func NewStateManager(dataDir string) *StateManager {
	return &StateManager{
		statePath: filepath.Join(dataDir, "gitsync", "state.json"),
	}
}

// Load loads the state from disk.
func (m *StateManager) Load() (*State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	data, hash, err := m.readFile()
	if err != nil {
		return nil, err
	}
	return m.load(data, hash)
}

// readFile returns the content of the state file and its hash, which is ""
// when there is no file.
func (m *StateManager) readFile() (data []byte, hash string, _ error) {
	data, err := fileutil.ReadFile(m.statePath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("failed to read state file: %w", err)
	}
	return data, ComputeContentHash(data), nil
}

// load makes the content that readFile returned the current state. The caller
// holds mu.
func (m *StateManager) load(data []byte, hash string) (*State, error) {
	if hash == "" {
		m.state = &State{
			Version: 1,
			Items:   make(map[string]*SyncItemState),
		}
		m.savedHash = ""
		return m.state, nil
	}

	var state State
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, fmt.Errorf("failed to parse state file: %w", err)
	}

	if state.Items == nil {
		state.Items = make(map[string]*SyncItemState)
	}
	normalizeTrackedItems(&state)

	// Recheck content after loading; persisted stats may predate a same-tick edit.
	for _, itemState := range state.Items {
		itemState.LastStatModTime = nil
		itemState.LastStatSize = nil
	}

	m.state, m.savedHash = &state, hash
	return m.state, nil
}

func normalizeTrackedItems(state *State) {
	items := make(map[string]*SyncItemState, len(state.Items))
	moved := make(map[string]*SyncItemState)
	for itemID, itemState := range state.Items {
		if itemState == nil {
			continue
		}
		if itemState.Kind == "" {
			// A record without a kind predates calendar, publishing and skill
			// items, so a calendars/, a2a/ or skills/ ID in it names a DAG.
			itemState.Kind = SyncItemKindForID(itemID)
			if itemState.Kind == SyncItemKindCalendar || itemState.Kind == SyncItemKindA2APublishing || itemState.Kind == SyncItemKindSkill {
				itemState.Kind = SyncItemKindDAG
			}
		}
		switch itemState.Kind {
		case SyncItemKindFile:
			// The files of skills were supporting files before skill items.
			if isSkillItemID(itemID) {
				itemState.Kind = SyncItemKindSkill
			}
		case SyncItemKindDAG:
			// A YAML file of a skill was a DAG, whose ID drops the extension.
			if id := itemID + normalizeDAGFileExtension(itemState.FileExtension); isSkillItemID(id) {
				itemState.Kind = SyncItemKindSkill
				itemState.FileExtension = ""
				moved[id] = itemState
				continue
			}
		case SyncItemKindWikiPage, SyncItemKindWikiPageAsset, SyncItemKindCalendar, SyncItemKindA2APublishing, SyncItemKindSkill, SyncItemKindBaseConfig:
		default:
			continue
		}
		items[itemID] = itemState
	}
	// A record kept under its own ID wins over one moved to that ID.
	for id, itemState := range moved {
		if _, taken := items[id]; !taken {
			items[id] = itemState
		}
	}
	state.Items = items
}

// Save saves the state to disk.
func (m *StateManager) Save(state *State) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Ensure directory exists
	dir := filepath.Dir(m.statePath)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return fmt.Errorf("failed to create state directory: %w", err)
	}

	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal state: %w", err)
	}

	if err := fileutil.WriteFileAtomic(m.statePath, data, 0600); err != nil {
		return fmt.Errorf("failed to write state file: %w", err)
	}

	m.state, m.savedHash = state, ComputeContentHash(data)
	return nil
}

// GetState returns the state in memory, or loads the state file when another
// process, such as a CLI command beside the server, changed it since the last
// read or write here. It compares the content, since a file's time and size
// can stay the same after a change.
func (m *StateManager) GetState() (*State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	data, hash, err := m.readFile()
	if err != nil {
		return nil, err
	}
	if m.state != nil && hash == m.savedHash {
		return m.state, nil
	}
	return m.load(data, hash)
}

// ComputeContentHash computes the SHA256 hash of content bytes.
func ComputeContentHash(content []byte) string {
	hash, _ := computeContentHash(bytes.NewReader(content))
	return hash
}

func computeContentHash(reader io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, reader); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}
