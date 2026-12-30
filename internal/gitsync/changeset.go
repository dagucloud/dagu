// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/dagucloud/dagu/v3/internal/wiki"
)

// RevisionDeleted is the revision of an item whose file is missing from
// disk.
const RevisionDeleted = "deleted"

// executableRevisionSuffix ends the revision of a supporting or skill file
// whose execute bit is set, so a change of the bit alone changes it.
const executableRevisionSuffix = "+x"

// PreviewContentLimit bounds each side of an item whose content a preview
// returns. A larger item has its sizes only, so a preview keeps no more of
// any file.
const PreviewContentLimit = 256 << 10

// ItemOperation is what a change set or a discard does to an item.
type ItemOperation string

const (
	// ItemOperationWrite writes the local file to the branch.
	ItemOperationWrite ItemOperation = "write"
	// ItemOperationDelete removes the item from the branch.
	ItemOperationDelete ItemOperation = "delete"
	// ItemOperationUnchanged leaves an item that matches the branch as it is.
	ItemOperationUnchanged ItemOperation = "unchanged"
	// ItemOperationRestore restores the local file from the branch.
	ItemOperationRestore ItemOperation = "restore"
)

// ItemSelector names one item, or every item under a folder.
type ItemSelector struct {
	// Kind is SyncItemKindDAG, SyncItemKindWikiPage,
	// SyncItemKindWikiPageAsset, or SyncItemKindSkill when Path is relative
	// to the local folder of that kind, SyncItemKindFile when Path is a file
	// of the DAG directory, and empty when Path is an item ID. A DAG selector
	// gives DAG items alone.
	Kind SyncItemKind
	// Path is a DAG name, a Wiki page ID, the page ID whose attachments
	// an asset selector names, a path below the skills folder, the path of
	// a file with its extension, or an item ID.
	Path string
	// Tree selects every item under Path instead of Path itself.
	Tree bool
}

// ItemView is an item as its file on disk is now.
type ItemView struct {
	ID   string
	Kind SyncItemKind
	// Status is StatusConflict for a deletion in conflict, which publishes
	// only with Resolves, as a conflict does.
	Status SyncStatus
	// Revision identifies the item's content and, for a file that keeps its
	// execute bit, that bit. It is RevisionDeleted for a missing item.
	Revision string
}

// ItemRevision pins an item to the revision a caller read.
type ItemRevision struct {
	ID       string
	Revision string
	// Resolves is the remote commit of the conflict the caller settled.
	Resolves string
}

// ChangeSet is the items to publish in one commit, and its message.
type ChangeSet struct {
	Items   []ItemRevision
	Message string
}

// PlannedItem is what a change set or a discard does to one item.
type PlannedItem struct {
	ItemView
	Operation ItemOperation
	// NeverSynced reports that the item was never in sync with the remote,
	// so that its local text may be one that no one has published.
	NeverSynced bool
	// The fields below are set by previews of an item the operation
	// changes. BeforeSize and AfterSize are the sizes of its content before
	// and after the operation. Binary reports content that is not text.
	// Before and After are the content, a missing side nil, when both sides
	// are text of at most PreviewContentLimit bytes.
	Binary     bool
	BeforeSize int64
	AfterSize  int64
	Before     []byte
	After      []byte
}

// ChangePlan is what PublishChanges would do with a change set.
type ChangePlan struct {
	Branch     string
	Repository string
	Items      []PlannedItem
	// RemoteCommit is the commit the remote branch points at. Behind
	// reports that the clone lacks it, and RemoteChanged names the planned
	// items whose files the remote changed since.
	RemoteCommit  string
	Behind        bool
	RemoteChanged []string
	// RemoteError is why the remote could not be read. The other remote
	// fields are then empty.
	RemoteError string
}

// ChangeResult is the outcome of PublishChanges.
type ChangeResult struct {
	Branch     string
	Repository string
	Items      []PlannedItem
	// Committed reports a commit, which Commit names. A change set whose
	// items all match the branch makes none.
	Committed bool
	Commit    string
}

// PullPreview is what a pull would bring.
type PullPreview struct {
	Branch       string
	Repository   string
	HeadCommit   string
	RemoteCommit string
	// Items are the items the remote changed since the last pull, and
	// those whose files the pull writes because they are missing here
	// without a pending deletion.
	Items []IncomingItem
	// InventoriesChange reports that the pull would change the node
	// inventories to match the inventory file of the branch.
	InventoriesChange bool
	// FirstPull reports that no pull has completed yet. The first pull
	// takes every file of the branch, which the preview does not list, and
	// the commit fields are empty.
	FirstPull bool
}

// IncomingItem is an item that a pull would change.
type IncomingItem struct {
	ID string
	// Conflict reports local edits that the pull would keep as a conflict.
	Conflict bool
}

// StaleRevisionError reports items whose files changed since the caller
// read their revisions. Items holds them as they are now.
type StaleRevisionError struct {
	Items []ItemView
}

func (e *StaleRevisionError) Error() string {
	ids := make([]string, len(e.Items))
	for i, item := range e.Items {
		ids[i] = item.ID
	}
	return fmt.Sprintf("these sync items changed since their revisions were read: %s", strings.Join(ids, ", "))
}

// RemoteAheadError reports a push the remote refused because its branch
// has commits that the clone lacks.
type RemoteAheadError struct {
	RemoteCommit string
	Cause        error
}

func (e *RemoteAheadError) Error() string {
	return fmt.Sprintf("the remote branch moved to %s, which the clone lacks; pull, then publish again", shortCommit(e.RemoteCommit))
}

func (e *RemoteAheadError) Unwrap() error { return e.Cause }

// PushRejectedError reports a push that a reachable remote refused for a
// reason other than new commits, such as branch protection.
type PushRejectedError struct {
	Cause error
}

func (e *PushRejectedError) Error() string {
	return fmt.Sprintf("the remote refused the push: %v", e.Cause)
}

func (e *PushRejectedError) Unwrap() error { return e.Cause }

func shortCommit(hash string) string {
	if len(hash) > 12 {
		return hash[:12]
	}
	return hash
}

// itemRead is how much of an item's file readLocalItem keeps.
type itemRead int

const (
	// readRevision hashes the file without keeping its content.
	readRevision itemRead = iota
	// readContent keeps the file's content too.
	readContent
	// readPreview keeps the content of a file that a preview can show:
	// one of at most PreviewContentLimit bytes of a kind that is not
	// binary.
	readPreview
	// readCachedRevision is readRevision that takes the hash git sync
	// recorded for the file while its size and modification time are the
	// ones recorded with it, as a status scan does.
	readCachedRevision
	// readText keeps the content of a text file of any size, and reads a
	// binary one, which it marks, as readCachedRevision does.
	readText
)

// localItem is an item as its file on disk is now.
type localItem struct {
	id string
	// recorded is a copy of the item's sync state, or nil for a file that
	// git sync has not seen.
	recorded  *SyncItemState
	kind      SyncItemKind
	extension string
	filePath  string
	status    SyncStatus
	// hash, info, and checkedAt are the file as read, empty for a missing
	// item, and content is the file as read with readContent, readPreview,
	// or readText. checkedAt precedes the read.
	hash       string
	content    []byte
	info       os.FileInfo
	checkedAt  time.Time
	executable bool
	revision   string
	// binary is set when readText found the file binary.
	binary bool
}

func (item *localItem) view() ItemView {
	status := item.status
	if status == StatusMissing && item.recorded.inConflict() {
		status = StatusConflict
	}
	return ItemView{ID: item.id, Kind: item.kind, Status: status, Revision: item.revision}
}

// size returns the size of the item's file as read, 0 for a missing item.
func (item *localItem) size() int64 {
	if item.info == nil {
		return 0
	}
	if item.content != nil {
		return int64(len(item.content))
	}
	return item.info.Size()
}

// conflictCommit returns the remote commit of the item's conflict, which a
// local deletion of the item keeps, or "".
func (item *localItem) conflictCommit() string {
	r := item.recorded
	if r == nil {
		return ""
	}
	if r.inConflict() {
		return r.RemoteCommit
	}
	return ""
}

// fileRevision returns the revision of content whose hash is hash, with the
// execute bit executable.
func fileRevision(hash string, executable bool) string {
	revision := hash
	if executable {
		revision += executableRevisionSuffix
	}
	return revision
}

// readLocalItem reads the item id from disk, as much as read says, without
// changing state. It returns nil for an ID that names no item: no file, and
// no record of one. For a new file that git sync does not list, as check
// decides, it returns nil to a read and the refusal to a publish. The caller
// holds mu.
func (s *serviceImpl) readLocalItem(ctx context.Context, state *State, id string, read itemRead, check *newFileCheck) (*localItem, error) {
	item := &localItem{id: id}
	if recorded := state.Items[id]; recorded != nil {
		copied := *recorded
		item.recorded = &copied
		item.extension = s.syncItemFileExtension(id, &copied)
		item.kind = itemKind(state, id)
	} else {
		kind, extension, ok, err := s.untrackedItemFile(ctx, id, check)
		if err != nil || !ok {
			return nil, err
		}
		item.kind, item.extension = kind, extension
	}
	if item.recorded == nil || item.recorded.Status == StatusUntracked {
		reason, err := check.unlisted(ctx, id, item.kind, item.extension)
		if err != nil {
			return nil, err
		}
		if reason != "" && check.publish {
			return nil, check.refuse(id, item.kind, item.extension, reason)
		}
		if reason != "" {
			return nil, nil
		}
	}
	filePath, err := s.safeItemFilePath(id, item.kind, item.extension)
	if err != nil {
		return nil, err
	}
	item.filePath = filePath

	item.checkedAt = time.Now()
	if read == readText {
		read = readContent
		if item.kind == SyncItemKindWikiPageAsset {
			read = readCachedRevision
		} else if _, binary, err := s.inspectItemFile(id, item.kind, filePath, true); err == nil && binary {
			item.binary = true
			read = readCachedRevision
		}
	}
	if read == readCachedRevision {
		item.hash, item.info, err = s.cachedItemHash(item)
	} else if read != readContent {
		item.hash, item.info, err = s.hashItemFileInfo(id, item.kind, filePath)
		// A preview reads a small file again for its content, and keeps
		// the revision of that read, so the two agree.
		if read == readPreview && err == nil &&
			item.kind != SyncItemKindWikiPageAsset && item.info.Size() <= PreviewContentLimit {
			read = readContent
		}
	}
	if read == readContent {
		item.content, item.info, err = s.readItemFileInfo(id, item.kind, filePath)
		if err == nil {
			item.hash = ComputeContentHash(item.content)
		}
	}
	if isGone(err) {
		if item.recorded == nil || item.recorded.Status == StatusUntracked {
			return nil, nil
		}
		item.status = StatusMissing
		item.revision = RevisionDeleted
		return item, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read sync item %q: %w", id, err)
	}
	item.executable = executableFile(item.kind, item.recorded, item.info.Mode(), func() bool {
		if item.content != nil {
			return bytes.HasPrefix(item.content, shebang)
		}
		return fileStartsWithShebang(s.itemBaseDir(item.kind), filePath)
	})
	item.revision = fileRevision(item.hash, item.executable)

	r := item.recorded
	switch {
	case r == nil || r.Status == StatusUntracked:
		item.status = StatusUntracked
	case r.inConflict():
		// A conflict whose file was deleted and written again is still one.
		item.status = StatusConflict
	case item.hash == r.LastSyncedHash &&
		(!isFileKind(item.kind) || item.executable == r.LastSyncedExecutable):
		item.status = StatusSynced
	default:
		item.status = StatusModified
	}
	return item, nil
}

// cachedItemHash returns the hash of the file of item, as
// readCachedRevision reads it.
func (s *serviceImpl) cachedItemHash(item *localItem) (string, os.FileInfo, error) {
	if r := item.recorded; r != nil && r.LocalHash != "" {
		info, err := safeFileInfoWithinBase(s.itemBaseDir(item.kind), item.filePath)
		if err != nil {
			return "", nil, err
		}
		if statMatchesCache(r, info) {
			return r.LocalHash, info, nil
		}
	}
	return s.hashItemFileInfo(item.id, item.kind, item.filePath)
}

// itemKind returns the kind of the item id: the kind state records for it,
// or the kind its ID names.
func itemKind(state *State, id string) SyncItemKind {
	if recorded := state.Items[id]; recorded != nil && recorded.Kind != "" {
		return recorded.Kind
	}
	return SyncItemKindForID(id)
}

// untrackedItemFile returns the kind and extension of the local file that
// the item id, which git sync has not recorded, names, as a scan of the
// local folders would find it, with check for the files of the DAG
// directory. It reports false when no such file exists. The caller holds mu.
func (s *serviceImpl) untrackedItemFile(ctx context.Context, id string, check *newFileCheck) (SyncItemKind, string, bool, error) {
	if id == "" || normalizeDAGIDSeparators(id) != id {
		return "", "", false, nil
	}
	kind := SyncItemKindForID(id)
	var extensions []string
	switch kind {
	case SyncItemKindWikiPage:
		page, ok := strings.CutPrefix(id, s.repoWikiDir+"/")
		if !ok || wiki.ValidatePageID(page) != nil {
			return "", "", false, nil
		}
		extensions = []string{wikiPageExtension}
	case SyncItemKindWikiPageAsset:
		if !strings.HasPrefix(id, s.repoWikiDir+"/") || !isValidAssetItemID(id) {
			return "", "", false, nil
		}
		extensions = []string{""}
	case SyncItemKindSkill:
		extensions = []string{""}
	case SyncItemKindCalendar:
		extensions = []string{calendarFileExtension}
	case SyncItemKindA2APublishing:
		extensions = []string{a2aFileExtension}
	case SyncItemKindDAG:
		if isBaseConfigID(id) {
			return "", "", false, nil
		}
		return s.untrackedDAGDirFile(ctx, id, check)
	case SyncItemKindBaseConfig:
		if !s.baseConfig {
			return "", "", false, nil
		}
		extensions = []string{baseConfigFileExtension}
	case SyncItemKindFile:
		// An ID never names a supporting file.
		return "", "", false, nil
	}
	for _, extension := range extensions {
		if s.isExcluded(id + extension) {
			return "", "", false, nil
		}
		filePath, err := s.safeItemFilePath(id, kind, extension)
		if err != nil {
			return "", "", false, nil
		}
		if info, err := os.Lstat(filePath); err == nil && info.Mode().IsRegular() {
			return kind, extension, true, nil
		}
	}
	return "", "", false, nil
}

// untrackedDAGDirFile returns the kind and extension of the regular file of
// the DAG directory that the item id names: a DAG in a YAML file, or a file
// at the ID itself, as a pull names the files of the branch. Of these, it
// takes the first that git sync lists, as check decides, or else the first
// there, whose reason a publish gives. The caller holds mu.
func (s *serviceImpl) untrackedDAGDirFile(ctx context.Context, id string, check *newFileCheck) (SyncItemKind, string, bool, error) {
	var first *repoSyncItem
	for _, extension := range []string{dagYAMLExtension, dagYMLExtension, ""} {
		item, ok := s.dagDirFileItem(id + extension)
		if !ok || item.id != id {
			continue
		}
		filePath, err := s.safeItemFilePath(id, item.kind, item.extension)
		if err != nil {
			continue
		}
		if info, err := os.Lstat(filePath); err != nil || !info.Mode().IsRegular() {
			continue
		}
		reason, err := check.unlisted(ctx, id, item.kind, item.extension)
		if err != nil {
			return "", "", false, err
		}
		if reason == "" {
			return item.kind, item.extension, true, nil
		}
		if first == nil {
			first = &item
		}
	}
	if first == nil {
		return "", "", false, nil
	}
	return first.kind, first.extension, true, nil
}

// dagDirFileItem returns the item of the file at rel of the DAG directory,
// as a pull names the file of the branch at the same place. It reports
// false for a file that is no item. The caller holds mu.
func (s *serviceImpl) dagDirFileItem(rel string) (repoSyncItem, bool) {
	return s.repoFileItem(TrackedFile{Path: path.Join(cleanRepoPath(s.cfg.Path), rel)})
}

// selectorItemID returns the item ID that sel names, or "" for a file that
// is no item, such as one in a folder that git sync leaves out.
func (s *serviceImpl) selectorItemID(sel ItemSelector) (string, error) {
	switch sel.Kind {
	case "":
		return sel.Path, nil
	case SyncItemKindDAG:
		return sel.Path, nil
	case SyncItemKindFile:
		rel, err := normalizeItemID(sel.Path, SyncItemKindFile)
		if err != nil {
			return "", err
		}
		item, ok := s.dagDirFileItem(rel)
		if !ok {
			return "", nil
		}
		return item.id, nil
	case SyncItemKindWikiPage:
		return path.Join(s.repoWikiDir, sel.Path), nil
	case SyncItemKindWikiPageAsset:
		return path.Join(s.repoWikiDir, wikiPageAssetsDirName, sel.Path), nil
	case SyncItemKindSkill:
		return path.Join(skillsDir, sel.Path), nil
	case SyncItemKindCalendar, SyncItemKindA2APublishing, SyncItemKindBaseConfig:
		fallthrough
	default:
		return "", &ValidationError{Field: "kind", Message: fmt.Sprintf("unsupported sync item kind %q", sel.Kind)}
	}
}

// Items returns the items that selectors name, as their files on disk are
// now. An ID that names no item is left out. It changes no state, and stops
// waiting for an operation in progress when ctx ends.
func (s *serviceImpl) Items(ctx context.Context, selectors []ItemSelector) ([]ItemView, error) {
	if err := s.validateEnabled(); err != nil {
		return nil, err
	}

	if err := s.mu.LockContext(ctx); err != nil {
		return nil, err
	}
	defer s.mu.Unlock()
	defer s.holdExcluded()()

	if err := s.loadRepoWikiDir(); err != nil {
		return nil, err
	}
	state, err := s.stateManager.GetState()
	if err != nil {
		return nil, err
	}

	var ids []string
	// files maps the ID of each file selector to the paths of their files.
	files := map[string][]string{}
	// dags holds the IDs of DAG selectors, which give DAG items alone.
	dags := map[string]bool{}
	seen := map[string]struct{}{}
	add := func(id string) {
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}
	for _, sel := range selectors {
		id, err := s.selectorItemID(sel)
		if err != nil {
			return nil, err
		}
		if id == "" {
			continue
		}
		if sel.Kind == SyncItemKindFile {
			rel, _ := normalizeItemID(sel.Path, SyncItemKindFile) // selectorItemID checked it
			files[id] = append(files[id], rel)
		}
		if sel.Kind == SyncItemKindDAG {
			dags[id] = true
		}
		if !sel.Tree {
			add(id)
			continue
		}
		prefix := strings.TrimSuffix(id, "/") + "/"
		var under []string
		for itemID := range state.Items {
			if strings.HasPrefix(itemID, prefix) {
				under = append(under, itemID)
			}
		}
		under = append(under, s.localTreeItemIDs(sel.Kind, prefix)...)
		sort.Strings(under)
		for _, itemID := range under {
			add(itemID)
		}
	}

	check := newFileCheck{s: s}
	views := make([]ItemView, 0, len(ids))
	for _, id := range ids {
		item, err := s.readLocalItem(ctx, state, id, readRevision, &check)
		if err != nil {
			return nil, err
		}
		if item == nil || (dags[id] && item.kind != SyncItemKindDAG && len(files[id]) == 0) {
			continue
		}
		for _, rel := range files[id] {
			if err := s.requireFileOfItem(item, rel); err != nil {
				return nil, err
			}
		}
		views = append(views, item.view())
	}
	return views, nil
}

// requireFileOfItem refuses item, the item that the file at rel of the DAG
// directory names, when its file is another one, such as scripts/deploy.yaml
// for scripts/deploy, whose IDs are the same. The caller holds mu.
func (s *serviceImpl) requireFileOfItem(item *localItem, rel string) error {
	if item.filePath == filepath.Join(s.dagsDir, filepath.FromSlash(rel)) {
		return nil
	}
	return &ValidationError{Field: "path", Message: fmt.Sprintf(
		"%s has the git sync item ID of %s, so git sync cannot publish it; rename one of the two files",
		rel, item.id+item.extension)}
}

// localTreeItemIDs returns the IDs of the local files of kind under the
// folder of the item ID prefix, walking that folder alone. A file that is
// no item is left to readLocalItem to drop. The caller holds mu.
func (s *serviceImpl) localTreeItemIDs(kind SyncItemKind, prefix string) []string {
	var base, rel string
	var ok bool
	switch kind {
	case SyncItemKindWikiPage, SyncItemKindWikiPageAsset:
		base = s.localWikiDir()
		rel, ok = strings.CutPrefix(prefix, s.repoWikiDir+"/")
	case SyncItemKindSkill:
		base = s.dagsDir
		rel, ok = prefix, true
	case SyncItemKindDAG, SyncItemKindFile, SyncItemKindCalendar, SyncItemKindA2APublishing, SyncItemKindBaseConfig:
		// No folder of theirs holds items below its top.
	}
	if !ok {
		return nil
	}
	root, err := safeJoinWithinBase(base, filepath.FromSlash(strings.TrimSuffix(rel, "/")))
	if err != nil {
		return nil
	}
	var ids []string
	_ = filepath.WalkDir(root, func(filePath string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if entry.IsDir() {
			// A page's attachments are items of their own folder.
			if kind == SyncItemKindWikiPage && entry.Name() == wikiPageAssetsDirName {
				return filepath.SkipDir
			}
			return nil
		}
		relPath, err := filepath.Rel(root, filePath)
		if err != nil {
			return nil
		}
		id := prefix + filepath.ToSlash(relPath)
		if kind == SyncItemKindWikiPage {
			var page bool
			if id, page = strings.CutSuffix(id, wikiPageExtension); !page {
				return nil
			}
		}
		ids = append(ids, id)
		return nil
	})
	return ids
}

// loadRepoWikiDir selects the clone's Wiki folder, which a pull may have
// moved between wiki/ and docs/. The caller holds mu.
func (s *serviceImpl) loadRepoWikiDir() error {
	repoWikiDir, err := s.selectRepoWikiDir()
	if err != nil {
		return err
	}
	s.repoWikiDir = repoWikiDir
	return nil
}

// plannedChange is one item of a checked change set.
type plannedChange struct {
	item      *localItem
	operation ItemOperation
	repoPath  string
	// replaced are other paths the branch holds for the item, such as its
	// file under another extension, which the change removes.
	replaced []string
}

// staged reports whether the change alters the clone.
func (c plannedChange) staged(clone *GitClient) bool {
	switch c.operation {
	case ItemOperationWrite:
		return true
	case ItemOperationDelete:
		return len(c.replaced) > 0 || clone.FileExists(c.repoPath)
	case ItemOperationUnchanged, ItemOperationRestore:
	}
	return false
}

// planChanges checks items against the files on disk, reading each as
// much as read says, and decides what a publish does with each. The caller
// holds mu and the excluded paths, and has opened the clone.
func (s *serviceImpl) planChanges(ctx context.Context, state *State, items []ItemRevision, read itemRead, check *newFileCheck) ([]plannedChange, error) {
	if len(items) == 0 {
		return nil, &ValidationError{Field: "items", Message: "at least one sync item is required"}
	}

	var tracked map[string][]string
	trackedPaths := func() (map[string][]string, error) {
		if tracked != nil {
			return tracked, nil
		}
		var err error
		tracked, err = s.trackedItemRepoPaths()
		return tracked, err
	}

	seen := make(map[string]struct{}, len(items))
	changes := make([]plannedChange, 0, len(items))
	var stale []ItemView
	for _, pinned := range items {
		item, err := s.checkedLocalItem(ctx, state, pinned, seen, read, check)
		if err != nil {
			return nil, err
		}
		if item.revision != pinned.Revision {
			stale = append(stale, item.view())
			continue
		}

		change := plannedChange{item: item}
		conflict := item.conflictCommit()
		switch {
		case conflict != "" && pinned.Resolves != conflict:
			r := item.recorded
			return nil, &ConflictError{DAGID: item.id, RemoteCommit: r.RemoteCommit, RemoteAuthor: r.RemoteAuthor, RemoteMessage: r.RemoteMessage}
		case conflict == "" && pinned.Resolves != "":
			return nil, &ValidationError{Field: item.id, Message: "resolves applies only to an item in conflict"}
		}
		switch item.status {
		case StatusSynced:
			change.operation = ItemOperationUnchanged
		case StatusMissing:
			change.operation = ItemOperationDelete
		case StatusModified, StatusUntracked, StatusConflict:
			change.operation = ItemOperationWrite
		}

		if item.recorded != nil || change.operation != ItemOperationUnchanged {
			// An unchanged item has a path too, so a preview can say that the
			// remote changed it.
			if change.repoPath, err = s.safeItemRepoPath(item.id, item.kind, item.extension); err != nil {
				return nil, err
			}
		}
		if change.operation != ItemOperationUnchanged {
			if err := s.checkWritable(item.id + item.extension); err != nil {
				return nil, err
			}
			if item.recorded != nil && item.recorded.RemoteDeleted {
				paths, err := trackedPaths()
				if err != nil {
					return nil, err
				}
				for _, p := range paths[item.id] {
					if p != change.repoPath || change.operation == ItemOperationDelete {
						change.replaced = append(change.replaced, p)
					}
				}
			}
			if item.status == StatusUntracked {
				if err := check.requireOwnName(item.id, change.repoPath, change.replaced); err != nil {
					return nil, err
				}
			}
		}
		changes = append(changes, change)
	}
	if len(stale) > 0 {
		return nil, &StaleRevisionError{Items: stale}
	}
	return changes, nil
}

// checkedLocalItem reads the item that pinned names, as much as read says,
// and with check as readLocalItem does, after checking that its ID is a
// normalized item ID listed once. An item read as deleted that neither a
// file nor state holds any longer, as after another publish of its deletion,
// is synced.
func (s *serviceImpl) checkedLocalItem(ctx context.Context, state *State, pinned ItemRevision, seen map[string]struct{}, read itemRead, check *newFileCheck) (*localItem, error) {
	id := pinned.ID
	if strings.TrimSpace(id) == "" {
		return nil, &ValidationError{Field: "items", Message: "sync item ID cannot be empty"}
	}
	if _, dup := seen[id]; dup {
		return nil, &ValidationError{Field: id, Message: "sync item is listed more than once"}
	}
	seen[id] = struct{}{}
	if pinned.Revision == "" {
		return nil, &ValidationError{Field: id, Message: "revision is required"}
	}
	kind := itemKind(state, id)
	normalized, err := normalizeItemID(id, kind)
	if err != nil {
		return nil, err
	}
	if normalized != id {
		return nil, &InvalidDAGIDError{DAGID: id, Reason: fmt.Sprintf("must be normalized as %q", normalized)}
	}
	item, err := s.readLocalItem(ctx, state, id, read, check)
	if err != nil {
		return nil, err
	}
	if item == nil {
		if pinned.Revision != RevisionDeleted {
			return nil, &DAGNotFoundError{DAGID: id}
		}
		item = &localItem{id: id, kind: kind, status: StatusSynced, revision: RevisionDeleted}
	}
	return item, nil
}

// PlanChanges checks changes as PublishChanges does and returns what it
// would commit, with each item's content before and after. It fetches the
// branch to report whether the remote moved, and writes nothing else.
func (s *serviceImpl) PlanChanges(ctx context.Context, changes ChangeSet) (*ChangePlan, error) {
	if err := s.validatePushEnabled(); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.holdExcluded()()

	state, err := s.readyForChanges()
	if err != nil {
		return nil, err
	}
	planned, err := s.planChanges(ctx, state, changes.Items, readPreview, &newFileCheck{s: s, publish: true})
	if err != nil {
		return nil, err
	}

	head, err := s.gitClient.GetHeadCommit()
	if err != nil {
		return nil, err
	}

	plan := &ChangePlan{Branch: s.cfg.Branch, Repository: DisplayURL(s.cfg.Repository)}
	for _, change := range planned {
		item := plannedItem(change.item, change.operation)
		if change.operation != ItemOperationUnchanged {
			before, beforeSize, err := s.commitPreview(change.item.kind, change.repoPath, head)
			if err != nil {
				return nil, err
			}
			var after []byte
			var afterSize int64
			if change.operation == ItemOperationWrite {
				after, afterSize = change.item.content, change.item.size()
			}
			item.setPreview(change.item.kind, before, after, beforeSize, afterSize)
		}
		plan.Items = append(plan.Items, item)
	}

	remote, paths, err := s.gitClient.FetchChanges(ctx)
	if err != nil {
		plan.RemoteError = err.Error()
		return plan, nil
	}
	plan.RemoteCommit, plan.Behind = remote, remote != head
	changed := make(map[string]struct{}, len(paths))
	for _, p := range paths {
		changed[p] = struct{}{}
	}
	for _, change := range planned {
		for _, p := range append([]string{change.repoPath}, change.replaced...) {
			if _, ok := changed[p]; ok && p != "" {
				plan.RemoteChanged = append(plan.RemoteChanged, change.item.id)
				break
			}
		}
	}
	return plan, nil
}

// PublishChanges commits the items of changes, at their revisions, in one
// commit and pushes it, or changes nothing. Each item's file must still
// have its revision. A modified or untracked item is written, a missing
// one deleted, and one that matches the branch left as it is. An item in
// conflict is written only when its Resolves names its remote commit.
func (s *serviceImpl) PublishChanges(ctx context.Context, changes ChangeSet) (*ChangeResult, error) {
	if err := s.validatePushEnabled(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(changes.Message) == "" {
		return nil, &ValidationError{Field: "message", Message: "a commit message is required"}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.holdExcluded()()

	state, err := s.readyForChanges()
	if err != nil {
		return nil, err
	}
	check := newFileCheck{s: s, publish: true}
	planned, err := s.planChanges(ctx, state, changes.Items, readRevision, &check)
	if err != nil {
		return nil, err
	}

	result := &ChangeResult{Branch: s.cfg.Branch, Repository: DisplayURL(s.cfg.Repository)}
	// base is the commit the written items are synced at: the new commit,
	// or HEAD when the files already match it.
	var base string
	if slices.ContainsFunc(planned, func(c plannedChange) bool { return c.staged(s.gitClient) }) {
		head, err := s.gitClient.GetHeadCommit()
		if err != nil {
			return nil, err
		}
		base, err = s.gitClient.commitAndPush(ctx, changes.Message, func() error {
			for _, change := range planned {
				if err := s.stageChange(ctx, state, change, &check); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return nil, s.classifyPushError(ctx, head, err)
		}
		if base != head {
			result.Committed, result.Commit = true, base
		}
	}

	for _, change := range planned {
		item := change.item
		switch change.operation {
		case ItemOperationWrite:
			synced := s.newSyncedItemState(item.kind, item.extension, base, item.hash, item.executable)
			updateStatCache(synced, item.info, item.checkedAt)
			state.Items[item.id] = synced
		case ItemOperationDelete:
			delete(state.Items, item.id)
		case ItemOperationUnchanged, ItemOperationRestore:
			// The item's state stays as it is.
		}
		result.Items = append(result.Items, plannedItem(item, change.operation))
	}
	if result.Committed {
		s.updateSuccessStateWithCommit(state, result.Commit)
	} else if err := s.stateManager.Save(state); err != nil {
		return nil, err
	}
	return result, nil
}

// readyForChanges returns the state for a change set or a discard, after
// checking that the excluded paths are known and that a pull of the
// configured path has finished, and opens the clone. The caller holds mu
// and the excluded paths.
func (s *serviceImpl) readyForChanges() (*State, error) {
	if s.excludedErr != nil {
		return nil, s.excludedErr
	}
	state, err := s.stateManager.GetState()
	if err != nil {
		return nil, err
	}
	if err := s.requirePulledPath(state); err != nil {
		return nil, err
	}
	if err := s.openClone(state); err != nil {
		return nil, err
	}
	return state, nil
}

// stageChange stages one change of a change set in the clone. It reads the
// file of a written item only now, so a change set keeps one file in
// memory at a time, and refuses an item that no longer has its revision,
// a deleted one whose file came back too.
func (s *serviceImpl) stageChange(ctx context.Context, state *State, change plannedChange, check *newFileCheck) error {
	switch change.operation {
	case ItemOperationWrite:
		content, err := s.pinnedContent(ctx, state, change.item, check)
		if err != nil {
			return err
		}
		perm := os.FileMode(0600)
		if change.item.executable {
			perm = 0700
		}
		if err := safeWriteFileWithinBase(s.gitClient.repoPath, s.gitClient.GetFilePath(change.repoPath), content, perm); err != nil {
			return fmt.Errorf("failed to write %q to the clone: %w", change.item.id, err)
		}
		if err := s.gitClient.RemoveFiles(change.replaced); err != nil {
			return err
		}
		return s.gitClient.addFileMode(change.repoPath, change.item.executable)
	case ItemOperationDelete:
		if err := s.pinnedDeletion(ctx, state, change.item, check); err != nil {
			return err
		}
		if err := s.gitClient.RemoveFiles(change.replaced); err != nil {
			return err
		}
		if slices.Contains(change.replaced, change.repoPath) || !s.gitClient.FileExists(change.repoPath) {
			return nil
		}
		return s.gitClient.RemoveFile(change.repoPath)
	case ItemOperationUnchanged, ItemOperationRestore:
	}
	return nil
}

// classifyPushError returns err, the failure of a commit and push from
// head, as a RemoteAheadError when the remote branch moved past head, and
// as a PushRejectedError when the remote is reachable and did not move. The
// clone has rolled back by then.
func (s *serviceImpl) classifyPushError(ctx context.Context, head string, err error) error {
	var netErr *NetworkError
	if !errors.As(err, &netErr) || netErr.Operation != "push" || ctx.Err() != nil {
		return err
	}
	remote, listErr := s.gitClient.RemoteHead(ctx)
	switch {
	case listErr != nil:
		return err
	case remote != head:
		return &RemoteAheadError{RemoteCommit: remote, Cause: err}
	case isTransportFailure(netErr.Cause):
		// The remote did not answer the push, so it refused nothing.
		return err
	default:
		return &PushRejectedError{Cause: netErr.Cause}
	}
}

// isTransportFailure reports whether err is a connection that failed or
// timed out rather than an answer from the remote.
func isTransportFailure(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, context.DeadlineExceeded)
}

// pinnedContent reads the file of item, which planChanges read at its
// revision, and returns its content while the file still has that
// revision.
func (s *serviceImpl) pinnedContent(ctx context.Context, state *State, item *localItem, check *newFileCheck) ([]byte, error) {
	now, err := s.readLocalItem(ctx, state, item.id, readContent, check)
	if err != nil {
		return nil, err
	}
	if now == nil {
		// No file or record holds the item any longer, which checkedLocalItem
		// reads as synced at the revision deleted.
		gone := ItemView{ID: item.id, Kind: item.kind, Status: StatusSynced, Revision: RevisionDeleted}
		return nil, &StaleRevisionError{Items: []ItemView{gone}}
	}
	if now.revision != item.revision {
		return nil, &StaleRevisionError{Items: []ItemView{now.view()}}
	}
	return now.content, nil
}

// pinnedDeletion refuses the deletion of item, whose file planChanges found
// missing, when the file was written again since.
func (s *serviceImpl) pinnedDeletion(ctx context.Context, state *State, item *localItem, check *newFileCheck) error {
	now, err := s.readLocalItem(ctx, state, item.id, readRevision, check)
	if err != nil {
		return err
	}
	if now != nil && now.revision != RevisionDeleted {
		return &StaleRevisionError{Items: []ItemView{now.view()}}
	}
	return nil
}

// commitPreview returns the size of the file at repoPath of commit, an item
// of kind, and its content when a preview can show it: 0 and nil when the
// commit has no such file.
func (s *serviceImpl) commitPreview(kind SyncItemKind, repoPath, commit string) ([]byte, int64, error) {
	file, err := s.gitClient.fileAtCommit(repoPath, commit)
	if errors.Is(err, object.ErrFileNotFound) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	if kind == SyncItemKindWikiPageAsset || file.Size > PreviewContentLimit {
		return nil, file.Size, nil
	}
	content, err := file.Contents()
	return []byte(content), file.Size, err
}

// plannedItem returns the planned operation of item.
func plannedItem(item *localItem, operation ItemOperation) PlannedItem {
	return PlannedItem{ItemView: item.view(), Operation: operation, NeverSynced: item.recorded.neverSynced()}
}

// setPreview sets what a preview shows of the item, one of kind: the sizes
// of its content before and after the operation, and that content when both
// sides are text of at most PreviewContentLimit bytes. A side of at most
// that many bytes holds its content, nil only when it is missing.
func (p *PlannedItem) setPreview(kind SyncItemKind, before, after []byte, beforeSize, afterSize int64) {
	p.BeforeSize, p.AfterSize = beforeSize, afterSize
	if kind == SyncItemKindWikiPageAsset {
		p.Binary = true
		return
	}
	if beforeSize > PreviewContentLimit || afterSize > PreviewContentLimit {
		return
	}
	for _, content := range [][]byte{before, after} {
		if binary, _ := isBinaryReader(bytes.NewReader(content)); binary {
			p.Binary = true
			return
		}
	}
	p.Before, p.After = before, after
}

// DiscardItems restores each item from the branch: the remote version of
// a conflict, and the version synced last otherwise. Each item's file
// must still have its revision, and an untracked item has no version to
// restore. With dryRun, it returns what it would do, with each item's
// content before and after, and writes nothing.
func (s *serviceImpl) DiscardItems(ctx context.Context, items []ItemRevision, dryRun bool) ([]PlannedItem, error) {
	if err := s.validateEnabled(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, &ValidationError{Field: "items", Message: "at least one sync item is required"}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.holdExcluded()()

	state, err := s.readyForChanges()
	if err != nil {
		return nil, err
	}

	read := readRevision
	if dryRun {
		read = readPreview
	}
	check := newFileCheck{s: s}
	seen := make(map[string]struct{}, len(items))
	var targets []*itemRestore
	var planned []PlannedItem
	var stale []ItemView
	var lockPaths []string
	for _, pinned := range items {
		item, err := s.checkedLocalItem(ctx, state, pinned, seen, read, &check)
		if err != nil {
			return nil, err
		}
		paths, err := s.lockedFilePaths(item.kind, item.id)
		if err != nil {
			return nil, err
		}
		lockPaths = append(lockPaths, paths...)
		if item.revision != pinned.Revision {
			stale = append(stale, item.view())
			continue
		}
		if pinned.Resolves != "" {
			return nil, &ValidationError{Field: item.id, Message: "resolves applies only to a publish"}
		}
		if item.status == StatusUntracked {
			return nil, &ValidationError{Field: item.id, Message: "sync item is untracked and has no version on the branch to restore"}
		}
		entry := plannedItem(item, ItemOperationUnchanged)
		if item.status != StatusSynced {
			if err := s.checkWritable(item.id + item.extension); err != nil {
				return nil, err
			}
			// Every restore is checked before any is written, so a refused
			// item leaves the others as they were.
			restore, err := s.planRestore(state, item.id)
			if err != nil {
				return nil, err
			}
			targets = append(targets, restore)
			entry.Operation = ItemOperationRestore
			if dryRun {
				var after []byte
				var afterSize int64
				if !restore.remove {
					if after, afterSize, err = s.commitPreview(item.kind, restore.repoPath, restore.commit); err != nil {
						return nil, err
					}
				}
				entry.setPreview(item.kind, item.content, after, item.size(), afterSize)
			}
		}
		planned = append(planned, entry)
	}
	if len(stale) > 0 {
		return nil, &StaleRevisionError{Items: stale}
	}
	if dryRun {
		return planned, nil
	}

	checkedAt := time.Now()
	var restored []string
	// Every selected file that has a lock stays locked from the second
	// revision check through the writes, so a save in between is neither
	// missed nor overwritten.
	err = s.withFileLocks(ctx, lockPaths, func() error {
		for _, pinned := range items {
			now, err := s.checkedLocalItem(ctx, state, pinned, map[string]struct{}{}, readRevision, &check)
			if err != nil {
				return err
			}
			if now.revision != pinned.Revision {
				stale = append(stale, now.view())
			}
		}
		if len(stale) > 0 {
			return &StaleRevisionError{Items: stale}
		}
		for _, restore := range targets {
			if err := s.writeRestore(restore); err != nil {
				return err
			}
			s.recordRestore(state, restore, checkedAt)
			restored = append(restored, restore.id)
		}
		return nil
	})
	if err == nil {
		err = s.stateManager.Save(state)
	} else if len(restored) > 0 {
		_ = s.stateManager.Save(state)
	}
	if err != nil && len(restored) > 0 {
		// The files restored before the failure keep their new content,
		// so their revisions changed.
		return nil, fmt.Errorf("restored %s before failing: %w", strings.Join(restored, ", "), err)
	}
	if err != nil {
		return nil, err
	}
	return planned, nil
}

// PreviewPull fetches the branch and returns the items that the remote
// changed since the clone's commit, without changing any local file.
func (s *serviceImpl) PreviewPull(ctx context.Context) (*PullPreview, error) {
	if err := s.validateEnabled(); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.holdExcluded()()

	if s.excludedErr != nil {
		return nil, s.excludedErr
	}
	preview := &PullPreview{Branch: s.cfg.Branch, Repository: DisplayURL(s.cfg.Repository)}
	state, err := s.stateManager.GetState()
	if err != nil {
		return nil, err
	}
	err = s.openClone(state)
	if errors.Is(err, ErrPullPending) {
		// Only a pull clones, and publishes need the clone a pull made, so
		// a preview leaves the first pull to that pull. A pull that cloned
		// and then failed has synced nothing either.
		preview.FirstPull = true
		return preview, nil
	}
	if err != nil {
		return nil, err
	}
	head, err := s.gitClient.GetHeadCommit()
	if err != nil {
		return nil, err
	}
	remote, paths, err := s.gitClient.FetchChanges(ctx)
	if err != nil {
		return nil, err
	}
	preview.HeadCommit, preview.RemoteCommit = head, remote

	keepsDeletions := s.keepsLocalDeletions(state)
	check := newFileCheck{s: s}
	seen := map[string]struct{}{}
	for _, repoPath := range paths {
		if !s.underSyncPath(repoPath) {
			continue
		}
		repoItem, ok := s.repoFileItem(TrackedFile{Path: repoPath})
		if !ok {
			continue
		}
		if _, dup := seen[repoItem.id]; dup {
			continue
		}
		seen[repoItem.id] = struct{}{}
		conflict, err := s.pullWouldConflict(ctx, state, repoItem, remote, keepsDeletions, &check)
		if err != nil {
			return nil, err
		}
		preview.Items = append(preview.Items, IncomingItem{ID: repoItem.id, Conflict: conflict})
	}
	// A pull also writes each file of the branch that no local item holds
	// or deletes, as after a pull whose local sync failed or a forgotten
	// deletion, though the branch did not change it.
	tracked, err := s.gitClient.ListTrackedFiles()
	if err != nil {
		return nil, err
	}
	for _, file := range tracked {
		repoItem, ok := s.repoFileItem(file)
		if !ok {
			continue
		}
		if _, dup := seen[repoItem.id]; dup || !s.missingLocally(state, repoItem, keepsDeletions) {
			continue
		}
		seen[repoItem.id] = struct{}{}
		preview.Items = append(preview.Items, IncomingItem{ID: repoItem.id})
	}
	sort.Slice(preview.Items, func(i, j int) bool { return preview.Items[i].ID < preview.Items[j].ID })
	if preview.InventoriesChange, err = s.inventoriesWouldChange(ctx, remote); err != nil {
		return nil, err
	}
	return preview, nil
}

// missingLocally reports whether the item of repoItem has no local file
// under any extension it may have and no pending deletion, so a pull
// writes its file. keepsDeletions is as keepsLocalDeletions returns it.
func (s *serviceImpl) missingLocally(state *State, repoItem repoSyncItem, keepsDeletions func(SyncItemKind) bool) bool {
	extensions := []string{repoItem.extension}
	if recorded := state.Items[repoItem.id]; recorded != nil {
		if recorded.Status != StatusUntracked && keepsDeletions(itemKind(state, repoItem.id)) {
			// A pull keeps the deletion of a tracked file pending.
			return false
		}
		extensions = []string{s.syncItemFileExtension(repoItem.id, recorded)}
	} else if repoItem.kind == SyncItemKindDAG {
		extensions = []string{dagYAMLExtension, dagYMLExtension}
	}
	for _, extension := range extensions {
		filePath, err := s.safeItemFilePath(repoItem.id, repoItem.kind, extension)
		if err != nil {
			return false
		}
		if _, err := os.Lstat(filePath); !isGone(err) {
			return false
		}
	}
	return true
}

// inventoriesWouldChange reports whether a pull of remote would change the
// node inventories to match the inventory file at remote. It fails as that
// pull would fail on the file.
func (s *serviceImpl) inventoriesWouldChange(ctx context.Context, remote string) (bool, error) {
	return s.matchInventories(ctx, func() ([]byte, error) {
		file, err := s.gitClient.fileAtCommit(path.Clean(filepath.ToSlash(s.cfg.InventoryPath)), remote)
		if errors.Is(err, object.ErrFileNotFound) {
			return nil, fs.ErrNotExist
		}
		if err != nil {
			return nil, fmt.Errorf("reading inventory file %s: %w", s.cfg.InventoryPath, err)
		}
		data, err := file.Contents()
		return []byte(data), err
	}, true)
}

// underSyncPath reports whether repoPath, relative to the repository's
// root, lies under the configured path.
func (s *serviceImpl) underSyncPath(repoPath string) bool {
	root := cleanRepoPath(s.cfg.Path)
	return root == "." || strings.HasPrefix(repoPath, root+"/")
}

// pullWouldConflict reports whether a pull of remote keeps the item as a
// conflict, as a pull decides it: a local edit that differs from the
// remote's version, in content or execute bit, or that the remote deleted,
// and a local deletion of an item the remote changed since its last sync.
// keepsDeletions is as keepsLocalDeletions returns it, and check is as
// readLocalItem takes it.
func (s *serviceImpl) pullWouldConflict(ctx context.Context, state *State, repoItem repoSyncItem, remote string, keepsDeletions func(SyncItemKind) bool, check *newFileCheck) (bool, error) {
	item, err := s.readLocalItem(ctx, state, repoItem.id, readRevision, check)
	if err != nil || item == nil {
		return false, err
	}
	switch item.status {
	case StatusSynced:
		// A pull writes the remote version over an unedited file.
		return false, nil
	case StatusMissing:
		if !keepsDeletions(item.kind) {
			// A pull restores the file when it keeps no local deletion,
			// and keeps the deletion otherwise.
			return false, nil
		}
	case StatusModified, StatusUntracked, StatusConflict:
		// A local change, compared with the remote's version below.
	}
	file, err := s.gitClient.fileAtCommit(repoItem.repoPath, remote)
	if errors.Is(err, object.ErrFileNotFound) {
		// A pull keeps a tracked edit of a deleted file as a conflict,
		// forgets an item deleted on both sides, and leaves an untracked
		// file alone.
		return item.status == StatusModified || item.status == StatusConflict, nil
	}
	if err != nil {
		return false, err
	}
	content, err := file.Contents()
	if err != nil {
		return false, err
	}
	remoteHash := ComputeContentHash([]byte(content))
	remoteExecutable := file.Mode == filemode.Executable
	if item.recorded.syncedVersion(remoteHash, remoteExecutable) {
		// The remote is back at the synced version, which ends a conflict.
		return false, nil
	}
	if item.status == StatusMissing || remoteHash != item.hash {
		return true, nil
	}
	if !isFileKind(item.kind) {
		return false, nil
	}
	// As in a pull, only a synced baseline knows the bit where file modes
	// do not keep it, as on Windows; otherwise the remote's counts.
	fallback := remoteExecutable
	if item.recorded != nil && item.recorded.LastSyncedHash != "" {
		fallback = item.recorded.LastSyncedExecutable
	}
	return executableMode(item.info.Mode(), fallback) != remoteExecutable, nil
}
