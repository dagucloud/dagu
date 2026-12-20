// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ssh

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/sshconn"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/workpath"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/pkg/sftp"
)

var _ executor.Executor = (*sftpExecutor)(nil)

type sftpExecutor struct {
	executorLifecycle
	client      *sshconn.Client
	direction   string // "upload" or "download"
	source      string
	destination string
	stdout      io.Writer
	stderr      io.Writer
}

// NewSFTPExecutor creates a new SFTP executor for file transfers.
func NewSFTPExecutor(ctx context.Context, step ir.Step) (executor.Executor, error) {
	config := step.ExecutorConfig.Config
	// Transfer options alone must not override the DAG-level SSH client.
	step.ExecutorConfig.Config = maps.Clone(config)
	delete(step.ExecutorConfig.Config, "direction")
	delete(step.ExecutorConfig.Config, "source")
	delete(step.ExecutorConfig.Config, "destination")
	client, err := resolveSSHClient(ctx, step)
	if err != nil {
		return nil, fmt.Errorf("failed to set up sftp step: %w", err)
	}
	if client == nil {
		return nil, fmt.Errorf("ssh configuration is not found for sftp step")
	}

	direction := getStringConfig(config, "direction", "upload")
	if direction != "upload" && direction != "download" {
		return nil, fmt.Errorf("invalid direction %q: must be 'upload' or 'download'", direction)
	}

	source := getStringConfig(config, "source", "")
	if source == "" {
		return nil, fmt.Errorf("source path is required for sftp step")
	}

	destination := getStringConfig(config, "destination", "")
	if destination == "" {
		return nil, fmt.Errorf("destination path is required for sftp step")
	}

	workDir := runtime.GetEnv(ctx).WorkingDir
	if direction == "download" {
		destination = workpath.Resolve(workDir, destination)
	} else {
		source = workpath.Resolve(workDir, source)
	}

	return &sftpExecutor{
		client:      client,
		direction:   direction,
		source:      source,
		destination: destination,
		stdout:      os.Stdout,
		stderr:      os.Stderr,
	}, nil
}

// resolveSSHClient resolves the SSH client from step config or context.
func resolveSSHClient(ctx context.Context, step ir.Step) (*sshconn.Client, error) {
	if len(step.ExecutorConfig.Config) > 0 {
		if node := nodeConnectionFor(ctx, step.ExecutorConfig.Config); node != nil {
			return node.clientWith(ctx, step.ExecutorConfig.Config)
		}
		return FromMapConfig(ctx, step.ExecutorConfig.Config)
	}
	return getSSHClientFromContext(ctx), nil
}

// getStringConfig returns a string value from config map with a default.
func getStringConfig(config map[string]any, key, defaultVal string) string {
	if val, ok := config[key].(string); ok && val != "" {
		return val
	}
	return defaultVal
}

func (e *sftpExecutor) SetStdout(out io.Writer) {
	e.stdout = out
}

func (e *sftpExecutor) SetStderr(out io.Writer) {
	e.stderr = out
}

func (e *sftpExecutor) Kill(_ os.Signal) error {
	return e.shutdown(true)
}

func (e *sftpExecutor) Run(ctx context.Context) error {
	runCtx, ok := e.begin(ctx)
	if !ok {
		return context.Canceled
	}
	defer func() {
		if closeErr := e.shutdown(false); closeErr != nil {
			logger.Warn(ctx, "SFTP cleanup error", tag.Error(closeErr))
		}
	}()

	// Dial SSH connection directly - SFTP doesn't need a session, just the connection
	conn, err := e.client.Dial(runCtx)
	if err != nil {
		return fmt.Errorf("failed to connect to SSH server: %w", err)
	}
	if !e.registerTransport(conn) {
		_ = conn.Close()
		if ctxErr := runCtx.Err(); ctxErr != nil {
			return ctxErr
		}
		return context.Canceled
	}

	sftpClient, err := sftp.NewClient(conn)
	if err != nil {
		if ctxErr := runCtx.Err(); ctxErr != nil {
			return ctxErr
		}
		return fmt.Errorf("failed to create SFTP client: %w", err)
	}
	if !e.registerResource(sftpClient) {
		_ = sftpClient.Close()
		if ctxErr := runCtx.Err(); ctxErr != nil {
			return ctxErr
		}
		return context.Canceled
	}

	var runErr error
	if e.direction == "download" {
		runErr = e.download(runCtx, sftpClient)
	} else {
		runErr = e.upload(runCtx, sftpClient)
	}
	if ctxErr := runCtx.Err(); ctxErr != nil {
		return ctxErr
	}
	return runErr
}

// upload transfers files from local to remote.
func (e *sftpExecutor) upload(ctx context.Context, sftpClient *sftp.Client) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Check if source is a file or directory
	info, err := os.Stat(e.source)
	if err != nil {
		return fmt.Errorf("failed to stat source %s: %w", e.source, err)
	}

	if info.IsDir() {
		return e.uploadDir(ctx, sftpClient, e.source, e.destination)
	}
	return e.uploadFile(ctx, sftpClient, e.source, e.destination)
}

// uploadFile uploads a single file atomically.
// It writes to a temp file first, then renames to the final destination.
// This prevents partial files from being left on the remote server if the upload fails.
func (e *sftpExecutor) uploadFile(ctx context.Context, sftpClient *sftp.Client, localPath, remotePath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	logger.Info(ctx, "Uploading file",
		slog.String("source", localPath),
		slog.String("destination", remotePath),
	)

	// Open local file
	localFile, err := os.Open(localPath) //nolint:gosec // localPath is the step's configured source or a file under it
	if err != nil {
		return fmt.Errorf("failed to open local file: %w", err)
	}
	defer func() { _ = localFile.Close() }()

	// Get file info for permissions
	info, err := localFile.Stat()
	if err != nil {
		return fmt.Errorf("failed to stat local file: %w", err)
	}

	// Ensure remote directory exists (use path.Dir for POSIX remote paths)
	remoteDir := path.Dir(remotePath)
	if err := sftpClient.MkdirAll(remoteDir); err != nil {
		return fmt.Errorf("failed to create remote directory %s: %w", remoteDir, err)
	}

	// Use atomic upload: write to temp file, then rename
	// Random suffix prevents collisions and makes orphaned files identifiable
	var randBytes [8]byte
	if _, err := rand.Read(randBytes[:]); err != nil {
		return fmt.Errorf("failed to generate random suffix for temp file: %w", err)
	}
	tempPath := remotePath + ".dagu-tmp-" + hex.EncodeToString(randBytes[:])

	// Create temp file on remote
	remoteFile, err := sftpClient.Create(tempPath)
	if err != nil {
		return fmt.Errorf("failed to create remote temp file: %w", err)
	}

	// Copy contents to temp file
	bytes, copyErr := io.Copy(remoteFile, localFile)

	// Close the file before rename (required on some systems)
	closeErr := remoteFile.Close()

	// If copy or close failed, clean up temp file and return error
	if copyErr != nil {
		_ = sftpClient.Remove(tempPath) // Best effort cleanup
		return fmt.Errorf("failed to copy file: %w", copyErr)
	}
	if closeErr != nil {
		_ = sftpClient.Remove(tempPath) // Best effort cleanup
		return fmt.Errorf("failed to close remote temp file: %w", closeErr)
	}

	// Set permissions on temp file before rename
	if err := sftpClient.Chmod(tempPath, info.Mode()); err != nil {
		logger.Warn(ctx, "Failed to set remote file permissions", tag.Error(err))
	}

	// Atomic rename: temp file -> final destination
	// Remove existing file first (rename won't overwrite on all systems)
	_ = sftpClient.Remove(remotePath)
	if err := sftpClient.Rename(tempPath, remotePath); err != nil {
		_ = sftpClient.Remove(tempPath) // Best effort cleanup
		return fmt.Errorf("failed to rename temp file to final destination: %w", err)
	}

	_, _ = fmt.Fprintf(e.stdout, "Uploaded %s (%d bytes) to %s\n", localPath, bytes, remotePath)
	return nil
}

// uploadDir uploads a directory recursively.
func (e *sftpExecutor) uploadDir(ctx context.Context, sftpClient *sftp.Client, localDir, remoteDir string) error {
	logger.Info(ctx, "Uploading directory",
		slog.String("source", localDir),
		slog.String("destination", remoteDir),
	)

	return filepath.Walk(localDir, func(localPath string, info os.FileInfo, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			return err
		}

		// Calculate relative path from local directory
		relPath, err := filepath.Rel(localDir, localPath)
		if err != nil {
			return fmt.Errorf("failed to get relative path: %w", err)
		}
		// Use path.Join for remote POSIX paths (converts OS-specific separators to forward slashes)
		remotePath := path.Join(remoteDir, filepath.ToSlash(relPath))

		if info.IsDir() {
			// Create remote directory
			if err := sftpClient.MkdirAll(remotePath); err != nil {
				return fmt.Errorf("failed to create remote directory %s: %w", remotePath, err)
			}
			return nil
		}

		// Upload file
		return e.uploadFile(ctx, sftpClient, localPath, remotePath)
	})
}

// download transfers files from remote to local.
func (e *sftpExecutor) download(ctx context.Context, sftpClient *sftp.Client) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Check if source is a file or directory
	info, err := sftpClient.Stat(e.source)
	if err != nil {
		return fmt.Errorf("failed to stat remote %s: %w", e.source, err)
	}

	if info.IsDir() {
		return e.downloadDir(ctx, sftpClient, e.source, e.destination)
	}
	return e.downloadFile(ctx, sftpClient, e.source, e.destination)
}

// downloadFile downloads a single file.
func (e *sftpExecutor) downloadFile(ctx context.Context, sftpClient *sftp.Client, remotePath, localPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	logger.Info(ctx, "Downloading file",
		slog.String("source", remotePath),
		slog.String("destination", localPath),
	)

	// Open remote file
	remoteFile, err := sftpClient.Open(remotePath)
	if err != nil {
		return fmt.Errorf("failed to open remote file: %w", err)
	}
	defer func() { _ = remoteFile.Close() }()

	// Get file info for permissions
	info, err := remoteFile.Stat()
	if err != nil {
		return fmt.Errorf("failed to stat remote file: %w", err)
	}

	// Ensure local directory exists
	localDir := filepath.Dir(localPath)
	if err := os.MkdirAll(localDir, 0o755); err != nil { //nolint:gosec // a directory for the step's output keeps the usual mode
		return fmt.Errorf("failed to create local directory %s: %w", localDir, err)
	}

	// An earlier download may have left the file read-only. A regular file is
	// replaced all the same, and gets its mode back if the replacement fails.
	// Lstat leaves the target of a symlink as it is.
	var replaced bool
	if existing, err := os.Lstat(localPath); err == nil && existing.Mode().IsRegular() &&
		addOwnerPerm(localPath, existing.Mode(), 0o200) {
		defer func() {
			if !replaced {
				_ = os.Chmod(localPath, existing.Mode())
			}
		}()
	}

	// Create local file
	localFile, err := os.Create(localPath) //nolint:gosec // localPath is the step's configured destination or an entry joined under it
	if err != nil {
		return fmt.Errorf("failed to create local file: %w", err)
	}

	// Copy contents
	bytes, copyErr := io.Copy(localFile, remoteFile)
	closeErr := localFile.Close()
	if copyErr != nil {
		return fmt.Errorf("failed to copy file: %w", copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("failed to close local file: %w", closeErr)
	}
	replaced = true

	// Set permissions
	if err := os.Chmod(localPath, info.Mode()); err != nil {
		logger.Warn(ctx, "Failed to set local file permissions", tag.Error(err))
	}

	_, _ = fmt.Fprintf(e.stdout, "Downloaded %s (%d bytes) to %s\n", remotePath, bytes, localPath)
	return nil
}

// downloadDir downloads a directory recursively.
func (e *sftpExecutor) downloadDir(ctx context.Context, sftpClient *sftp.Client, remoteDir, localDir string) error {
	logger.Info(ctx, "Downloading directory",
		slog.String("source", remoteDir),
		slog.String("destination", localDir),
	)

	// Each directory is writable while the download fills it. When the walk
	// ends, even after a failure, each one takes its final mode, deepest
	// first. A retry or a later download makes it writable again.
	var dirs []dirMode
	defer func() {
		for _, dir := range slices.Backward(dirs) {
			if err := os.Chmod(dir.path, dir.mode); err != nil {
				logger.Warn(ctx, "Failed to set local directory permissions", tag.Error(err))
			}
		}
	}()

	walker := sftpClient.Walk(remoteDir)
	for walker.Step() {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := walker.Err(); err != nil {
			return fmt.Errorf("error walking remote directory: %w", err)
		}

		remotePath := walker.Path()
		info := walker.Stat()

		localPath, err := downloadPath(remoteDir, remotePath, localDir)
		if err != nil {
			return err
		}

		if info.IsDir() {
			final, err := prepareDownloadDir(localPath, info.Mode())
			if err != nil {
				return err
			}
			if final != nil {
				dirs = append(dirs, *final)
			}
			continue
		}

		// Download file
		if err := e.downloadFile(ctx, sftpClient, remotePath, localPath); err != nil {
			return err
		}
	}

	return nil
}

// dirMode is the mode a downloaded directory takes once its entries are
// written.
type dirMode struct {
	path string
	mode os.FileMode
}

// ownerPerm holds the owner permissions that a directory needs while the
// download writes its entries.
const ownerPerm os.FileMode = 0o700

// prepareDownloadDir makes localPath a directory that the download can write
// into, for a remote directory of the given mode. It returns the mode the
// directory takes once its entries are written, or nil when it keeps its
// current mode. A directory the download creates loses the owner permissions
// that the remote mode denies, and an existing directory keeps the mode it had.
func prepareDownloadDir(localPath string, mode os.FileMode) (*dirMode, error) {
	info, err := os.Lstat(localPath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return createDownloadDir(localPath, mode)
	case err == nil && info.IsDir():
		return unlockDownloadDir(localPath, info.Mode()), nil
	}
	// Anything else, such as a symlink, is used as it is and never unlocked:
	// MkdirAll accepts a path that resolves to a directory and reports any
	// other.
	if err := os.MkdirAll(localPath, mode|ownerPerm); err != nil {
		return nil, fmt.Errorf("failed to create local directory %s: %w", localPath, err)
	}
	return nil, nil
}

// createDownloadDir creates the local directory localPath for a remote
// directory of the given mode, with full owner permissions. It returns the
// mode the directory takes afterwards, or nil when it keeps its mode: the
// remote mode grants the owner full permissions, or the system is Windows,
// which does not restrict directories by mode.
func createDownloadDir(localPath string, mode os.FileMode) (*dirMode, error) {
	if err := os.MkdirAll(localPath, mode|ownerPerm); err != nil {
		return nil, fmt.Errorf("failed to create local directory %s: %w", localPath, err)
	}
	denied := ownerPerm &^ mode.Perm()
	if denied == 0 || goruntime.GOOS == "windows" {
		return nil, nil
	}
	// The created mode already reflects the umask, so only the owner
	// permissions added for the download are removed.
	created, err := os.Stat(localPath)
	if err != nil {
		return nil, fmt.Errorf("failed to stat local directory %s: %w", localPath, err)
	}
	return &dirMode{path: localPath, mode: created.Mode() &^ denied}, nil
}

// unlockDownloadDir gives the existing directory localPath of the given mode
// full owner permissions. It returns the mode to restore afterwards, or nil
// when its mode did not change: it already grants the owner full
// permissions, it cannot be changed, or the system is Windows, which does not
// restrict directories by mode.
func unlockDownloadDir(localPath string, mode os.FileMode) *dirMode {
	if goruntime.GOOS == "windows" || !addOwnerPerm(localPath, mode, ownerPerm) {
		return nil
	}
	return &dirMode{path: localPath, mode: mode}
}

// addOwnerPerm adds the owner permissions perm to the existing entry name of
// the given mode, and reports whether its mode changed. A failed change is no
// error: the entry may still be writable through its group or an ACL, and
// the write that follows decides.
func addOwnerPerm(name string, mode, perm os.FileMode) bool {
	if mode.Perm()&perm == perm {
		return false
	}
	return os.Chmod(name, mode|perm) == nil
}

// downloadPath returns where the entry remotePath of a download of the remote
// directory remoteDir goes under localDir. The server names the entries, so
// an entry outside remoteDir is refused instead of written outside localDir.
func downloadPath(remoteDir, remotePath, localDir string) (string, error) {
	dir, entry := path.Clean(remoteDir), path.Clean(remotePath)
	prefix := strings.TrimSuffix(dir, "/") + "/"
	var rel string
	switch {
	case entry == dir:
	case dir == ".":
		rel = entry
	case strings.HasPrefix(entry, prefix):
		rel = strings.TrimPrefix(entry, prefix)
	default:
		return "", fmt.Errorf("remote entry %s is outside %s", remotePath, remoteDir)
	}
	local := filepath.FromSlash(rel)
	if rel != "" && !filepath.IsLocal(local) {
		return "", fmt.Errorf("remote entry %s is outside %s", remotePath, remoteDir)
	}
	return filepath.Join(localDir, local), nil
}

func init() {
	caps := registry.ExecutorCapabilities{
		// SFTP executor doesn't use command/script - it uses source/destination paths
		Command:          false,
		MultipleCommands: false,
		Script:           false,
		Shell:            false,
	}
	executor.RegisterExecutor("sftp", NewSFTPExecutor, nil, caps)
}
