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

	// A file never takes the place of a directory, not even of an empty one.
	if existing, err := sftpClient.Lstat(remotePath); err == nil && existing.IsDir() {
		return fmt.Errorf("remote destination %s is a directory", remotePath)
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
	suffix := hex.EncodeToString(randBytes[:])
	tempPath := remotePath + ".dagu-tmp-" + suffix
	backupPath := remotePath + ".dagu-old-" + suffix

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

	if err := replaceRemoteFile(sftpClient, tempPath, remotePath, backupPath); err != nil {
		_ = sftpClient.Remove(tempPath) // Best effort cleanup
		return fmt.Errorf("failed to rename temp file to final destination: %w", err)
	}

	_, _ = fmt.Fprintf(e.stdout, "Uploaded %s (%d bytes) to %s\n", localPath, bytes, remotePath)
	return nil
}

// replaceRemoteFile renames tempPath to remotePath. When that fails, a file
// that was at remotePath before is still there. A server that cannot replace a
// file in one step holds the old one at backupPath in between.
func replaceRemoteFile(sftpClient *sftp.Client, tempPath, remotePath, backupPath string) error {
	// This OpenSSH extension replaces an existing file in one step. Some servers
	// announce it but treat it as a plain rename, so a failure is not final.
	if _, ok := sftpClient.HasExtension("posix-rename@openssh.com"); ok {
		if err := sftpClient.PosixRename(tempPath, remotePath); err == nil {
			return nil
		}
	}

	// A plain SFTP rename may refuse to overwrite. Move the existing file
	// aside then, and put it back if the new one cannot take its place.
	renameErr := sftpClient.Rename(tempPath, remotePath)
	if renameErr == nil {
		return nil
	}
	if err := sftpClient.Rename(remotePath, backupPath); err != nil {
		return renameErr
	}
	// A directory may have appeared there since the upload began.
	backup, err := sftpClient.Lstat(backupPath)
	if err == nil && backup.IsDir() {
		err = fmt.Errorf("remote destination %s is a directory", remotePath)
	}
	if err == nil {
		err = sftpClient.Rename(tempPath, remotePath)
	}
	if err != nil {
		if restoreErr := sftpClient.Rename(backupPath, remotePath); restoreErr != nil {
			return fmt.Errorf("%w (what was there before is kept as %s: %w)", err, backupPath, restoreErr)
		}
		return err
	}
	_ = sftpClient.Remove(backupPath) // Best effort cleanup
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

	// Ensure local directory exists
	localDir := filepath.Dir(e.destination)
	if err := os.MkdirAll(localDir, 0o755); err != nil { //nolint:gosec // a directory for the step's output keeps the usual mode
		return fmt.Errorf("failed to create local directory %s: %w", localDir, err)
	}
	root, err := os.OpenRoot(localDir)
	if err != nil {
		return fmt.Errorf("failed to open local directory %s: %w", localDir, err)
	}
	defer func() { _ = root.Close() }()
	return e.downloadFile(ctx, sftpClient, e.source, e.destination, root)
}

// downloadFile downloads a single file to localPath, which lies in root.
// Every mode change it makes goes through root.
func (e *sftpExecutor) downloadFile(ctx context.Context, sftpClient *sftp.Client, remotePath, localPath string, root *os.Root) error {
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

	// An earlier download may have left the file read-only. A regular file is
	// replaced all the same, and gets its mode back if the replacement fails.
	// Lstat leaves the target of a symlink as it is.
	name, err := rootName(root, localPath)
	if err != nil {
		return err
	}
	var replaced bool
	if existing, err := root.Lstat(name); err == nil && existing.Mode().IsRegular() &&
		addOwnerPerm(root, name, existing.Mode(), 0o200) {
		defer func() {
			if !replaced {
				_ = root.Chmod(name, existing.Mode())
			}
		}()
	}

	// A new file starts with no more permissions than the remote mode, which
	// holds even where root cannot apply that mode afterwards.
	localFile, err := os.OpenFile(localPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, info.Mode().Perm()) //nolint:gosec // localPath is the step's configured destination or an entry joined under it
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
	if err := root.Chmod(name, info.Mode()); err != nil {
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
	// first. A retry or a later download makes it writable again. Every mode
	// change goes through root, the local copy of remoteDir, which refuses a
	// path that leaves it through a symlink.
	var root *os.Root
	var dirs []dirMode
	defer func() {
		if root == nil {
			return
		}
		for _, dir := range slices.Backward(dirs) {
			if err := root.Chmod(dir.name, dir.mode); err != nil {
				logger.Warn(ctx, "Failed to set local directory permissions", tag.Error(err))
			}
		}
		_ = root.Close()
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

		var final *dirMode
		switch {
		case root == nil:
			// The walk starts at remoteDir itself.
			root, final, err = openDownloadRoot(remoteDir, localPath, info)
		case info.IsDir():
			final, err = prepareDownloadDir(root, localPath, info.Mode())
		default:
			err = e.downloadFile(ctx, sftpClient, remotePath, localPath, root)
		}
		if err != nil {
			return err
		}
		if final != nil {
			dirs = append(dirs, *final)
		}
	}

	return nil
}

// dirMode is the mode that the directory name of a download's root takes once
// its entries are written.
type dirMode struct {
	name string
	mode os.FileMode
}

// ownerPerm holds the owner permissions that a directory needs while the
// download writes its entries.
const ownerPerm os.FileMode = 0o700

// openDownloadRoot prepares localDir for the remote directory remoteDir, as
// prepareDownloadDir prepares the directories below it, and opens it as the
// root of the download. The walk does not follow a symlink at remoteDir, so
// one is refused instead of downloaded as an empty directory.
func openDownloadRoot(remoteDir, localDir string, info fs.FileInfo) (*os.Root, *dirMode, error) {
	if !info.IsDir() {
		return nil, nil, fmt.Errorf("remote %s is not a directory", remoteDir)
	}
	mode := info.Mode()
	before, lstatErr := os.Lstat(localDir)
	if err := os.MkdirAll(localDir, mode|ownerPerm); err != nil {
		return nil, nil, fmt.Errorf("failed to create local directory %s: %w", localDir, err)
	}
	root, err := os.OpenRoot(localDir)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to open local directory %s: %w", localDir, err)
	}
	return root, readyDownloadDir(root, ".", mode, before, lstatErr), nil
}

// prepareDownloadDir makes localPath, which lies in root, a directory that the
// download can write into, for a remote directory of the given mode. It
// returns the mode the directory takes once its entries are written, or nil
// when it keeps its current mode.
func prepareDownloadDir(root *os.Root, localPath string, mode os.FileMode) (*dirMode, error) {
	name, err := rootName(root, localPath)
	if err != nil {
		return nil, err
	}
	before, lstatErr := root.Lstat(name)
	if err := os.MkdirAll(localPath, mode|ownerPerm); err != nil {
		return nil, fmt.Errorf("failed to create local directory %s: %w", localPath, err)
	}
	return readyDownloadDir(root, name, mode, before, lstatErr), nil
}

// readyDownloadDir lets the download write into the directory name of root,
// for a remote directory of the given mode. before and lstatErr are what
// Lstat reported on name before the download made sure it exists. It returns
// the mode the directory takes once its entries are written, or nil when it
// keeps its mode. A directory the download created loses the owner
// permissions that the remote mode denies. An existing directory has full
// owner permissions until then and its own mode afterwards. Anything else,
// such as a symlink or a path that leaves root, keeps its mode, as does every
// directory on Windows, which does not restrict directories by mode.
func readyDownloadDir(root *os.Root, name string, mode os.FileMode, before fs.FileInfo, lstatErr error) *dirMode {
	if goruntime.GOOS == "windows" {
		return nil
	}
	switch {
	case errors.Is(lstatErr, fs.ErrNotExist):
		denied := ownerPerm &^ mode.Perm()
		if denied == 0 {
			return nil
		}
		// The created mode already reflects the umask, so only the owner
		// permissions added for the download are removed.
		created, err := root.Stat(name)
		if err != nil {
			return nil
		}
		return &dirMode{name: name, mode: created.Mode() &^ denied}
	case lstatErr == nil && before.IsDir() && addOwnerPerm(root, name, before.Mode(), ownerPerm):
		return &dirMode{name: name, mode: before.Mode()}
	}
	return nil
}

// addOwnerPerm adds the owner permissions perm to the existing entry name of
// root, whose mode is mode, and reports whether its mode changed. A failed
// change is no error: the entry may still be writable through its group or
// an ACL, and the write that follows decides.
func addOwnerPerm(root *os.Root, name string, mode, perm os.FileMode) bool {
	if mode.Perm()&perm == perm {
		return false
	}
	return root.Chmod(name, mode|perm) == nil
}

// rootName returns the name of localPath, a path below root, in root.
func rootName(root *os.Root, localPath string) (string, error) {
	name, err := filepath.Rel(root.Name(), localPath)
	if err != nil {
		return "", fmt.Errorf("local path %s is not in %s: %w", localPath, root.Name(), err)
	}
	return name, nil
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
