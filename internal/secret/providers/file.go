// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package providers

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
)

func init() {
	registerResolver("file", func(baseDirs []string) Resolver {
		return &fileResolver{
			baseDirs: baseDirs,
		}
	})
}

type sandboxFoldersKey struct{}

// WithSandboxFolders returns ctx for resolving the secrets of a DAG with a
// sandboxed step. A file secret is then read only from a regular file,
// through a path that follows the rule of folders (Spec 117, "Files").
func WithSandboxFolders(ctx context.Context, folders sandbox.Folders) context.Context {
	return context.WithValue(ctx, sandboxFoldersKey{}, folders)
}

// sandboxFolders returns the folders that ctx got from WithSandboxFolders.
func sandboxFolders(ctx context.Context) (sandbox.Folders, bool) {
	folders, ok := ctx.Value(sandboxFoldersKey{}).(sandbox.Folders)
	return folders, ok
}

// fileResolver reads secrets from files on the filesystem.
// This provider is designed for:
//   - Kubernetes Secret Store CSI Driver (production)
//   - Docker secrets (production)
//   - Local development with secret files outside git
//
// Security note: NOT recommended for storing plain text secrets in DAG directories
// or version control.
type fileResolver struct {
	baseDirs []string // Base directories to try for relative path resolution
}

// Name returns the provider identifier.
func (r *fileResolver) Name() string {
	return "file"
}

// Validate checks if the secret reference is valid for file access.
func (r *fileResolver) Validate(ref secretref.Ref) error {
	if ref.Key == "" {
		return fmt.Errorf("key (file path) is required")
	}
	return nil
}

// CheckCapability reports that file access checks use filesystem metadata and
// open permissions without reading file contents.
func (r *fileResolver) CheckCapability(secretref.Ref) CheckCapability {
	return CheckCapabilityNoFetch
}

// Resolve reads the secret value from a file.
func (r *fileResolver) Resolve(ctx context.Context, ref secretref.Ref) (string, error) {
	filePath := r.resolvePath(ref.Key)

	content, err := readSecretFile(ctx, filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("secret file not found: %s", filePath)
		}
		if os.IsPermission(err) {
			return "", fmt.Errorf("permission denied reading secret file: %s", filePath)
		}
		return "", fmt.Errorf("failed to read secret file %s: %w", filePath, err)
	}

	return string(content), nil
}

// CheckAccessibility verifies the file exists and is readable without fetching its content.
func (r *fileResolver) CheckAccessibility(ctx context.Context, ref secretref.Ref) error {
	filePath := r.resolvePath(ref.Key)
	if folders, ok := sandboxFolders(ctx); ok {
		file, err := openSandboxedSecretFile(folders, filePath)
		if err != nil {
			return fmt.Errorf("secret file is not readable: %s: %w", filePath, err)
		}
		return file.Close()
	}

	// Check if file exists and get info
	info, err := os.Stat(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("secret file not found: %s", filePath)
		}
		if os.IsPermission(err) {
			return fmt.Errorf("permission denied accessing secret file: %s", filePath)
		}
		return fmt.Errorf("failed to access secret file %s: %w", filePath, err)
	}

	// Verify it's a file, not a directory
	if info.IsDir() {
		return fmt.Errorf("secret path is a directory, not a file: %s", filePath)
	}

	// Verify file is readable (try opening)
	//nolint:gosec // File path is from user configuration, this is expected
	file, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("secret file is not readable: %s: %w", filePath, err)
	}
	defer func() {
		_ = file.Close()
	}()

	return nil
}

// readSecretFile reads the secret file at path, under the rule of
// WithSandboxFolders when ctx carries it.
func readSecretFile(ctx context.Context, path string) ([]byte, error) {
	folders, ok := sandboxFolders(ctx)
	if !ok {
		//nolint:gosec // File path is from user configuration, this is expected
		return os.ReadFile(path)
	}
	file, err := openSandboxedSecretFile(folders, path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	return io.ReadAll(file)
}

// openSandboxedSecretFile opens the secret file at path for a DAG with a
// sandboxed step. A program in the sandbox can put a symbolic link in a folder
// shared with it, such as the working directory that a relative key resolves
// against, so the path follows the rule of folders. A relative path, one that
// no base folder holds, names the same file as for any other DAG.
func openSandboxedSecretFile(folders sandbox.Folders, path string) (*os.File, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	return folders.OpenRegularFile(abs)
}

// resolvePath converts relative paths to absolute paths.
// Absolute paths are returned as-is.
// Relative paths are resolved by trying each base directory in order until a file is found.
func (r *fileResolver) resolvePath(path string) string {
	if filepath.IsAbs(path) {
		return path
	}

	// Relative path: try each base directory in order
	for _, baseDir := range r.baseDirs {
		if baseDir == "" {
			continue
		}
		absPath := filepath.Join(baseDir, path)
		// Check if file exists at this path
		if _, err := os.Stat(absPath); err == nil {
			return absPath
		}
	}

	// If no base directories or file not found in any of them, return the path as-is
	// This will cause a "file not found" error in Resolve()
	return path
}
