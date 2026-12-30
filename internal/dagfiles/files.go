// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagfiles

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
)

// The functions below take a path relative to the DAG directory dir, with
// slashes. None of them leaves dir, also when a folder in it is swapped for
// a symbolic link meanwhile, and each refuses a path through a link, which
// Classify hides. dir itself may be a link.

var (
	// ErrInvalidPath reports a path that is empty, not clean, or leaves the
	// DAG directory.
	ErrInvalidPath = errors.New("not a clean path inside the DAG directory")
	// ErrLink reports a path that is, or goes through, a symbolic link.
	ErrLink = errors.New("is a symbolic link or goes through one")
	// ErrNotFile reports a path that names a folder or a special file.
	ErrNotFile = errors.New("is not a file")
	// ErrNotDir reports a path that names a file where a folder is needed.
	ErrNotDir = errors.New("is not a folder")
	// ErrConflict reports a file that is not the one that the caller read.
	ErrConflict = errors.New("the file changed since it was read")
	// ErrSpelling reports a path that reaches an entry under another
	// spelling than its name on disk, as a file system that ignores case
	// allows.
	ErrSpelling = errors.New("is spelled otherwise on disk")
)

// conflict is an error that wraps ErrConflict and says what to do.
type conflict string

func (c conflict) Error() string { return string(c) }

func (c conflict) Is(target error) bool { return target == ErrConflict }

const (
	// newFileMode is the mode of a new file, as of a file that Git sync
	// pulls.
	newFileMode fs.FileMode = 0o600
	// newDirMode is the mode of a folder made for a new file.
	newDirMode fs.FileMode = 0o750
)

// Entry is a file or folder in a folder of a DAG directory.
type Entry struct {
	Name string
	// Mode is the mode of the entry itself, not of what a link points to.
	Mode fs.FileMode
	// Size is the size of a file in bytes.
	Size int64
}

// File is a file of a DAG directory as it was read.
type File struct {
	// Content is the text of the file, or nil for a file over the limit of
	// Read or one that is not UTF-8 text.
	Content []byte
	// Hash is the lowercase hex SHA-256 of the file.
	Hash string
	Size int64
}

// CheckPath returns ErrInvalidPath unless rel is a clean, non-empty path
// that stays inside the DAG directory, with no separator but "/".
func CheckPath(rel string) error {
	if rel == "" || path.Clean(rel) != rel || !filepath.IsLocal(filepath.FromSlash(rel)) ||
		filepath.Separator != '/' && strings.ContainsRune(rel, filepath.Separator) {
		return fmt.Errorf("%q %w", rel, ErrInvalidPath)
	}
	return nil
}

// CheckExisting returns an error unless each part of rel that exists in dir
// is spelled as its name on disk and is no symbolic link, and each but the
// last is a folder. The error for another spelling wraps ErrSpelling and
// names the path on disk. A path that passes is the only one of its entry.
func CheckExisting(dir, rel string) error {
	if err := CheckPath(rel); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	// A file system that tells names apart by case has a name for each
	// entry, as far as letters go.
	exact := !fileutil.IsCaseInsensitiveFS(filepath.Join(dir, filepath.FromSlash(rel)))
	parts := strings.Split(rel, "/")
	for i := range parts {
		info, err := root.Lstat(filepath.FromSlash(strings.Join(parts[:i+1], "/")))
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if err != nil {
			return err
		}
		if !exact {
			if parts[i], err = diskName(root, parts[:i], parts[i], info); err != nil {
				return err
			}
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			return fmt.Errorf("%s %w", strings.Join(parts[:i+1], "/"), ErrLink)
		case i < len(parts)-1 && !info.IsDir():
			return fmt.Errorf("%s %w", strings.Join(parts[:i+1], "/"), ErrNotDir)
		}
	}
	if onDisk := strings.Join(parts, "/"); onDisk != rel {
		return fmt.Errorf("%s %w, as %s; use that path", rel, ErrSpelling, onDisk)
	}
	return nil
}

// diskName returns the name on disk of the entry of info in the folder at
// parent in root, which name reaches.
func diskName(root *os.Root, parent []string, name string, info fs.FileInfo) (string, error) {
	folder, err := fileutil.OpenInRoot(root, filepath.FromSlash(path.Join(append([]string{"."}, parent...)...)))
	if err != nil {
		return "", err
	}
	defer func() { _ = folder.Close() }()
	names, err := folder.Readdirnames(-1)
	if err != nil || slices.Contains(names, name) {
		return name, err
	}
	for _, other := range names {
		otherInfo, err := root.Lstat(filepath.FromSlash(path.Join(append(slices.Clone(parent), other)...)))
		if err == nil && os.SameFile(info, otherInfo) {
			return other, nil
		}
	}
	return name, nil
}

// ReadDir returns the entries of the folder at rel in dir, "" for dir
// itself, in no particular order.
func ReadDir(dir, rel string) ([]Entry, error) {
	if rel != "" {
		if err := CheckPath(rel); err != nil {
			return nil, err
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	name := "."
	if rel != "" {
		if err := checkFolders(root, rel); err != nil {
			return nil, err
		}
		name = filepath.FromSlash(rel)
	}
	folder, err := fileutil.OpenInRoot(root, name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = folder.Close() }()
	dirEntries, err := folder.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	entries := make([]Entry, 0, len(dirEntries))
	for _, dirEntry := range dirEntries {
		info, err := dirEntry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue // Removed since the folder was read.
		}
		if err != nil {
			return nil, err
		}
		entries = append(entries, Entry{Name: dirEntry.Name(), Mode: info.Mode(), Size: info.Size()})
	}
	return entries, nil
}

// Read reads the file at rel in dir. It keeps the content of a file of at
// most limit bytes that is UTF-8 text.
func Read(dir, rel string, limit int64) (File, error) {
	if err := CheckPath(rel); err != nil {
		return File{}, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return File{}, err
	}
	defer func() { _ = root.Close() }()
	if _, err := lstatFile(root, rel); err != nil {
		return File{}, err
	}
	head := &headWriter{limit: limit, buf: []byte{}}
	hash, size, err := hashFile(root, rel, head)
	if err != nil {
		return File{}, err
	}
	file := File{Hash: hash, Size: size}
	if !head.over && utf8.Valid(head.buf) && bytes.IndexByte(head.buf, 0) < 0 {
		file.Content = head.buf
	}
	return file, nil
}

// Write replaces the file at rel in dir with content when the file has the
// SHA-256 hash, or creates it, and the folders above it, when hash is empty
// and no file is there. Otherwise it returns an error that wraps
// ErrConflict, also for a hash of a file that is gone. It reports whether it
// created the file.
//
// The file keeps its mode, and becomes executable where it is readable when
// content starts with "#!". A reader sees the old file or the new one, also
// after a crash, and never a temporary file that a scan of the directory
// takes for a file of its own. The caller holds the lock of the file.
func Write(dir, rel string, content []byte, hash string) (created bool, err error) {
	if err := CheckPath(rel); err != nil {
		return false, err
	}
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) && hash == "" {
		// A namespace may have no DAG directory yet.
		if err = os.MkdirAll(dir, newDirMode); err == nil {
			root, err = os.OpenRoot(dir)
		}
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, deleted(rel)
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = root.Close() }()
	mode := newFileMode
	info, err := lstatFile(root, rel)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if hash != "" {
			return false, deleted(rel)
		}
		if parent := path.Dir(rel); parent != "." {
			if err := makeFolders(root, dir, parent); err != nil {
				return false, err
			}
		}
		created = true
	case err != nil:
		return false, err
	default:
		if err := checkHash(root, rel, hash, "replace"); err != nil {
			return false, err
		}
		mode = info.Mode().Perm()
	}
	if bytes.HasPrefix(content, []byte("#!")) {
		mode |= (mode & 0o444) >> 2
	}
	if err := replaceFile(root, rel, content, mode); err != nil {
		return false, err
	}
	return created, fileutil.SyncDir(filepath.Join(dir, filepath.FromSlash(path.Dir(rel))))
}

// Remove removes the file at rel in dir when it has the SHA-256 hash, and
// otherwise returns an error that wraps ErrConflict. It leaves the folders
// above the file, also an empty one. The caller holds the lock of the file.
func Remove(dir, rel, hash string) error {
	if err := CheckPath(rel); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if _, err := lstatFile(root, rel); err != nil {
		return err
	}
	if err := checkHash(root, rel, hash, "delete"); err != nil {
		return err
	}
	if err := fileutil.RemoveInRoot(root, filepath.FromSlash(rel)); err != nil {
		return err
	}
	return fileutil.SyncDir(filepath.Join(dir, filepath.FromSlash(path.Dir(rel))))
}

// deleted returns the conflict of a save with the hash of the file at rel,
// which is gone.
func deleted(rel string) error {
	return conflict(rel + " was deleted since it was read; save it without a hash to create it again")
}

// checkHash returns an error that wraps ErrConflict unless the file at rel
// has the SHA-256 hash. verb names the change, for the message.
func checkHash(root *os.Root, rel, hash, verb string) error {
	if hash == "" {
		return conflict(fmt.Sprintf("%s exists; read it and send its hash to %s it", rel, verb))
	}
	actual, _, err := hashFile(root, rel, io.Discard)
	if err != nil {
		return err
	}
	if actual != hash {
		return conflict(fmt.Sprintf("%s changed since it was read: its sha256 is %s, not %s; read it again and redo the change", rel, actual, hash))
	}
	return nil
}

// hashFile returns the SHA-256 and the size of the file at rel, and copies
// the file to w.
func hashFile(root *os.Root, rel string, w io.Writer) (string, int64, error) {
	file, err := fileutil.OpenInRoot(root, filepath.FromSlash(rel))
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = file.Close() }()
	sum := sha256.New()
	size, err := io.Copy(io.MultiWriter(sum, w), file)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(sum.Sum(nil)), size, nil
}

// replaceFile writes content with mode to a temporary file beside rel,
// syncs it, and renames it over rel. The temporary name is hidden and ends
// in .tmp.<digits>, so no scan of the directory takes it for a DAG, a skill,
// or a new file, also when a crash leaves it behind.
func replaceFile(root *os.Root, rel string, content []byte, mode fs.FileMode) error {
	target := filepath.FromSlash(rel)
	temp := filepath.Join(filepath.Dir(target), fmt.Sprintf(".dagu-file.tmp.%d", rand.Uint64())) //nolint:gosec // the name of a temporary file, not a secret
	file, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = file.Write(content)
	if err == nil {
		// The umask narrows the mode given at creation.
		err = file.Chmod(mode)
	}
	if err == nil {
		err = fileutil.Sync(file)
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = fileutil.RenameInRoot(root, temp, target)
	}
	if err != nil {
		_ = fileutil.RemoveInRoot(root, temp)
	}
	return err
}

// lstatFile returns the information of the regular file at rel after
// checking the folders above it.
func lstatFile(root *os.Root, rel string) (fs.FileInfo, error) {
	if parent := path.Dir(rel); parent != "." {
		if err := checkFolders(root, parent); err != nil {
			return nil, err
		}
	}
	info, err := root.Lstat(filepath.FromSlash(rel))
	switch {
	case err != nil:
		return nil, err
	case info.Mode()&fs.ModeSymlink != 0:
		return nil, fmt.Errorf("%s %w", rel, ErrLink)
	case !info.Mode().IsRegular():
		return nil, fmt.Errorf("%s %w", rel, ErrNotFile)
	}
	return info, nil
}

// checkFolders returns an error unless each folder of rel, down to rel
// itself, is a folder and no link.
func checkFolders(root *os.Root, rel string) error {
	return walkFolders(root, rel, func(string) error { return nil })
}

// makeFolders makes the folders of rel that are missing in root, which is
// dir, down to rel itself. It syncs the folder that holds each, so a crash
// keeps them.
func makeFolders(root *os.Root, dir, rel string) error {
	return walkFolders(root, rel, func(folder string) error {
		err := root.Mkdir(filepath.FromSlash(folder), newDirMode)
		if errors.Is(err, fs.ErrExist) {
			return checkFolder(root, folder)
		}
		if err != nil {
			return err
		}
		return fileutil.SyncDir(filepath.Join(dir, filepath.FromSlash(path.Dir(folder))))
	})
}

// walkFolders checks each folder of rel from the top, and calls missing for
// one that is not there.
func walkFolders(root *os.Root, rel string, missing func(folder string) error) error {
	segments := strings.Split(rel, "/")
	for i := range segments {
		folder := strings.Join(segments[:i+1], "/")
		err := checkFolder(root, folder)
		if errors.Is(err, fs.ErrNotExist) {
			err = missing(folder)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// checkFolder returns an error unless folder is a folder and no link.
func checkFolder(root *os.Root, folder string) error {
	info, err := root.Lstat(filepath.FromSlash(folder))
	switch {
	case err != nil:
		return err
	case info.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("%s %w", folder, ErrLink)
	case !info.IsDir():
		return fmt.Errorf("%s %w", folder, ErrNotDir)
	}
	return nil
}

// headWriter keeps the first limit bytes written to it, and notes whether
// more came.
type headWriter struct {
	limit int64
	buf   []byte
	over  bool
}

func (w *headWriter) Write(p []byte) (int, error) {
	if room := w.limit - int64(len(w.buf)); int64(len(p)) > room {
		w.over = true
		w.buf = nil
		w.limit = 0
		return len(p), nil
	}
	w.buf = append(w.buf, p...)
	return len(p), nil
}
