// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package fileutil

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// Common errors for file operations
var (
	ErrUnexpectedEOF         = errors.New("unexpected end of input after escape character")
	ErrUnknownEscapeSequence = errors.New("unknown escape sequence")
)

// Errors of Windows that a look at a path can return.
const (
	errorBadNetPath = syscall.Errno(53)
	errorDirectory  = syscall.Errno(267)
)

// IsAbsent reports whether err, from a look at a path, says that nothing is
// there: the path does not exist, or a parent of it is a file. On Windows,
// the latter is ERROR_DIRECTORY, which syscall.ENOTDIR does not match. A
// network path that cannot be reached, ERROR_BAD_NETPATH, is not absent,
// although it matches fs.ErrNotExist.
func IsAbsent(err error) bool {
	if runtime.GOOS == "windows" {
		if errors.Is(err, errorBadNetPath) {
			return false
		}
		if errors.Is(err, errorDirectory) {
			return true
		}
	}
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// IsDir returns true if path is a directory.
func IsDir(path string) bool {
	stat, err := os.Stat(path)
	if err != nil {
		return false
	}
	return stat.IsDir()
}

// FileExists reports whether a file or directory exists at path. It reports
// false only when the path is missing; any other error, such as a denied
// permission, counts as existing.
func FileExists(path string) bool {
	_, err := os.Stat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

// IsFile reports whether the named path exists and is a regular file.
// It returns false if the path does not exist or if an error occurs while obtaining file info.
func IsFile(path string) bool {
	stat, err := os.Stat(path)
	if err != nil {
		return false
	}
	return stat.Mode().IsRegular()
}

// OpenOrCreateFile opens or creates the named file for appending with synchronous I/O and sets permissions to 0600.
// It returns the opened *os.File or a non-nil error if the operation fails.
func OpenOrCreateFile(filepath string) (*os.File, error) {
	return openOrCreateFile(filepath, SyncWritesFlag())
}

// SyncWritesFlag returns the open flag that makes each write reach stable
// storage before it returns: os.O_SYNC, or none in test binaries, as Sync
// does nothing there.
func SyncWritesFlag() int {
	if skipSync {
		return 0
	}
	return os.O_SYNC
}

// OpenOrCreateFileWithoutSync opens or creates the named file for appending using OS buffering and sets permissions to 0600.
// Writes are visible to readers, but callers must call Sync when durable persistence is required.
func OpenOrCreateFileWithoutSync(filepath string) (*os.File, error) {
	return openOrCreateFile(filepath, 0)
}

// OpenOrCreateFileForRandomWrite opens or creates a file for writes at explicit offsets.
func OpenOrCreateFileForRandomWrite(filepath string) (*os.File, error) {
	return openFileWithFlags(filepath, os.O_CREATE|os.O_WRONLY)
}

func openOrCreateFile(filepath string, extraFlags int) (*os.File, error) {
	return openFileWithFlags(filepath, os.O_CREATE|os.O_WRONLY|os.O_APPEND|extraFlags)
}

func openFileWithFlags(filepath string, flags int) (*os.File, error) {
	var file *os.File
	err := retryWindowsFileOp(func() error {
		opened, err := os.OpenFile(filepath, flags, 0600) // nolint:gosec
		if err != nil {
			return err
		}
		file = opened
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create/open log file %s: %w", filepath, err)
	}

	return file, nil
}

// MustTempDir returns temporary directory.
// This function is used only for testing.
func MustTempDir(pattern string) string {
	t, err := os.MkdirTemp("", pattern)
	if err != nil {
		panic(err)
	}
	return t
}

// TruncString truncates string to max length.
func TruncString(val string, max int) string {
	if len(val) > max {
		return val[:max]
	}
	return val
}

const (
	yamlExtension = ".yaml"
	ymlExtension  = ".yml"
)

// ValidYAMLExtensions contains valid YAML extensions.
var ValidYAMLExtensions = []string{yamlExtension, ymlExtension}

// IsYAMLFile checks if a file has a valid YAML extension (.yaml or .yml).
// The extension match is case-insensitive. Returns false for empty strings
// or files without extensions.
func IsYAMLFile(filename string) bool {
	if filename == "" {
		return false
	}
	return slices.Contains(ValidYAMLExtensions, strings.ToLower(filepath.Ext(filename)))
}

// TrimYAMLFileExtension trims the .yml or .yaml extension from a filename.
// The extension match is case-insensitive.
func TrimYAMLFileExtension(filename string) string {
	if filename == "" {
		return ""
	}

	ext := filepath.Ext(filename)
	switch strings.ToLower(ext) {
	case ymlExtension, yamlExtension:
		return strings.TrimSuffix(filename, ext)
	default:
		return filename
	}
}

// IsFileWithExtension is a more generic function that checks if a file
// has any of the provided extensions.
func IsFileWithExtension(filename string, validExtensions []string) bool {
	if filename == "" || len(validExtensions) == 0 {
		return false
	}
	return slices.Contains(validExtensions, filepath.Ext(filename))
}

// EnsureYAMLExtension adds .yaml extension if not present
// if it has .yml extension, replace it with .yaml
func EnsureYAMLExtension(filename string) string {
	if filename == "" {
		return ""
	}

	ext := filepath.Ext(filename)
	switch strings.ToLower(ext) {
	case ymlExtension, yamlExtension:
		return filename

	default:
		return filename + yamlExtension
	}
}

// ResolvePath resolves a path to an absolute path.
// It handles empty paths, tilde expansion, environment variables,
// and converts to an absolute path.
func ResolvePath(path string) (string, error) {
	path = strings.TrimSpace(path)

	// Handle empty path case
	if path == "" {
		return "", nil
	}

	// Expand environment variables
	path = os.ExpandEnv(path)

	// Expand tilde to user's home directory
	path, err := ExpandHomeDir(path)
	if err != nil {
		return "", err
	}

	// Convert to absolute path
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("failed to get absolute path: %w", err)
	}

	// Clean the path
	cleanPath := filepath.Clean(absPath)

	return cleanPath, nil
}

// ExpandHomeDir expands a leading "~" or "~/..." to the current user's home
// directory. The shell-style "~name" form is rejected because Go offers no
// portable way to resolve another user's home directory. A "~" anywhere else
// in the path is left untouched.
func ExpandHomeDir(path string) (string, error) {
	if !strings.HasPrefix(path, "~") {
		return path, nil
	}
	if len(path) > 1 && path[1] != '/' && path[1] != '\\' {
		return "", fmt.Errorf("cannot expand %q: ~name refers to another user's home directory, which is not supported", path)
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get user home directory: %w", err)
	}
	// Both separators are accepted after "~"; strip them so a path like
	// ~\dotenv does not join the backslash into the filename on Unix.
	return filepath.Join(homeDir, strings.TrimLeft(path[1:], `/\`)), nil
}

// ResolvePathOrBlank works like ResolvePath but returns original path on error.
// Useful when you're confident the path resolution will succeed.
func ResolvePathOrBlank(path string) string {
	resolvedPath, err := ResolvePath(path)
	if err != nil {
		log.Println("Failed to resolve path:", err)
		return path
	}
	return resolvedPath
}

// CreateTempDAGFile creates a temporary file with DAG YAML content.
// The file is created in {os.TempDir()}/dagu/{subDir}/ with pattern {dagName}-*.yaml.
// Additional YAML documents can be appended by providing extraDocs.
// Returns the path to the created file or an error.
func CreateTempDAGFile(subDir, dagName string, yamlData []byte, extraDocs ...[]byte) (string, error) {
	// Create a temporary directory if it doesn't exist
	tempDir := filepath.Join(os.TempDir(), "dagu", subDir)
	if err := os.MkdirAll(tempDir, 0750); err != nil {
		return "", fmt.Errorf("failed to create temp directory: %w", err)
	}

	// Cap prefix so basename (without .yaml) stays within the 40-char DAG name
	// limit. os.CreateTemp replaces '*' with up to 10 random digits, plus the
	// '-' separator we add = 11 chars of overhead.
	const maxTempPrefix = 29 // 40 (DAGNameMaxLen) - 11 (separator + random suffix)
	patternName := strings.TrimSpace(dagName)
	if patternName != "" {
		patternName = filepath.Base(patternName)
		if IsYAMLFile(patternName) {
			patternName = strings.TrimSuffix(patternName, filepath.Ext(patternName))
		}
	}
	if patternName == "" {
		patternName = "dag"
	}
	pattern := fmt.Sprintf("%s-*.yaml", TruncString(patternName, maxTempPrefix))
	tempFile, err := os.CreateTemp(tempDir, pattern)
	if err != nil {
		return "", fmt.Errorf("failed to create temp file: %w", err)
	}

	tempFileName := tempFile.Name()
	writeErr := func() error {
		defer func() { _ = tempFile.Close() }()

		// Write the primary YAML data
		if _, err := tempFile.Write(yamlData); err != nil {
			return err
		}

		// Write additional YAML documents if provided
		lastData := yamlData
		for _, doc := range extraDocs {
			// Ensure previous data ends with newline before adding separator
			// YAML spec requires document separator to start on its own line
			if len(lastData) > 0 && lastData[len(lastData)-1] != '\n' {
				if _, err := tempFile.WriteString("\n"); err != nil {
					return err
				}
			}
			if _, err := tempFile.WriteString("---\n"); err != nil {
				return err
			}
			if _, err := tempFile.Write(doc); err != nil {
				return err
			}
			lastData = doc
		}
		return nil
	}()

	if writeErr != nil {
		_ = os.Remove(tempFileName)
		return "", fmt.Errorf("failed to write YAML data: %w", writeErr)
	}

	return tempFileName, nil
}

// WriteFileAtomic durably replaces filePath with data. Once it returns nil,
// the destination contains the complete new contents after a process or host
// crash, provided the underlying filesystem honors fsync.
func WriteFileAtomic(filePath string, data []byte, perm os.FileMode) error {
	return writeFileAtomic(filePath, data, perm, os.CreateTemp, true, nil)
}

// WriteFileAtomicChecked writes filePath as WriteFileAtomic does, or as
// WriteFileAtomicExclusive does when exclusive is true, and calls check
// once the new contents are written and synced, right before they become
// visible. An error of check removes them and leaves filePath as it was.
// createTemp is as for WriteFileAtomicNoDirSync.
func WriteFileAtomicChecked(filePath string, data []byte, perm os.FileMode, exclusive bool, createTemp CreateTempFunc, check func() error) error {
	if exclusive {
		return writeFileAtomicExclusive(filePath, data, perm, createTemp, check)
	}
	return writeFileAtomic(filePath, data, perm, createTemp, true, check)
}

// CreateTempFunc creates a temporary file the way os.CreateTemp does.
type CreateTempFunc func(dir, pattern string) (*os.File, error)

// WriteFileAtomicNoDirSync replaces filePath with data like WriteFileAtomic,
// but does not fsync the parent directory. The new contents are synced to
// disk before the rename, so a reader never sees a partial file, but after a
// host crash the old file may still be there. Use it for data that is
// rewritten often and can be rebuilt, such as a heartbeat. createTemp creates
// the temporary file in the destination directory; pass os.CreateTemp unless a
// caller needs to wrap it.
func WriteFileAtomicNoDirSync(filePath string, data []byte, perm os.FileMode, createTemp CreateTempFunc) error {
	return writeFileAtomic(filePath, data, perm, createTemp, false, nil)
}

func writeFileAtomic(filePath string, data []byte, perm os.FileMode, createTemp CreateTempFunc, syncParentDir bool, check func() error) error {
	dir := filepath.Dir(filePath)
	base := filepath.Base(filePath)

	tempPath, err := writeSyncedTempFile(dir, base, data, perm, createTemp)
	if err != nil {
		return err
	}

	// A retried rename checks again, so a check that fails while a sharing
	// violation delays it stops the write.
	attempt, rejected := checkedAttempt(check, func() error { return replaceFileOp(tempPath, filePath) })
	if err := retryWindowsFileOp(attempt); err != nil {
		_ = Remove(tempPath)
		if *rejected != nil {
			return *rejected
		}
		return fmt.Errorf("failed to rename %s to %s: %w", tempPath, filePath, err)
	}
	if !syncParentDir {
		return nil
	}
	if err := SyncDir(dir); err != nil {
		return fmt.Errorf("failed to sync directory %s: %w", dir, err)
	}
	return nil
}

// ReplaceFileDurable replaces target with source and persists the directory entry change.
func ReplaceFileDurable(source, target string) error {
	if err := ReplaceFile(source, target); err != nil {
		return err
	}
	return SyncDir(filepath.Dir(target))
}

// SyncDir persists directory entry changes where the platform requires it.
func SyncDir(path string) error {
	if skipSync {
		return nil
	}
	return syncDirOp(path)
}

// syncDirOp is the platform directory-sync implementation; tests replace it
// via OnSyncDirForTest to observe synced directories.
var syncDirOp = syncDir

// OnSyncDirForTest makes SyncDir call fn instead of syncing for the rest of
// the test, even though test binaries normally skip fsync. It changes how the
// whole process syncs, so a test that calls it must not run in parallel.
func OnSyncDirForTest(t *testing.T, fn func(path string) error) {
	t.Helper()
	prevSkip := skipSync
	prevOp := syncDirOp
	skipSync = false
	syncDirOp = fn
	t.Cleanup(func() {
		skipSync = prevSkip
		syncDirOp = prevOp
	})
}

// MkdirAllDurable creates path and any missing parents like MkdirAll, and
// makes the directories it creates survive a power loss. Once it returns nil,
// their entries are on stable storage, and so is the entry of the existing
// directory it created them in, even when another call made that directory
// and has not synced it. A path that already exists is left as it is. The error
// satisfies os.ErrNotExist when another call removes one of the directories
// meanwhile, and never os.ErrExist.
func MkdirAllDurable(path string, perm os.FileMode) error {
	missing, err := missingDirs(filepath.Clean(path))
	if err != nil || len(missing) == 0 {
		return err
	}
	// The deepest existing directory may be one that another call has just
	// created and not synced yet, or never will, having failed or died.
	if err := syncEntry(filepath.Dir(missing[0])); err != nil {
		return err
	}
	// Each directory is created only once the entry of the one it goes in is
	// synced. A directory that holds another therefore always has its entry on
	// stable storage, and only the deepest existing one can lack it, which the
	// sync above covers.
	for _, dir := range missing {
		err := retryWindowsFileOp(func() error { return os.Mkdir(dir, perm) })
		if errors.Is(err, os.ErrExist) {
			err = checkDir(dir)
		}
		if err != nil {
			return err
		}
		// When a concurrent call created it first, its entry is synced here all
		// the same, so as not to depend on that call.
		if err := SyncDir(filepath.Dir(dir)); err != nil {
			return fmt.Errorf("failed to sync directory %s: %w", filepath.Dir(dir), err)
		}
	}
	return nil
}

// checkDir returns nil when path is a directory, and an error that satisfies
// os.ErrNotExist when nothing is there.
func checkDir(path string) error {
	info, err := Stat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return &os.PathError{Op: "mkdir", Path: path, Err: syscall.ENOTDIR}
	}
	return nil
}

// missingDirs returns the directories missing on the way to path, outermost
// first.
func missingDirs(path string) ([]string, error) {
	var missing []string
	for dir := path; ; {
		err := checkDir(dir)
		if err == nil {
			slices.Reverse(missing)
			return missing, nil
		}
		parent := filepath.Dir(dir)
		if !errors.Is(err, os.ErrNotExist) || parent == dir {
			return nil, err
		}
		missing = append(missing, dir)
		dir = parent
	}
}

// syncEntry puts the entry of dir in its parent on stable storage.
func syncEntry(dir string) error {
	parent := filepath.Dir(dir)
	if parent == dir {
		return nil
	}
	err := SyncDir(parent)
	// A parent that cannot be opened is someone else's, such as a home
	// directory of mode 0711 holding a data directory an administrator made,
	// and so is the entry it holds.
	if err != nil && !errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("failed to sync directory %s: %w", parent, err)
	}
	return nil
}

// Sync commits the contents of f to stable storage. A pipe, terminal or
// device such as /dev/null has nothing to persist, and syncing one fails, so
// Sync syncs regular files only.
func Sync(f *os.File) error {
	if skipSync {
		return nil
	}
	if info, err := f.Stat(); err == nil && !info.Mode().IsRegular() {
		return nil
	}
	return f.Sync()
}

// skipSync turns syncs off in test binaries: a test cannot observe whether
// data survived a crash, and the syncs took most of the time of the tests
// that write state, the more so on Windows and macOS.
var skipSync = testing.Testing()

// WriteFileAtomicExclusive durably creates filePath without replacing an
// existing file. It returns an error satisfying fs.ErrExist when the
// destination already exists.
func WriteFileAtomicExclusive(filePath string, data []byte, perm os.FileMode) error {
	return writeFileAtomicExclusive(filePath, data, perm, os.CreateTemp, nil)
}

func writeFileAtomicExclusive(filePath string, data []byte, perm os.FileMode, createTemp CreateTempFunc, check func() error) error {
	dir := filepath.Dir(filePath)
	base := filepath.Base(filePath)

	tempPath, err := writeSyncedTempFile(dir, base, data, perm, createTemp)
	if err != nil {
		return err
	}
	attempt, rejected := checkedAttempt(check, func() error { return installFileNoReplace(tempPath, filePath) })
	if err := retryWindowsFileOp(attempt); err != nil {
		_ = Remove(tempPath)
		if *rejected != nil {
			return *rejected
		}
		return fmt.Errorf("failed to install %s as %s: %w", tempPath, filePath, err)
	}
	if err := SyncDir(dir); err != nil {
		return fmt.Errorf("failed to sync directory %s: %w", dir, err)
	}
	return nil
}

// replaceFileOp is the rename of a staged file over its destination; tests
// replace it to make an attempt fail.
var replaceFileOp = replaceFile

// errRejected ends the retries of an attempt whose check failed; its text
// is no transient file error.
var errRejected = errors.New("the write was rejected by its check")

// checkedAttempt returns op preceded by check, when set, so each attempt of
// a retried op runs with a fresh check. rejected holds check's error once
// it fails, and the attempt then does not run op.
func checkedAttempt(check, op func() error) (attempt func() error, rejected *error) {
	rejected = new(error)
	return func() error {
		if check != nil {
			if err := check(); err != nil {
				*rejected = err
				return errRejected
			}
		}
		return op()
	}, rejected
}

// RemoveFileDurable removes path and persists the directory entry change.
func RemoveFileDurable(path string) error {
	if err := Remove(path); err != nil {
		return err
	}
	return SyncDir(filepath.Dir(path))
}

func writeSyncedTempFile(dir, base string, data []byte, perm os.FileMode, createTemp CreateTempFunc) (string, error) {
	// Creating a file can hit a sharing violation while another process is
	// removing or scanning the directory, so retry it like the other ops.
	var tempFile *os.File
	err := retryWindowsFileOp(func() error {
		created, err := createTemp(dir, base+".tmp.*")
		tempFile = created
		return err
	})
	if err != nil {
		return "", fmt.Errorf("failed to create temp file in %s: %w", dir, err)
	}
	tempPath := tempFile.Name()
	cleanup := func() {
		_ = tempFile.Close()
		_ = Remove(tempPath)
	}

	if _, err := tempFile.Write(data); err != nil {
		cleanup()
		return "", fmt.Errorf("failed to write temp file %s: %w", tempPath, err)
	}
	if err := tempFile.Chmod(perm); err != nil {
		cleanup()
		return "", fmt.Errorf("failed to set permissions on temp file %s: %w", tempPath, err)
	}
	if err := Sync(tempFile); err != nil {
		cleanup()
		return "", fmt.Errorf("failed to sync temp file %s: %w", tempPath, err)
	}
	if err := tempFile.Close(); err != nil {
		_ = Remove(tempPath)
		return "", fmt.Errorf("failed to close temp file %s: %w", tempPath, err)
	}
	return tempPath, nil
}

// WriteJSONAtomic marshals v to indented JSON and writes it atomically to filePath.
func WriteJSONAtomic(filePath string, v any, perm os.FileMode) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal JSON: %w", err)
	}
	return WriteFileAtomic(filePath, data, perm)
}
