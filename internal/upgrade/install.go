// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package upgrade

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/mholt/archives"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// InstallOptions configures the installation operation.
type InstallOptions struct {
	ArchivePath     string // Downloaded .tar.gz
	TargetPath      string // Path to current dagu binary
	CreateBackup    bool
	ExpectedVersion string // Version that the new binary must report
}

// InstallResult contains information about the installation.
type InstallResult struct {
	BackupPath string
	Installed  bool
}

// Install extracts the binary from the archive and replaces the current
// binary. It replaces nothing unless the new binary, put beside the current
// one, runs and reports ExpectedVersion. The programs of sandboxes that the
// archive holds then replace those beside the binary first: a dagu runs
// only the programs of its own release, so the old binary refuses the new
// programs until it is replaced, also when the install stops between the
// two.
func Install(ctx context.Context, opts InstallOptions) (*InstallResult, error) {
	result := &InstallResult{}

	tempDir, err := os.MkdirTemp("", "dagu-upgrade-*")
	if err != nil {
		return nil, fmt.Errorf("failed to create temp directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(tempDir) }()

	if err := extractArchive(ctx, opts.ArchivePath, tempDir); err != nil {
		return nil, fmt.Errorf("failed to extract archive: %w", err)
	}

	binaryName := "dagu"
	if runtime.GOOS == "windows" {
		binaryName = "dagu.exe"
	}

	extractedBinary, err := findBinary(tempDir, binaryName)
	if err != nil {
		return nil, err
	}

	if opts.CreateBackup {
		backupPath := opts.TargetPath + ".bak"
		if _, err := os.Stat(backupPath); err == nil {
			// Backup already exists; use a timestamped name to avoid overwriting
			backupPath = fmt.Sprintf("%s.bak.%s", opts.TargetPath, time.Now().Format("20060102150405"))
		}
		if err := copyFile(opts.TargetPath, backupPath); err != nil {
			return nil, fmt.Errorf("failed to create backup: %w", err)
		}
		result.BackupPath = backupPath
	}

	staged, err := stageBinary(extractedBinary, opts.TargetPath)
	if err != nil {
		return nil, err
	}
	replaced := false
	defer func() {
		if !replaced {
			_ = os.Remove(staged)
		}
	}()

	// The binary runs from the folder where it goes, not from the temporary
	// one: either may be on a file system that forbids running programs.
	if err := VerifyBinary(staged, opts.ExpectedVersion); err != nil {
		return nil, fmt.Errorf("new binary rejected (nothing replaced): %w", err)
	}

	programs := filepath.Join(filepath.Dir(extractedBinary), sandbox.ProgramsDir)
	if info, err := os.Stat(programs); err == nil && info.IsDir() {
		if err := installPrograms(programs, filepath.Join(filepath.Dir(opts.TargetPath), sandbox.ProgramsDir)); err != nil {
			return nil, err
		}
	}

	if err := replaceBinary(staged, opts.TargetPath); err != nil {
		if result.BackupPath != "" {
			_ = copyFile(result.BackupPath, opts.TargetPath)
		}
		return nil, fmt.Errorf("failed to replace binary: %w", err)
	}
	replaced = true

	result.Installed = true
	return result, nil
}

// extractArchive extracts a tar.gz archive to the destination directory.
func extractArchive(ctx context.Context, archivePath, destDir string) error {
	srcFile, err := os.Open(archivePath) //nolint:gosec // archivePath is from controlled internal source
	if err != nil {
		return fmt.Errorf("failed to open archive: %w", err)
	}
	defer func() { _ = srcFile.Close() }()

	format, _, err := archives.Identify(ctx, filepath.Base(archivePath), srcFile)
	if err != nil {
		return fmt.Errorf("failed to identify archive format: %w", err)
	}

	if _, err := srcFile.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("failed to reset file position: %w", err)
	}

	extractor, ok := format.(archives.Extractor)
	if !ok {
		return fmt.Errorf("archive format does not support extraction")
	}

	// Writing through root rejects entry names that are absolute or escape
	// destDir.
	root, err := os.OpenRoot(destDir)
	if err != nil {
		return fmt.Errorf("failed to open destination directory: %w", err)
	}
	defer func() { _ = root.Close() }()

	err = extractor.Extract(ctx, srcFile, func(_ context.Context, f archives.FileInfo) error {
		if f.IsDir() {
			return nil
		}

		// A release archive holds only directories and regular files. Any
		// other entry would otherwise be written as an empty regular file.
		if !f.Mode().IsRegular() || f.LinkTarget != "" {
			return fmt.Errorf("unsupported non-regular entry in archive: %s", f.NameInArchive)
		}

		if err := root.MkdirAll(filepath.Dir(f.NameInArchive), 0o750); err != nil {
			return err
		}

		src, err := f.Open()
		if err != nil {
			return err
		}

		dst, err := root.OpenFile(f.NameInArchive, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, f.Mode().Perm())
		if err != nil {
			_ = src.Close()
			return err
		}

		_, copyErr := io.Copy(dst, src)
		_ = src.Close()
		closeErr := dst.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})

	return err
}

// findBinary searches for the binary in the extracted directory.
func findBinary(dir, binaryName string) (string, error) {
	var found string

	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() {
			return nil
		}

		if d.Name() == binaryName {
			found = path
			return filepath.SkipAll
		}

		return nil
	})

	if err != nil {
		return "", fmt.Errorf("error searching for binary: %w", err)
	}

	if found == "" {
		return "", fmt.Errorf("binary %s not found in archive", binaryName)
	}

	return found, nil
}

// stageBinary copies src to a temporary file beside target, with the mode of
// target, and returns its path. The file keeps the extension of target, by
// which Windows runs it.
func stageBinary(src, target string) (string, error) {
	perm := os.FileMode(0755)
	if info, err := os.Stat(target); err == nil {
		perm = info.Mode().Perm()
	}

	tempFile, err := os.CreateTemp(filepath.Dir(target), "dagu-new-*"+filepath.Ext(target))
	if err != nil {
		return "", fmt.Errorf("failed to create temp file: %w", err)
	}
	tempPath := tempFile.Name()
	_ = tempFile.Close()

	if err := copyFile(src, tempPath); err != nil {
		_ = os.Remove(tempPath)
		return "", err
	}

	if err := os.Chmod(tempPath, perm); err != nil {
		_ = os.Remove(tempPath)
		return "", fmt.Errorf("failed to set permissions: %w", err)
	}

	return tempPath, nil
}

// replaceBinary puts the staged binary in place of target.
func replaceBinary(staged, target string) error {
	if runtime.GOOS == "windows" {
		return replaceWindowsBinary(staged, target)
	}
	return os.Rename(staged, target)
}

// replaceWindowsBinary renames the old binary to .old and then the staged
// one to target: Windows renames a running program but does not replace it.
func replaceWindowsBinary(staged, target string) error {
	oldPath := target + ".old"
	_ = os.Remove(oldPath)

	if err := os.Rename(target, oldPath); err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("failed to rename old binary: %w", err)
		}
	}

	if err := os.Rename(staged, target); err != nil {
		// Try to restore old binary
		_ = os.Rename(oldPath, target)
		return err
	}

	_ = os.Remove(oldPath)
	return nil
}

// copyFile copies a file from src to dst.
func copyFile(src, dst string) error {
	srcFile, err := os.Open(src) //nolint:gosec // src is from controlled internal source
	if err != nil {
		return fmt.Errorf("failed to open source file: %w", err)
	}
	defer func() { _ = srcFile.Close() }()

	srcInfo, err := srcFile.Stat()
	if err != nil {
		return fmt.Errorf("failed to stat source file: %w", err)
	}

	dstFile, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, srcInfo.Mode()) //nolint:gosec // dst is from controlled internal source
	if err != nil {
		return fmt.Errorf("failed to create destination file: %w", err)
	}

	if _, err := io.Copy(dstFile, srcFile); err != nil {
		_ = dstFile.Close()
		return fmt.Errorf("failed to copy file: %w", err)
	}
	if err := dstFile.Close(); err != nil {
		return fmt.Errorf("failed to close destination file: %w", err)
	}

	return nil
}

// GetExecutablePath returns the path to the currently running binary.
func GetExecutablePath() (string, error) {
	execPath, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("failed to get executable path: %w", err)
	}

	execPath, err = filepath.EvalSymlinks(execPath)
	if err != nil {
		return "", fmt.Errorf("failed to resolve symlinks: %w", err)
	}

	return execPath, nil
}

// CheckWritePermission verifies we can write to the target directory.
func CheckWritePermission(targetPath string) error {
	dir := filepath.Dir(targetPath)
	tempFile, err := os.CreateTemp(dir, ".dagu-permission-check-*")
	if err != nil {
		if os.IsPermission(err) {
			return fmt.Errorf("permission denied: cannot write to %s (%s)", dir, permissionHint(runtime.GOOS))
		}
		return fmt.Errorf("cannot write to directory %s: %w", dir, err)
	}
	name := tempFile.Name()
	_ = tempFile.Close()
	_ = os.Remove(name)
	return nil
}

// permissionHint suggests how to rerun the upgrade with write access to the
// install directory.
func permissionHint(goos string) string {
	if goos == "windows" {
		return "try running as Administrator"
	}
	return "try running with sudo"
}

// VerifyBinary runs the binary with the "version" argument to verify that it
// works and reports expectedVersion.
func VerifyBinary(binaryPath, expectedVersion string) error {
	cmd := exec.Command(binaryPath, "version") //nolint:gosec // binaryPath is the binary of a release that Install staged
	// Use CombinedOutput to capture both stdout and stderr (older versions write to stderr)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("binary verification failed: %w", err)
	}
	if !strings.Contains(string(output), ExtractVersionFromTag(expectedVersion)) {
		return fmt.Errorf("version mismatch: expected %s in output, got: %s",
			ExtractVersionFromTag(expectedVersion), strings.TrimSpace(string(output)))
	}
	return nil
}
