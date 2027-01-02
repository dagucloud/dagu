// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v3/internal/a2apub"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/dagfiles"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/skill"
	"github.com/dagucloud/dagu/v3/internal/wiki"
)

// Service defines the interface for Git sync operations.
type Service interface {
	// Pull fetches and merges changes from the remote repository. With an
	// inventory path, it then makes the node inventories match that file.
	Pull(ctx context.Context) (*SyncResult, error)

	// Publish commits and pushes a single sync item to the remote.
	Publish(ctx context.Context, itemID, message string, force bool) (*SyncResult, error)

	// PublishAll commits and pushes the sync items of itemIDs, and deletes
	// the files of the missing items of deleteIDs from the branch, in one
	// commit. The deleted items are listed in Deleted. It fails with a
	// ValidationError, and commits nothing, when an item of itemIDs is
	// missing, an item of deleteIDs is not missing or its file is back, or
	// an item is in both. With a deletion in the commit, a file that cannot
	// be copied fails it too.
	PublishAll(ctx context.Context, message string, itemIDs, deleteIDs []string) (*SyncResult, error)

	// Discard discards local changes for a sync item.
	Discard(ctx context.Context, itemID string) error

	// GetStatus returns the overall sync status.
	GetStatus(ctx context.Context) (*OverallStatus, error)

	// GetSyncItemStatus returns the sync status for a specific item.
	GetSyncItemStatus(ctx context.Context, itemID string) (*SyncItemState, error)

	// GetSyncItemDiff returns the diff between local and remote versions of an item.
	GetSyncItemDiff(ctx context.Context, itemID string) (*SyncItemDiff, error)

	// Forget removes state entries for missing, untracked, or conflicting items.
	Forget(ctx context.Context, itemIDs []string) ([]string, error)

	// Cleanup removes all missing entries from state but deletions in
	// conflict, which wait for a decision.
	Cleanup(ctx context.Context) ([]string, error)

	// Delete removes an item from remote, local disk, and state. It fails
	// with a ValidationError when the item's file cannot be looked up.
	Delete(ctx context.Context, itemID, message string, force bool) error

	// DeleteBatch removes multiple items from remote, local disk, and state in a single commit.
	// It fails with a ValidationError when the file of an item cannot be looked up.
	DeleteBatch(ctx context.Context, itemIDs []string, message string, force bool) ([]string, error)

	// DeleteAllMissing removes all missing items from remote, local, and state.
	// An item whose file is back, or cannot be read, stays. It fails with a
	// ValidationError when none of the synced files of a directory can be
	// found.
	DeleteAllMissing(ctx context.Context, message string) ([]string, error)

	// Move renames a tracked item.
	Move(ctx context.Context, oldID, newID, message string, force bool) (*SyncResult, error)

	// Items returns the items that selectors name, as their files on disk
	// are now, with their revisions. It changes no state, and stops waiting
	// for an operation in progress, such as a pull, when ctx ends.
	Items(ctx context.Context, selectors []ItemSelector) ([]ItemView, error)

	// PlanChanges returns what PublishChanges would do with changes,
	// without committing anything.
	PlanChanges(ctx context.Context, changes ChangeSet) (*ChangePlan, error)

	// PublishChanges commits the items of changes, at their revisions, in
	// one commit and pushes it, or changes nothing.
	PublishChanges(ctx context.Context, changes ChangeSet) (*ChangeResult, error)

	// DiscardItems restores items, at their revisions, from the branch.
	DiscardItems(ctx context.Context, items []ItemRevision, dryRun bool) ([]PlannedItem, error)

	// FileRules returns the rules that classify the files of the DAG
	// directory. While Git sync is on, the .gitignore files of the clone
	// above the synced folder count too.
	FileRules(ctx context.Context) (*dagfiles.Rules, error)

	// FilesChanged tells the service that a file of the DAG directory was
	// saved or deleted, so that the next status shows the change at once.
	FilesChanged(ctx context.Context)

	// PreviewPull returns the items a pull would change, without changing
	// any local file.
	PreviewPull(ctx context.Context) (*PullPreview, error)

	// GetConfig returns the current configuration.
	GetConfig(ctx context.Context) (*Config, error)

	// UpdateConfig updates the configuration and stops the auto-sync
	// background worker, which Start starts again with it.
	UpdateConfig(ctx context.Context, cfg *Config) error

	// Release hands paths, relative to the repository's root, to another
	// sync. It refuses with ErrPullPending while the configured path
	// waits for a pull, with a *ValidationError when a path names a synced
	// file in another case than the repository spells it or is a synced DAG
	// or page itself, and with an *UnpublishedEditsError when an item under
	// them has local edits not yet published. Otherwise it runs commit,
	// after which the service leaves the paths out, then removes the local
	// files of the items under them that it synced, stops tracking those
	// items, and returns their IDs. Files it never synced stay. A file it
	// cannot remove, or one edited meanwhile, stays too: the returned error
	// names it, and the status does until a later pass removes it or it is
	// deleted. When commit returns an error, nothing changes. No other
	// operation of the service runs meanwhile.
	Release(ctx context.Context, paths []string, commit func() error) ([]string, error)

	// TestConnection tests the connection to the remote repository.
	TestConnection(ctx context.Context) (*ConnectionResult, error)

	// Start starts the auto-sync background worker.
	Start(ctx context.Context) error

	// Stop stops the auto-sync background worker.
	Stop() error
}

// SyncResult represents the result of a sync operation.
type SyncResult struct {
	Success   bool        `json:"success"`
	Message   string      `json:"message,omitempty"`
	Synced    []string    `json:"synced,omitempty"`
	Deleted   []string    `json:"deleted,omitempty"`
	Modified  []string    `json:"modified,omitempty"`
	Conflicts []string    `json:"conflicts,omitempty"`
	Errors    []SyncError `json:"errors,omitempty"`
	Timestamp time.Time   `json:"timestamp"`

	// InventoriesUpdated reports that a pull changed the node inventories
	// to match the inventory file.
	InventoriesUpdated bool `json:"inventoriesUpdated,omitempty"`

	// Suspended lists the new DAGs that a pull suspended, since it found them
	// renamed from a suspended DAG.
	Suspended []string `json:"suspended,omitempty"`

	// NotSuspended lists the DAGs that a pull or a move renamed from a
	// suspended DAG and that are not suspended: another DAG has the new name,
	// and the two have one suspend flag.
	NotSuspended []string `json:"notSuspended,omitempty"`

	// LeftWebhooks lists the webhooks that a pull left under the old names of
	// DAGs that it found renamed.
	LeftWebhooks []LeftWebhook `json:"leftWebhooks,omitempty"`
}

// LeftWebhook is a webhook that still points to the DAG From, which a pull takes
// for renamed to To, since that new DAG has the content of From, which left the
// repository. Equal content only suggests a rename, and the senders of one DAG
// must not start another on a guess.
type LeftWebhook struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// String says what is left to do about the webhook.
func (w LeftWebhook) String() string {
	oldName, newName := path.Base(w.From), path.Base(w.To)
	return fmt.Sprintf("the webhook of %s still points to %s: create one for %s and give senders its URL", oldName, oldName, newName)
}

// noteSuspensions adds to the message what the suspend flags of renamed DAGs do
// that nobody would expect. Those of hiding hide other DAGs.
func (r *SyncResult) noteSuspensions(hiding []string) {
	if len(hiding) > 0 {
		r.Message += "; the suspend flag also holds back queued runs and retries of the hidden DAG of that name: " + strings.Join(hiding, ", ")
	}
	if len(r.NotSuspended) > 0 {
		r.Message += "; not suspended, since another DAG has the new name of a suspended DAG: " + strings.Join(r.NotSuspended, ", ")
	}
}

// SyncError represents an error during sync.
type SyncError struct {
	ItemID  string `json:"dagId,omitempty"`
	Message string `json:"message"`
}

// OverallStatus represents the overall sync status.
type OverallStatus struct {
	Enabled        bool                      `json:"enabled"`
	Repository     string                    `json:"repository,omitempty"`
	Branch         string                    `json:"branch,omitempty"`
	Summary        SummaryStatus             `json:"summary"`
	LastSyncAt     *time.Time                `json:"lastSyncAt,omitempty"`
	LastSyncCommit string                    `json:"lastSyncCommit,omitempty"`
	LastSyncStatus string                    `json:"lastSyncStatus,omitempty"`
	LastError      *string                   `json:"lastError,omitempty"`
	Items          map[string]*SyncItemState `json:"dags,omitempty"`
	Counts         StatusCounts              `json:"counts"`

	// PendingPath is the configured path while the last pull synced
	// another one; publish, delete, and move wait for a pull of it.
	PendingPath string `json:"pendingPath,omitempty"`

	// NewFiles is what the last look for new files left out, or nil when it
	// left out none but those that are never listed.
	NewFiles *NewFiles `json:"newFiles,omitempty"`
}

// SummaryStatus represents the summary status for the header badge.
type SummaryStatus string

const (
	SummarySynced   SummaryStatus = "synced"
	SummaryPending  SummaryStatus = "pending"
	SummaryConflict SummaryStatus = "conflict"
	SummaryMissing  SummaryStatus = "missing"
	SummaryError    SummaryStatus = "error"
)

// StatusCounts contains counts for each status type.
type StatusCounts struct {
	Synced    int `json:"synced"`
	Modified  int `json:"modified"`
	Untracked int `json:"untracked"`
	Conflict  int `json:"conflict"`
	Missing   int `json:"missing"`
}

// ConnectionResult represents the result of a connection test.
type ConnectionResult struct {
	Success bool   `json:"success"`
	Message string `json:"message,omitempty"`
	Error   string `json:"error,omitempty"`
}

// SyncItemDiff represents the diff between local and remote versions of an item.
// Binary items carry sizes instead of content.
type SyncItemDiff struct {
	ItemID           string       `json:"dagId"`
	Kind             SyncItemKind `json:"kind"`
	FileExtension    string       `json:"fileExtension"`
	Status           SyncStatus   `json:"status"`
	Binary           bool         `json:"binary,omitempty"`
	LocalContent     string       `json:"localContent"`
	RemoteContent    string       `json:"remoteContent,omitempty"`
	LocalSize        *int64       `json:"localSize,omitempty"`
	RemoteSize       *int64       `json:"remoteSize,omitempty"`
	RemoteCommit     string       `json:"remoteCommit,omitempty"`
	RemoteAuthor     string       `json:"remoteAuthor,omitempty"`
	RemoteMessage    string       `json:"remoteMessage,omitempty"`
	RemoteDeleted    bool         `json:"remoteDeleted,omitempty"`
	LocalExecutable  *bool        `json:"localExecutable,omitempty"`
	RemoteExecutable *bool        `json:"remoteExecutable,omitempty"`

	// Revision is the local file's revision, as ItemView gives it.
	Revision string `json:"revision,omitempty"`
	// Conflict reports that the item conflicts with a remote change, also
	// when its file was deleted here, which leaves Status missing.
	Conflict bool `json:"conflict,omitempty"`
	// BaseContent is a conflicting text item's content as last synced, the
	// base of a merge of the local and remote versions. It is nil when the
	// clone lacks that commit.
	BaseContent *string `json:"baseContent,omitempty"`
	// NeverSynced reports that the item was never in sync with the remote,
	// so that its local text may be one that no one has published.
	NeverSynced bool `json:"neverSynced,omitempty"`
}

const (
	dagYAMLExtension  = ".yaml"
	dagYMLExtension   = ".yml"
	wikiPageExtension = ".md"
	// calendarFileExtension ends every calendar file name, as Dagu reads
	// calendars only from <name>.yaml.
	calendarFileExtension = ".yaml"
	// a2aFileExtension ends every publishing file name; the loader reads
	// only <id>.yaml.
	a2aFileExtension = a2apub.FileExtension
	// baseConfigFileExtension ends the name of a base config, which is read
	// only from base.yaml.
	baseConfigFileExtension = dagYAMLExtension
)

func normalizeDAGFileExtension(extension string) string {
	if strings.EqualFold(extension, wikiPageExtension) {
		return wikiPageExtension
	}
	if strings.EqualFold(extension, dagYMLExtension) {
		return dagYMLExtension
	}
	return dagYAMLExtension
}

// serviceImpl implements the Service interface.
type serviceImpl struct {
	cfg          *Config
	dagsDir      string
	wikiDir      string
	repoWikiDir  string
	calendarsDir string
	a2aDir       string
	// baseConfig makes base.yaml at the top of dagsDir a sync item.
	baseConfig   bool
	dataDir      string
	stateManager *StateManager
	gitClient    *GitClient
	mu           serviceLock
	// loopMu guards stopCh and running apart from mu, so Stop does not
	// wait for an operation in flight to take them.
	loopMu  sync.Mutex
	stopCh  chan struct{}
	running bool

	// loops runs the auto-sync loop, so Stop can wait for it to end.
	loops sync.WaitGroup
	// pathPulls counts the pulls of a changed path that are running or
	// about to run.
	pathPulls atomic.Int32

	// inventories are the node inventories a pull keeps in step with the
	// inventory file, or nil.
	inventories InventoryStore

	// tokens hands out the tokens of AuthTypeConnection, or is nil.
	tokens TokenSource

	// syncErr is the error of the last failed pull when it could not be
	// saved in the state file, so GetStatus still reports it. Guarded by mu;
	// a successful sync clears it.
	syncErr error

	// excluded returns the paths the service leaves out, or is nil.
	excluded func(cfg *Config) ([]string, error)
	// excludedNow holds excluded's paths while an operation runs, so that
	// all of its passes leave out the same paths, and excludedErr the
	// error excluded returned. mu guards both.
	excludedNow []string
	excludedErr error

	// dagFileLocks orders the service's writes of DAG files with the DAG
	// store's, or is nil.
	dagFileLocks DAGFileLocks

	// dagData holds what a renamed DAG keeps, or is nil.
	dagData DAGData

	// newFiles is what the last look for new files in the DAG directory
	// left out, newFilesAt when the look ended, and newFilesTop the
	// modification time of the DAG directory when it began. mu guards them.
	newFiles *NewFiles
	// newFilesState is the state that has the new files of that look.
	newFilesState *State
	newFilesAt    time.Time
	newFilesTop   time.Time
	// lookAgain makes the next status look for new files again. It needs
	// no mu, so that a save of a file does not wait for a pull.
	lookAgain atomic.Bool
}

// DAGFileLocks runs fn while holding the DAG store's write lock of each DAG
// file at paths, which a file that does not exist yet has too.
type DAGFileLocks func(ctx context.Context, paths []string, fn func() error) error

// WithDAGFileLocks makes the service hold the DAG store's write locks of a
// DAG's file while it checks the file and then writes or removes it, so that
// no save of the DAG lands in between and is lost. The same holds for the
// base config, see WithBaseConfig.
func WithDAGFileLocks(locks DAGFileLocks) ServiceOption {
	return func(s *serviceImpl) {
		s.dagFileLocks = locks
	}
}

// DAGData holds what is kept for DAGs by the names of their files, and
// tells which files of the DAG directory are another's.
type DAGData interface {
	IsSuspended(ctx context.Context, name string) (bool, error)
	// CarrySuspension suspends the DAG called newName when the one called
	// oldName is suspended.
	CarrySuspension(ctx context.Context, oldName, newName string) error
	// CarryData gives the DAG called newName a copy of the settings,
	// notifications, and the like of the one called oldName. With keep, newName
	// keeps what it has of its own. drop takes them from oldName, with the pin
	// and, when webhook is set, the webhook, and reports whether oldName still
	// has a webhook.
	CarryData(ctx context.Context, oldName, newName string, keep, webhook bool) (drop func(context.Context) (webhookLeft bool), err error)
	// NamesInUse returns how DAGs other than the one whose file is at the path
	// except use the file name of each of ids.
	NamesInUse(ctx context.Context, ids []string, except string) (map[string]persis.DAGNameUse, error)
	// CheckVisible returns an error that wraps persis.ErrOwnedElsewhere for
	// the file or folder at relPath, a slash-separated path in the DAG
	// directory, that belongs to another namespace or to the library. It
	// reads no file.
	CheckVisible(ctx context.Context, relPath string) error
}

// WithDAGData makes a DAG that the service renames, or that a pull finds
// renamed on the remote, keep under its new name what data holds for it. A
// file that data places in another namespace or the library is no new file.
func WithDAGData(data DAGData) ServiceOption {
	return func(s *serviceImpl) {
		s.dagData = data
	}
}

// renamedDAGs holds the IDs of DAGs with one content: those that are gone, and
// the new ones. With more than one of either, which became which is unknown.
type renamedDAGs struct {
	from, to []string
}

// carryOptions says how carryRenames treats the renames of a move or a pull.
type carryOptions struct {
	// items is what the repository has when a pull brings the new DAGs, of
	// which two can have one name.
	items []repoSyncItem
	// newPath is the file of a DAG that was renamed on disk before, which
	// does not count as another DAG with its name.
	newPath string
	// keep leaves the new name what it has of its own.
	keep bool
	// webhook carries the webhook too.
	webhook bool
}

// carriedRenames is what renamed DAGs have under their new names.
type carriedRenames struct {
	dags []*carriedDAG
	// suspended and notSuspended hold the new IDs of suspended DAGs, the
	// latter of those whose names other DAGs keep. hiding holds the suspended
	// ones that hide another DAG.
	suspended, notSuspended, hiding []string
}

// carriedDAG is a renamed DAG whose new name has a copy of what the old one
// has. Its file was at oldPath.
type carriedDAG struct {
	from, to, oldPath string
	drop              func(context.Context) (webhookLeft bool)
}

// carryRenames suspends the renamed DAGs whose old names are suspended, and
// gives their new names a copy of the settings, notifications, and the like of
// the old ones, which finishRename then takes from the old names. Every move
// and every pull carries them here, where nothing goes to a name that another
// DAG has.
func (s *serviceImpl) carryRenames(ctx context.Context, state *State, renames []*renamedDAGs, opts carryOptions) (carriedRenames, error) {
	var result carriedRenames
	if s.dagData == nil || len(renames) == 0 {
		return result, nil
	}
	var newIDs []string
	for _, renamed := range renames {
		newIDs = append(newIDs, renamed.to...)
	}
	uses, err := s.dagData.NamesInUse(ctx, newIDs, opts.newPath)
	if err != nil {
		return result, fmt.Errorf("failed to look up the new names of renamed DAGs: %w", err)
	}
	arriving := make(map[string]int)
	for _, item := range opts.items {
		if item.kind == SyncItemKindDAG {
			arriving[path.Base(item.id)]++
		}
	}
	// What is kept by a name that several files have is that of the DAG at the
	// top.
	useOf := func(newID string) persis.DAGNameUse {
		if name := path.Base(newID); name != newID && arriving[name] > 1 {
			return persis.DAGNameTaken
		}
		return uses[newID]
	}

	for _, renamed := range renames {
		if err := s.carrySuspension(ctx, renamed, useOf, &result); err != nil {
			return result, err
		}
		if len(renamed.from) != 1 || len(renamed.to) != 1 {
			warnSettingsStay(ctx, renamed.from, renamed.to, "several DAGs have one content")
			continue
		}
		dag, err := s.carryData(ctx, state, renamed.from[0], renamed.to[0], useOf, opts)
		if err != nil {
			return result, err
		}
		if dag != nil {
			result.dags = append(result.dags, dag)
		}
	}
	return result, nil
}

// carrySuspension keeps the renamed DAGs suspended. Which of several became
// which is unknown, so one that is suspended counts for all of them. A DAG
// whose new name another one keeps shares its suspend flag, which stays as it
// is. One that hides another DAG has the flag to itself, but for the runs of the
// other that are queued or retried.
func (s *serviceImpl) carrySuspension(ctx context.Context, renamed *renamedDAGs, useOf func(newID string) persis.DAGNameUse, result *carriedRenames) error {
	oldID, err := s.firstSuspended(ctx, renamed.from)
	if err != nil || oldID == "" {
		return err
	}
	for _, newID := range renamed.to {
		if use := useOf(newID); use != persis.DAGNameTaken {
			if err := s.dagData.CarrySuspension(ctx, path.Base(oldID), path.Base(newID)); err != nil {
				return fmt.Errorf("failed to keep the suspension of %q as %q: %w", oldID, newID, err)
			}
			logger.Info(ctx, "Suspended a DAG renamed from a suspended one",
				slog.String("from", oldID), slog.String("to", newID))
			result.suspended = append(result.suspended, newID)
			if use == persis.DAGNameHiding {
				logger.Warn(ctx, "The suspend flag of a renamed DAG also holds back queued runs and retries of the DAG that it hides",
					slog.String("from", oldID), slog.String("to", newID))
				result.hiding = append(result.hiding, newID)
			}
			continue
		}
		suspended, err := s.firstSuspended(ctx, []string{newID})
		if err != nil {
			return err
		}
		if suspended == "" {
			logger.Warn(ctx, "A DAG renamed from a suspended one is not suspended, since another DAG has the new name",
				slog.String("from", oldID), slog.String("to", newID))
			result.notSuspended = append(result.notSuspended, newID)
		}
	}
	return nil
}

// carryData gives the DAG newID a copy of what oldID has. It returns nil when
// that stays under the old name, since another DAG has either name.
func (s *serviceImpl) carryData(ctx context.Context, state *State, oldID, newID string, useOf func(newID string) persis.DAGNameUse, opts carryOptions) (*carriedDAG, error) {
	oldName, newName := path.Base(oldID), path.Base(newID)
	if oldName != oldID && s.sharesName(state, oldID) {
		warnSettingsStay(ctx, []string{oldID}, []string{newID}, "another DAG has the old name")
		return nil, nil
	}
	if useOf(newID) != persis.DAGNameFree {
		warnSettingsStay(ctx, []string{oldID}, []string{newID}, "another DAG has the new name")
		return nil, nil
	}
	oldPath, err := s.safeItemFilePath(oldID, SyncItemKindDAG, s.syncItemFileExtension(oldID, state.Items[oldID]))
	if err != nil {
		return nil, err
	}
	drop, err := s.dagData.CarryData(ctx, oldName, newName, opts.keep, opts.webhook)
	if err != nil {
		return nil, fmt.Errorf("failed to keep the settings of %q as %q: %w", oldID, newID, err)
	}
	return &carriedDAG{from: oldID, to: newID, oldPath: oldPath, drop: drop}, nil
}

func warnSettingsStay(ctx context.Context, from, to []string, reason string) {
	logger.Warn(ctx, "The settings of a renamed DAG stay under its old name",
		slog.Any("from", from), slog.Any("to", to), slog.String("reason", reason))
}

// finishRename takes from the old name what the new one has now, and reports
// whether the webhook stays there. A new DAG that has its file at the old path
// by now keeps everything.
func (s *serviceImpl) finishRename(ctx context.Context, dag *carriedDAG) (webhookLeft bool) {
	// The files have their new names already, also when the caller is gone.
	ctx = context.WithoutCancel(ctx)
	err := s.withDAGLocks(ctx, SyncItemKindDAG, func() error {
		if _, err := os.Lstat(dag.oldPath); os.IsNotExist(err) {
			webhookLeft = dag.drop(ctx)
		}
		return nil
	}, dag.from)
	if err != nil {
		warnSettingsStay(ctx, []string{dag.from}, []string{dag.to}, err.Error())
	}
	return webhookLeft
}

// sharesName reports whether the DAG id, which is in a folder, has the file name
// of another DAG. What is kept by the name is that of the DAG at the top.
func (s *serviceImpl) sharesName(state *State, id string) bool {
	name := path.Base(id)
	for otherID, other := range state.Items {
		if otherID != id && other.Kind == SyncItemKindDAG && other.Status != StatusMissing && path.Base(otherID) == name {
			return true
		}
	}
	// One at the top may not be in the state yet.
	for _, extension := range []string{dagYAMLExtension, dagYMLExtension} {
		if localPath, err := s.safeItemFilePath(name, SyncItemKindDAG, extension); err == nil && fileutil.FileExists(localPath) {
			return true
		}
	}
	return false
}

// dagFile is a DAG and the hash of its content.
type dagFile struct {
	id, hash string
}

// inAnyFolder returns the file without its folder, which is no part of the
// name that a DAG's suspension is kept by.
func (f dagFile) inAnyFolder() dagFile {
	return dagFile{id: path.Base(f.id), hash: f.hash}
}

// remoteRenames returns the DAGs that the remote renamed: new DAGs with the
// content that DAGs which left the repository were last synced with. A DAG
// that only moved to another folder is not renamed.
func (s *serviceImpl) remoteRenames(state *State, items []repoSyncItem, repoFileSet map[string]struct{}) ([]*renamedDAGs, error) {
	var left []dagFile
	for id, item := range state.Items {
		// A DAG that an earlier pull found deleted, and one that another sync
		// took over, did not leave with this pull.
		if _, stays := repoFileSet[id]; stays || item.Kind != SyncItemKindDAG || item.LastSyncedHash == "" || item.RemoteDeleted || item.HandedOff {
			continue
		}
		left = append(left, dagFile{id: id, hash: item.LastSyncedHash})
	}
	if len(left) == 0 {
		return nil, nil
	}
	added, err := s.newDAGs(state, items)
	if err != nil {
		return nil, err
	}

	leftNames, addedNames := make(map[dagFile]struct{}), make(map[dagFile]struct{})
	for _, dag := range left {
		leftNames[dag.inAnyFolder()] = struct{}{}
	}
	for _, dag := range added {
		addedNames[dag.inAnyFolder()] = struct{}{}
	}
	byHash := make(map[string]*renamedDAGs)
	for _, dag := range left {
		if _, moved := addedNames[dag.inAnyFolder()]; moved {
			continue
		}
		if byHash[dag.hash] == nil {
			byHash[dag.hash] = &renamedDAGs{}
		}
		byHash[dag.hash].from = append(byHash[dag.hash].from, dag.id)
	}
	var renames []*renamedDAGs
	for _, dag := range added {
		renamed := byHash[dag.hash]
		if _, moved := leftNames[dag.inAnyFolder()]; moved || renamed == nil {
			continue
		}
		if len(renamed.to) == 0 {
			slices.Sort(renamed.from)
			renames = append(renames, renamed)
		}
		renamed.to = append(renamed.to, dag.id)
	}
	return renames, nil
}

// newDAGs returns the DAGs of items that are not here yet.
func (s *serviceImpl) newDAGs(state *State, items []repoSyncItem) ([]dagFile, error) {
	var added []dagFile
	for _, item := range items {
		if item.kind != SyncItemKindDAG || state.Items[item.id] != nil {
			continue
		}
		localPath, err := s.safeItemFilePath(item.id, item.kind, item.extension)
		if err != nil {
			return nil, err
		}
		if _, err := os.Lstat(localPath); !os.IsNotExist(err) || s.untrackedDAGExtension(item) != "" {
			continue
		}
		repoFilePath, err := s.safeRepoPathToFilePath(item.repoPath)
		if err != nil {
			return nil, err
		}
		hash, err := safeHashFileWithinBase(s.gitClient.repoPath, repoFilePath)
		if err != nil {
			return nil, err
		}
		added = append(added, dagFile{id: item.id, hash: hash})
	}
	return added, nil
}

// finishRemoteRenames ends the renames of the DAGs, and returns the webhooks
// that stay under the old names. A DAG that stays as a conflict keeps its own.
func (s *serviceImpl) finishRemoteRenames(ctx context.Context, dags []*carriedDAG) []LeftWebhook {
	var left []LeftWebhook
	for _, dag := range dags {
		if s.finishRename(ctx, dag) {
			webhook := LeftWebhook{From: dag.from, To: dag.to}
			logger.Warn(ctx, "A pull found a DAG renamed: "+webhook.String(), slog.String("from", dag.from), slog.String("to", dag.to))
			left = append(left, webhook)
		}
	}
	return left
}

// firstSuspended returns the first of the DAGs ids that is suspended, or "".
func (s *serviceImpl) firstSuspended(ctx context.Context, ids []string) (string, error) {
	for _, id := range ids {
		suspended, err := s.dagData.IsSuspended(ctx, path.Base(id))
		if err != nil {
			return "", fmt.Errorf("failed to read the suspension of %q: %w", id, err)
		}
		if suspended {
			return id, nil
		}
	}
	return "", nil
}

// locksDAGFiles reports whether the files of items of kind have write locks
// that the service holds. The files of the DAG directory that are not DAGs
// have them too, since the API saves them under those locks.
func (s *serviceImpl) locksDAGFiles(kind SyncItemKind) bool {
	switch kind {
	case SyncItemKindDAG, SyncItemKindBaseConfig, SyncItemKindFile:
		return s.dagFileLocks != nil
	case SyncItemKindWikiPage, SyncItemKindWikiPageAsset, SyncItemKindCalendar, SyncItemKindA2APublishing, SyncItemKindSkill:
	}
	return false
}

// withDAGLocks runs fn while holding the write locks of the files of the
// items ids of kind.
func (s *serviceImpl) withDAGLocks(ctx context.Context, kind SyncItemKind, fn func() error, ids ...string) error {
	var paths []string
	for _, id := range ids {
		itemPaths, err := s.lockedFilePaths(kind, id)
		if err != nil {
			return err
		}
		paths = append(paths, itemPaths...)
	}
	return s.withFileLocks(ctx, paths, fn)
}

// withFileLocks runs fn while holding the write locks of the files at paths,
// as lockedFilePaths returns them.
func (s *serviceImpl) withFileLocks(ctx context.Context, paths []string, fn func() error) error {
	if len(paths) == 0 {
		return fn()
	}
	return s.dagFileLocks(ctx, paths, fn)
}

// lockedFilePaths returns the files of the item id of kind that have write
// locks: a DAG under both of its extensions, since a DAG is saved under
// either. The base config, whose ID no DAG has, is locked like a DAG. Items
// of a kind without such locks have none.
func (s *serviceImpl) lockedFilePaths(kind SyncItemKind, id string) ([]string, error) {
	if !s.locksDAGFiles(kind) {
		return nil, nil
	}
	if kind == SyncItemKindFile {
		filePath, err := s.safeItemFilePath(id, kind, "")
		if err != nil {
			return nil, err
		}
		return []string{filePath}, nil
	}
	idKind, extensions := SyncItemKindDAG, []string{dagYAMLExtension, dagYMLExtension}
	if id == baseConfigID {
		idKind, extensions = SyncItemKindBaseConfig, []string{baseConfigFileExtension}
	}
	paths := make([]string, 0, len(extensions))
	for _, extension := range extensions {
		filePath, err := s.safeItemFilePath(id, idKind, extension)
		if err != nil {
			return nil, err
		}
		paths = append(paths, filePath)
	}
	return paths, nil
}

// WithA2ADir sets the local directory of A2A publishing files, which
// defaults to a2a in the DAGs directory.
func WithA2ADir(dir string) ServiceOption {
	return func(s *serviceImpl) {
		s.a2aDir = dir
	}
}

// WithBaseConfig makes the service sync base.yaml at the top of the DAGs
// directory, which is the base config of a namespace other than the default
// one. Without it, a base.yaml is never synced: the default namespace reads
// its base config from paths.base_config, outside its DAGs directory.
func WithBaseConfig() ServiceOption {
	return func(s *serviceImpl) {
		s.baseConfig = true
	}
}

// WithExcludedPaths makes the service leave out the paths that excluded
// returns for the service's configuration: slash-separated paths relative
// to the repository's root, matched without regard to case, "." for the
// whole repository. A
// pull writes and deletes nothing under them, and nothing is published,
// deleted, or moved there; their items leave the sync state while their
// local files stay, except an edited one, which the status names until its
// file is deleted. excluded is called once per operation. While it
// returns an error, pulls and every write to the repository fail with it.
func WithExcludedPaths(excluded func(cfg *Config) ([]string, error)) ServiceOption {
	return func(s *serviceImpl) {
		s.excluded = excluded
	}
}

// isExcluded reports whether relPath, an item ID or a path relative to
// Config.Path, lies under a path that the service leaves out. The caller
// holds mu and the paths.
func (s *serviceImpl) isExcluded(relPath string) bool {
	return s.isRepoPathExcluded(path.Join(cleanRepoPath(s.cfg.Path), relPath))
}

// isRepoPathExcluded reports whether repoPath, a path relative to the
// repository's root, lies under a path that the service leaves out. The
// caller holds mu and the paths.
func (s *serviceImpl) isRepoPathExcluded(repoPath string) bool {
	return repoPathUnder(repoPath, s.excludedNow)
}

// repoPathUnderAsSpelled reports whether repoPath, a path relative to the
// repository's root, is or lies under one of dirs, clean paths of the same
// kind, spelled in the same case.
func repoPathUnderAsSpelled(repoPath string, dirs []string) bool {
	for _, dir := range dirs {
		if dir == "." || repoPath == dir || strings.HasPrefix(repoPath, dir+"/") {
			return true
		}
	}
	return false
}

// repoPathUnder reports whether repoPath, a path relative to the
// repository's root, is or lies under one of dirs, clean paths of the same
// kind, matched without regard to case.
func repoPathUnder(repoPath string, dirs []string) bool {
	repoPath = strings.ToLower(cleanRepoPath(repoPath))
	for _, dir := range dirs {
		dir = strings.ToLower(dir)
		if dir == "." || repoPath == dir || strings.HasPrefix(repoPath, dir+"/") {
			return true
		}
	}
	return false
}

// checkWritable returns an error when the service may not write the file
// at relPath, relative to Config.Path: it lies under an excluded path, or
// the excluded paths are unknown. The caller holds mu and the paths.
func (s *serviceImpl) checkWritable(relPath string) error {
	if s.excludedErr != nil {
		return s.excludedErr
	}
	if s.isExcluded(relPath) {
		return &InvalidDAGIDError{DAGID: relPath, Reason: "lies in a path this git sync leaves out"}
	}
	return nil
}

// holdExcluded fixes the paths the service leaves out until the returned
// func is called. The caller holds mu.
func (s *serviceImpl) holdExcluded() (release func()) {
	if s.excluded == nil {
		return func() {}
	}
	s.excludedNow, s.excludedErr = s.excluded(s.cfg)
	if s.excludedErr != nil {
		s.excludedErr = fmt.Errorf("cannot tell which paths namespaces sync: %w", s.excludedErr)
		s.excludedNow = nil
	}
	return func() { s.excludedNow, s.excludedErr = nil, nil }
}

// NewService creates a new Git sync service. Empty Wiki and calendar paths
// default to folders in dagsDir.
func NewService(cfg *Config, dagsDir, wikiPath, calendarsPath, dataDir string, opts ...ServiceOption) Service {
	repoPath := filepath.Join(dataDir, "gitsync", "repo")
	if wikiPath == "" {
		wikiPath = filepath.Join(dagsDir, wikiDir)
	}
	if calendarsPath == "" {
		calendarsPath = filepath.Join(dagsDir, calendarsDir)
	}
	s := &serviceImpl{
		cfg:          cfg,
		dagsDir:      dagsDir,
		wikiDir:      wikiPath,
		repoWikiDir:  wikiDir,
		calendarsDir: calendarsPath,
		a2aDir:       filepath.Join(dagsDir, a2aDir),
		dataDir:      dataDir,
		stateManager: NewStateManager(dataDir),
		gitClient:    NewGitClient(cfg, repoPath),
	}
	for _, opt := range opts {
		opt(s)
	}
	s.gitClient.tokens = s.tokens
	return s
}

// WithTokenSource sets where AuthTypeConnection gets its tokens. Without
// it, a sync with that authentication fails.
func WithTokenSource(tokens TokenSource) ServiceOption {
	return func(s *serviceImpl) {
		s.tokens = tokens
	}
}

// Pull fetches and merges changes from the remote repository.
func (s *serviceImpl) Pull(ctx context.Context) (*SyncResult, error) {
	if err := s.validateEnabled(); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.holdExcluded()()

	result := &SyncResult{Timestamp: time.Now()}
	if err := s.excludedErr; err != nil {
		result.Message = "Failed to pull changes"
		result.Errors = append(result.Errors, SyncError{Message: err.Error()})
		return result, err
	}

	// Ensure repo is cloned and opened
	if err := s.ensureRepoReady(ctx); err != nil {
		result.Success = false
		result.Message = "Failed to prepare repository"
		result.Errors = append(result.Errors, SyncError{Message: err.Error()})
		s.updateLastSyncError(err)
		return result, err
	}

	// Fetch and pull
	pullResult, err := s.gitClient.Pull(ctx)
	if err != nil {
		result.Success = false
		result.Message = "Failed to pull changes"
		result.Errors = append(result.Errors, SyncError{Message: err.Error()})
		s.updateLastSyncError(err)
		return result, err
	}

	// The pulled commit may have moved the Wiki between docs/ and wiki/.
	if s.repoWikiDir, err = s.selectRepoWikiDir(); err != nil {
		result.Success = false
		result.Message = "Failed to prepare repository"
		result.Errors = append(result.Errors, SyncError{Message: err.Error()})
		s.updateLastSyncError(err)
		return result, err
	}

	// Get current commit
	currentCommit, _ := s.gitClient.GetHeadCommit()

	// Sync repository files to local storage and save their metadata.
	syncResult, err := s.syncFilesToLocal(ctx, pullResult, currentCommit)
	if err != nil {
		result.Success = false
		result.Message = "Failed to sync files"
		result.Errors = append(result.Errors, SyncError{Message: err.Error()})
		s.updateLastSyncError(err)
		return result, err
	}

	result.Synced = syncResult.synced
	result.Deleted = syncResult.deleted
	result.Conflicts = syncResult.conflicts
	result.Suspended = syncResult.suspended
	result.NotSuspended = syncResult.notSuspended
	result.LeftWebhooks = syncResult.leftWebhooks

	// Inventories are compared even when the repository is up to date, so
	// a change made to them in Dagu is undone.
	result.InventoriesUpdated, err = s.syncInventories(ctx)
	if err != nil {
		result.Success = false
		result.Message = "Failed to sync node inventories"
		result.Errors = append(result.Errors, SyncError{Message: err.Error()})
		s.updateLastSyncError(err)
		return result, err
	}

	result.Success = true
	result.Message = s.buildPullMessage(pullResult.AlreadyUpToDate, syncResult.synced, syncResult.deleted, syncResult.conflicts)
	if result.InventoriesUpdated {
		result.Message += "; node inventories updated"
	}
	if len(result.Suspended) > 0 {
		result.Message += "; suspended, as renames of a suspended DAG: " + strings.Join(result.Suspended, ", ")
	}
	result.noteSuspensions(syncResult.hiding)
	for _, webhook := range result.LeftWebhooks {
		result.Message += "; " + webhook.String()
	}

	return result, nil
}

// syncFilesToLocal syncs repository files to their local storage roots.
// It updates sync metadata and saves state in a single write.
type repoSyncItem struct {
	id         string
	repoPath   string
	kind       SyncItemKind
	extension  string
	executable bool
}

type localSyncResult struct {
	synced       []string
	deleted      []string
	conflicts    []string
	suspended    []string
	notSuspended []string
	hiding       []string
	leftWebhooks []LeftWebhook
}

func (s *serviceImpl) syncFilesToLocal(ctx context.Context, pullResult *PullResult, commitHash string) (result localSyncResult, _ error) {
	checkedAt := time.Now()
	var synced []string
	var deleted []string
	var conflicts []string

	trackedFiles, err := s.gitClient.ListTrackedFiles()
	if err != nil {
		return localSyncResult{}, err
	}
	items := make([]repoSyncItem, 0, len(trackedFiles))
	itemByID := make(map[string]repoSyncItem, len(trackedFiles))
	tracked := make(map[string]struct{}, len(trackedFiles))
	for _, trackedFile := range trackedFiles {
		tracked[trackedFile.Path] = struct{}{}
		item, ok := s.repoFileItem(trackedFile)
		if !ok {
			continue
		}
		if existing, exists := itemByID[item.id]; exists {
			message := fmt.Sprintf("sync item ID collides for %q and %q", existing.repoPath, item.repoPath)
			if existing.kind == SyncItemKindDAG && item.kind == SyncItemKindDAG {
				message = "DAG exists with both .yaml and .yml extensions"
			}
			return localSyncResult{}, &ValidationError{Field: item.id, Message: message}
		}
		itemByID[item.id] = item
		items = append(items, item)
	}

	state, err := s.stateManager.GetState()
	if err != nil {
		return localSyncResult{}, err
	}
	s.ensureSyncItemFileExtensions(state)

	// Reconcile: detect missing/reappeared files before processing
	unreadable := make(map[string]string)
	s.reconcile(ctx, state, unreadable)

	// Refresh hashes to detect local modifications before checking for conflicts
	s.refreshLocalHashes(state, time.Now(), unreadable)

	samePath := s.syncedAtConfiguredPath(state)
	keepsDeletions := s.keepsLocalDeletions(state)

	repoFileSet := make(map[string]struct{}, len(items))
	for _, item := range items {
		repoFileSet[item.id] = struct{}{}
	}
	if err := s.forgetMovedWikiEdits(state, items, repoFileSet); err != nil {
		return localSyncResult{}, err
	}
	// What the DAGs keep comes before anything is removed, so that the pull
	// after one that fails here finds the renames again.
	var carried carriedRenames
	if s.dagData != nil {
		renames, err := s.remoteRenames(state, items, repoFileSet)
		if err != nil {
			return localSyncResult{}, err
		}
		if carried, err = s.carryRenames(ctx, state, renames, carryOptions{items: items}); err != nil {
			return localSyncResult{}, err
		}
		defer func() { result.leftWebhooks = s.finishRemoteRenames(ctx, carried.dags) }()
	}
	deleted, deleteConflicts, err := s.syncRemoteDeletes(ctx, state, repoFileSet, tracked, pullResult.CurrentCommit)
	if err != nil {
		return localSyncResult{}, err
	}
	conflicts = append(conflicts, deleteConflicts...)

	for _, item := range items {
		repoFilePath, err := s.safeRepoPathToFilePath(item.repoPath)
		if err != nil {
			return localSyncResult{}, err
		}

		known := state.Items[item.id]
		// Unchanged fast path: the item was synced against this exact commit
		// and refreshLocalHashes above found no local drift, so neither side
		// needs to be read. This keeps pulls from re-reading every file
		// (binary attachments in particular) on each auto-sync cycle.
		if samePath && known != nil && known.Kind == item.kind && known.Status == StatusSynced && known.BaseCommit == pullResult.CurrentCommit {
			continue
		}
		// A file is written under its locks, and so is the file of an item
		// that a remote kind change replaces.
		lockPaths, err := s.lockedFilePaths(item.kind, item.id)
		if err != nil {
			return localSyncResult{}, err
		}
		if known != nil && known.Kind != item.kind {
			replaced, err := s.lockedFilePaths(known.Kind, item.id)
			if err != nil {
				return localSyncResult{}, err
			}
			lockPaths = append(lockPaths, replaced...)
		}
		// step syncs the item. Unless locked is set, it stops where it would
		// write a local file and reports that it needs the locks.
		step := func(locked bool) (needsLocks bool, _ error) {
			itemState := state.Items[item.id]
			if itemState != nil && itemState.Kind != item.kind {
				// A remote kind change replaces the old item. Preserve local edits
				// as a deletion conflict; unchanged items can switch immediately.
				if itemState.Status == StatusSynced {
					matchesBase, err := s.localItemMatchesBase(item.id, itemState)
					if err != nil {
						return false, fmt.Errorf("failed to verify sync item %q before replacement: %w", item.id, err)
					}
					if !matchesBase {
						s.markRemoteDeleteConflict(itemState, pullResult.CurrentCommit)
						conflicts = append(conflicts, item.id)
						return false, nil
					}
				}
				if itemState.Status != StatusSynced && itemState.Status != StatusMissing {
					s.markRemoteDeleteConflict(itemState, pullResult.CurrentCommit)
					conflicts = append(conflicts, item.id)
					return false, nil
				}
				if !locked {
					return true, nil
				}
				if err := s.removeItemFile(item.id, itemState); err != nil && !isGone(err) {
					return false, fmt.Errorf("failed to replace sync item %q: %w", item.id, err)
				}
				delete(state.Items, item.id)
				itemState = nil
			}
			// A calendar listed only as untracked was made on the server, so Git
			// Sync knows no more of it than of one without a record.
			if itemState != nil && (item.kind == SyncItemKindCalendar || item.kind == SyncItemKindA2APublishing || item.kind == SyncItemKindBaseConfig) && itemState.Status == StatusUntracked {
				itemState = nil
			}
			localExtension := item.extension
			// A DAG never synced may sit under the other extension, where the
			// remote's file would hide it from DAG lookup. Kept as untracked, it
			// takes the remote's extension below and becomes a conflict.
			if itemState == nil && item.kind == SyncItemKindDAG {
				if other := s.untrackedDAGExtension(item); other != "" {
					itemState = &SyncItemState{Status: StatusUntracked, Kind: SyncItemKindDAG, FileExtension: other}
					state.Items[item.id] = itemState
				}
			}
			if itemState != nil && (item.kind == SyncItemKindDAG || item.kind == SyncItemKindWikiPage) {
				previousExtension := s.syncItemFileExtension(item.id, itemState)
				if previousExtension != item.extension {
					if !locked {
						return true, nil
					}
					if err := s.migrateLocalDAGExtension(item.id, previousExtension, item.extension); err != nil {
						return false, err
					}
					itemState.FileExtension = item.extension
				}
			}

			localPath, err := s.safeItemFilePath(item.id, item.kind, localExtension)
			if err != nil {
				return false, err
			}

			repoHash, err := safeHashFileWithinBase(s.gitClient.repoPath, repoFilePath)
			if err != nil {
				return false, err
			}
			remoteExecutable := isFileKind(item.kind) && item.executable

			localHash, err := s.hashItemFile(item.id, item.kind, localPath)
			if err != nil {
				if !isGone(err) {
					return false, fmt.Errorf("failed to write synced item %q: destination cannot be read: %w", item.id, err)
				}
				if keepsLocalDeletion(itemState, keepsDeletions) {
					// A local deletion is local work, as an edit is: it stays
					// pending while the branch holds the version it removed,
					// and conflicts with a newer one.
					if !itemState.syncedVersion(repoHash, remoteExecutable) {
						if !s.keepsRemoteConflict(itemState, item.repoPath, pullResult.CurrentCommit) {
							s.markDeletionConflict(itemState, pullResult.CurrentCommit, remoteExecutable)
						}
						conflicts = append(conflicts, item.id)
					} else {
						// The pulled commit holds the version removed too, as it
						// holds the base of an edit kept below.
						itemState.BaseCommit = pullResult.CurrentCommit
						itemState.endConflict()
					}
					return false, nil
				}
				if !locked {
					return true, nil
				}
				if err := s.copyRepoItemFile(item.id, item.kind, repoFilePath, localPath, remoteExecutable); err != nil {
					return false, fmt.Errorf("failed to write synced item %q: %w", item.id, err)
				}
				// Once the new local file is written, forget a missing item
				// with its content (prevents duplicates after move+pull).
				// Only same-kind entries qualify: identical bytes across kinds
				// must not forget an unrelated item. A deletion the pull keeps
				// pending is not a move either.
				for otherID, otherState := range state.Items {
					if otherID != item.id &&
						otherState.Status == StatusMissing && !keepsLocalDeletion(otherState, keepsDeletions) &&
						otherState.LastSyncedHash == repoHash &&
						otherState.Kind == item.kind {
						// Auto-forget the stale missing entry
						delete(state.Items, otherID)
						break
					}
				}
				now := time.Now()
				newState := newItemState(item, pullResult.CurrentCommit, repoHash, now)
				if fi, err := os.Stat(localPath); err == nil {
					updateStatCache(newState, fi, checkedAt)
				}
				state.Items[item.id] = newState
				synced = append(synced, item.id)
				return false, nil
			}

			// Only a synced baseline knows the bit, which Windows does not
			// keep in file modes; an untracked record has none.
			localExecutable := remoteExecutable
			if itemState != nil && itemState.LastSyncedHash != "" {
				localExecutable = itemState.LastSyncedExecutable
			}
			if isFileKind(item.kind) {
				if info, statErr := os.Stat(localPath); statErr == nil {
					localExecutable = executableMode(info.Mode(), localExecutable)
				}
			} else {
				localExecutable = false
			}
			localMatchesRemote := localHash == repoHash && localExecutable == remoteExecutable

			if localMatchesRemote {
				if itemState == nil || itemState.Status != StatusSynced || itemState.BaseCommit != pullResult.CurrentCommit || itemState.LastSyncedHash != repoHash || itemState.LastSyncedExecutable != remoteExecutable {
					now := time.Now()
					newState := newItemState(item, pullResult.CurrentCommit, repoHash, now)
					if fi, err := os.Stat(localPath); err == nil {
						updateStatCache(newState, fi, checkedAt)
					}
					state.Items[item.id] = newState
					synced = append(synced, item.id)
				}
				return false, nil
			}

			// A local file of any kind that Git Sync never synced holds local
			// work, also one that a status read recorded as untracked, so
			// differing content is a conflict.
			neverSynced := itemState.neverSynced()
			remoteChanged := !itemState.syncedVersion(repoHash, remoteExecutable)
			// The file was hashed just now, so an edit saved since the statuses
			// were refreshed counts as local work too.
			localChanged := neverSynced || itemState.Status == StatusModified || itemState.Status == StatusConflict ||
				localHash != itemState.LastSyncedHash ||
				(isFileKind(item.kind) && localExecutable != itemState.LastSyncedExecutable)
			if localChanged {
				if remoteChanged {
					remoteCommit := pullResult.CurrentCommit
					var remoteAuthor, remoteMessage string
					now := time.Now()
					detectedAt := &now
					if s.keepsRemoteConflict(itemState, item.repoPath, remoteCommit) {
						remoteCommit = itemState.RemoteCommit
						remoteAuthor, remoteMessage = itemState.RemoteAuthor, itemState.RemoteMessage
						detectedAt = itemState.ConflictDetectedAt
					} else if commitInfo, err := s.gitClient.GetCommitInfo(remoteCommit); err == nil && commitInfo != nil {
						remoteAuthor = commitInfo.Author
						remoteMessage = commitInfo.Message
					}
					// A file never synced shares no version with the remote's.
					baseCommit := ""
					lastHash := repoHash
					lastSyncedAt := (*time.Time)(nil)
					lastExecutable := remoteExecutable
					if !neverSynced {
						baseCommit = itemState.BaseCommit
						lastHash = itemState.LastSyncedHash
						lastSyncedAt = itemState.LastSyncedAt
						lastExecutable = itemState.LastSyncedExecutable
					}
					state.Items[item.id] = &SyncItemState{
						Status:               StatusConflict,
						Kind:                 item.kind,
						FileExtension:        localExtension,
						BaseCommit:           baseCommit,
						LastSyncedHash:       lastHash,
						LastSyncedAt:         lastSyncedAt,
						LocalHash:            localHash,
						LastSyncedExecutable: lastExecutable,
						LocalExecutable:      localExecutable,
						RemoteExecutable:     remoteExecutable,
						RemoteCommit:         remoteCommit,
						RemoteAuthor:         remoteAuthor,
						RemoteMessage:        remoteMessage,
						ConflictDetectedAt:   detectedAt,
					}
					if fi, err := os.Stat(localPath); err == nil {
						updateStatCache(state.Items[item.id], fi, checkedAt)
					}
					conflicts = append(conflicts, item.id)
				} else {
					// The pulled commit holds the edit's base too, and stays
					// in the clone where an earlier one may not, as after a
					// change of repository.
					itemState.BaseCommit = pullResult.CurrentCommit
					itemState.endConflict()
				}
				return false, nil
			}

			if !locked {
				return true, nil
			}
			if err := s.copyRepoItemFile(item.id, item.kind, repoFilePath, localPath, remoteExecutable); err != nil {
				return false, fmt.Errorf("failed to write synced item %q: %w", item.id, err)
			}
			now := time.Now()
			newState := newItemState(item, pullResult.CurrentCommit, repoHash, now)
			if fi, err := os.Stat(localPath); err == nil {
				updateStatCache(newState, fi, checkedAt)
			}
			state.Items[item.id] = newState
			synced = append(synced, item.id)
			return false, nil
		}
		// Most items need no write, so the step first runs without the
		// locks, and again under them when it is about to write: a pull
		// takes locks only for the DAGs whose files it changes.
		needsLocks, err := step(len(lockPaths) == 0)
		if err == nil && needsLocks {
			err = s.withFileLocks(ctx, lockPaths, func() error {
				_, err := step(true)
				return err
			})
		}
		if err != nil {
			return localSyncResult{}, err
		}
	}

	// Existing DAG and Wiki reconciliation remains unchanged.
	s.reconcileAfterPull(state, repoFileSet)
	_ = s.scanLocalItems(state)
	if !pullResult.AlreadyUpToDate || len(synced) > 0 || len(deleted) > 0 {
		// The pull changed files, such as a .gitignore, or a new file that
		// the branch has now.
		s.forgetNewFiles()
	}
	// The files of the path are synced now, so writes there are safe. The
	// inventories come after, and one that fails to import does not hold
	// up writes until it is fixed.
	state.Path = cleanRepoPath(s.cfg.Path)
	s.updateSuccessStateWithCommit(state, commitHash)

	return localSyncResult{
		synced: synced, deleted: deleted, conflicts: conflicts,
		suspended: carried.suspended, notSuspended: carried.notSuspended, hiding: carried.hiding,
	}, nil
}

func newItemState(item repoSyncItem, commitHash, contentHash string, now time.Time) *SyncItemState {
	return &SyncItemState{
		Status:               StatusSynced,
		Kind:                 item.kind,
		FileExtension:        item.extension,
		BaseCommit:           commitHash,
		LastSyncedHash:       contentHash,
		LastSyncedAt:         &now,
		LocalHash:            contentHash,
		LastSyncedExecutable: item.executable,
		LocalExecutable:      item.executable,
	}
}

func (s *serviceImpl) repoFileItem(file TrackedFile) (repoSyncItem, bool) {
	repoPath := filepath.ToSlash(file.Path)
	relPath := repoPath
	if s.cfg.Path != "" {
		prefix := strings.TrimSuffix(filepath.ToSlash(path.Clean(s.cfg.Path)), "/") + "/"
		relPath = strings.TrimPrefix(repoPath, prefix)
	}
	if relPath == "" || relPath == "." || s.isInventoryFile(repoPath) || s.isExcluded(relPath) {
		return repoSyncItem{}, false
	}

	extension := path.Ext(relPath)
	baseID := strings.TrimSuffix(relPath, extension)
	assetPrefix := path.Join(s.repoWikiDir, wikiPageAssetsDirName) + "/"
	if strings.HasPrefix(relPath, assetPrefix) {
		if !isValidAssetItemID(relPath) {
			return repoSyncItem{}, false
		}
		return repoSyncItem{id: relPath, repoPath: repoPath, kind: SyncItemKindWikiPageAsset}, true
	}
	wikiPrefix := s.repoWikiDir + "/"
	if strings.HasPrefix(relPath, wikiPrefix) {
		if strings.EqualFold(extension, wikiPageExtension) {
			if !isSyncableRepoFile(relPath, baseID) {
				return repoSyncItem{}, false
			}
			return repoSyncItem{id: baseID, repoPath: repoPath, kind: SyncItemKindWikiPage, extension: extension}, true
		}
		if extension == dagYAMLExtension || extension == dagYMLExtension {
			return repoSyncItem{}, false
		}
	}
	if isSkillItemID(relPath) {
		return repoSyncItem{id: relPath, repoPath: repoPath, kind: SyncItemKindSkill, executable: file.Executable}, true
	}
	if extension == calendarFileExtension && isCalendarItemID(baseID) {
		return repoSyncItem{id: baseID, repoPath: repoPath, kind: SyncItemKindCalendar, extension: extension}, true
	}
	if extension == a2aFileExtension && isA2AItemID(baseID) {
		return repoSyncItem{id: baseID, repoPath: repoPath, kind: SyncItemKindA2APublishing, extension: extension}, true
	}
	if s.baseConfig && relPath == baseConfigID+baseConfigFileExtension {
		return repoSyncItem{id: baseID, repoPath: repoPath, kind: SyncItemKindBaseConfig, extension: extension}, true
	}
	if extension == dagYAMLExtension || extension == dagYMLExtension {
		if isBaseConfigID(baseID) || s.inA2ADir(baseID) {
			return repoSyncItem{}, false
		}
		return repoSyncItem{id: baseID, repoPath: repoPath, kind: SyncItemKindDAG, extension: extension}, true
	}
	return repoSyncItem{id: relPath, repoPath: repoPath, kind: SyncItemKindFile, executable: file.Executable}, true
}

// inA2ADir reports whether a DAG item ID names a file that lies in the
// publishing directory, where a publishing item of the same name would
// write the same local file. Such a DAG is not synced.
func (s *serviceImpl) inA2ADir(dagID string) bool {
	rel, err := filepath.Rel(s.dagsDir, s.a2aDir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return path.Dir(dagID) == filepath.ToSlash(rel)
}

// dagTracked reports whether tracked, the repository paths Git tracks,
// holds the file of a DAG item.
func (s *serviceImpl) dagTracked(tracked map[string]struct{}, itemID string, itemState *SyncItemState) bool {
	repoPath, err := s.itemRepoPath(itemID, SyncItemKindDAG, itemState.FileExtension)
	if err != nil {
		return false
	}
	_, ok := tracked[repoPath]
	return ok
}

func (s *serviceImpl) trackedItemRepoPaths() (map[string][]string, error) {
	trackedFiles, err := s.gitClient.ListTrackedFiles()
	if err != nil {
		return nil, err
	}

	paths := make(map[string][]string)
	for _, trackedFile := range trackedFiles {
		item, ok := s.repoFileItem(trackedFile)
		if ok {
			paths[item.id] = append(paths[item.id], item.repoPath)
		}
	}
	return paths, nil
}

// forgetMovedWikiEdits drops the record of an edited Wiki item whose local file
// another remote item now maps to, as when docs/ moves to wiki/. The new item
// then finds a local file it never synced and keeps it, as a conflict if it
// differs. Unchanged items are left for syncRemoteDeletes.
func (s *serviceImpl) forgetMovedWikiEdits(state *State, items []repoSyncItem, repoFileSet map[string]struct{}) error {
	destinations := make(map[string]struct{})
	for _, item := range items {
		if item.kind != SyncItemKindWikiPage && item.kind != SyncItemKindWikiPageAsset {
			continue
		}
		if itemState := state.Items[item.id]; itemState != nil && itemState.Status != StatusUntracked {
			continue
		}
		filePath, err := s.safeItemFilePath(item.id, item.kind, item.extension)
		if err != nil {
			return err
		}
		destinations[filePath] = struct{}{}
	}

	for itemID, itemState := range state.Items {
		if _, exists := repoFileSet[itemID]; exists || itemState.HandedOff ||
			itemState.Status == StatusUntracked || itemState.Status == StatusMissing {
			continue
		}
		filePath, err := s.safeItemFilePath(itemID, itemState.Kind, s.syncItemFileExtension(itemID, itemState))
		if err != nil {
			return err
		}
		if _, moved := destinations[filePath]; !moved {
			continue
		}
		if itemState.Status == StatusSynced {
			matchesBase, err := s.localItemMatchesBase(itemID, itemState)
			if err != nil {
				return fmt.Errorf("failed to verify moved sync item %q: %w", itemID, err)
			}
			if matchesBase {
				continue
			}
		}
		delete(state.Items, itemID)
	}
	return nil
}

// syncRemoteDeletes removes unchanged local copies of tracked items that the
// remote no longer contains. Locally changed items become conflicts so their
// content is never lost; untracked items are local-only and left alone.
func (s *serviceImpl) syncRemoteDeletes(ctx context.Context, state *State, repoFileSet, tracked map[string]struct{}, remoteCommit string) ([]string, []string, error) {
	var deleted []string
	var conflicts []string
	for itemID, itemState := range state.Items {
		// A handed-off item's path is another sync's, so the remote set
		// leaves it out; reconcile removes its file.
		if itemState.Status == StatusUntracked || itemState.HandedOff {
			continue
		}
		if _, exists := repoFileSet[itemID]; exists {
			continue
		}
		if s.isInventoryItem(itemID, itemState) {
			// The file stopped being a sync item when inventory_path named
			// it. Its local copy is left as it is.
			delete(state.Items, itemID)
			continue
		}
		if itemState.Kind == SyncItemKindDAG && s.inA2ADir(itemID) && s.dagTracked(tracked, itemID, itemState) {
			// Git still tracks the DAG, which stopped being a sync item when
			// the publishing directory took its folder. Its local copy is
			// left as it is.
			delete(state.Items, itemID)
			continue
		}
		if itemState.Status == StatusMissing {
			delete(state.Items, itemID)
			continue
		}
		if itemState.Status == StatusSynced {
			var matchesBase bool
			err := s.withDAGLocks(ctx, itemState.Kind, func() error {
				var err error
				if matchesBase, err = s.localItemMatchesBase(itemID, itemState); err != nil {
					return fmt.Errorf("failed to verify remotely deleted sync item %q: %w", itemID, err)
				}
				if !matchesBase {
					return nil
				}
				if err := s.removeItemFile(itemID, itemState); err != nil && !isGone(err) {
					return fmt.Errorf("failed to remove remotely deleted sync item %q: %w", itemID, err)
				}
				return nil
			}, itemID)
			if err != nil {
				return nil, nil, err
			}
			if !matchesBase {
				s.markRemoteDeleteConflict(itemState, remoteCommit)
				conflicts = append(conflicts, itemID)
				continue
			}
			delete(state.Items, itemID)
			deleted = append(deleted, itemID)
			continue
		}
		if itemState.Status != StatusConflict || !itemState.RemoteDeleted {
			// A conflict with the deletion keeps the commit that deleted the
			// item, which a publish names in resolves.
			s.markRemoteDeleteConflict(itemState, remoteCommit)
		}
		conflicts = append(conflicts, itemID)
	}
	return deleted, conflicts, nil
}

func (s *serviceImpl) markRemoteDeleteConflict(itemState *SyncItemState, remoteCommit string) {
	itemState.Status = StatusConflict
	itemState.RemoteDeleted = true
	s.recordRemoteConflict(itemState, remoteCommit)
}

// markDeletionConflict records that remoteCommit changed an item whose file
// was deleted here. The item stays missing, and its deletion publishes only
// as the resolution of the conflict.
func (s *serviceImpl) markDeletionConflict(itemState *SyncItemState, remoteCommit string, remoteExecutable bool) {
	itemState.PreviousStatus = string(StatusConflict)
	itemState.RemoteDeleted = false
	itemState.RemoteExecutable = remoteExecutable
	s.recordRemoteConflict(itemState, remoteCommit)
}

// keepsRemoteConflict reports whether the conflict that itemState records
// stays as it is through a pull of commit: commit holds the item's file at
// repoPath as the conflict's remote commit does. The conflict then keeps
// that commit, which a publish names in resolves, so a commit that left the
// item alone does not refuse a resolution made before it.
func (s *serviceImpl) keepsRemoteConflict(itemState *SyncItemState, repoPath, commit string) bool {
	if itemState == nil || !itemState.inConflict() || itemState.RemoteDeleted || itemState.RemoteCommit == "" {
		return false
	}
	recorded, err := s.gitClient.fileAtCommit(repoPath, itemState.RemoteCommit)
	if err != nil {
		return false
	}
	current, err := s.gitClient.fileAtCommit(repoPath, commit)
	if err != nil {
		return false
	}
	return recorded.Hash == current.Hash && recorded.Mode == current.Mode
}

// recordRemoteConflict records remoteCommit as the remote change that the
// item conflicts with.
func (s *serviceImpl) recordRemoteConflict(itemState *SyncItemState, remoteCommit string) {
	info, _ := s.gitClient.GetCommitInfo(remoteCommit)
	now := time.Now()
	itemState.RemoteCommit = remoteCommit
	itemState.ConflictDetectedAt = &now
	if info != nil {
		itemState.RemoteAuthor = info.Author
		itemState.RemoteMessage = info.Message
	}
}

// keepsLocalDeletion reports whether a pull leaves the deletion of the item
// that itemState records pending rather than write the branch's file: the
// item's file was deleted here, and keeps says a pull keeps the local
// deletions of its kind.
func keepsLocalDeletion(itemState *SyncItemState, keeps func(SyncItemKind) bool) bool {
	return itemState != nil && itemState.Status == StatusMissing && keeps(itemState.Kind)
}

// keepsLocalDeletions returns whether a pull keeps the local deletions of
// the tracked items of state of a kind pending, as it keeps local edits:
// while they were synced from the configured path, a publish can push the
// deletions, and the local directory of the kind is present. A server that
// cannot publish follows the branch instead, and writing a deleted file
// back loses nothing. A directory counts as present when it, or an item
// directory that contains it, holds the file of a tracked item; one that
// does not was lost, as to a new volume, rather than emptied by deletions
// meant for the branch.
func (s *serviceImpl) keepsLocalDeletions(state *State) func(SyncItemKind) bool {
	if !s.cfg.PushEnabled || !s.syncedAtConfiguredPath(state) {
		return func(SyncItemKind) bool { return false }
	}
	present := s.presentItemDirs(state)
	return func(kind SyncItemKind) bool { return present[s.itemBaseDir(kind)] }
}

// presentItemDirs maps the local directories of the items of state to
// whether each is present: the outermost item directory that contains it,
// itself included, holds the file of a tracked item.
func (s *serviceImpl) presentItemDirs(state *State) map[string]bool {
	outermost := make(map[string]string)
	for id := range state.Items {
		dir := s.itemBaseDir(itemKind(state, id))
		outermost[dir] = dir
	}
	for dir := range outermost {
		for other := range outermost {
			if len(other) < len(outermost[dir]) && ensurePathWithinBase(other, dir) == nil {
				outermost[dir] = other
			}
		}
	}
	held := make(map[string]bool)
	for id, itemState := range state.Items {
		root := outermost[s.itemBaseDir(itemKind(state, id))]
		if itemState.Status == StatusUntracked || held[root] {
			continue
		}
		filePath, err := s.safeItemFilePath(id, itemKind(state, id), s.syncItemFileExtension(id, itemState))
		if err == nil && pathExists(filePath) {
			held[root] = true
		}
	}
	present := make(map[string]bool, len(outermost))
	for dir, root := range outermost {
		present[dir] = held[root]
	}
	return present
}

// syncedAtConfiguredPath reports whether the items of state were synced
// from the configured path. An item synced from the path the configuration
// named before may differ from the item of that ID in this path at the
// same commit. A state with no recorded path is compared as synced at the
// root.
func (s *serviceImpl) syncedAtConfiguredPath(state *State) bool {
	return cleanRepoPath(state.Path) == cleanRepoPath(s.cfg.Path)
}

// markReappeared records that the file of a missing item is back. An item
// that went missing in conflict stays in conflict, so a publish still needs
// its resolution; another is synced when the file matches its synced
// content, and modified otherwise.
func markReappeared(itemState *SyncItemState, matchesBase bool) {
	switch {
	case itemState.PreviousStatus == string(StatusConflict):
		itemState.Status = StatusConflict
	case matchesBase:
		itemState.Status = StatusSynced
	default:
		itemState.Status = StatusModified
		itemState.ModifiedAt = new(time.Now())
	}
	itemState.PreviousStatus = ""
	itemState.MissingAt = nil
}

// keepUnreadable returns a missing item whose file cannot be read to the
// status it had before, since the file may be there, and reports whether it
// changed the item. Its stat cache is dropped, so each later status reads
// the file until it can be hashed.
func keepUnreadable(itemState *SyncItemState) bool {
	if itemState.Status != StatusMissing {
		return false
	}
	markReappeared(itemState, itemState.PreviousStatus == string(StatusSynced))
	itemState.LastStatModTime, itemState.LastStatSize = nil, nil
	return true
}

// localItemMatchesBase refreshes itemState and reports whether the local file matches its synced content.
func (s *serviceImpl) localItemMatchesBase(itemID string, itemState *SyncItemState) (bool, error) {
	fileExtension := s.syncItemFileExtension(itemID, itemState)
	filePath, err := s.safeItemFilePath(itemID, itemState.Kind, fileExtension)
	if err != nil {
		return false, err
	}

	checkedAt := time.Now()
	localHash, info, err := s.hashItemFileInfo(itemID, itemState.Kind, filePath)
	if isGone(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}

	localExecutable := isFileKind(itemState.Kind) && executableMode(info.Mode(), itemState.LastSyncedExecutable)
	itemState.LocalHash = localHash
	itemState.LocalExecutable = localExecutable
	updateStatCache(itemState, info, checkedAt)

	matchesBase := localHash == itemState.LastSyncedHash &&
		(!isFileKind(itemState.Kind) || localExecutable == itemState.LastSyncedExecutable)
	switch {
	case itemState.Status == StatusMissing:
		markReappeared(itemState, matchesBase)
	case !matchesBase && itemState.Status == StatusSynced:
		itemState.Status = StatusModified
		itemState.ModifiedAt = new(time.Now())
	}

	return matchesBase, nil
}

// reconcileAfterPull removes state entries for items that are absent from both
// the remote repository and the local filesystem (auto-forget on pull).
func (s *serviceImpl) reconcileAfterPull(state *State, repoFileSet map[string]struct{}) {
	var toDelete []string
	for dagID, dagState := range state.Items {
		// Untracked items are local-only by definition.
		if dagState.Status == StatusUntracked {
			continue
		}

		// Keep items present in the remote repository.
		if _, inRepo := repoFileSet[dagID]; inRepo {
			continue
		}

		// Check if local file exists
		fileExtension := s.syncItemFileExtension(dagID, dagState)
		filePath, err := s.safeItemFilePath(dagID, dagState.Kind, fileExtension)
		if err != nil {
			continue
		}
		if !fileGone(filePath) {
			continue // file exists locally
		}

		// Forget items absent from both locations.
		toDelete = append(toDelete, dagID)
	}

	for _, dagID := range toDelete {
		delete(state.Items, dagID)
	}
}

// scanLocalItems marks local Wiki pages, calendars, skills, and A2A
// publishing files missing from state as untracked. The look for new files
// lists those of the DAG directory.
func (s *serviceImpl) scanLocalItems(state *State) error {
	s.scanWikiPageFiles(state)
	s.scanCalendarFiles(state)
	s.scanSkillFiles(state)
	s.scanKindFiles(state, s.a2aDir, a2aDir, SyncItemKindA2APublishing, a2aFileExtension, isA2AItemID)

	// Local files under an excluded path belong to another sync.
	for itemID, itemState := range state.Items {
		if itemState.Status == StatusUntracked && s.isExcluded(itemID+s.syncItemFileExtension(itemID, itemState)) {
			delete(state.Items, itemID)
		}
	}
	return nil
}

// scanCalendarFiles registers untracked calendar files.
func (s *serviceImpl) scanCalendarFiles(state *State) {
	s.scanKindFiles(state, s.calendarsDir, calendarsDir, SyncItemKindCalendar, calendarFileExtension, isCalendarItemID)
}

// scanKindFiles registers the untracked <name>.yaml files of dir as items of
// kind, whose IDs are name below the repository folder repoDir.
func (s *serviceImpl) scanKindFiles(state *State, dir, repoDir string, kind SyncItemKind, extension string, validID func(string) bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), extension)
		itemID := path.Join(repoDir, name)
		if !ok || entry.IsDir() || !validID(itemID) {
			continue
		}
		if _, exists := state.Items[itemID]; exists {
			continue
		}
		filePath, err := safeJoinWithinBase(dir, entry.Name())
		if err != nil {
			continue
		}
		checkedAt := time.Now()
		content, err := safeReadFileWithinBase(dir, filePath)
		if err != nil {
			continue
		}
		now := time.Now()
		itemState := &SyncItemState{
			Status:        StatusUntracked,
			Kind:          kind,
			FileExtension: extension,
			LocalHash:     ComputeContentHash(content),
			ModifiedAt:    &now,
		}
		if info, err := os.Stat(filePath); err == nil {
			updateStatCache(itemState, info, checkedAt)
		}
		state.Items[itemID] = itemState
	}
}

// scanSkillFiles registers the untracked files of the skills in the skills
// folder.
func (s *serviceImpl) scanSkillFiles(state *State) {
	root := filepath.Join(s.dagsDir, skillsDir)
	_ = filepath.WalkDir(root, func(filePath string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		relPath, err := filepath.Rel(s.dagsDir, filePath)
		if err != nil {
			return nil
		}
		itemID := filepath.ToSlash(relPath)
		if entry.IsDir() {
			// The skill store keeps its locks and deleted skills in hidden
			// folders, and a folder that another sync owns is not read.
			if (filepath.Dir(filePath) == root && !skill.IsSafeFolderName(entry.Name())) || s.isExcluded(itemID) {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || !isSkillItemID(itemID) || s.isExcluded(itemID) {
			return nil
		}
		if _, exists := state.Items[itemID]; exists {
			return nil
		}
		checkedAt := time.Now()
		content, err := safeReadFileWithinBase(s.dagsDir, filePath)
		if err != nil {
			return nil
		}
		now := time.Now()
		itemState := &SyncItemState{
			Status:     StatusUntracked,
			Kind:       SyncItemKindSkill,
			LocalHash:  ComputeContentHash(content),
			ModifiedAt: &now,
		}
		if info, err := os.Stat(filePath); err == nil {
			itemState.LocalExecutable = executableMode(info.Mode(), false)
			updateStatCache(itemState, info, checkedAt)
		}
		state.Items[itemID] = itemState
		return nil
	})
}

func (s *serviceImpl) scanWikiPageFiles(state *State) {
	wikiRoot := s.localWikiDir()
	_ = filepath.WalkDir(wikiRoot, func(filePath string, entry os.DirEntry, walkErr error) error {
		if walkErr == nil && entry.IsDir() && entry.Name() == wikiPageAssetsDirName {
			// The attachment subtree belongs to the page-asset scanner.
			return filepath.SkipDir
		}
		ext := filepath.Ext(filePath)
		if walkErr != nil || entry.IsDir() || !strings.EqualFold(ext, wikiPageExtension) {
			return nil
		}
		relPath, err := filepath.Rel(wikiRoot, filePath)
		if err != nil {
			return nil
		}
		pageID := strings.TrimSuffix(filepath.ToSlash(relPath), ext)
		if wiki.ValidatePageID(pageID) != nil {
			return nil
		}
		itemID := path.Join(s.repoWikiDir, pageID)
		if _, exists := state.Items[itemID]; exists {
			return nil
		}
		checkedAt := time.Now()
		content, err := safeReadFileWithinBase(wikiRoot, filePath)
		if err != nil {
			return nil
		}
		now := time.Now()
		itemState := &SyncItemState{
			Status:        StatusUntracked,
			Kind:          SyncItemKindWikiPage,
			FileExtension: ext,
			LocalHash:     ComputeContentHash(content),
			ModifiedAt:    &now,
		}
		if info, err := os.Stat(filePath); err == nil {
			updateStatCache(itemState, info, checkedAt)
		}
		state.Items[itemID] = itemState
		return nil
	})
	s.scanWikiPageAssetFiles(state)
}

// isValidAssetItemID reports whether an asset item ID names a valid
// attachment location under the Wiki repository root.
func isValidAssetItemID(itemID string) bool {
	normalized := normalizeDAGIDSeparators(itemID)
	rel := strings.TrimPrefix(normalized, wikiRepoDirForID(normalized)+"/"+wikiPageAssetsDirName+"/")
	if rel == normalized {
		return false
	}
	idx := strings.LastIndex(rel, "/")
	if idx <= 0 {
		return false
	}
	wikiPageID, name := rel[:idx], rel[idx+1:]
	if wiki.ValidatePageID(wikiPageID) != nil {
		return false
	}
	return wiki.ValidateAttachmentName(name) == nil
}

// scanWikiPageAssetFiles registers untracked Wiki page attachments.
func (s *serviceImpl) scanWikiPageAssetFiles(state *State) {
	assetDir := filepath.Join(s.localWikiDir(), wikiPageAssetsDirName)
	_ = filepath.WalkDir(assetDir, func(filePath string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return nil
		}
		relPath, err := filepath.Rel(s.localWikiDir(), filePath)
		if err != nil {
			return nil
		}
		itemID := path.Join(s.repoWikiDir, filepath.ToSlash(relPath))
		if !isValidAssetItemID(itemID) {
			return nil
		}
		if _, exists := state.Items[itemID]; exists {
			return nil
		}
		checkedAt := time.Now()
		content, err := safeReadFileWithinBase(s.localWikiDir(), filePath)
		if err != nil {
			return nil
		}
		now := time.Now()
		itemState := &SyncItemState{
			Status:     StatusUntracked,
			Kind:       SyncItemKindWikiPageAsset,
			LocalHash:  ComputeContentHash(content),
			ModifiedAt: &now,
		}
		if info, err := os.Stat(filePath); err == nil {
			updateStatCache(itemState, info, checkedAt)
		}
		state.Items[itemID] = itemState
		return nil
	})
}

// refreshLocalHashes recalculates hashes for tracked items and updates
// modified status. It skips the items in unreadable, and adds there the items
// that it cannot read, as reconcile does.
func (s *serviceImpl) refreshLocalHashes(state *State, now time.Time, unreadable map[string]string) bool {
	changed := false
	for dagID, dagState := range state.Items {
		// Skip untracked (no remote to compare), conflict (already detected), and missing (file absent)
		if dagState.Status == StatusUntracked || dagState.Status == StatusConflict || dagState.Status == StatusMissing {
			continue
		}

		if _, failed := unreadable[dagID]; failed {
			continue
		}

		// Read current local file
		fileExtension := s.syncItemFileExtension(dagID, dagState)
		filePath, err := s.safeItemFilePath(dagID, dagState.Kind, fileExtension)
		if err != nil {
			continue
		}

		// Stat-before-hash: skip expensive read+hash if mtime+size unchanged
		info, statErr := os.Stat(filePath)
		if statErr != nil {
			// File might be deleted, skip for now
			if !isGone(statErr) {
				unreadable[dagID] = dagID + fileExtension
			}
			continue
		}

		localExecutable := isFileKind(dagState.Kind) && executableMode(info.Mode(), dagState.LastSyncedExecutable)
		if statMatchesCache(dagState, info) && dagState.LocalExecutable == localExecutable {
			continue
		}

		currentHash, err := s.hashItemFile(dagID, dagState.Kind, filePath)
		if err != nil {
			if !isGone(err) {
				unreadable[dagID] = dagID + fileExtension
			}
			continue
		}

		updateStatCache(dagState, info, now)

		// Update LocalHash if changed
		if dagState.LocalHash != currentHash {
			dagState.LocalHash = currentHash
			changed = true
		}
		if dagState.LocalExecutable != localExecutable {
			dagState.LocalExecutable = localExecutable
			changed = true
		}

		matchesBase := currentHash == dagState.LastSyncedHash &&
			(!isFileKind(dagState.Kind) || localExecutable == dagState.LastSyncedExecutable)
		if dagState.Status == StatusSynced && !matchesBase {
			dagState.Status = StatusModified
			dagState.ModifiedAt = new(time.Now())
			changed = true
		} else if dagState.Status == StatusModified && matchesBase {
			// User reverted changes manually - back to synced
			dagState.Status = StatusSynced
			dagState.ModifiedAt = nil
			changed = true
		}
	}
	return changed
}

// updateStatCache caches metadata that was stable at checkedAt.
// checkedAt must precede the content read or write associated with LocalHash.
func updateStatCache(dagState *SyncItemState, info os.FileInfo, checkedAt time.Time) {
	// Leave recent stats uncached so same-tick edits remain detectable on later checks.
	if checkedAt.Sub(info.ModTime()) < statCacheRacyWindow {
		dagState.LastStatModTime = nil
		dagState.LastStatSize = nil
		return
	}

	modTime := info.ModTime()
	size := info.Size()
	dagState.LastStatModTime = &modTime
	dagState.LastStatSize = &size
}

// Recent mtimes can be shared by rapid same-size writes on coarse filesystems.
const statCacheRacyWindow = time.Second

// statMatchesCache returns true if the file info matches the cached stat values.
func statMatchesCache(dagState *SyncItemState, info os.FileInfo) bool {
	if dagState.LastStatModTime == nil || dagState.LastStatSize == nil {
		return false
	}
	return info.ModTime().Equal(*dagState.LastStatModTime) && info.Size() == *dagState.LastStatSize
}

// reconcile detects missing files and reappeared files, updating state
// accordingly, and returns whether any state changed. It adds the items that
// it cannot read to unreadable, which maps their IDs to their files; they
// keep the status they had.
func (s *serviceImpl) reconcile(ctx context.Context, state *State, unreadable map[string]string) (changed bool) {
	var toDelete []string
	// The items lie under the path pulled last until a pull of a changed
	// path replaces them.
	synced := cleanRepoPath(s.cfg.Path)
	if state.Path != "" {
		synced = cleanRepoPath(state.Path)
	}

	for dagID, dagState := range state.Items {
		// The item's file name counts too: a namespace may sync a directory
		// named like it, such as ops.yaml/.
		if s.isRepoPathExcluded(path.Join(synced, dagID+s.syncItemFileExtension(dagID, dagState))) {
			// Another sync owns the item now. Its file stays as it is,
			// unless a handoff left it to be removed below. An edited one
			// is marked as handed off too, so the status names it until it
			// is deleted rather than leave it untracked beside the other
			// sync's copy; its edits are never removed.
			if !dagState.HandedOff {
				if clean, err := s.localItemMatchesBase(dagID, dagState); err == nil && !clean {
					dagState.HandedOff = true
				} else {
					toDelete = append(toDelete, dagID)
				}
				changed = true
			}
			continue
		}
		if dagState.HandedOff && s.excludedErr == nil {
			// The path is this service's again.
			dagState.HandedOff = false
			changed = true
		}
		fileExtension := s.syncItemFileExtension(dagID, dagState)
		filePath, err := s.safeItemFilePath(dagID, dagState.Kind, fileExtension)
		if err != nil {
			continue
		}

		info, statErr := os.Stat(filePath)
		if statErr != nil && !isGone(statErr) {
			unreadable[dagID] = dagID + fileExtension
			changed = keepUnreadable(dagState) || changed
			continue
		}
		fileExists := statErr == nil

		switch dagState.Status {
		case StatusMissing:
			if fileExists {
				// File reappeared — hash it and decide new status
				checkedAt := time.Now()
				currentHash, err := s.hashItemFile(dagID, dagState.Kind, filePath)
				if err != nil {
					if !isGone(err) {
						unreadable[dagID] = dagID + fileExtension
						changed = keepUnreadable(dagState) || changed
					}
					continue
				}
				localExecutable := isFileKind(dagState.Kind) && executableMode(info.Mode(), dagState.LastSyncedExecutable)
				markReappeared(dagState, currentHash == dagState.LastSyncedHash &&
					(!isFileKind(dagState.Kind) || localExecutable == dagState.LastSyncedExecutable))
				dagState.LocalHash = currentHash
				dagState.LocalExecutable = localExecutable
				updateStatCache(dagState, info, checkedAt)
				changed = true
			}

		case StatusUntracked:
			if !fileExists {
				// Untracked file deleted — remove entry entirely
				toDelete = append(toDelete, dagID)
				changed = true
			}

		case StatusSynced, StatusModified, StatusConflict:
			if !fileExists {
				// Tracked file disappeared — mark as missing
				now := time.Now()
				dagState.PreviousStatus = string(dagState.Status)
				dagState.MissingAt = &now
				dagState.Status = StatusMissing
				changed = true
			}
		}
	}

	for _, dagID := range toDelete {
		delete(state.Items, dagID)
	}

	if s.excludedErr == nil {
		// A file that a handoff could not remove, the status names until
		// a removal here succeeds.
		before := len(state.Items)
		_, _ = s.removeHandedOff(ctx, state, s.isExcluded)
		changed = changed || len(state.Items) != before
	}

	return changed
}

// Publish commits and pushes a single sync item to the remote.
func (s *serviceImpl) Publish(ctx context.Context, dagID, message string, force bool) (*SyncResult, error) {
	if err := s.validatePushEnabled(); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.holdExcluded()()

	result := &SyncResult{Timestamp: time.Now()}
	if err := s.excludedErr; err != nil {
		result.Message = "Failed to pull changes"
		result.Errors = append(result.Errors, SyncError{Message: err.Error()})
		return result, err
	}

	state, err := s.stateManager.GetState()
	if err != nil {
		return nil, err
	}
	if err := s.requirePulledPath(state); err != nil {
		return nil, err
	}

	dagState := state.Items[dagID]
	if dagState == nil {
		// It may be a new file that no status has listed yet. The look needs
		// the Wiki folder of the branch, as a status does.
		if err := s.loadRepoWikiDir(); err != nil {
			return nil, err
		}
		s.forgetNewFiles()
		if _, err := s.lookForNewFiles(ctx, state); err != nil {
			return nil, err
		}
		dagState = state.Items[dagID]
	}
	if dagState == nil {
		// The look leaves out a file that git sync does not list, which a
		// publish refuses with the reason.
		check := newFileCheck{s: s}
		file, err := s.untrackedItemFile(ctx, dagID, &check)
		if err != nil {
			return nil, err
		}
		if file != nil {
			if err := check.requireListed(ctx, dagID, file.kind, file.extension); err != nil {
				return nil, err
			}
		}
		return nil, &DAGNotFoundError{DAGID: dagID}
	}

	if err := s.validatePublishable(dagState, dagID, force); err != nil {
		return nil, err
	}

	fileExtension := s.syncItemFileExtension(dagID, dagState)
	dagFilePath, err := s.safeItemFilePath(dagID, dagState.Kind, fileExtension)
	if err != nil {
		return nil, err
	}
	repoFilePath, err := s.safeItemRepoPath(dagID, dagState.Kind, fileExtension)
	if err != nil {
		return nil, err
	}
	repoAbsPath := s.gitClient.GetFilePath(repoFilePath)

	if err := s.openClone(state); err != nil {
		return nil, err
	}
	var replacementPaths []string
	if dagState.RemoteDeleted {
		trackedPaths, err := s.trackedItemRepoPaths()
		if err != nil {
			return nil, err
		}
		for _, trackedPath := range trackedPaths[dagID] {
			if trackedPath != repoFilePath {
				replacementPaths = append(replacementPaths, trackedPath)
			}
		}
	}
	if err := s.requireNewFiles(ctx, state, []string{dagID}); err != nil {
		return nil, err
	}

	checkedAt := time.Now()
	content, err := s.readItemFile(dagID, dagState.Kind, dagFilePath)
	if err != nil {
		return nil, fmt.Errorf("failed to read sync item file: %w", err)
	}

	executable := isFileKind(dagState.Kind) && dagState.LastSyncedExecutable
	if info, err := os.Stat(dagFilePath); err == nil {
		executable = executableFile(dagState.Kind, dagState, info.Mode(), hasShebang(content))
	}
	perm := os.FileMode(0600)
	if executable {
		perm = 0700
	}
	if message == "" {
		message = fmt.Sprintf("Update %s", dagID)
	}
	commitHash, err := s.gitClient.commitAndPush(ctx, message, func() error {
		if err := safeWriteFileWithinBase(s.gitClient.repoPath, repoAbsPath, content, perm); err != nil {
			return fmt.Errorf("failed to write to repo: %w", err)
		}
		if err := s.gitClient.RemoveFiles(replacementPaths); err != nil {
			return err
		}
		return s.gitClient.addFileMode(repoFilePath, executable)
	})
	if err != nil {
		return nil, err
	}

	// Update the item state to synced.
	contentHash := ComputeContentHash(content)
	newState := s.newSyncedItemState(dagState.Kind, fileExtension, commitHash, contentHash, executable)
	if fi, err := os.Stat(dagFilePath); err == nil {
		updateStatCache(newState, fi, checkedAt)
	}
	state.Items[dagID] = newState
	s.updateSuccessStateWithCommit(state, commitHash)

	result.Success = true
	result.Message = fmt.Sprintf("Published %s", dagID)
	result.Synced = []string{dagID}

	return result, nil
}

// PublishAll commits and pushes the specified sync items.
func (s *serviceImpl) PublishAll(ctx context.Context, message string, dagIDs, deleteIDs []string) (*SyncResult, error) {
	if err := s.validatePushEnabled(); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.holdExcluded()()

	result := &SyncResult{Timestamp: time.Now()}
	if err := s.excludedErr; err != nil {
		result.Message = "Failed to pull changes"
		result.Errors = append(result.Errors, SyncError{Message: err.Error()})
		return result, err
	}

	state, err := s.stateManager.GetState()
	if err != nil {
		return nil, err
	}
	if err := s.requirePulledPath(state); err != nil {
		return nil, err
	}

	publishTargets, deleteTargets, err := s.resolvePublishTargets(state, dagIDs, deleteIDs)
	if err != nil {
		return nil, err
	}

	if err := s.openClone(state); err != nil {
		return nil, err
	}
	if err := s.requireNewFiles(ctx, state, publishTargets); err != nil {
		return nil, err
	}

	successfulDAGs := make([]string, 0, len(publishTargets))
	if message == "" {
		message = "Update sync items"
	}
	// A file that cannot be copied is skipped, unless the commit deletes a
	// file: a deletion without its copy, as of a rename, loses the file.
	copyFailed := func(dagID string, err error) error {
		if len(deleteTargets) > 0 {
			return fmt.Errorf("%s cannot be copied, so nothing is published: %w", dagID, err)
		}
		result.Errors = append(result.Errors, SyncError{ItemID: dagID, Message: err.Error()})
		return nil
	}
	commitHash, err := s.gitClient.commitAndPush(ctx, message, func() error {
		for i, dagID := range slices.Concat(deleteTargets, publishTargets) {
			dagState := state.Items[dagID]
			fileExtension := s.syncItemFileExtension(dagID, dagState)
			dagFilePath, err := s.safeItemFilePath(dagID, dagState.Kind, fileExtension)
			if err != nil {
				return err
			}
			repoFilePath, err := s.safeItemRepoPath(dagID, dagState.Kind, fileExtension)
			if err != nil {
				return err
			}
			if i < len(deleteTargets) {
				// The deletion was chosen while the file was gone. A file
				// that is back since stops the whole commit, so that the
				// caller decides again.
				if _, err := os.Stat(dagFilePath); !isGone(err) {
					reason := "its file is back; read the status again, then publish"
					if err != nil {
						reason = "its file cannot be looked up: " + err.Error()
					}
					return &ValidationError{Field: dagID, Message: reason}
				}
				if s.gitClient.FileExists(repoFilePath) {
					if err := s.gitClient.RemoveFile(repoFilePath); err != nil {
						return err
					}
				}
				continue
			}
			repoAbsPath := s.gitClient.GetFilePath(repoFilePath)

			content, err := s.readItemFile(dagID, dagState.Kind, dagFilePath)
			if err != nil {
				if err := copyFailed(dagID, err); err != nil {
					return err
				}
				continue
			}

			executable := isFileKind(dagState.Kind) && dagState.LastSyncedExecutable
			if info, err := os.Stat(dagFilePath); err == nil {
				executable = executableFile(dagState.Kind, dagState, info.Mode(), hasShebang(content))
			}
			perm := os.FileMode(0600)
			if executable {
				perm = 0700
			}
			if err := safeWriteFileWithinBase(s.gitClient.repoPath, repoAbsPath, content, perm); err != nil {
				if err := copyFailed(dagID, err); err != nil {
					return err
				}
				continue
			}
			if err := s.gitClient.addFileMode(repoFilePath, executable); err != nil {
				return err
			}

			successfulDAGs = append(successfulDAGs, dagID)
		}

		if len(successfulDAGs) == 0 && len(deleteTargets) == 0 {
			return fmt.Errorf("all files failed to copy: %d error(s)", len(result.Errors))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	for _, dagID := range deleteTargets {
		delete(state.Items, dagID)
	}
	result.Deleted = deleteTargets

	// Update state only for successfully published items.
	for _, dagID := range successfulDAGs {
		dagState := state.Items[dagID]
		fileExtension := s.syncItemFileExtension(dagID, dagState)
		dagFilePath, err := s.safeItemFilePath(dagID, dagState.Kind, fileExtension)
		if err != nil {
			return nil, err
		}
		checkedAt := time.Now()
		content, _ := s.readItemFile(dagID, dagState.Kind, dagFilePath)
		contentHash := ComputeContentHash(content)
		executable := isFileKind(dagState.Kind) && dagState.LastSyncedExecutable
		if info, err := os.Stat(dagFilePath); err == nil {
			executable = executableFile(dagState.Kind, dagState, info.Mode(), hasShebang(content))
		}
		newState := s.newSyncedItemState(dagState.Kind, fileExtension, commitHash, contentHash, executable)
		if fi, err := os.Stat(dagFilePath); err == nil {
			updateStatCache(newState, fi, checkedAt)
		}
		state.Items[dagID] = newState
		result.Synced = append(result.Synced, dagID)
	}

	s.updateSuccessStateWithCommit(state, commitHash)

	result.Success = true
	result.Message = fmt.Sprintf("Published %d sync item(s)", len(result.Synced)+len(result.Deleted))

	return result, nil
}

// Discard discards local changes for a sync item.
func (s *serviceImpl) Discard(ctx context.Context, dagID string) error {
	if err := s.validateEnabled(); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.holdExcluded()()

	state, err := s.stateManager.GetState()
	if err != nil {
		return err
	}

	dagState := state.Items[dagID]
	if dagState == nil {
		return &DAGNotFoundError{DAGID: dagID}
	}

	if err := s.checkWritable(dagID + s.syncItemFileExtension(dagID, dagState)); err != nil {
		return err
	}

	// Open repo
	if err := s.openClone(state); err != nil {
		return err
	}
	removed := dagState.RemoteDeleted
	if err := s.discardItem(ctx, state, dagID); err != nil {
		return err
	}
	if removed {
		return s.stateManager.Save(state)
	}
	_ = s.stateManager.Save(state) // Best effort - discard was successful, state will sync on next operation

	return nil
}

// discardItem restores the item dagID of state from the opened clone, or
// removes its file when the remote deleted it, and updates its state
// without saving it. The caller holds mu and the excluded paths.
func (s *serviceImpl) discardItem(ctx context.Context, state *State, dagID string) error {
	restore, err := s.planRestore(state, dagID)
	if err != nil {
		return err
	}
	checkedAt := time.Now()
	if err := s.withDAGLocks(ctx, restore.itemState.Kind, func() error {
		return s.writeRestore(restore)
	}, dagID); err != nil {
		return err
	}
	s.recordRestore(state, restore, checkedAt)
	return nil
}

// itemRestore is what a discard writes for one item.
type itemRestore struct {
	id        string
	itemState *SyncItemState
	extension string
	filePath  string
	// remove reports that the remote deleted the item, whose file is then
	// removed. Otherwise the file at repoPath of commit replaces the file
	// with executable, and hash is its content's once written.
	remove     bool
	repoPath   string
	executable bool
	commit     string
	hash       string
}

// planRestore finds what a discard of the item id of state writes: the
// remote version of a conflict, and the version synced last otherwise. It
// checks that the clone holds that version without reading it. The caller
// holds mu and the excluded paths, and has opened the clone.
func (s *serviceImpl) planRestore(state *State, id string) (*itemRestore, error) {
	itemState := state.Items[id]
	restore := &itemRestore{id: id, itemState: itemState, extension: s.syncItemFileExtension(id, itemState)}
	if itemState.RemoteDeleted {
		restore.remove = true
		return restore, nil
	}
	var err error
	if restore.repoPath, err = s.safeItemRepoPath(id, itemState.Kind, restore.extension); err != nil {
		return nil, err
	}
	if restore.filePath, err = s.safeItemFilePath(id, itemState.Kind, restore.extension); err != nil {
		return nil, err
	}
	restore.executable, restore.commit = itemState.LastSyncedExecutable, itemState.BaseCommit
	if itemState.inConflict() {
		restore.executable, restore.commit = itemState.RemoteExecutable, itemState.RemoteCommit
	}
	if _, err := s.gitClient.fileAtCommit(restore.repoPath, restore.commit); err != nil {
		return nil, fmt.Errorf("failed to read repo file: %w", err)
	}
	return restore, nil
}

// writeRestore writes the file that restore plans, or removes it. The
// caller holds the item's file lock.
func (s *serviceImpl) writeRestore(restore *itemRestore) error {
	if restore.remove {
		if err := s.removeItemFile(restore.id, restore.itemState); err != nil && !isGone(err) {
			return fmt.Errorf("failed to remove remotely deleted sync item: %w", err)
		}
		return nil
	}
	content, err := s.gitClient.GetFileContentAtCommit(restore.repoPath, restore.commit)
	if err != nil {
		return fmt.Errorf("failed to read repo file: %w", err)
	}
	if err := s.writeItemFile(restore.id, restore.itemState.Kind, restore.filePath, content, restore.executable); err != nil {
		return fmt.Errorf("failed to write sync item file: %w", err)
	}
	restore.hash = ComputeContentHash(content)
	return nil
}

// recordRestore updates state, without saving it, for the restore that
// writeRestore applied after checkedAt.
func (s *serviceImpl) recordRestore(state *State, restore *itemRestore, checkedAt time.Time) {
	if restore.remove {
		delete(state.Items, restore.id)
		return
	}
	newState := s.newSyncedItemState(restore.itemState.Kind, restore.extension, restore.commit, restore.hash, restore.executable)
	if fi, err := os.Stat(restore.filePath); err == nil {
		updateStatCache(newState, fi, checkedAt)
	}
	state.Items[restore.id] = newState
}

// Forget removes state entries for missing, untracked, or conflicting items.
// Items in synced or modified status are rejected.
func (s *serviceImpl) Forget(_ context.Context, itemIDs []string) ([]string, error) {
	if err := s.validateEnabled(); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.holdExcluded()()

	state, err := s.stateManager.GetState()
	if err != nil {
		return nil, err
	}

	// Phase 1: validate all IDs before mutating state.
	var toForget []string
	for _, itemID := range itemIDs {
		dagState, exists := state.Items[itemID]
		if !exists {
			return nil, &DAGNotFoundError{DAGID: itemID}
		}

		switch dagState.Status {
		case StatusSynced, StatusModified:
			return nil, fmt.Errorf("%w: %q is %s — only missing, untracked, or conflicting sync items can be forgotten",
				ErrCannotForget, itemID, dagState.Status)
		case StatusMissing, StatusUntracked, StatusConflict:
			toForget = append(toForget, itemID)
		}
	}

	// Phase 2: delete all validated entries.
	var forgotten []string
	for _, itemID := range toForget {
		delete(state.Items, itemID)
		forgotten = append(forgotten, itemID)
	}

	if len(forgotten) > 0 {
		if err := s.stateManager.Save(state); err != nil {
			return nil, fmt.Errorf("failed to save state: %w", err)
		}
	}

	return forgotten, nil
}

// Cleanup removes all missing entries from state but deletions in
// conflict, which wait for a decision.
func (s *serviceImpl) Cleanup(_ context.Context) ([]string, error) {
	if err := s.validateEnabled(); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.holdExcluded()()

	state, err := s.stateManager.GetState()
	if err != nil {
		return nil, err
	}

	var forgotten []string
	for dagID, dagState := range state.Items {
		if dagState.Status == StatusMissing && !dagState.inConflict() {
			delete(state.Items, dagID)
			forgotten = append(forgotten, dagID)
		}
	}

	if len(forgotten) > 0 {
		sort.Strings(forgotten)
		if err := s.stateManager.Save(state); err != nil {
			return nil, fmt.Errorf("failed to save state: %w", err)
		}
	}

	return forgotten, nil
}

// Delete removes a sync item from remote, local storage, and state.
func (s *serviceImpl) Delete(ctx context.Context, itemID, message string, force bool) error {
	if err := s.validatePushEnabled(); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.holdExcluded()()

	state, err := s.stateManager.GetState()
	if err != nil {
		return err
	}
	if err := s.requirePulledPath(state); err != nil {
		return err
	}

	dagState, exists := state.Items[itemID]
	if !exists {
		return &DAGNotFoundError{DAGID: itemID}
	}

	// Reject untracked — use forget instead
	if dagState.Status == StatusUntracked {
		return ErrCannotDeleteUntracked
	}
	if err := s.requireFileLookup(itemID, dagState); err != nil {
		return err
	}
	if dagState.Status == StatusSynced || dagState.Status == StatusMissing {
		matchesBase, err := s.localItemMatchesBase(itemID, dagState)
		if err != nil {
			return fmt.Errorf("failed to verify sync item %q before deletion: %w", itemID, err)
		}
		if !matchesBase && !force {
			if err := s.stateManager.Save(state); err != nil {
				return err
			}
			return &ValidationError{
				Field:   itemID,
				Message: "sync item has local modifications — use force to delete anyway",
			}
		}
	}

	// Reject local changes without force.
	if (dagState.Status == StatusModified || dagState.inConflict()) && !force {
		return &ValidationError{
			Field:   itemID,
			Message: "sync item has local modifications — use force to delete anyway",
		}
	}

	// Ensure repo is ready
	if err := s.openClone(state); err != nil {
		return err
	}
	fileExtension := s.syncItemFileExtension(itemID, dagState)
	repoPath, err := s.safeItemRepoPath(itemID, dagState.Kind, fileExtension)
	if err != nil {
		return err
	}
	var replacementPaths []string
	if dagState.RemoteDeleted {
		trackedPaths, err := s.trackedItemRepoPaths()
		if err != nil {
			return err
		}
		replacementPaths = trackedPaths[itemID]
		if len(replacementPaths) == 0 {
			if err := s.removeDeletedItemFile(ctx, itemID, dagState, force); err != nil && !isGone(err) {
				return fmt.Errorf("failed to remove local file %q: %w", itemID, err)
			}
			delete(state.Items, itemID)
			return s.stateManager.Save(state)
		}
	}

	if message == "" {
		message = fmt.Sprintf("Delete %s", itemID)
	}
	commitHash, err := s.gitClient.commitAndPush(ctx, message, func() error {
		if dagState.RemoteDeleted {
			if err := s.gitClient.RemoveFiles(replacementPaths); err != nil {
				return fmt.Errorf("failed to stage removal of %q: %w", itemID, err)
			}
			return nil
		}
		if err := s.gitClient.RemoveFile(repoPath); err != nil && dagState.Status != StatusMissing {
			return fmt.Errorf("failed to stage removal of %q: %w", itemID, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := s.removeDeletedItemFile(ctx, itemID, dagState, force); err != nil && !isGone(err) {
		s.markRemoteDeleteConflict(dagState, commitHash)
		s.updateSuccessStateWithCommit(state, commitHash)
		return fmt.Errorf("remote deletion committed but local file %q could not be removed: %w", itemID, err)
	}

	delete(state.Items, itemID)
	s.updateSuccessStateWithCommit(state, commitHash)

	return nil
}

// requireFileLookup refuses the deletion of an item whose file can neither
// be found nor be known to be gone, such as one in a folder without
// permission: the deletion would reach the branch before the removal of the
// file failed.
func (s *serviceImpl) requireFileLookup(itemID string, itemState *SyncItemState) error {
	filePath, err := s.safeItemFilePath(itemID, itemState.Kind, s.syncItemFileExtension(itemID, itemState))
	if err != nil {
		return err
	}
	if _, err := os.Stat(filePath); err != nil && !isGone(err) {
		return &ValidationError{Field: itemID, Message: "its file cannot be looked up: " + err.Error()}
	}
	return nil
}

// errEditedBeforeRemoval reports a local file that a deletion keeps because
// its content changed after the deletion was checked.
var errEditedBeforeRemoval = errors.New("the local file was edited while the deletion was in progress")

// removeDeletedItemFile removes the local file of an item whose deletion
// passed its checks. Unless force is set, a file that no longer has the
// content synced last is kept, and the error is errEditedBeforeRemoval: the
// checks ran before the deletion was pushed, and the file may have been saved
// since.
func (s *serviceImpl) removeDeletedItemFile(ctx context.Context, itemID string, itemState *SyncItemState, force bool) error {
	return s.withDAGLocks(ctx, itemState.Kind, func() error {
		if !force {
			matchesBase, err := s.localItemMatchesBase(itemID, itemState)
			if err != nil {
				return fmt.Errorf("failed to verify sync item %q before removing its file: %w", itemID, err)
			}
			if !matchesBase {
				return errEditedBeforeRemoval
			}
		}
		return s.removeItemFile(itemID, itemState)
	}, itemID)
}

// DeleteBatch removes multiple items from remote, local disk, and state in a single commit.
func (s *serviceImpl) DeleteBatch(ctx context.Context, itemIDs []string, message string, force bool) ([]string, error) {
	if err := s.validatePushEnabled(); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.holdExcluded()()

	state, err := s.stateManager.GetState()
	if err != nil {
		return nil, err
	}
	if err := s.requirePulledPath(state); err != nil {
		return nil, err
	}

	// Phase 1: validate and de-duplicate all items before any mutation.
	type deleteTarget struct {
		itemID           string
		status           SyncStatus
		repoPath         string
		replacementPaths []string
		remoteDeleted    bool
	}
	var targets []deleteTarget
	seen := make(map[string]struct{}, len(itemIDs))
	hasRemoteDeleted := false

	for _, itemID := range itemIDs {
		if _, dup := seen[itemID]; dup {
			continue
		}
		seen[itemID] = struct{}{}

		dagState, exists := state.Items[itemID]
		if !exists {
			return nil, &DAGNotFoundError{DAGID: itemID}
		}

		if dagState.Status == StatusUntracked {
			return nil, ErrCannotDeleteUntracked
		}
		if err := s.requireFileLookup(itemID, dagState); err != nil {
			return nil, err
		}
		if dagState.Status == StatusSynced || dagState.Status == StatusMissing {
			matchesBase, err := s.localItemMatchesBase(itemID, dagState)
			if err != nil {
				return nil, fmt.Errorf("failed to verify sync item %q before deletion: %w", itemID, err)
			}
			if !matchesBase && !force {
				if err := s.stateManager.Save(state); err != nil {
					return nil, err
				}
				return nil, &ValidationError{
					Field:   itemID,
					Message: "sync item has local modifications — use force to delete anyway",
				}
			}
		}

		if (dagState.Status == StatusModified || dagState.inConflict()) && !force {
			return nil, &ValidationError{
				Field:   itemID,
				Message: "sync item has local modifications — use force to delete anyway",
			}
		}

		fileExtension := s.syncItemFileExtension(itemID, dagState)
		repoPath, err := s.safeItemRepoPath(itemID, dagState.Kind, fileExtension)
		if err != nil {
			return nil, err
		}

		targets = append(targets, deleteTarget{
			itemID:        itemID,
			status:        dagState.Status,
			repoPath:      repoPath,
			remoteDeleted: dagState.RemoteDeleted,
		})
		hasRemoteDeleted = hasRemoteDeleted || dagState.RemoteDeleted
	}

	if len(targets) == 0 {
		return nil, nil
	}

	// Phase 2: execute deletion.
	if err := s.openClone(state); err != nil {
		return nil, err
	}

	if hasRemoteDeleted {
		trackedPaths, err := s.trackedItemRepoPaths()
		if err != nil {
			return nil, err
		}
		for i := range targets {
			if targets[i].remoteDeleted {
				targets[i].replacementPaths = trackedPaths[targets[i].itemID]
			}
		}
	}

	staged := false
	for _, t := range targets {
		if !t.remoteDeleted || len(t.replacementPaths) > 0 {
			staged = true
		}
	}

	commitHash := state.LastSyncCommit
	if staged {
		if message == "" {
			message = fmt.Sprintf("Delete %d sync item(s)", len(targets))
		}
		commitHash, err = s.gitClient.commitAndPush(ctx, message, func() error {
			for _, t := range targets {
				if t.remoteDeleted {
					if len(t.replacementPaths) == 0 {
						continue
					}
					if err := s.gitClient.RemoveFiles(t.replacementPaths); err != nil {
						return fmt.Errorf("failed to stage removal of %q: %w", t.itemID, err)
					}
					continue
				}
				if err := s.gitClient.RemoveFile(t.repoPath); err != nil && t.status != StatusMissing {
					return fmt.Errorf("failed to stage removal of %q: %w", t.itemID, err)
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	var deleted []string
	var removeErr error
	for _, t := range targets {
		itemState := state.Items[t.itemID]
		if err := s.removeDeletedItemFile(ctx, t.itemID, itemState, force); err != nil && !isGone(err) {
			if !t.remoteDeleted || len(t.replacementPaths) > 0 {
				s.markRemoteDeleteConflict(itemState, commitHash)
			}
			removeErr = errors.Join(removeErr, fmt.Errorf("failed to remove local file %q: %w", t.itemID, err))
			continue
		}
		delete(state.Items, t.itemID)
		deleted = append(deleted, t.itemID)
	}
	sort.Strings(deleted)
	if staged {
		s.updateSuccessStateWithCommit(state, commitHash)
	} else if err := s.stateManager.Save(state); err != nil {
		return nil, err
	}
	if removeErr != nil {
		return deleted, fmt.Errorf("remote deletion committed but local cleanup failed: %w", removeErr)
	}

	return deleted, nil
}

// DeleteAllMissing removes all missing items from remote, local storage, and state.
func (s *serviceImpl) DeleteAllMissing(ctx context.Context, message string) ([]string, error) {
	if err := s.validatePushEnabled(); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.holdExcluded()()

	state, err := s.stateManager.GetState()
	if err != nil {
		return nil, err
	}
	if err := s.requirePulledPath(state); err != nil {
		return nil, err
	}

	// Collect the missing items whose files are still gone. A file that is
	// back, or that cannot be read, stays on the branch until a status read
	// records it again.
	var missingIDs []string
	var repoPaths []string
	for dagID, dagState := range state.Items {
		// A deletion in conflict needs a forced delete of its own.
		if dagState.Status != StatusMissing || dagState.inConflict() {
			continue
		}
		fileExtension := s.syncItemFileExtension(dagID, dagState)
		filePath, err := s.safeItemFilePath(dagID, dagState.Kind, fileExtension)
		if err != nil || !fileGone(filePath) {
			continue
		}
		repoPath, err := s.safeItemRepoPath(dagID, dagState.Kind, fileExtension)
		if err != nil {
			continue
		}
		missingIDs = append(missingIDs, dagID)
		repoPaths = append(repoPaths, repoPath)
	}

	if len(missingIDs) == 0 {
		return nil, nil
	}
	sort.Strings(missingIDs)

	// An empty mount point looks like a directory whose files were all
	// deleted. A pull takes such a directory for lost, and so does this.
	present := s.presentItemDirs(state)
	for _, dagID := range missingIDs {
		if dir := s.itemBaseDir(itemKind(state, dagID)); !present[dir] {
			return nil, &ValidationError{
				Field: dir,
				Message: "the directory holds none of its synced files, so its disk may not be mounted; " +
					"a pull restores the files, and deleting them by name removes them from the repository",
			}
		}
	}

	if err := s.openClone(state); err != nil {
		return nil, err
	}

	if message == "" {
		message = fmt.Sprintf("Delete %d missing sync item(s)", len(missingIDs))
	}
	commitHash, err := s.gitClient.commitAndPush(ctx, message, func() error {
		// Missing items may already be absent from the repository.
		_ = s.gitClient.RemoveFiles(repoPaths)
		return nil
	})
	if err != nil {
		return nil, err
	}

	// On success: delete all entries
	for _, dagID := range missingIDs {
		delete(state.Items, dagID)
	}
	s.updateSuccessStateWithCommit(state, commitHash)

	return missingIDs, nil
}

// Move renames a tracked item.
func (s *serviceImpl) Move(ctx context.Context, oldID, newID, message string, force bool) (*SyncResult, error) {
	if err := s.validatePushEnabled(); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.holdExcluded()()

	state, err := s.stateManager.GetState()
	if err != nil {
		return nil, err
	}
	if err := s.requirePulledPath(state); err != nil {
		return nil, err
	}

	oldState, exists := state.Items[oldID]
	kind := SyncItemKindForID(oldID)
	if exists && oldState.Kind != "" {
		kind = oldState.Kind
	}
	normalized, err := normalizeItemID(oldID, kind)
	if err != nil {
		return nil, err
	}
	if normalized != oldID {
		return nil, &InvalidDAGIDError{DAGID: oldID, Reason: fmt.Sprintf("must be normalized as %q", normalized)}
	}
	normalized, err = normalizeItemID(newID, kind)
	if err != nil {
		return nil, err
	}
	if normalized != newID {
		return nil, &InvalidDAGIDError{DAGID: newID, Reason: fmt.Sprintf("must be normalized as %q", normalized)}
	}
	if !exists {
		if SyncItemKindForID(oldID) != SyncItemKindForID(newID) {
			return nil, &ValidationError{Field: "newItemId", Message: "source and destination must have the same item type"}
		}
		return nil, &DAGNotFoundError{DAGID: oldID}
	}
	if oldState.Kind == SyncItemKindWikiPageAsset && !isValidAssetItemID(newID) {
		return nil, &ValidationError{Field: "newItemId", Message: "destination is not a valid attachment path"}
	}
	if oldState.Kind == SyncItemKindWikiPage && !isWikiPageFile(newID) {
		return nil, &ValidationError{Field: "newItemId", Message: "source and destination must have the same item type"}
	}
	// A .yml DAG under a2a/ is a DAG, not a publishing file, so it may move
	// within that folder when the folder is not the publishing directory.
	ymlDAGInA2AFolder := isA2AItemID(newID) && strings.EqualFold(oldState.FileExtension, dagYMLExtension) && !s.inA2ADir(newID)
	if oldState.Kind == SyncItemKindDAG && SyncItemKindForID(newID) != SyncItemKindDAG && !ymlDAGInA2AFolder {
		return nil, &ValidationError{Field: "newItemId", Message: "source and destination must have the same item type"}
	}
	if oldState.Kind == SyncItemKindDAG && s.inA2ADir(newID) {
		return nil, &ValidationError{Field: "newItemId", Message: "destination lies in the A2A publishing directory"}
	}
	if oldState.Kind == SyncItemKindCalendar && !isCalendarItemID(newID) {
		return nil, &ValidationError{Field: "newItemId", Message: "destination must be a calendar in the calendars folder"}
	}
	if oldState.Kind == SyncItemKindA2APublishing && !isA2AItemID(newID) {
		return nil, &ValidationError{Field: "newItemId", Message: "destination must be a publishing file in the a2a folder"}
	}
	if isFileKind(oldState.Kind) {
		// The kind of a path depends on the folders under the sync path.
		destRepoPath, err := s.itemRepoPath(newID, oldState.Kind, "")
		if err != nil {
			return nil, err
		}
		item, ok := s.repoFileItem(TrackedFile{Path: destRepoPath})
		if !ok || item.kind != oldState.Kind {
			noun := "a supporting file"
			if oldState.Kind == SyncItemKindSkill {
				noun = "a file of a skill"
			}
			return nil, &ValidationError{Field: "newItemId", Message: "destination must remain " + noun}
		}
	}

	// Reject untracked source — not tracked in remote
	if oldState.Status == StatusUntracked {
		return nil, &ValidationError{
			Field:   oldID,
			Message: "untracked sync items cannot be moved — publish first",
		}
	}

	// Reject conflict without force
	if oldState.inConflict() && !force {
		return nil, &ConflictError{
			DAGID:         oldID,
			RemoteCommit:  oldState.RemoteCommit,
			RemoteAuthor:  oldState.RemoteAuthor,
			RemoteMessage: oldState.RemoteMessage,
		}
	}

	// Check destination is not already tracked (except untracked in retroactive mode)
	if destState, destExists := state.Items[newID]; destExists {
		if destState.Status != StatusUntracked {
			return nil, &ValidationError{
				Field:   "newItemId",
				Message: fmt.Sprintf("destination %q is already tracked with status %s", newID, destState.Status),
			}
		}
	}

	// Resolve file paths
	fileExtension := s.syncItemFileExtension(oldID, oldState)
	oldLocalPath, err := s.safeItemFilePath(oldID, oldState.Kind, fileExtension)
	if err != nil {
		return nil, err
	}
	newLocalPath, err := s.safeItemFilePath(newID, oldState.Kind, fileExtension)
	if err != nil {
		return nil, err
	}
	oldRepoPath, err := s.safeItemRepoPath(oldID, oldState.Kind, fileExtension)
	if err != nil {
		return nil, err
	}
	newRepoPath, err := s.safeItemRepoPath(newID, oldState.Kind, fileExtension)
	if err != nil {
		return nil, err
	}
	for itemID, itemState := range state.Items {
		if itemID == oldID || itemID == newID {
			continue
		}
		itemPath, err := s.safeItemFilePath(itemID, itemState.Kind, itemState.FileExtension)
		if err == nil && filepath.Clean(itemPath) == filepath.Clean(newLocalPath) {
			return nil, &ValidationError{Field: "newItemId", Message: "destination collides with another sync item"}
		}
	}

	// Read through the no-follow path before changing local or Git state.
	checkedAt := time.Now()
	content, fileInfo, readErr := s.readItemFileInfo(oldID, oldState.Kind, oldLocalPath)
	oldFileExists := readErr == nil
	if readErr != nil && !os.IsNotExist(readErr) {
		return nil, fmt.Errorf("failed to read source file: %w", readErr)
	}
	if !oldFileExists {
		if oldState.Status != StatusMissing {
			return nil, &ValidationError{
				Field:   oldID,
				Message: "source file does not exist on disk and destination file is not present",
			}
		}
		content, fileInfo, readErr = s.readItemFileInfo(newID, oldState.Kind, newLocalPath)
		if os.IsNotExist(readErr) {
			return nil, &ValidationError{
				Field:   oldID,
				Message: "source file does not exist on disk and destination file is not present",
			}
		}
		if readErr != nil {
			return nil, fmt.Errorf("failed to read destination file: %w", readErr)
		}
	} else if _, _, err := s.inspectItemFile(newID, oldState.Kind, newLocalPath, false); err == nil {
		return nil, &ValidationError{Field: "newItemId", Message: "destination file already exists"}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("failed to inspect destination file: %w", err)
	}

	if err := s.openClone(state); err != nil {
		return nil, err
	}

	executable := isFileKind(oldState.Kind) && executableMode(fileInfo.Mode(), oldState.LastSyncedExecutable)
	newRepoAbsPath := s.gitClient.GetFilePath(newRepoPath)
	perm := os.FileMode(0600)
	if executable {
		perm = 0700
	}
	if message == "" {
		message = fmt.Sprintf("Move %s to %s", oldID, newID)
	}
	var renames []*renamedDAGs
	// A folder is no part of the name that a DAG's suspension and settings are
	// kept by.
	if oldState.Kind == SyncItemKindDAG && path.Base(oldID) != path.Base(newID) {
		renames = []*renamedDAGs{{from: []string{oldID}, to: []string{newID}}}
	}
	var carried carriedRenames
	if !oldFileExists {
		// The file was renamed before this move, which records it.
		carried, err = s.carryRenames(ctx, state, renames, carryOptions{newPath: newLocalPath, keep: true, webhook: true})
		if err != nil {
			return nil, err
		}
	}
	commitHash, err := s.gitClient.commitAndPush(ctx, message, func() error {
		if err := safeWriteFileWithinBase(s.gitClient.repoPath, newRepoAbsPath, content, perm); err != nil {
			return fmt.Errorf("failed to write to repo: %w", err)
		}
		// The source can already be absent in retroactive moves.
		_ = s.gitClient.RemoveFile(oldRepoPath)
		return s.gitClient.addFileMode(newRepoPath, executable)
	})
	if err != nil {
		return nil, err
	}
	if oldFileExists {
		err := s.withDAGLocks(ctx, oldState.Kind, func() error {
			// The rename refuses a file made there since the check above, which
			// then keeps its own suspension and settings.
			if _, err := os.Lstat(newLocalPath); os.IsNotExist(err) {
				if carried, err = s.carryRenames(ctx, state, renames, carryOptions{webhook: true}); err != nil {
					return err
				}
			}
			if err := s.renameItemFile(oldID, newID, oldState.Kind, oldLocalPath, newLocalPath); err != nil {
				return err
			}
			for _, dag := range carried.dags {
				dag.drop(ctx)
			}
			return nil
		}, oldID, newID)
		if err != nil {
			return nil, fmt.Errorf("remote move committed but local rename failed; pull to reconcile: %w", err)
		}
	} else {
		for _, dag := range carried.dags {
			s.finishRename(ctx, dag)
		}
	}

	contentHash := ComputeContentHash(content)
	newItemState := s.newSyncedItemState(oldState.Kind, fileExtension, commitHash, contentHash, executable)
	if fi, _, err := s.inspectItemFile(newID, oldState.Kind, newLocalPath, false); err == nil {
		updateStatCache(newItemState, fi, checkedAt)
	}

	// If destination was untracked, remove the old untracked entry
	delete(state.Items, newID)
	// Remove old entry and add new
	delete(state.Items, oldID)
	state.Items[newID] = newItemState
	s.updateSuccessStateWithCommit(state, commitHash)

	result := &SyncResult{
		Success:      true,
		Message:      fmt.Sprintf("Moved %s to %s", oldID, newID),
		Timestamp:    time.Now(),
		NotSuspended: carried.notSuspended,
	}
	result.noteSuspensions(carried.hiding)
	return result, nil
}

// GetStatus returns the overall sync status.
func (s *serviceImpl) GetStatus(ctx context.Context) (*OverallStatus, error) {
	status := &OverallStatus{
		Enabled: s.cfg.Enabled,
	}

	if !s.cfg.Enabled {
		return status, nil
	}

	if err := s.mu.LockContext(ctx); err != nil {
		return nil, err
	}
	defer s.mu.Unlock()
	defer s.holdExcluded()()

	status.Repository = s.cfg.Repository
	status.Branch = s.cfg.Branch
	repoWikiDir, err := s.selectRepoWikiDir()
	if err != nil {
		status.Summary = SummaryError
		status.LastError = new(err.Error())
		return status, nil
	}
	s.repoWikiDir = repoWikiDir

	state, err := s.stateManager.GetState()
	if err != nil {
		status.Summary = SummaryError
		status.LastError = new(err.Error())
		return status, nil
	}
	extensionsChanged := s.ensureSyncItemFileExtensions(state)

	// Scan for new local items not yet tracked.
	prevCount := len(state.Items)
	_ = s.scanLocalItems(state)
	// The items of the other scans keep their names when a new file of the
	// DAG directory has one of them.
	looked, lookErr := s.lookForNewFiles(ctx, state)
	newItems := looked || len(state.Items) > prevCount

	// Reconcile: detect missing/reappeared files
	unreadable := make(map[string]string)
	reconciled := s.reconcile(ctx, state, unreadable)

	// Refresh hashes for tracked items to detect local modifications.
	hashesChanged := s.refreshLocalHashes(state, time.Now(), unreadable)

	// Save state if anything changed (best effort - read-only operation)
	if extensionsChanged || newItems || hashesChanged || reconciled {
		_ = s.stateManager.Save(state)
	}

	status.LastSyncAt = state.LastSyncAt
	status.LastSyncCommit = state.LastSyncCommit
	status.LastSyncStatus = state.LastSyncStatus
	if state.LastError != nil {
		// An error saved by an earlier version may repeat the URL whole.
		status.LastError = new(redactCredentialText(*state.LastError, s.cfg))
	}
	if s.syncErr != nil {
		// A pull failed while the state file could not be read, so the
		// state above still shows the sync before it.
		status.LastSyncStatus = "error"
		status.LastError = new(redactCredentialText(s.syncErr.Error(), s.cfg))
	}
	status.Items = cloneSyncItemStates(state.Items)

	status.Counts = computeStatusCounts(state.Items)

	// Determine summary status (priority: error > conflict > missing > pending > synced)
	if status.Counts.Conflict > 0 {
		status.Summary = SummaryConflict
	} else if status.Counts.Missing > 0 {
		status.Summary = SummaryMissing
	} else if status.Counts.Modified > 0 || status.Counts.Untracked > 0 {
		status.Summary = SummaryPending
	} else {
		status.Summary = SummarySynced
	}
	if status.PendingPath = s.pendingPath(state); status.PendingPath != "" && status.Summary == SummarySynced {
		status.Summary = SummaryPending
	}

	if state.LastError != nil || s.syncErr != nil {
		status.Summary = SummaryError
	}
	if len(unreadable) > 0 {
		addStatusError(status, "these files cannot be read, so they keep their last status: "+
			nameFirstFiles(slices.Sorted(maps.Values(unreadable))))
	}
	if lookErr != nil {
		addStatusError(status, "cannot look for new files in the DAG directory: "+lookErr.Error())
	}
	if s.newFiles != nil && !s.newFiles.empty() {
		status.NewFiles = s.newFiles
	}
	if files := s.handedOffFiles(state); len(files) > 0 {
		addStatusError(status, "these files, whose path another sync took over, could not be removed: "+
			strings.Join(files, ", ")+"; delete them, or retry: the next pull removes those not edited")
	}

	return status, nil
}

// namedFilesLimit is how many files a status error names before it counts
// the others, which keeps the error short when a whole folder cannot be read.
const namedFilesLimit = 3

// nameFirstFiles lists the first files of files, and the number of the
// others.
func nameFirstFiles(files []string) string {
	if len(files) <= namedFilesLimit {
		return strings.Join(files, ", ")
	}
	return fmt.Sprintf("%s, and %d more", strings.Join(files[:namedFilesLimit], ", "), len(files)-namedFilesLimit)
}

// addStatusError adds message to the error of status.
func addStatusError(status *OverallStatus, message string) {
	if status.LastError != nil {
		message = *status.LastError + "; " + message
	}
	status.LastError = &message
	status.Summary = SummaryError
}

// GetSyncItemStatus returns the sync status for a specific item.
func (s *serviceImpl) GetSyncItemStatus(_ context.Context, itemID string) (*SyncItemState, error) {
	if err := s.validateEnabled(); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.holdExcluded()()

	state, err := s.stateManager.GetState()
	if err != nil {
		return nil, err
	}

	itemState := state.Items[itemID]
	if itemState == nil {
		return nil, &DAGNotFoundError{DAGID: itemID}
	}

	previousExtension := itemState.FileExtension
	s.syncItemFileExtension(itemID, itemState)
	if itemState.FileExtension != previousExtension {
		_ = s.stateManager.Save(state)
	}

	stateCopy := *itemState
	return &stateCopy, nil
}

// GetSyncItemDiff returns the diff between local and remote versions of an item.
func (s *serviceImpl) GetSyncItemDiff(ctx context.Context, itemID string) (*SyncItemDiff, error) {
	if err := s.validateEnabled(); err != nil {
		return nil, err
	}

	if err := s.mu.LockContext(ctx); err != nil {
		return nil, err
	}
	defer s.mu.Unlock()
	defer s.holdExcluded()()

	state, err := s.stateManager.GetState()
	if err != nil {
		return nil, err
	}

	if err := s.loadRepoWikiDir(); err != nil {
		return nil, err
	}
	// The diff leaves a binary file's content out, so only a text file is
	// read whole. A binary file's revision comes from the status scan's
	// hash while the file is as that scan saw it, since the Files page
	// reads the diff on every poll.
	local, err := s.readLocalItem(ctx, state, itemID, readText, &newFileCheck{s: s})
	if err != nil {
		return nil, err
	}
	itemState := state.Items[itemID]
	if itemState == nil {
		if local == nil {
			return nil, &DAGNotFoundError{DAGID: itemID}
		}
		// A local file that no status scan has recorded yet.
		itemState = &SyncItemState{Status: StatusUntracked, Kind: local.kind, FileExtension: local.extension}
	} else if local != nil && local.status != itemState.Status {
		// The recorded status can predate the file's last edit. A file
		// deleted since then keeps what it was, as a status scan records,
		// so a deleted conflict stays one.
		current := *itemState
		if local.status == StatusMissing {
			current.PreviousStatus = string(itemState.Status)
		}
		current.Status = local.status
		itemState = &current
	}

	diff := &SyncItemDiff{
		ItemID:        itemID,
		Kind:          itemState.Kind,
		FileExtension: s.syncItemFileExtension(itemID, itemState),
		Status:        itemState.Status,
		RemoteDeleted: itemState.RemoteDeleted,
		Revision:      RevisionDeleted,
		Conflict:      itemState.inConflict(),
		NeverSynced:   itemState.neverSynced(),
	}
	if local != nil {
		diff.Revision = local.revision
	}

	// The revision, content, and mode come from one read of the file, so
	// they agree when another writer saves it meanwhile.
	knownBinary := itemState.Kind == SyncItemKindWikiPageAsset
	localPresent := local != nil && local.status != StatusMissing
	var localInfo os.FileInfo
	var localBinary bool
	if localPresent {
		localInfo = local.info
		if !knownBinary {
			localBinary = local.binary
			if !localBinary {
				localBinary, _ = isBinaryReader(bytes.NewReader(local.content))
			}
		}
	}

	var remoteSize int64
	var remoteBinary bool
	remotePresent := false
	switch itemState.Status {
	case StatusSynced:
		diff.RemoteCommit = itemState.BaseCommit
		remotePresent = localPresent
		if localInfo != nil {
			remoteSize = localInfo.Size()
			remoteBinary = localBinary
		}

	case StatusModified:
		diff.RemoteCommit = itemState.BaseCommit
		remotePresent = itemState.BaseCommit != ""

	case StatusConflict:
		remotePresent = setConflictRemote(diff, itemState)

	case StatusUntracked:
		// No remote version for untracked files

	case StatusMissing:
		if itemState.inConflict() {
			// A deletion in conflict compares with the remote change.
			remotePresent = setConflictRemote(diff, itemState)
			break
		}
		diff.RemoteCommit = itemState.BaseCommit
		remotePresent = itemState.BaseCommit != ""
	}

	if remotePresent && itemState.Status != StatusSynced {
		remoteSize, remoteBinary, err = s.inspectRemoteItem(
			itemID,
			itemState.Kind,
			diff.FileExtension,
			diff.RemoteCommit,
			!knownBinary,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to inspect remote file: %w", err)
		}
	}

	if isFileKind(itemState.Kind) {
		localExecutable := itemState.LastSyncedExecutable
		if localPresent {
			localExecutable = local.executable
		}
		diff.LocalExecutable = &localExecutable
		remoteExecutable := itemState.LastSyncedExecutable
		if itemState.inConflict() {
			remoteExecutable = itemState.RemoteExecutable
		}
		if !itemState.RemoteDeleted && itemState.Status != StatusUntracked {
			diff.RemoteExecutable = &remoteExecutable
		}
	}

	diff.Binary = knownBinary || localBinary || remoteBinary
	if diff.Binary {
		if localPresent {
			size := localInfo.Size()
			diff.LocalSize = &size
		}
		if remotePresent {
			size := remoteSize
			diff.RemoteSize = &size
		}
		return diff, nil
	}

	var localContent []byte
	if localPresent {
		localContent = local.content
	}

	var remoteContent []byte
	if remotePresent {
		if itemState.Status == StatusSynced {
			remoteContent = localContent
		} else {
			remoteContent, err = s.fetchRemoteContent(itemID, itemState.Kind, diff.FileExtension, diff.RemoteCommit)
			if err != nil {
				return nil, fmt.Errorf("failed to read remote file: %w", err)
			}
		}
	}
	diff.LocalContent = string(localContent)
	diff.RemoteContent = string(remoteContent)
	if itemState.inConflict() && itemState.BaseCommit != "" {
		// A shallow clone may lack the base commit; the diff then has none.
		if base, err := s.fetchRemoteContent(itemID, itemState.Kind, diff.FileExtension, itemState.BaseCommit); err == nil {
			diff.BaseContent = new(string(base))
		}
	}

	return diff, nil
}

// setConflictRemote sets the remote side of diff to the remote change of the
// conflict that itemState records, and reports whether that change has a
// file.
func setConflictRemote(diff *SyncItemDiff, itemState *SyncItemState) bool {
	diff.RemoteCommit = itemState.RemoteCommit
	diff.RemoteAuthor = itemState.RemoteAuthor
	diff.RemoteMessage = itemState.RemoteMessage
	return !itemState.RemoteDeleted && itemState.RemoteCommit != ""
}

func cloneSyncItemStates(states map[string]*SyncItemState) map[string]*SyncItemState {
	cloned := make(map[string]*SyncItemState, len(states))
	for itemID, itemState := range states {
		if itemState == nil {
			cloned[itemID] = nil
			continue
		}
		stateCopy := *itemState
		cloned[itemID] = &stateCopy
	}
	return cloned
}

func isBinaryReader(reader io.Reader) (bool, error) {
	buffered := bufio.NewReader(reader)
	for {
		r, size, err := buffered.ReadRune()
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if r == 0 || r == utf8.RuneError && size == 1 {
			return true, nil
		}
	}
}

func (s *serviceImpl) inspectRemoteItem(
	itemID string,
	kind SyncItemKind,
	fileExtension string,
	commitHash string,
	detectBinary bool,
) (int64, bool, error) {
	if err := s.gitClient.Open(); err != nil {
		return 0, false, err
	}
	repoPath, err := s.safeItemRepoPath(itemID, kind, fileExtension)
	if err != nil {
		return 0, false, err
	}
	return s.gitClient.inspectFileAtCommit(repoPath, commitHash, detectBinary)
}

// fetchRemoteContent retrieves item content from a specific commit.
func (s *serviceImpl) fetchRemoteContent(itemID string, kind SyncItemKind, fileExtension, commitHash string) ([]byte, error) {
	if commitHash == "" {
		return nil, nil
	}
	if err := s.gitClient.Open(); err != nil {
		return nil, err
	}
	repoPath, err := s.safeItemRepoPath(itemID, kind, fileExtension)
	if err != nil {
		return nil, err
	}
	content, err := s.gitClient.GetFileContentAtCommit(repoPath, commitHash)
	if err != nil {
		return nil, err
	}
	return content, nil
}

// GetConfig returns the current configuration.
// It is a copy, so a caller that changes it changes nothing until
// UpdateConfig.
func (s *serviceImpl) GetConfig(_ context.Context) (*Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg := *s.cfg
	return &cfg, nil
}

// FileRules returns the rules that classify the files of the DAG directory.
func (s *serviceImpl) FileRules(_ context.Context) (*dagfiles.Rules, error) {
	s.mu.Lock()
	enabled, clone, prefix := s.cfg.Enabled, s.gitClient.repoPath, s.cfg.Path
	s.mu.Unlock()
	if !enabled {
		return dagfiles.New(s.dagsDir, "", "")
	}
	return dagfiles.New(s.dagsDir, clone, prefix)
}

// FilesChanged makes the next status look for new files again.
func (s *serviceImpl) FilesChanged(context.Context) {
	s.forgetNewFiles()
}

// UpdateConfig updates the configuration. A change of path starts a pull
// of the new path, which publish, delete, and move wait for. A change of
// repository or branch removes the clone, which the next pull makes again.
// The auto sync stops, for the caller to start again with the new settings.
func (s *serviceImpl) UpdateConfig(ctx context.Context, cfg *Config) error {
	s.mu.Lock()
	previous := s.cfg
	var aside string
	if previous != nil && (previous.Repository != cfg.Repository || previous.Branch != cfg.Branch) {
		// A clone fetches only the branch it was made for, and refuses to
		// reach another repository than the one it was made from. It is
		// moved aside in one step, so a failure keeps it whole.
		aside = s.gitClient.repoPath + ".previous"
		err := fileutil.RemoveAll(aside)
		if err == nil {
			err = fileutil.Rename(s.gitClient.repoPath, aside)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			s.mu.Unlock()
			return fmt.Errorf("set aside the clone of the previous repository or branch: %w", err)
		}
	}
	s.cfg = cfg
	s.gitClient = NewGitClient(cfg, filepath.Join(s.dataDir, "gitsync", "repo"))
	s.gitClient.tokens = s.tokens
	// A start in flight, which read the previous settings, ends here. Its
	// loop is not waited for, as a pull in it waits for mu.
	s.loopMu.Lock()
	if s.running {
		close(s.stopCh)
		s.running = false
	}
	s.loopMu.Unlock()
	pull := false
	if cfg.Enabled && previous != nil && cleanRepoPath(previous.Path) != cleanRepoPath(cfg.Path) {
		if state, err := s.stateManager.GetState(); err == nil && state.Path == "" && state.LastSyncCommit != "" {
			// The last pull, made before the synced path was recorded,
			// synced the previous path.
			state.Path = cleanRepoPath(previous.Path)
			_ = s.stateManager.Save(state)
		}
		pull = s.markPathPull()
	}
	s.mu.Unlock()
	if aside != "" {
		// A clone left aside goes with the next change of repository or
		// branch.
		_ = fileutil.RemoveAll(aside)
	}
	if pull {
		s.loops.Go(func() { s.pullPath(context.WithoutCancel(ctx)) })
	}
	return nil
}

// Release hands paths to another sync, as Service describes. An item whose
// file cannot be removed stays tracked, marked handed off, so that a later
// operation removes it; the returned error then names each such file.
func (s *serviceImpl) Release(ctx context.Context, paths []string, commit func() error) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	state, err := s.stateManager.GetState()
	if err != nil {
		return nil, err
	}
	// Until a pull of the configured path finishes, the items lie under
	// the path pulled last, so their paths in the repository are not known.
	if err := s.requirePulledPath(state); err != nil {
		return nil, err
	}
	s.ensureSyncItemFileExtensions(state)
	var handed, edited []string
	for itemID, itemState := range state.Items {
		file := itemID + s.syncItemFileExtension(itemID, itemState)
		repoPath := path.Join(cleanRepoPath(s.cfg.Path), file)
		if itemState.Status == StatusUntracked || !repoPathUnder(repoPath, paths) {
			continue
		}
		// The service leaves the paths out in any case, but the other
		// sync reads them as Git spells them: a path spelled otherwise
		// would leave the files in neither sync.
		if !repoPathUnderAsSpelled(repoPath, paths) {
			given := ""
			for _, dir := range paths {
				if repoPathUnder(repoPath, []string{dir}) {
					given = dir
				}
			}
			return nil, &ValidationError{Field: "path", Message: fmt.Sprintf(
				"%q names %q in another case than the repository spells it; give the path as the repository spells it",
				given, repoPath)}
		}
		// A path that is a synced DAG or page itself names no folder, so
		// the other sync would read nothing there. The inventory file is
		// one the service syncs as a plain file.
		if itemState.Kind != SyncItemKindFile && slices.Contains(paths, repoPath) {
			return nil, &ValidationError{Field: "path", Message: fmt.Sprintf(
				"%q names a file, not a folder; give the folder that holds the files", repoPath)}
		}
		// Only the content tells an unpublished edit: one undone since
		// leaves the item clean, whatever its status says.
		clean, err := s.localItemMatchesBase(itemID, itemState)
		if err != nil {
			return nil, err
		}
		if !clean {
			edited = append(edited, file)
			continue
		}
		handed = append(handed, itemID)
	}
	if len(edited) > 0 {
		sort.Strings(edited)
		return nil, &UnpublishedEditsError{Items: edited}
	}
	// The marks are saved before the paths change hands, so that a process
	// stopped in between removes the files on its next pass; while the
	// paths stay this service's, a pass clears them.
	markHandedOff := func(handedOff bool) error {
		for _, itemID := range handed {
			state.Items[itemID].HandedOff = handedOff
		}
		return s.stateManager.Save(state)
	}
	if err := markHandedOff(true); err != nil {
		_ = markHandedOff(false)
		return nil, fmt.Errorf("save the sync state: %w", err)
	}
	if err := commit(); err != nil {
		_ = markHandedOff(false)
		return nil, err
	}
	// An item an earlier handoff left marked may be this service's again;
	// a later pass, which reads the paths left out now, decides on it.
	removed, removeErr := s.removeHandedOff(ctx, state, func(file string) bool {
		return repoPathUnder(path.Join(cleanRepoPath(s.cfg.Path), file), paths)
	})
	if err := s.stateManager.Save(state); err != nil {
		return removed, errors.Join(removeErr, fmt.Errorf("save the sync state: %w", err))
	}
	return removed, removeErr
}

// removeHandedOff removes the local files of the items marked handed off
// that owned reports another sync owns, and stops tracking each once its
// file is gone. An item edited since its last sync keeps its file and its
// mark, so the status names it until the file is deleted. It returns the
// IDs whose files it removed, and an error naming each file it could not
// remove and why. The caller holds mu.
func (s *serviceImpl) removeHandedOff(ctx context.Context, state *State, owned func(file string) bool) ([]string, error) {
	var removed, failed []string
	for itemID, itemState := range state.Items {
		file := itemID + s.syncItemFileExtension(itemID, itemState)
		if !itemState.HandedOff || !owned(file) {
			continue
		}
		var clean bool
		err := s.withDAGLocks(ctx, itemState.Kind, func() error {
			var err error
			if clean, err = s.localItemMatchesBase(itemID, itemState); err != nil || !clean {
				return err
			}
			return s.removeItemFileRetrying(itemID, itemState)
		}, itemID)
		if err == nil && !clean {
			failed = append(failed, file+" (edited since its last sync)")
			continue
		}
		if os.IsNotExist(err) {
			delete(state.Items, itemID)
			continue
		}
		if err != nil {
			if pathErr, ok := errors.AsType[*os.PathError](err); ok {
				err = pathErr.Err
			}
			failed = append(failed, fmt.Sprintf("%s (%v)", file, err))
			continue
		}
		delete(state.Items, itemID)
		removed = append(removed, itemID)
	}
	sort.Strings(removed)
	if len(failed) > 0 {
		sort.Strings(failed)
		return removed, errors.New(strings.Join(failed, ", "))
	}
	return removed, nil
}

// removeItemFileRetrying removes the local file of an item as
// removeItemFile does, retrying while Windows briefly holds the file.
func (s *serviceImpl) removeItemFileRetrying(itemID string, itemState *SyncItemState) error {
	filePath, err := s.safeItemFilePath(itemID, itemState.Kind, itemState.FileExtension)
	if err != nil {
		return err
	}
	baseDir := s.itemBaseDir(itemState.Kind)
	relPath, err := relativePathWithinBase(baseDir, filePath)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(baseDir)
	if err != nil {
		return err
	}
	defer func() {
		_ = root.Close()
	}()
	if err := rejectUnsafeRootPath(root, relPath, filePath, "remove", true); err != nil {
		return err
	}
	if err := fileutil.RemoveInRoot(root, relPath); err != nil {
		return err
	}
	removeEmptyRootParents(root, relPath)
	return nil
}

// handedOffFiles returns the files of the items marked handed off, which
// could not be removed yet.
func (s *serviceImpl) handedOffFiles(state *State) []string {
	var files []string
	for itemID, itemState := range state.Items {
		if itemState.HandedOff {
			files = append(files, itemID+s.syncItemFileExtension(itemID, itemState))
		}
	}
	sort.Strings(files)
	return files
}

// pendingPath returns the configured path when the last pull synced
// another one, and "" otherwise. A state with no recorded path, written
// before the synced path was recorded, counts as synced at the configured
// path. The caller holds mu.
func (s *serviceImpl) pendingPath(state *State) string {
	configured := cleanRepoPath(s.cfg.Path)
	// Every pull and write that records a synced item records the path,
	// so a state without one holds no item synced elsewhere: it is
	// git_sync's from before paths were recorded, or holds no synced item.
	if state.Path == "" || cleanRepoPath(state.Path) == configured {
		return ""
	}
	return configured
}

// markPathPull reports whether the configured path is not the one the last
// pull synced, and if so counts a pull of it as about to run. The caller
// holds mu.
func (s *serviceImpl) markPathPull() bool {
	state, err := s.stateManager.GetState()
	if err != nil || s.pendingPath(state) == "" {
		return false
	}
	s.pathPulls.Add(1)
	return true
}

// pullPath runs the pull that markPathPull counted.
func (s *serviceImpl) pullPath(ctx context.Context) {
	defer s.pathPulls.Add(-1)
	_, _ = s.Pull(ctx)
}

// requirePulledPath refuses a change of the remote while the last pull
// synced another path than the configured one: the items' state does not
// yet tell what a change would overwrite there. The caller holds mu.
func (s *serviceImpl) requirePulledPath(state *State) error {
	path := s.pendingPath(state)
	if path == "" {
		return nil
	}
	where := fmt.Sprintf("%q", path)
	if path == "." {
		where = "the repository root"
	}
	if s.pathPulls.Load() > 0 {
		return &pullPendingError{msg: fmt.Sprintf(
			"the sync path changed to %s and a pull of it is running; retry once it finishes", where)}
	}
	return &pullPendingError{msg: fmt.Sprintf(
		"the sync path changed to %s and no pull of it has finished; pull, then retry", where)}
}

// TestConnection tests the connection to the remote repository.
func (s *serviceImpl) TestConnection(ctx context.Context) (*ConnectionResult, error) {
	if !s.cfg.Enabled {
		return &ConnectionResult{
			Success: false,
			Error:   "Git sync is not enabled",
		}, nil
	}

	if !s.cfg.IsValid() {
		return &ConnectionResult{
			Success: false,
			Error:   "Git sync configuration is invalid",
		}, nil
	}

	err := s.gitClient.TestConnection(ctx)
	if err != nil {
		return &ConnectionResult{
			Success: false,
			Error:   err.Error(),
		}, nil
	}

	return &ConnectionResult{
		Success: true,
		Message: "Connection successful",
	}, nil
}

// Start starts the auto-sync background worker.
func (s *serviceImpl) Start(ctx context.Context) error {
	s.loopMu.Lock()
	if s.running {
		s.loopMu.Unlock()
		return nil
	}
	s.running = true
	stop := make(chan struct{})
	s.stopCh = stop
	s.loopMu.Unlock()

	// The settings are read once the worker runs, so that UpdateConfig,
	// which stops it, either comes first or ends this start.
	s.mu.Lock()
	cfg := s.cfg
	s.mu.Unlock()
	if !cfg.Enabled {
		s.loopMu.Lock()
		if s.stopCh == stop {
			s.running = false
		}
		s.loopMu.Unlock()
		return nil
	}

	// Initial sync on startup. A path the configuration changed to since
	// the last pull is pulled at once, as publish, delete, and move wait
	// for that pull.
	s.mu.Lock()
	pathChanged := s.markPathPull()
	s.mu.Unlock()
	if pathChanged {
		s.pullPath(ctx)
	} else if cfg.AutoSync.OnStartup {
		_, _ = s.Pull(ctx)
	}

	// Start periodic sync if interval > 0, unless Stop came during the
	// initial sync.
	if interval := cfg.AutoSync.Interval; cfg.AutoSync.Enabled && interval > 0 {
		s.loopMu.Lock()
		if s.stopCh == stop && s.running {
			s.loops.Go(func() { s.runAutoSync(ctx, stop, autoSyncPeriod(interval)) })
		}
		s.loopMu.Unlock()
	}

	return nil
}

// Stop stops the auto-sync background worker and waits until it has ended.
func (s *serviceImpl) Stop() error {
	s.loopMu.Lock()
	if !s.running {
		s.loopMu.Unlock()
		return nil
	}
	close(s.stopCh)
	s.running = false
	s.loopMu.Unlock()

	s.loops.Wait()
	return nil
}

// runAutoSync runs the auto-sync loop.
// autoSyncPeriod returns an auto-sync interval in seconds as a duration. An
// interval too long for a duration, which a setting saved before the API
// bounded it may hold, never fires instead of overflowing the ticker.
func autoSyncPeriod(seconds int) time.Duration {
	if int64(seconds) > math.MaxInt64/int64(time.Second) {
		return math.MaxInt64
	}
	return time.Duration(seconds) * time.Second
}

func (s *serviceImpl) runAutoSync(ctx context.Context, stop <-chan struct{}, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			// A tick that races Stop must not start a pull after it.
			select {
			case <-stop:
				return
			default:
			}
			if _, err := s.Pull(ctx); err != nil {
				// We don't return error here to keep the loop running,
				// but the error is already updated in s.updateLastSyncError via s.Pull
				fmt.Fprintf(os.Stderr, "Auto-sync failed: %v\n", err)
			}
		}
	}
}

// Helper methods

func (s *serviceImpl) updateLastSyncError(err error) {
	state, stateErr := s.stateManager.GetState()
	if stateErr != nil {
		// Keep the failure where GetStatus can see it once the state file
		// is readable again.
		s.syncErr = err
		return
	}
	s.syncErr = nil
	state.LastError = new(err.Error())
	state.LastSyncStatus = "error"
	_ = s.stateManager.Save(state)
}

func (s *serviceImpl) filePathToDAGID(filePath string) string {
	filePath = filepath.ToSlash(filePath)
	// Remove path prefix if configured
	if s.cfg.Path != "" {
		prefix := strings.TrimSuffix(filepath.ToSlash(s.cfg.Path), "/") + "/"
		filePath = strings.TrimPrefix(filePath, prefix)
	}
	// Asset IDs keep the extension: attachment names in one directory may
	// differ only by extension.
	if isWikiPageAssetFile(filePath) {
		return filePath
	}
	// Remove extension
	ext := path.Ext(filePath)
	dagID := strings.TrimSuffix(filePath, ext)
	return dagID
}

func isSyncableRepoFile(filePath, itemID string) bool {
	if isBaseConfigID(itemID) {
		return false
	}
	// Attachments are classified by location and validated by name; the
	// extension switch below never applies to them, so a .md file under the
	// asset subtree can never become a Wiki page item.
	if isWikiPageAssetFile(itemID) {
		return isValidAssetItemID(itemID)
	}
	switch strings.ToLower(path.Ext(filePath)) {
	case wikiPageExtension:
		return isWikiPageFile(itemID)
	case dagYAMLExtension, dagYMLExtension:
		return !isWikiPageFile(itemID)
	default:
		return false
	}
}

// resolvePublishTargets validates and canonicalizes item IDs for batch
// publish: the items to copy, and the missing items to delete.
func (s *serviceImpl) resolvePublishTargets(state *State, dagIDs, deleteIDs []string) ([]string, []string, error) {
	if len(dagIDs)+len(deleteIDs) == 0 {
		return nil, nil, &ValidationError{
			Field:   "dagIds",
			Message: "at least one sync item ID is required",
		}
	}

	resolved := make([]string, 0, len(dagIDs))
	var deletions []string
	// toDelete tells, for each item ID seen, whether deleteIDs holds it.
	toDelete := make(map[string]bool, len(dagIDs)+len(deleteIDs))
	for i, dagID := range slices.Concat(dagIDs, deleteIDs) {
		deletion := i >= len(dagIDs)
		field, index := "dagIds", i
		if deletion {
			field, index = "deleteIds", i-len(dagIDs)
		}
		if strings.TrimSpace(dagID) == "" {
			return nil, nil, &ValidationError{
				Field:   fmt.Sprintf("%s[%d]", field, index),
				Message: "sync item ID cannot be empty",
			}
		}

		kind := SyncItemKindForID(dagID)
		if dagState := state.Items[dagID]; dagState != nil && dagState.Kind != "" {
			kind = dagState.Kind
		}
		normalized, err := normalizeItemID(dagID, kind)
		if err != nil {
			return nil, nil, err
		}
		if normalized != dagID {
			return nil, nil, &InvalidDAGIDError{
				DAGID:  dagID,
				Reason: fmt.Sprintf("must be normalized as %q", normalized),
			}
		}

		if seenDeletion, exists := toDelete[dagID]; exists {
			if seenDeletion != deletion {
				return nil, nil, &ValidationError{
					Field:   field,
					Message: fmt.Sprintf("sync item %q is both to publish and to delete", dagID),
				}
			}
			continue
		}
		toDelete[dagID] = deletion

		dagState, exists := state.Items[dagID]
		if !exists {
			return nil, nil, &ValidationError{
				Field:   field,
				Message: fmt.Sprintf("sync item %q is not tracked by git sync", dagID),
			}
		}

		if deletion {
			if dagState.inConflict() {
				return nil, nil, &ValidationError{
					Field:   field,
					Message: fmt.Sprintf("sync item %q has conflicts and cannot be batch-published", dagID),
				}
			}
			if dagState.Status != StatusMissing {
				return nil, nil, &ValidationError{
					Field:   field,
					Message: fmt.Sprintf("sync item %q is not missing any more; read the status again, then publish", dagID),
				}
			}
			deletions = append(deletions, dagID)
			continue
		}

		switch dagState.Status {
		case StatusModified, StatusUntracked:
			resolved = append(resolved, dagID)
		case StatusConflict:
			return nil, nil, &ValidationError{
				Field:   "dagIds",
				Message: fmt.Sprintf("sync item %q has conflicts and cannot be batch-published", dagID),
			}
		case StatusSynced:
			return nil, nil, &ValidationError{
				Field:   "dagIds",
				Message: fmt.Sprintf("sync item %q has no local changes", dagID),
			}
		case StatusMissing:
			return nil, nil, &ValidationError{
				Field:   "dagIds",
				Message: fmt.Sprintf("sync item %q is missing from disk and cannot be published", dagID),
			}
		default:
			return nil, nil, &ValidationError{
				Field:   "dagIds",
				Message: fmt.Sprintf("sync item %q is in unsupported status %q", dagID, dagState.Status),
			}
		}
	}

	if len(resolved)+len(deletions) == 0 {
		return nil, nil, &ValidationError{
			Field:   "dagIds",
			Message: "no publishable sync item IDs provided",
		}
	}

	sort.Strings(resolved)
	sort.Strings(deletions)
	return resolved, deletions, nil
}

func normalizeDAGID(dagID string) (string, error) {
	if dagID == "" {
		return "", &InvalidDAGIDError{DAGID: dagID, Reason: "cannot be empty"}
	}

	normalized := normalizeDAGIDSeparators(dagID)
	if path.IsAbs(normalized) || looksLikeWindowsAbsolutePath(normalized) {
		return "", &InvalidDAGIDError{DAGID: dagID, Reason: "absolute paths are not allowed"}
	}

	clean := path.Clean(normalized)
	if clean == "." || clean == ".." {
		return "", &InvalidDAGIDError{DAGID: dagID, Reason: "must point to a sync item ID, not current/parent directory"}
	}
	if strings.HasPrefix(clean, "../") {
		return "", &InvalidDAGIDError{DAGID: dagID, Reason: "path traversal is not allowed"}
	}
	if isBaseConfigID(clean) {
		return "", &InvalidDAGIDError{DAGID: dagID, Reason: "base configuration paths are not sync item IDs"}
	}

	return clean, nil
}

func looksLikeWindowsAbsolutePath(p string) bool {
	if len(p) >= 2 && p[1] == ':' {
		c := p[0]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			return true
		}
	}
	return strings.HasPrefix(p, "//")
}

func safeJoinWithinBase(baseDir, relativePath string) (string, error) {
	if filepath.IsAbs(relativePath) {
		return "", &InvalidDAGIDError{
			DAGID:  relativePath,
			Reason: "absolute paths are not allowed",
		}
	}

	cleanRel := filepath.Clean(relativePath)
	if cleanRel == "." || cleanRel == ".." {
		return "", &InvalidDAGIDError{
			DAGID:  relativePath,
			Reason: "must be a valid relative path",
		}
	}
	if strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
		return "", &InvalidDAGIDError{
			DAGID:  relativePath,
			Reason: "path traversal is not allowed",
		}
	}

	fullPath := filepath.Join(baseDir, cleanRel)
	relToBase, err := filepath.Rel(baseDir, fullPath)
	if err != nil {
		return "", &InvalidDAGIDError{
			DAGID:  relativePath,
			Reason: "cannot resolve path safely",
		}
	}
	if relToBase == ".." || strings.HasPrefix(relToBase, ".."+string(filepath.Separator)) {
		return "", &InvalidDAGIDError{
			DAGID:  relativePath,
			Reason: "path escapes allowed base directory",
		}
	}

	return fullPath, nil
}

func ensurePathWithinBase(baseDir, targetPath string) error {
	_, err := relativePathWithinBase(baseDir, targetPath)
	return err
}

func relativePathWithinBase(baseDir, targetPath string) (string, error) {
	baseAbs, err := filepath.Abs(baseDir)
	if err != nil {
		return "", &InvalidDAGIDError{
			DAGID:  targetPath,
			Reason: "cannot resolve base directory",
		}
	}
	targetAbs, err := filepath.Abs(targetPath)
	if err != nil {
		return "", &InvalidDAGIDError{
			DAGID:  targetPath,
			Reason: "cannot resolve path safely",
		}
	}
	relToBase, err := filepath.Rel(baseAbs, targetAbs)
	if err != nil {
		return "", &InvalidDAGIDError{
			DAGID:  targetPath,
			Reason: "cannot resolve path safely",
		}
	}
	if relToBase == ".." || strings.HasPrefix(relToBase, ".."+string(filepath.Separator)) || filepath.IsAbs(relToBase) {
		return "", &InvalidDAGIDError{
			DAGID:  targetPath,
			Reason: "path escapes allowed base directory",
		}
	}
	return relToBase, nil
}

func ensureExistingPathWithinBase(baseDir, targetPath string) error {
	resolvedBase, err := filepath.EvalSymlinks(baseDir)
	if err != nil {
		return err
	}
	resolvedTarget, err := filepath.EvalSymlinks(targetPath)
	if err != nil {
		return err
	}
	return ensurePathWithinBase(resolvedBase, resolvedTarget)
}

func safeReadFileWithinBase(baseDir, targetPath string) ([]byte, error) {
	file, err := safeOpenFileWithinBase(baseDir, targetPath)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = file.Close()
	}()
	return io.ReadAll(file)
}

func safeReadFileInfoWithinBase(baseDir, targetPath string) ([]byte, os.FileInfo, error) {
	file, err := safeOpenFileWithinBase(baseDir, targetPath)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		_ = file.Close()
	}()
	info, err := file.Stat()
	if err != nil {
		return nil, nil, err
	}
	content, err := io.ReadAll(file)
	if err != nil {
		return nil, nil, err
	}
	return content, info, nil
}

func safeInspectFileWithinBase(baseDir, targetPath string, detectBinary bool) (os.FileInfo, bool, error) {
	if !detectBinary {
		info, err := safeFileInfoWithinBase(baseDir, targetPath)
		return info, false, err
	}
	file, err := safeOpenFileWithinBase(baseDir, targetPath)
	if err != nil {
		return nil, false, err
	}
	defer func() {
		_ = file.Close()
	}()
	info, err := file.Stat()
	if err != nil {
		return nil, false, err
	}
	binary, err := isBinaryReader(file)
	if err != nil {
		return nil, false, err
	}
	return info, binary, nil
}

func safeFileInfoWithinBase(baseDir, targetPath string) (os.FileInfo, error) {
	relPath, err := relativePathWithinBase(baseDir, targetPath)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(baseDir)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = root.Close()
	}()
	cleanPath := filepath.Clean(relPath)
	if err := ensureSafeRootDirPath(root, filepath.Dir(cleanPath), targetPath, "inspect", false); err != nil {
		return nil, err
	}
	info, err := root.Lstat(cleanPath)
	if err != nil {
		return nil, err
	}
	if err := rejectUnsafeFileInfo(info, targetPath, "inspect"); err != nil {
		return nil, err
	}
	return info, nil
}

func safeHashFileWithinBase(baseDir, targetPath string) (string, error) {
	file, err := safeOpenFileWithinBase(baseDir, targetPath)
	if err != nil {
		return "", err
	}
	defer func() {
		_ = file.Close()
	}()
	return computeContentHash(file)
}

func safeHashFileInfoWithinBase(baseDir, targetPath string) (string, os.FileInfo, error) {
	file, err := safeOpenFileWithinBase(baseDir, targetPath)
	if err != nil {
		return "", nil, err
	}
	defer func() {
		_ = file.Close()
	}()
	info, err := file.Stat()
	if err != nil {
		return "", nil, err
	}
	hash, err := computeContentHash(file)
	if err != nil {
		return "", nil, err
	}
	return hash, info, nil
}

func safeOpenFileWithinBase(baseDir, targetPath string) (*os.File, error) {
	relPath, err := relativePathWithinBase(baseDir, targetPath)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(baseDir)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = root.Close()
	}()
	if err := rejectUnsafeRootPath(root, relPath, targetPath, "read", false); err != nil {
		return nil, err
	}
	if err := ensureExistingPathWithinBase(baseDir, targetPath); err != nil {
		return nil, err
	}
	file, err := openRootFileNoFollow(root, relPath, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	if err := validateOpenedRootFile(root, relPath, targetPath, "read", file); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func safeWriteFileWithinBase(baseDir, targetPath string, content []byte, perm os.FileMode) error {
	return safeWriteStreamWithinBase(baseDir, targetPath, bytes.NewReader(content), perm)
}

func safeCopyFileWithinBases(sourceBase, sourcePath, targetBase, targetPath string, perm os.FileMode) error {
	source, err := safeOpenFileWithinBase(sourceBase, sourcePath)
	if err != nil {
		return err
	}
	defer func() {
		_ = source.Close()
	}()
	return safeWriteStreamWithinBase(targetBase, targetPath, source, perm)
}

func safeWriteStreamWithinBase(baseDir, targetPath string, content io.Reader, perm os.FileMode) error {
	relPath, err := relativePathWithinBase(baseDir, targetPath)
	if err != nil {
		return err
	}
	parentDir := filepath.Dir(targetPath)
	if err := ensurePathWithinBase(baseDir, parentDir); err != nil {
		return err
	}
	if err := os.MkdirAll(baseDir, 0750); err != nil {
		return err
	}
	root, err := os.OpenRoot(baseDir)
	if err != nil {
		return err
	}
	defer func() {
		_ = root.Close()
	}()
	parentRel := filepath.Dir(relPath)
	if err := ensureSafeRootDirPath(root, parentRel, targetPath, "write", true); err != nil {
		return err
	}
	if err := ensureExistingPathWithinBase(baseDir, parentDir); err != nil {
		return err
	}
	if err := rejectUnsafeRootPath(root, relPath, targetPath, "write", true); err != nil {
		return err
	}
	return replaceRootFile(root, relPath, content, perm)
}

// replaceRootFile writes content to a temporary file beside relPath and
// renames it over relPath. A reader that has the old file open, such as a
// shell that runs it, reads the old file to its end; on NFS, a reader on
// another host may get a read error instead. A write that fails leaves the
// old file whole. A symbolic link that appears at relPath meanwhile is
// replaced, not followed.
//
// The file is not synced to disk, as a sync per file makes a pull of many
// files slow. A pulled file that a power loss leaves empty shows as
// modified, and a discard restores it from the clone.
func replaceRootFile(root *os.Root, relPath string, content io.Reader, perm os.FileMode) error {
	// Each reader of the DAG directory skips a hidden name or one that ends
	// in .tmp.<digits>, as the skill reader requires, so none takes the
	// temporary file for one of its own. The name does not grow with the
	// target's, which may be close to the limit of a file name, and O_EXCL
	// keeps two writes in one folder apart.
	tempName := fmt.Sprintf(".dagu-sync.tmp.%d", rand.Uint64()) //nolint:gosec // the name of a temporary file, not a secret
	tempPath := filepath.Join(filepath.Dir(relPath), tempName)
	file, err := openRootFileNoFollow(root, tempPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, content)
	if err == nil {
		// The umask narrows the mode given at creation.
		err = file.Chmod(perm)
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = fileutil.RenameInRoot(root, tempPath, relPath)
	}
	if err != nil {
		_ = fileutil.RemoveInRoot(root, tempPath)
	}
	return err
}

func safeRemoveFileWithinBase(baseDir, targetPath string) error {
	relPath, err := relativePathWithinBase(baseDir, targetPath)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(baseDir)
	if err != nil {
		return err
	}
	defer func() {
		_ = root.Close()
	}()
	if err := rejectUnsafeRootPath(root, relPath, targetPath, "remove", true); err != nil {
		return err
	}
	if err := root.Remove(relPath); err != nil {
		return err
	}
	removeEmptyRootParents(root, relPath)
	return nil
}

// removeEmptyRootParents prunes directories left empty by a removal, as Git
// does not track empty directories. The root itself is always kept.
func removeEmptyRootParents(root *os.Root, relPath string) {
	for dir := filepath.Dir(filepath.Clean(relPath)); dir != "."; dir = filepath.Dir(dir) {
		info, err := root.Lstat(dir)
		if err != nil || !info.IsDir() {
			return
		}
		// Removing a non-empty directory fails, which ends the walk.
		if err := root.Remove(dir); err != nil {
			return
		}
	}
}

func safeRenameFileWithinBase(baseDir, oldPath, newPath string) error {
	oldRel, err := relativePathWithinBase(baseDir, oldPath)
	if err != nil {
		return err
	}
	newRel, err := relativePathWithinBase(baseDir, newPath)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(baseDir)
	if err != nil {
		return err
	}
	defer func() {
		_ = root.Close()
	}()
	if err := rejectUnsafeRootPath(root, oldRel, oldPath, "rename", false); err != nil {
		return err
	}
	if err := ensureSafeRootDirPath(root, filepath.Dir(newRel), newPath, "rename", true); err != nil {
		return err
	}
	if _, err := root.Lstat(newRel); err == nil {
		return fmt.Errorf("destination file already exists: %s", newPath)
	} else if !os.IsNotExist(err) {
		return err
	}
	return root.Rename(oldRel, newRel)
}

func rejectUnsafeRootPath(root *os.Root, relPath, targetPath, operation string, allowNotExist bool) error {
	cleanPath := filepath.Clean(relPath)
	parentRel := filepath.Dir(cleanPath)
	if err := ensureSafeRootDirPath(root, parentRel, targetPath, operation, false); err != nil {
		return err
	}
	info, err := root.Lstat(cleanPath)
	if err != nil {
		if allowNotExist && os.IsNotExist(err) {
			return nil
		}
		return err
	}
	return rejectUnsafeFileInfo(info, targetPath, operation)
}

func ensureSafeRootDirPath(root *os.Root, relDir, targetPath, operation string, create bool) error {
	cleanDir := filepath.Clean(relDir)
	if cleanDir == "." {
		return nil
	}
	current := ""
	for segment := range strings.SplitSeq(cleanDir, string(filepath.Separator)) {
		if segment == "" || segment == "." {
			continue
		}
		if segment == ".." {
			return fmt.Errorf("refusing to %s path outside root: %s", operation, targetPath)
		}
		if current == "" {
			current = segment
		} else {
			current = filepath.Join(current, segment)
		}
		info, err := root.Lstat(current)
		if create && os.IsNotExist(err) {
			if err := root.Mkdir(current, 0750); err != nil && !os.IsExist(err) {
				return err
			}
			info, err = root.Lstat(current)
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to %s through symlink: %s", operation, targetPath)
		}
		if !info.IsDir() {
			return fmt.Errorf("refusing to %s through non-directory path segment: %s: %w", operation, targetPath, syscall.ENOTDIR)
		}
	}
	return nil
}

func validateOpenedRootFile(root *os.Root, relPath, targetPath, operation string, file *os.File) error {
	fileInfo, err := file.Stat()
	if err != nil {
		return err
	}
	if err := rejectUnsafeFileInfo(fileInfo, targetPath, operation); err != nil {
		return err
	}
	cleanPath := filepath.Clean(relPath)
	parentRel := filepath.Dir(cleanPath)
	if err := ensureSafeRootDirPath(root, parentRel, targetPath, operation, false); err != nil {
		return err
	}
	pathInfo, err := root.Lstat(cleanPath)
	if err != nil {
		return err
	}
	if err := rejectUnsafeFileInfo(pathInfo, targetPath, operation); err != nil {
		return err
	}
	if !os.SameFile(pathInfo, fileInfo) {
		return fmt.Errorf("refusing to %s path changed while opening: %s", operation, targetPath)
	}
	return nil
}

func rejectUnsafeFileInfo(info os.FileInfo, targetPath, operation string) error {
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to %s through symlink: %s", operation, targetPath)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing to %s non-regular file: %s", operation, targetPath)
	}
	return nil
}

func (s *serviceImpl) writeDAGFile(dagID, filePath string, content []byte) error {
	if _, err := normalizeDAGID(dagID); err != nil {
		return err
	}
	return safeWriteFileWithinBase(s.localBaseDir(dagID), filePath, content, 0600)
}

func (s *serviceImpl) readDAGFile(dagID, filePath string) ([]byte, error) {
	if _, err := normalizeDAGID(dagID); err != nil {
		return nil, err
	}
	return safeReadFileWithinBase(s.localBaseDir(dagID), filePath)
}

func (s *serviceImpl) writeItemFile(itemID string, kind SyncItemKind, filePath string, content []byte, executable bool) error {
	if _, err := normalizeItemID(itemID, kind); err != nil {
		return err
	}
	perm := os.FileMode(0600)
	if isFileKind(kind) && executable {
		perm = 0700
	}
	return safeWriteFileWithinBase(s.itemBaseDir(kind), filePath, content, perm)
}

func (s *serviceImpl) readItemFile(itemID string, kind SyncItemKind, filePath string) ([]byte, error) {
	if _, err := normalizeItemID(itemID, kind); err != nil {
		return nil, err
	}
	return safeReadFileWithinBase(s.itemBaseDir(kind), filePath)
}

func (s *serviceImpl) readItemFileInfo(itemID string, kind SyncItemKind, filePath string) ([]byte, os.FileInfo, error) {
	if _, err := normalizeItemID(itemID, kind); err != nil {
		return nil, nil, err
	}
	return safeReadFileInfoWithinBase(s.itemBaseDir(kind), filePath)
}

func (s *serviceImpl) inspectItemFile(
	itemID string,
	kind SyncItemKind,
	filePath string,
	detectBinary bool,
) (os.FileInfo, bool, error) {
	if _, err := normalizeItemID(itemID, kind); err != nil {
		return nil, false, err
	}
	return safeInspectFileWithinBase(s.itemBaseDir(kind), filePath, detectBinary)
}

func (s *serviceImpl) hashItemFile(itemID string, kind SyncItemKind, filePath string) (string, error) {
	if _, err := normalizeItemID(itemID, kind); err != nil {
		return "", err
	}
	return safeHashFileWithinBase(s.itemBaseDir(kind), filePath)
}

func (s *serviceImpl) hashItemFileInfo(itemID string, kind SyncItemKind, filePath string) (string, os.FileInfo, error) {
	if _, err := normalizeItemID(itemID, kind); err != nil {
		return "", nil, err
	}
	return safeHashFileInfoWithinBase(s.itemBaseDir(kind), filePath)
}

func (s *serviceImpl) copyRepoItemFile(itemID string, kind SyncItemKind, repoPath, filePath string, executable bool) error {
	if _, err := normalizeItemID(itemID, kind); err != nil {
		return err
	}
	perm := os.FileMode(0600)
	if isFileKind(kind) && executable {
		perm = 0700
	}
	return safeCopyFileWithinBases(s.gitClient.repoPath, repoPath, s.itemBaseDir(kind), filePath, perm)
}

func (s *serviceImpl) removeItemFile(itemID string, itemState *SyncItemState) error {
	filePath, err := s.safeItemFilePath(itemID, itemState.Kind, itemState.FileExtension)
	if err != nil {
		return err
	}
	return safeRemoveFileWithinBase(s.itemBaseDir(itemState.Kind), filePath)
}

func (s *serviceImpl) renameItemFile(oldID, newID string, kind SyncItemKind, oldPath, newPath string) error {
	if _, err := normalizeItemID(oldID, kind); err != nil {
		return err
	}
	if _, err := normalizeItemID(newID, kind); err != nil {
		return err
	}
	return safeRenameFileWithinBase(s.itemBaseDir(kind), oldPath, newPath)
}

func (s *serviceImpl) safeItemFilePath(itemID string, kind SyncItemKind, extension string) (string, error) {
	normalized, err := normalizeItemID(itemID, kind)
	if err != nil {
		return "", err
	}
	baseDir := s.itemBaseDir(kind)
	localID := normalized
	switch kind {
	case SyncItemKindWikiPage, SyncItemKindWikiPageAsset:
		localID = strings.TrimPrefix(normalized, wikiRepoDirForID(normalized)+"/")
	case SyncItemKindCalendar:
		localID = strings.TrimPrefix(normalized, calendarsDir+"/")
	case SyncItemKindA2APublishing:
		localID = strings.TrimPrefix(normalized, a2aDir+"/")
	case SyncItemKindFile, SyncItemKindSkill:
		extension = ""
	case SyncItemKindDAG, SyncItemKindBaseConfig:
	default:
		return "", &ValidationError{Field: itemID, Message: "unsupported sync item kind"}
	}
	return safeJoinWithinBase(baseDir, filepath.FromSlash(localID+normalizeItemExtension(kind, extension)))
}

// safeItemRepoPath returns the repository path of a sync item. It refuses
// the inventory file, which Dagu never writes.
func (s *serviceImpl) safeItemRepoPath(itemID string, kind SyncItemKind, extension string) (string, error) {
	repoPath, err := s.itemRepoPath(itemID, kind, extension)
	if err != nil {
		return "", err
	}
	if s.isInventoryFile(repoPath) {
		return "", &InvalidDAGIDError{DAGID: itemID, Reason: "is the git sync inventory file, which Dagu never writes"}
	}
	if s.excludedErr != nil {
		return "", s.excludedErr
	}
	if s.isRepoPathExcluded(repoPath) {
		return "", &InvalidDAGIDError{DAGID: itemID, Reason: "lies in a path this git sync leaves out"}
	}
	return repoPath, nil
}

func (s *serviceImpl) itemRepoPath(itemID string, kind SyncItemKind, extension string) (string, error) {
	normalized, err := normalizeItemID(itemID, kind)
	if err != nil {
		return "", err
	}
	repoPath := normalized + normalizeItemExtension(kind, extension)
	if s.cfg != nil && s.cfg.Path != "" {
		repoPath = path.Join(filepath.ToSlash(s.cfg.Path), repoPath)
	}
	safePath, err := safeJoinWithinBase(s.gitClient.repoPath, filepath.FromSlash(repoPath))
	if err != nil {
		return "", err
	}
	relPath, err := filepath.Rel(s.gitClient.repoPath, safePath)
	if err != nil {
		return "", &InvalidDAGIDError{DAGID: itemID, Reason: "cannot resolve repository path"}
	}
	return filepath.ToSlash(relPath), nil
}

func normalizeItemExtension(kind SyncItemKind, extension string) string {
	switch kind {
	case SyncItemKindFile, SyncItemKindSkill, SyncItemKindWikiPageAsset:
		return ""
	case SyncItemKindWikiPage:
		if strings.EqualFold(extension, wikiPageExtension) {
			return extension
		}
		return wikiPageExtension
	case SyncItemKindDAG:
		return normalizeDAGFileExtension(extension)
	case SyncItemKindCalendar:
		return calendarFileExtension
	case SyncItemKindA2APublishing:
		return a2aFileExtension
	case SyncItemKindBaseConfig:
		return baseConfigFileExtension
	default:
		return ""
	}
}

func normalizeItemID(itemID string, kind SyncItemKind) (string, error) {
	if kind == SyncItemKindBaseConfig {
		if itemID != baseConfigID {
			return "", &InvalidDAGIDError{DAGID: itemID, Reason: "a base config is always " + baseConfigID}
		}
		return itemID, nil
	}
	if !isFileKind(kind) {
		return normalizeDAGID(itemID)
	}
	if itemID == "" {
		return "", &InvalidDAGIDError{DAGID: itemID, Reason: "cannot be empty"}
	}
	normalized := normalizeDAGIDSeparators(itemID)
	if path.IsAbs(normalized) || looksLikeWindowsAbsolutePath(normalized) {
		return "", &InvalidDAGIDError{DAGID: itemID, Reason: "absolute paths are not allowed"}
	}
	clean := path.Clean(normalized)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", &InvalidDAGIDError{DAGID: itemID, Reason: "path traversal is not allowed"}
	}
	return clean, nil
}

func isExecutable(mode os.FileMode) bool {
	return mode.Perm()&0100 != 0
}

func executableMode(mode os.FileMode, fallback bool) bool {
	// Windows does not expose Git's executable bit through file modes.
	if runtime.GOOS == "windows" {
		return fallback
	}

	return isExecutable(mode)
}

func (s *serviceImpl) safeDAGIDToFilePath(dagID, fileExtension string) (string, error) {
	normalized, err := normalizeDAGID(dagID)
	if err != nil {
		return "", err
	}
	baseDir := s.dagsDir
	localID := normalized
	if isWikiPageFile(normalized) || isWikiPageAssetFile(normalized) {
		baseDir = s.localWikiDir()
		localID = strings.TrimPrefix(normalized, wikiRepoDirForID(normalized)+"/")
	}
	return safeJoinWithinBase(baseDir, filepath.FromSlash(localID+normalizeLocalFileExtension(normalized, fileExtension)))
}

func (s *serviceImpl) localWikiDir() string {
	if s.wikiDir != "" {
		return s.wikiDir
	}
	return filepath.Join(s.dagsDir, wikiDir)
}

func (s *serviceImpl) itemBaseDir(kind SyncItemKind) string {
	switch kind {
	case SyncItemKindWikiPage, SyncItemKindWikiPageAsset:
		return s.localWikiDir()
	case SyncItemKindCalendar:
		return s.calendarsDir
	case SyncItemKindA2APublishing:
		return s.a2aDir
	case SyncItemKindDAG, SyncItemKindFile, SyncItemKindSkill, SyncItemKindBaseConfig:
	}
	return s.dagsDir
}

func (s *serviceImpl) localBaseDir(itemID string) string {
	if isWikiPageFile(itemID) || isWikiPageAssetFile(itemID) {
		return s.localWikiDir()
	}
	return s.dagsDir
}

func normalizeLocalFileExtension(itemID, extension string) string {
	// Asset IDs already carry their extension; nothing is appended.
	if isWikiPageAssetFile(itemID) {
		return ""
	}
	if isWikiPageFile(itemID) {
		if strings.EqualFold(extension, wikiPageExtension) {
			return extension
		}
		return wikiPageExtension
	}
	return normalizeDAGFileExtension(extension)
}

func (s *serviceImpl) safeRepoPathToFilePath(repoPath string) (string, error) {
	return safeJoinWithinBase(s.gitClient.repoPath, filepath.FromSlash(repoPath))
}

func (s *serviceImpl) safeDAGIDToRepoPath(dagID, fileExtension string) (string, error) {
	normalized, err := normalizeDAGID(dagID)
	if err != nil {
		return "", err
	}

	extension := normalizeDAGFileExtension(fileExtension)
	if isWikiPageAssetFile(normalized) {
		extension = ""
	} else if isWikiPageFile(normalized) {
		extension = wikiPageExtension
	}
	repoPath := normalized + extension
	if s.cfg != nil && s.cfg.Path != "" {
		repoPath = path.Join(filepath.ToSlash(s.cfg.Path), repoPath)
	}

	safePath, err := safeJoinWithinBase(s.gitClient.repoPath, filepath.FromSlash(repoPath))
	if err != nil {
		return "", err
	}
	relPath, err := filepath.Rel(s.gitClient.repoPath, safePath)
	if err != nil {
		return "", &InvalidDAGIDError{
			DAGID:  dagID,
			Reason: "cannot resolve repository path",
		}
	}
	return filepath.ToSlash(relPath), nil
}

func (s *serviceImpl) syncItemFileExtension(dagID string, dagState *SyncItemState) string {
	kind := SyncItemKindForID(dagID)
	if dagState != nil && dagState.Kind != "" {
		kind = dagState.Kind
	}

	if isFileKind(kind) {
		if dagState != nil {
			dagState.FileExtension = ""
		}
		return ""
	}
	if kind == SyncItemKindWikiPageAsset {
		if dagState != nil {
			dagState.Kind = SyncItemKindWikiPageAsset
			dagState.FileExtension = ""
		}
		return ""
	}
	if kind == SyncItemKindCalendar {
		if dagState != nil {
			dagState.Kind = SyncItemKindCalendar
			dagState.FileExtension = calendarFileExtension
		}
		return calendarFileExtension
	}
	if kind == SyncItemKindA2APublishing {
		if dagState != nil {
			dagState.Kind = SyncItemKindA2APublishing
			dagState.FileExtension = a2aFileExtension
		}
		return a2aFileExtension
	}
	if kind == SyncItemKindBaseConfig {
		if dagState != nil {
			dagState.Kind = SyncItemKindBaseConfig
			dagState.FileExtension = baseConfigFileExtension
		}
		return baseConfigFileExtension
	}
	if kind == SyncItemKindWikiPage {
		if dagState != nil {
			dagState.Kind = SyncItemKindWikiPage
			if strings.EqualFold(dagState.FileExtension, wikiPageExtension) {
				return dagState.FileExtension
			}
			dagState.FileExtension = wikiPageExtension
		}
		return wikiPageExtension
	}
	if dagState != nil {
		dagState.Kind = SyncItemKindDAG
		switch {
		case strings.EqualFold(dagState.FileExtension, dagYMLExtension):
			dagState.FileExtension = dagYMLExtension
			return dagYMLExtension
		case strings.EqualFold(dagState.FileExtension, dagYAMLExtension):
			dagState.FileExtension = dagYAMLExtension
			return dagYAMLExtension
		}
	}

	for _, fileExtension := range []string{dagYAMLExtension, dagYMLExtension} {
		filePath, err := s.safeDAGIDToFilePath(dagID, fileExtension)
		if err == nil {
			if _, err := os.Stat(filePath); err == nil {
				if dagState != nil {
					dagState.FileExtension = fileExtension
				}
				return fileExtension
			}
		}
	}

	if s.gitClient != nil {
		for _, fileExtension := range []string{dagYAMLExtension, dagYMLExtension} {
			repoPath, err := s.safeDAGIDToRepoPath(dagID, fileExtension)
			if err != nil {
				continue
			}
			filePath, err := s.safeRepoPathToFilePath(repoPath)
			if err == nil {
				if _, err := os.Stat(filePath); err == nil {
					if dagState != nil {
						dagState.FileExtension = fileExtension
					}
					return fileExtension
				}
			}
		}
	}

	if dagState != nil {
		dagState.FileExtension = dagYAMLExtension
	}
	return dagYAMLExtension
}

func (s *serviceImpl) ensureSyncItemFileExtensions(state *State) bool {
	changed := false
	for dagID, dagState := range state.Items {
		if dagState == nil {
			continue
		}
		previousExtension := dagState.FileExtension
		previousKind := dagState.Kind
		s.syncItemFileExtension(dagID, dagState)
		if dagState.FileExtension != previousExtension || dagState.Kind != previousKind {
			changed = true
		}
	}
	return changed
}

// untrackedDAGExtension returns the other DAG extension than the remote
// item's when a local file exists under it and none under the remote's,
// and "" otherwise.
func (s *serviceImpl) untrackedDAGExtension(item repoSyncItem) string {
	other := dagYAMLExtension
	if item.extension == dagYAMLExtension {
		other = dagYMLExtension
	}
	remotePath, err := s.safeItemFilePath(item.id, item.kind, item.extension)
	if err != nil {
		return ""
	}
	otherPath, err := s.safeItemFilePath(item.id, item.kind, other)
	if err != nil {
		return ""
	}
	if _, err := os.Lstat(remotePath); !os.IsNotExist(err) {
		return ""
	}
	if info, err := os.Lstat(otherPath); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return other
}

func (s *serviceImpl) migrateLocalDAGExtension(dagID, oldExtension, newExtension string) error {
	oldPath, err := s.safeDAGIDToFilePath(dagID, oldExtension)
	if err != nil {
		return err
	}
	newPath, err := s.safeDAGIDToFilePath(dagID, newExtension)
	if err != nil {
		return err
	}

	content, err := s.readDAGFile(dagID, oldPath)
	if err != nil {
		if isGone(err) {
			return nil
		}
		return fmt.Errorf("failed to read DAG %q before changing its file extension: %w", dagID, err)
	}

	if _, err := os.Stat(newPath); err == nil {
		return &ValidationError{
			Field:   dagID,
			Message: "DAG exists with both .yaml and .yml extensions",
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("failed to inspect DAG %q before changing its file extension: %w", dagID, err)
	}

	if err := s.writeDAGFile(dagID, newPath, content); err != nil {
		return fmt.Errorf("failed to write DAG %q with its remote file extension: %w", dagID, err)
	}
	if err := os.Remove(oldPath); err != nil {
		if rollbackErr := os.Remove(newPath); rollbackErr != nil {
			return fmt.Errorf("failed to remove old DAG file: %w (destination rollback failed: %v)", err, rollbackErr)
		}
		return fmt.Errorf("failed to remove old DAG file: %w", err)
	}

	return nil
}

// validateEnabled checks if git sync is enabled and configured.
func (s *serviceImpl) validateEnabled() error {
	if !s.cfg.Enabled {
		return ErrNotEnabled
	}
	if !s.cfg.IsValid() {
		return ErrNotConfigured
	}
	return nil
}

// validatePushEnabled checks if push operations are allowed.
func (s *serviceImpl) validatePushEnabled() error {
	if err := s.validateEnabled(); err != nil {
		return err
	}
	if !s.cfg.PushEnabled {
		return ErrPushDisabled
	}
	return nil
}

// validatePublishable checks if an item can be published.
func (s *serviceImpl) validatePublishable(itemState *SyncItemState, itemID string, force bool) error {
	if itemState.Status == StatusMissing {
		return &ValidationError{
			Field:   itemID,
			Message: "sync item is missing from disk and cannot be published",
		}
	}
	if itemState.Status == StatusConflict && !force {
		return &ConflictError{
			DAGID:         itemID,
			RemoteCommit:  itemState.RemoteCommit,
			RemoteAuthor:  itemState.RemoteAuthor,
			RemoteMessage: itemState.RemoteMessage,
		}
	}
	if itemState.Status == StatusSynced {
		return ErrNoChanges
	}
	return nil
}

// ensureRepoReady ensures the repository is cloned and opened.
func (s *serviceImpl) ensureRepoReady(ctx context.Context) error {
	if !s.gitClient.IsCloned() {
		return s.gitClient.Clone(ctx)
	}
	return s.gitClient.Open()
}

// openClone opens the clone at the commit that state was last synced at,
// for an operation that takes the clone for the branch as this server knows
// it. A pull that failed after it fetched, and a process killed during a
// publish, leave the clone at another commit or with other files: a change
// made from there would replace remote changes that no pull has shown. The
// error is ErrPullPending when no pull of the branch has finished. The
// caller holds mu and the excluded paths.
func (s *serviceImpl) openClone(state *State) error {
	err := s.gitClient.openAt(state.LastSyncCommit)
	if errors.Is(err, ErrRepoNotCloned) {
		return &pullPendingError{msg: "no pull of the branch has finished; pull, then retry"}
	}
	if err != nil {
		return err
	}
	return s.loadRepoWikiDir()
}

func (s *serviceImpl) selectRepoWikiDir() (string, error) {
	root := s.gitClient.repoPath
	if s.cfg != nil && s.cfg.Path != "" {
		root = filepath.Join(root, s.cfg.Path)
	}
	// A directory that another sync owns is not this sync's wiki.
	wikiExists := pathExists(filepath.Join(root, wikiDir)) && !s.isExcluded(wikiDir)
	docsExists := pathExists(filepath.Join(root, legacyDocsDir)) && !s.isExcluded(legacyDocsDir)
	if wikiExists && docsExists {
		return "", fmt.Errorf("git sync repository contains both %q and legacy %q Wiki directories", wikiDir, legacyDocsDir)
	}
	if docsExists {
		return legacyDocsDir, nil
	}
	return wikiDir, nil
}

func pathExists(filePath string) bool {
	_, err := os.Stat(filePath)
	return err == nil
}

// fileGone reports whether the file at filePath does not exist.
func fileGone(filePath string) bool {
	_, err := os.Stat(filePath)
	return isGone(err)
}

// isGone reports whether err, from looking up or reading a file, says that
// the file does not exist: nothing has its name, or a folder on its path is
// a file. After any other error, as in a folder without permission, the
// file may still be there.
func isGone(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// newSyncedItemState creates a new SyncItemState in synced status.
func (s *serviceImpl) newSyncedItemState(
	kind SyncItemKind,
	fileExtension, commitHash, contentHash string,
	executable bool,
) *SyncItemState {
	now := time.Now()
	return &SyncItemState{
		Status:               StatusSynced,
		Kind:                 kind,
		FileExtension:        normalizeItemExtension(kind, fileExtension),
		BaseCommit:           commitHash,
		LastSyncedHash:       contentHash,
		LastSyncedAt:         &now,
		LocalHash:            contentHash,
		LastSyncedExecutable: executable,
		LocalExecutable:      executable,
	}
}

// updateSuccessStateWithCommit updates and saves the state after a successful sync.
func (s *serviceImpl) updateSuccessStateWithCommit(state *State, commitHash string) {
	if state.Path == "" {
		// A state saved before the path was recorded has its items synced
		// at the configured path, which a later change of path must see.
		state.Path = cleanRepoPath(s.cfg.Path)
	}
	state.LastSyncAt = new(time.Now())
	state.LastSyncCommit = commitHash
	state.LastSyncStatus = "success"
	state.LastError = nil
	s.syncErr = nil
	state.Repository = s.cfg.Repository
	state.Branch = s.cfg.Branch
	_ = s.stateManager.Save(state) // Best effort - state will be recovered on next load
}

// buildPullMessage constructs the result message for a pull operation.
func (s *serviceImpl) buildPullMessage(alreadyUpToDate bool, synced, deleted, conflicts []string) string {
	if len(conflicts) > 0 {
		return fmt.Sprintf("Pulled with %d conflict(s)", len(conflicts))
	}
	if alreadyUpToDate && len(deleted) == 0 {
		return "Already up to date"
	}
	return fmt.Sprintf("Synced %d and deleted %d sync item(s)", len(synced), len(deleted))
}

// computeStatusCounts computes the counts for each item status. A deletion
// in conflict counts as a conflict, which it needs the decision of.
func computeStatusCounts(items map[string]*SyncItemState) StatusCounts {
	var counts StatusCounts
	for _, itemState := range items {
		status := itemState.Status
		if itemState.inConflict() {
			status = StatusConflict
		}
		switch status {
		case StatusSynced:
			counts.Synced++
		case StatusModified:
			counts.Modified++
		case StatusUntracked:
			counts.Untracked++
		case StatusConflict:
			counts.Conflict++
		case StatusMissing:
			counts.Missing++
		}
	}
	return counts
}
