// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentturn

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/agentcli"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
)

// Files names what a turn leaves in the folders of its CLI, which the end of
// the turn removes. The conversation adapter of the CLI tells the files of
// the conversation, those that the CLI adds during the turn included.
type Files struct {
	// CLI is the name of the built-in CLI.
	CLI string `json:"cli"`
	// Conversation is the ID of the conversation, or "" in the first turn
	// of a CLI that chooses the ID itself.
	Conversation string `json:"conversation,omitempty"`
	// Dir and StateDir are those of agentcli.Placement.
	Dir      string `json:"dir"`
	StateDir string `json:"stateDir,omitempty"`
	// AttemptDir is the private folder of the attempt that holds Dir, or ""
	// for a Dir that outlives the attempt. The whole folder is the turn's.
	AttemptDir string `json:"attemptDir,omitempty"`
	// Made is the topmost folder of Dir, Dir included, that the turn makes,
	// or "" when Dir was there. Begin sets it.
	Made string `json:"made,omitempty"`
}

// errLinked refuses to remove files through a folder that a link replaced.
var errLinked = errors.New("a link replaced the folder or one above it")

// resolved returns f with every link of its folders resolved, so that a link
// that replaces one of them later shows, and with Made.
func (f Files) resolved() (Files, error) {
	for _, dir := range []*string{&f.Dir, &f.StateDir, &f.AttemptDir} {
		if *dir == "" {
			continue
		}
		var err error
		if *dir, err = realPath(*dir); err != nil {
			return f, err
		}
	}
	f.Made = missingFolder(f.Dir)
	return f, nil
}

// realPath returns the absolute path of dir with every link resolved. The
// folders at its end that do not exist keep their names.
func realPath(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	missing := missingFolder(dir)
	if missing == "" {
		return filepath.EvalSymlinks(dir)
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(missing))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(filepath.Dir(missing), dir)
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, rel), nil
}

// missingFolder returns the topmost folder of the path dir, dir included,
// that does not exist, or "" when dir exists.
func missingFolder(dir string) string {
	missing := ""
	for {
		if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
			return missing
		}
		missing = dir
		parent := filepath.Dir(dir)
		if parent == dir {
			return missing
		}
		dir = parent
	}
}

// openRoot opens dir, a folder that resolved returned, or returns nil when it
// does not exist.
func openRoot(dir string) (*os.Root, error) {
	resolved, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if resolved != dir {
		return nil, fmt.Errorf("%s: %w", dir, errLinked)
	}
	return os.OpenRoot(dir)
}

// remove removes what f names. It leaves every folder of Dir when Dir is shared
// with another turn.
func (f Files) remove(shared bool) error {
	if f.AttemptDir != "" {
		return f.removeAttemptDir()
	}
	if err := f.removeConversation(shared); err != nil {
		return err
	}
	if !shared {
		f.removeMadeFolders()
	}
	return nil
}

// removeAttemptDir removes the private folder of the attempt, also when a
// process left a folder in it that its owner cannot write or read.
func (f Files) removeAttemptDir() error {
	root, err := openRoot(filepath.Dir(f.AttemptDir))
	if root == nil {
		return err
	}
	defer func() { _ = root.Close() }()
	name := filepath.Base(f.AttemptDir)
	if fileutil.RemoveAllInRoot(root, name) == nil {
		return nil
	}
	// WalkDir passes each folder to the func before it reads the folder.
	_ = fs.WalkDir(root.FS(), name, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			_ = root.Chmod(filepath.FromSlash(path), turnDirMode)
		}
		return nil
	})
	if err := fileutil.RemoveAllInRoot(root, name); err != nil {
		return fmt.Errorf("the folder of the attempt was not removed: %w", err)
	}
	return nil
}

// removeConversation removes the files of the conversation and the session
// state that no turn keeps.
func (f Files) removeConversation(shared bool) error {
	if f.Conversation == "" {
		// The CLI chooses the ID, so no file names one before the CLI ran,
		// and a turn that learned none holds no file that Dagu can tell.
		return nil
	}
	cli, ok := agentcli.Lookup(f.CLI)
	if !ok || cli.Conversation == nil {
		return fmt.Errorf("the CLI %q of the turn holds no conversation", f.CLI)
	}
	return errors.Join(f.removeFiles(cli.Conversation, shared), f.removeState(cli.Conversation))
}

// removeFiles removes the files of the conversation from Dir, and, unless Dir is
// shared, each folder that they leave empty. It never follows a link: the
// adapter lists regular files alone.
func (f Files) removeFiles(adapter *agentcli.Conversation, shared bool) error {
	root, err := openRoot(f.Dir)
	if root == nil {
		return err
	}
	defer func() { _ = root.Close() }()
	names, err := adapter.Files(root.FS(), f.Conversation)
	if err != nil {
		return fmt.Errorf("list the files of the conversation in %s: %w", f.Dir, err)
	}
	var errs []error
	folders := map[string]bool{}
	for _, name := range names {
		if err := fileutil.RemoveInRoot(root, filepath.FromSlash(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
		for dir := path.Dir(name); dir != "." && !shared; dir = path.Dir(dir) {
			folders[dir] = true
		}
	}
	// The deepest folder goes first. One that holds another file stays.
	deepest := slices.SortedFunc(maps.Keys(folders), func(a, b string) int {
		return strings.Count(b, "/") - strings.Count(a, "/")
	})
	for _, dir := range deepest {
		_ = fileutil.RemoveInRoot(root, filepath.FromSlash(dir))
	}
	if len(errs) > 0 {
		return fmt.Errorf("the files of the conversation in %s were not all removed: %w", f.Dir, errors.Join(errs...))
	}
	return nil
}

// removeState removes the folders of the session state that no turn keeps.
// It never follows a link: a link in place of a folder is removed, not the
// folder that it names.
func (f Files) removeState(adapter *agentcli.Conversation) error {
	if adapter.Discard == nil || f.StateDir == "" {
		return nil
	}
	root, err := openRoot(f.StateDir)
	if root == nil {
		return err
	}
	defer func() { _ = root.Close() }()
	var errs []error
	for _, dir := range adapter.Discard(f.Conversation) {
		dir = filepath.FromSlash(dir)
		// A folder that a link holds is not the CLI's own, and RemoveAll
		// would follow the link.
		linked, err := linkAbove(root, dir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if linked {
			continue
		}
		if err := fileutil.RemoveAllInRoot(root, dir); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("the session state in %s was not all removed: %w", f.StateDir, errors.Join(errs...))
	}
	return nil
}

// removeMadeFolders removes the folders that the turn made for its files,
// the deepest first. It stops at the first one that is not empty, which
// the CLI or a turn of another step still uses.
func (f Files) removeMadeFolders() {
	if f.Made == "" {
		return
	}
	base := filepath.Dir(f.Made)
	rel, err := filepath.Rel(base, f.Dir)
	if err != nil {
		return
	}
	root, err := openRoot(base)
	if root == nil || err != nil {
		return
	}
	defer func() { _ = root.Close() }()
	for ; rel != "."; rel = filepath.Dir(rel) {
		if err := fileutil.RemoveInRoot(root, rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return
		}
	}
}

// linkAbove reports whether a folder above name in root is a link.
func linkAbove(root *os.Root, name string) (bool, error) {
	for dir := filepath.Dir(name); dir != "."; dir = filepath.Dir(dir) {
		info, err := root.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return true, nil
		}
	}
	return false, nil
}
