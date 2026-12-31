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
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v3/internal/dagfiles"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/skill"
)

// A look for new files in the DAG directory is bounded, so that a folder that
// does not belong in Git, such as one of packages, costs little.
const (
	// newFilesInterval is how long one look serves the status from its end,
	// unless the top of the DAG directory changed since.
	newFilesInterval = 30 * time.Second
	// maxNewFiles and maxNewFileFolders are where a look stops.
	maxNewFiles       = 1000
	maxNewFileFolders = 2000
)

// shebang starts a script that names its interpreter.
var shebang = []byte("#!")

// NewFilesLimit is the limit at which a look for new files stopped.
type NewFilesLimit string

const (
	NewFilesLimitFiles   NewFilesLimit = "files"
	NewFilesLimitFolders NewFilesLimit = "folders"
)

// NewFiles is what the last look for new files in the DAG directory left out
// of the items, besides the files that a .gitignore ignores or that are never
// synced.
type NewFiles struct {
	// Limit is the limit at which the look stopped, or empty when it saw
	// every folder. The new files beyond it are not listed.
	Limit NewFilesLimit `json:"limit,omitempty"`
	// SameName holds groups of files of one item ID, also in another case,
	// of which some are new. A pull fails while the branch has two of them,
	// so the new ones are not listed.
	SameName [][]string `json:"sameName,omitempty"`
	// Unreadable lists the folders, each ending in a slash, and the new files
	// that could not be read. The new files in them are not listed.
	Unreadable []string `json:"unreadable,omitempty"`
}

func (f *NewFiles) empty() bool {
	return f.Limit == "" && len(f.SameName) == 0 && len(f.Unreadable) == 0
}

// stop records that the look stopped at limit, unless it reached another
// one first.
func (f *NewFiles) stop(limit NewFilesLimit) {
	if f.Limit == "" {
		f.Limit = limit
	}
}

// newFile is a file of the DAG directory that no tracked item has.
type newFile struct {
	// rel is the path of the file in the DAG directory, with slashes.
	rel  string
	item repoSyncItem
	info os.FileInfo
}

// isDAGDirKind reports whether the files of items of kind lie in the DAG
// directory, where the look for new files finds them. The other kinds have
// scans of their own.
func isDAGDirKind(kind SyncItemKind) bool {
	switch kind {
	case SyncItemKindDAG, SyncItemKindFile, SyncItemKindBaseConfig:
		return true
	case SyncItemKindWikiPage, SyncItemKindWikiPageAsset, SyncItemKindCalendar, SyncItemKindA2APublishing, SyncItemKindSkill:
	}
	return false
}

// keptByLook reports whether the look for new files keeps the item: a new
// file of the DAG directory.
func keptByLook(itemState *SyncItemState) bool {
	return itemState.Status == StatusUntracked && isDAGDirKind(itemState.Kind)
}

// lookForNewFiles makes the untracked items of the DAG directory the new
// files there, and reports whether it changed state. It reads folders and
// the details of files, and opens no file. One look serves for
// newFilesInterval, unless a file was added to or removed from the top of the
// DAG directory since, so that a new DAG shows at once, the state was loaded
// again, or forgetNewFiles was called. The caller holds mu and the excluded
// paths.
func (s *serviceImpl) lookForNewFiles(ctx context.Context, state *State) (bool, error) {
	if s.excludedErr != nil {
		// The look would not know the folders that other syncs own.
		return false, nil
	}
	again := s.lookAgain.Swap(false)
	startedAt := time.Now()
	var top time.Time
	if info, err := os.Stat(s.dagsDir); err == nil {
		top = info.ModTime()
	}
	if !again && s.newFiles != nil && s.newFilesState == state && startedAt.Sub(s.newFilesAt) < newFilesInterval && top.Equal(s.newFilesTop) {
		return false, nil
	}
	found, files, err := s.findNewFiles(ctx, state)
	if err != nil {
		s.newFiles = nil
		return false, err
	}
	changed := s.recordNewFiles(state, s.listNewFiles(state, files, found))
	for _, group := range found.SameName {
		slices.Sort(group)
	}
	slices.SortFunc(found.SameName, slices.Compare)
	slices.Sort(found.Unreadable)
	if startedAt.Sub(top) < statCacheRacyWindow {
		// A change in the same tick as the last one may leave the time as it
		// was, so the next status looks again.
		top = time.Time{}
	}
	s.newFiles, s.newFilesState, s.newFilesAt, s.newFilesTop = found, state, time.Now(), top
	return changed, nil
}

// forgetNewFiles makes the next status look for new files again.
func (s *serviceImpl) forgetNewFiles() {
	s.lookAgain.Store(true)
}

// findNewFiles returns the files of the DAG directory that no tracked item
// has, folder by folder from the top, up to the limits, and what it left out.
// A folder that a .gitignore ignores is never opened.
func (s *serviceImpl) findNewFiles(ctx context.Context, state *State) (*NewFiles, []newFile, error) {
	rules, err := dagfiles.New(s.dagsDir, s.gitClient.repoPath, s.cfg.Path)
	if err != nil {
		return nil, nil, err
	}
	prefix := cleanRepoPath(s.cfg.Path)

	found := &NewFiles{}
	var files []newFile
	queue := []string{""}
	folders := len(queue)
	for len(queue) > 0 {
		dir := queue[0]
		queue = queue[1:]
		entries, err := os.ReadDir(filepath.Join(s.dagsDir, filepath.FromSlash(dir)))
		switch {
		case err == nil:
		case isGone(err):
			continue
		case dir == "":
			return nil, nil, err
		default:
			found.Unreadable = append(found.Unreadable, dir+"/")
			continue
		}
		rules.NoteFolder(dir, entries)
		for _, entry := range entries {
			rel := path.Join(dir, entry.Name())
			if !s.mayHoldNewFiles(rules, rel, entry) {
				continue
			}
			if entry.IsDir() {
				if folders == maxNewFileFolders {
					found.stop(NewFilesLimitFolders)
					continue
				}
				elsewhere, err := s.ownedElsewhere(ctx, rel)
				if err != nil {
					return nil, nil, err
				}
				if elsewhere {
					continue
				}
				folders++
				queue = append(queue, rel)
				continue
			}
			if !entry.Type().IsRegular() {
				continue
			}
			item, ok := s.repoFileItem(TrackedFile{Path: path.Join(prefix, rel)})
			if !ok || !isDAGDirKind(item.kind) {
				continue
			}
			if known := state.Items[item.id]; known != nil && known.Status != StatusUntracked && s.isFileOf(item.id, known, rel) {
				continue
			}
			elsewhere, err := s.ownedElsewhere(ctx, rel)
			if err != nil {
				return nil, nil, err
			}
			if elsewhere {
				continue
			}
			if len(files) == maxNewFiles {
				found.stop(NewFilesLimitFiles)
				return found, files, nil
			}
			info, err := entry.Info()
			if err != nil {
				if !isGone(err) {
					found.Unreadable = append(found.Unreadable, rel)
				}
				continue
			}
			if !info.Mode().IsRegular() {
				// It was replaced since the folder was read.
				continue
			}
			files = append(files, newFile{rel: rel, item: item, info: info})
		}
	}
	return found, files, nil
}

// mayHoldNewFiles reports whether the entry at rel in the DAG directory is a
// file that may be new, or a folder that may hold one: one that rules list,
// that no other sync owns, and that is no data Dagu keeps for itself.
func (s *serviceImpl) mayHoldNewFiles(rules *dagfiles.Rules, rel string, entry os.DirEntry) bool {
	if rules.Classify(rel, entry.Type()) != dagfiles.Listed {
		return false
	}
	// Git sync refuses a path with a backslash, which Windows reads as a
	// separator.
	if strings.Contains(entry.Name(), `\`) || s.isExcluded(rel) {
		return false
	}
	if entry.IsDir() {
		// The skill store keeps its locks and imports in hidden folders.
		if path.Dir(rel) == skillsDir && !skill.IsSafeFolderName(entry.Name()) {
			return false
		}
		return !s.isOtherKindDir(filepath.Join(s.dagsDir, filepath.FromSlash(rel)))
	}
	return true
}

// ownedElsewhere reports whether the file or folder at rel in the DAG
// directory belongs to another namespace or to the library, as a DAG of a v2
// workspace that runs in place does.
func (s *serviceImpl) ownedElsewhere(ctx context.Context, rel string) (bool, error) {
	if s.dagData == nil {
		return false, nil
	}
	err := s.dagData.CheckVisible(ctx, rel)
	switch {
	case errors.Is(err, persis.ErrOwnedElsewhere):
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		// A file of this namespace that the caller alone may not see.
		return false, nil
	}
	return false, err
}

// isOtherKindDir reports whether dir is the folder of the Wiki, the calendars,
// or the A2A publishing files, whose files other scans list.
func (s *serviceImpl) isOtherKindDir(dir string) bool {
	for _, other := range []string{s.localWikiDir(), s.calendarsDir, s.a2aDir} {
		if other != "" && filepath.Clean(other) == dir {
			return true
		}
	}
	return false
}

// isFileOf reports whether the file at rel in the DAG directory is the file of
// the item id recorded in itemState.
func (s *serviceImpl) isFileOf(id string, itemState *SyncItemState, rel string) bool {
	filePath, err := s.safeItemFilePath(id, itemState.Kind, s.syncItemFileExtension(id, itemState))
	return err == nil && filePath == filepath.Join(s.dagsDir, filepath.FromSlash(rel))
}

// listNewFiles returns the files that state lists: each whose name no other
// file has. A file whose item ID, also in another case, a recorded item or
// another new file has is left out, and found names the files of that name.
func (s *serviceImpl) listNewFiles(state *State, files []newFile, found *NewFiles) []newFile {
	owners := make(map[string][]string)
	for id, itemState := range state.Items {
		if !keptByLook(itemState) {
			owners[strings.ToLower(id)] = append(owners[strings.ToLower(id)], id)
		}
	}
	var names []string
	byName := make(map[string][]newFile)
	for _, file := range files {
		name := strings.ToLower(file.item.id)
		if _, seen := byName[name]; !seen {
			names = append(names, name)
		}
		byName[name] = append(byName[name], file)
	}

	var listed []newFile
	for _, name := range names {
		group := byName[name]
		if ids := owners[name]; len(ids) > 0 {
			var others []string
			for _, file := range group {
				if !s.isFileOfAny(state, ids, file.info) {
					others = append(others, file.rel)
				}
			}
			if len(others) > 0 {
				for _, id := range ids {
					others = append(others, id+s.syncItemFileExtension(id, state.Items[id]))
				}
				found.SameName = append(found.SameName, others)
			}
			continue
		}
		if len(group) > 1 {
			rels := make([]string, len(group))
			for i, file := range group {
				rels[i] = file.rel
			}
			found.SameName = append(found.SameName, rels)
			continue
		}
		listed = append(listed, group[0])
	}
	return listed
}

// isFileOfAny reports whether info is of the file of one of the items ids, as
// on a file system that ignores case, which finds the file of scripts/run.sh
// under Scripts/run.sh too.
func (s *serviceImpl) isFileOfAny(state *State, ids []string, info os.FileInfo) bool {
	for _, id := range ids {
		itemState := state.Items[id]
		filePath, err := s.safeItemFilePath(id, itemState.Kind, s.syncItemFileExtension(id, itemState))
		if err != nil {
			continue
		}
		if own, err := os.Stat(filePath); err == nil && os.SameFile(own, info) {
			return true
		}
	}
	return false
}

// recordNewFiles records listed in state as untracked items, and drops the
// other items that the look keeps. It reports whether it changed state.
func (s *serviceImpl) recordNewFiles(state *State, listed []newFile) bool {
	changed := false
	kept := make(map[string]struct{}, len(listed))
	for _, file := range listed {
		id := file.item.id
		kept[id] = struct{}{}
		if known := state.Items[id]; known != nil && keptByLook(known) && s.isFileOf(id, known, file.rel) {
			continue
		}
		state.Items[id] = &SyncItemState{
			Status:        StatusUntracked,
			Kind:          file.item.kind,
			FileExtension: file.item.extension,
			ModifiedAt:    new(time.Now()),
		}
		changed = true
	}
	for id, itemState := range state.Items {
		if _, ok := kept[id]; !ok && keptByLook(itemState) {
			delete(state.Items, id)
			changed = true
		}
	}
	return changed
}

// requireNewFiles refuses to publish the untracked items among ids that
// newFileCheck refuses. The caller holds mu and has opened the clone.
func (s *serviceImpl) requireNewFiles(ctx context.Context, state *State, ids []string) error {
	check := newFileCheck{s: s}
	for _, id := range ids {
		itemState := state.Items[id]
		if itemState.Status != StatusUntracked {
			continue
		}
		extension := s.syncItemFileExtension(id, itemState)
		if err := check.requireListed(ctx, id, itemState.Kind, extension); err != nil {
			return err
		}
		repoPath, err := s.safeItemRepoPath(id, itemState.Kind, extension)
		if err != nil {
			return err
		}
		if err := check.requireOwnName(id, repoPath, nil); err != nil {
			return err
		}
	}
	return nil
}

// newFileCheck decides, for one call, which new files of the DAG directory
// git sync lists, and whether they may be published. It decides each file
// once, and reads the rules of the DAG directory and the names of the branch
// when it first needs them. The caller holds mu.
type newFileCheck struct {
	s *serviceImpl
	// publish makes readLocalItem refuse, with the reason, a new file that git
	// sync does not list. A read leaves such a file out.
	publish bool
	rules   *dagfiles.Rules
	// reasons holds what unlisted decided, by the path of the file.
	reasons map[string]string
	names   map[string][]string
}

// unlisted returns why git sync does not list the file of the untracked item
// id of kind, whose file has extension: a .gitignore ignores it, it is hidden,
// or it belongs to another namespace or to the library. It returns "" for a
// listed file, and for a file outside the DAG directory, which other scans
// list.
func (c *newFileCheck) unlisted(ctx context.Context, id string, kind SyncItemKind, extension string) (string, error) {
	if !isDAGDirKind(kind) {
		return "", nil
	}
	filePath, err := c.s.safeItemFilePath(id, kind, extension)
	if err != nil {
		return "", err
	}
	if reason, ok := c.reasons[filePath]; ok {
		return reason, nil
	}
	reason, err := c.classify(ctx, filePath)
	if err != nil {
		return "", err
	}
	if c.reasons == nil {
		c.reasons = map[string]string{}
	}
	c.reasons[filePath] = reason
	return reason, nil
}

// classify returns why git sync does not list the file at filePath in the DAG
// directory, as unlisted does.
func (c *newFileCheck) classify(ctx context.Context, filePath string) (string, error) {
	if c.rules == nil {
		rules, err := dagfiles.New(c.s.dagsDir, c.s.gitClient.repoPath, c.s.cfg.Path)
		if err != nil {
			return "", err
		}
		c.rules = rules
	}
	rel, err := filepath.Rel(c.s.dagsDir, filePath)
	if err != nil {
		return "", err
	}
	// A link is hidden. A file that is gone fails the read that follows.
	var mode fs.FileMode
	if info, err := os.Lstat(filePath); err == nil {
		mode = info.Mode()
	}
	rel = filepath.ToSlash(rel)
	switch c.rules.Classify(rel, mode) {
	case dagfiles.Listed:
	case dagfiles.Ignored:
		return "a .gitignore ignores it", nil
	case dagfiles.Hidden:
		return "it is hidden", nil
	}
	elsewhere, err := c.s.ownedElsewhere(ctx, rel)
	if err != nil || !elsewhere {
		return "", err
	}
	return "it belongs to another namespace or to the library", nil
}

// requireListed refuses to publish the untracked item id of kind, whose file
// has extension, when git sync does not list the file, and says why. The next
// status then looks for new files again.
func (c *newFileCheck) requireListed(ctx context.Context, id string, kind SyncItemKind, extension string) error {
	reason, err := c.unlisted(ctx, id, kind, extension)
	if err != nil || reason == "" {
		return err
	}
	return c.refuse(id, kind, extension, reason)
}

// refuse returns the refusal to publish the untracked item id of kind, whose
// file has extension and which git sync does not list for reason. The next
// status then looks for new files again.
func (c *newFileCheck) refuse(id string, kind SyncItemKind, extension, reason string) error {
	repoPath, err := c.s.safeItemRepoPath(id, kind, extension)
	if err != nil {
		return err
	}
	c.s.forgetNewFiles()
	return &ValidationError{Field: id, Message: fmt.Sprintf("cannot publish %s: %s, so git sync does not list it", repoPath, reason)}
}

// namesInBranch maps the item IDs of the files of the branch, in lower case,
// to the paths of those files in the repository.
func (s *serviceImpl) namesInBranch() (map[string][]string, error) {
	tracked, err := s.trackedItemRepoPaths()
	if err != nil {
		return nil, err
	}
	names := make(map[string][]string, len(tracked))
	for id, paths := range tracked {
		name := strings.ToLower(id)
		names[name] = append(names[name], paths...)
	}
	return names, nil
}

// requireOwnName refuses to add the file of the untracked item id at repoPath
// while the branch has another file of its name: one of the same item ID,
// also in another case. A pull fails while the branch has both. replaced holds
// the paths that the same commit removes. The caller has opened the clone.
func (c *newFileCheck) requireOwnName(id, repoPath string, replaced []string) error {
	if c.names == nil {
		names, err := c.s.namesInBranch()
		if err != nil {
			return err
		}
		c.names = names
	}
	paths := c.names[strings.ToLower(id)]
	if slices.Contains(paths, repoPath) {
		return nil
	}
	for _, other := range paths {
		if !slices.Contains(replaced, other) {
			return &ValidationError{Field: id, Message: fmt.Sprintf(
				"cannot publish %s: its name is taken by %s in the branch, and a pull fails while the branch has both; rename one of them",
				repoPath, other)}
		}
	}
	return nil
}

// executableFile reports whether the file of an item of kind, with mode and
// the sync state recorded, or nil, is executable. Where file modes keep no
// execute bit, as on Windows, a file keeps the bit it was last synced with,
// and a new one is executable when it starts with #!, which startsWithShebang
// reports.
func executableFile(kind SyncItemKind, recorded *SyncItemState, mode os.FileMode, startsWithShebang func() bool) bool {
	switch {
	case !isFileKind(kind):
		return false
	case runtime.GOOS != "windows":
		return isExecutable(mode)
	case recorded == nil || recorded.Status == StatusUntracked:
		return startsWithShebang()
	default:
		return recorded.LastSyncedExecutable
	}
}

// hasShebang returns a func that reports whether content starts with #!.
func hasShebang(content []byte) func() bool {
	return func() bool { return bytes.HasPrefix(content, shebang) }
}

// fileStartsWithShebang reports whether the file at filePath in baseDir starts
// with #!.
func fileStartsWithShebang(baseDir, filePath string) bool {
	file, err := safeOpenFileWithinBase(baseDir, filePath)
	if err != nil {
		return false
	}
	defer func() {
		_ = file.Close()
	}()
	head := make([]byte, len(shebang))
	_, err = io.ReadFull(file, head)
	return err == nil && bytes.Equal(head, shebang)
}
