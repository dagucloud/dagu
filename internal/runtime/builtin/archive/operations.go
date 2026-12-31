// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package archive

import (
	"archive/tar"
	"archive/zip"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/mholt/archives"
)

type extractionResult struct {
	Operation       string   `json:"operation"`
	Source          string   `json:"source"`
	Destination     string   `json:"destination"`
	FilesExtracted  int64    `json:"filesExtracted"`
	BytesExtracted  int64    `json:"bytesExtracted"`
	FilesSkipped    int64    `json:"filesSkipped"`
	Duration        string   `json:"duration"`
	Errors          []string `json:"errors,omitempty"`
	VerifyPerformed bool     `json:"verifyPerformed"`
}

type creationResult struct {
	Operation       string   `json:"operation"`
	Source          string   `json:"source"`
	Destination     string   `json:"destination"`
	FilesAdded      int64    `json:"filesAdded"`
	BytesArchived   int64    `json:"bytesArchived"`
	Duration        string   `json:"duration"`
	Errors          []string `json:"errors,omitempty"`
	VerifyPerformed bool     `json:"verifyPerformed"`
}

type listEntry struct {
	Path    string    `json:"path"`
	Size    int64     `json:"size"`
	Mode    string    `json:"mode"`
	ModTime time.Time `json:"modTime"`
	IsDir   bool      `json:"isDir"`
}

type listResult struct {
	Operation   string      `json:"operation"`
	Source      string      `json:"source"`
	TotalFiles  int         `json:"totalFiles"`
	TotalSize   int64       `json:"totalSize"`
	Entries     []listEntry `json:"files"`
	Verified    bool        `json:"verified"`
	ElapsedTime string      `json:"duration"`
}

func (e *executorImpl) runExtract(ctx context.Context) error {
	start := time.Now()
	res := extractionResult{
		Operation:   opExtract,
		Source:      e.cfg.Source,
		Destination: e.cfg.Destination,
	}

	sourceInfo, err := os.Stat(e.sourcePath)
	if err != nil {
		return wrapError(ErrSourceNotFound, err)
	}
	if sourceInfo.IsDir() {
		return wrapError(ErrConfig, fmt.Errorf("source must be a file"))
	}

	srcFile, err := os.Open(e.sourcePath)
	if err != nil {
		return wrapError(ErrSourceNotFound, err)
	}
	defer func() { _ = srcFile.Close() }()

	format, err := e.determineFormat(ctx, e.sourcePath, srcFile)
	if err != nil {
		return err
	}

	extractor, ok := format.(archives.Extractor)
	if !ok {
		return wrapError(ErrFormatDetection, fmt.Errorf("format does not support extraction"))
	}

	if e.cfg.VerifyIntegrity {
		if err := e.verifyArchiveReadable(ctx, e.sourcePath, srcFile, format); err != nil {
			return wrapError(ErrCorrupted, err)
		}
		res.VerifyPerformed = true
		if err := resetReader(srcFile); err != nil {
			return wrapError(ErrExtract, err)
		}
	}

	dest := e.destPath
	destRoot := filepath.Clean(dest)
	if err := e.ensureDir(dest); err != nil {
		return err
	}
	// Writes go through root, which refuses any path that leaves the
	// destination, including through links that earlier entries created.
	var root *os.Root
	var destReal string
	if !e.cfg.DryRun {
		if root, err = os.OpenRoot(destRoot); err != nil {
			return wrapError(ErrDestination, err)
		}
		defer func() { _ = root.Close() }()
		if destReal, err = filepath.EvalSymlinks(destRoot); err != nil {
			return wrapError(ErrDestination, err)
		}
	}

	preservePaths := e.cfg.PreservePaths
	handle := func(handleCtx context.Context, file archives.FileInfo) (err error) {
		select {
		case <-handleCtx.Done():
			return handleCtx.Err()
		default:
		}

		entry, rel, sanitizeErr := sanitizeArchivePath(file.NameInArchive, e.cfg.StripComponents, preservePaths)
		if sanitizeErr != nil {
			return sanitizeErr
		}
		if rel == "" {
			if file.IsDir() {
				return nil
			}
			e.warn("skipping unnamed file in archive")
			res.FilesSkipped++
			return nil
		}

		if !matchesFilters(entry, e.cfg.Include, e.cfg.Exclude) {
			res.FilesSkipped++
			return nil
		}

		targetPath, joinErr := e.secureJoin(dest, rel)
		if joinErr != nil {
			return joinErr
		}

		if e.cfg.DryRun {
			if !file.IsDir() {
				res.FilesExtracted++
				res.BytesExtracted += file.Size()
			}
			return nil
		}

		if file.IsDir() {
			return mkdirInRoot(root, rel)
		}
		if parent := filepath.Dir(rel); parent != "." {
			if err := mkdirInRoot(root, parent); err != nil {
				return err
			}
		}

		if !e.cfg.Overwrite {
			if _, err := root.Lstat(rel); err == nil {
				return fmt.Errorf("%w: destination %q exists (overwrite disabled)", ErrDestination, targetPath)
			}
		}

		if file.Mode()&os.ModeSymlink != 0 {
			linkTarget := file.LinkTarget
			if linkTarget == "" {
				return fmt.Errorf("%w: empty symlink target", ErrCorrupted)
			}
			// On Windows, a target with a volume name, such as C:foo, resolves
			// from that volume even when filepath.IsAbs reports false.
			if filepath.IsAbs(linkTarget) || filepath.VolumeName(linkTarget) != "" {
				return fmt.Errorf("%w: symlink target %q is absolute", ErrCorrupted, linkTarget)
			}

			safeTarget, err := linkTargetWithin(destReal, filepath.Join(destRoot, filepath.Dir(rel)), linkTarget)
			if err != nil {
				return err
			}

			_ = root.Remove(rel)
			if err := root.Symlink(safeTarget, rel); err != nil {
				if errors.Is(err, fs.ErrPermission) {
					return fmt.Errorf("%w: %v", ErrPermission, err)
				}
				return wrapError(ErrDestination, err)
			}
			res.FilesExtracted++
			return nil
		}

		if header, ok := file.Header.(*tar.Header); ok && header.Typeflag == tar.TypeLink {
			if err := e.extractHardlink(root, rel, file.LinkTarget); err != nil {
				return err
			}
			res.FilesExtracted++
			return nil
		}

		// Replace an existing entry instead of writing into it: its data may
		// belong to another name through a hard link or a symbolic link.
		if e.cfg.Overwrite {
			if err := removeInRoot(root, rel); err != nil {
				return err
			}
		}
		destFile, err := root.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fileModeFor(file))
		if err != nil {
			if errors.Is(err, fs.ErrPermission) {
				return fmt.Errorf("%w: %v", ErrPermission, err)
			}
			return wrapError(ErrDestination, err)
		}
		defer func() {
			if closeErr := destFile.Close(); closeErr != nil && err == nil {
				err = wrapError(ErrDestination, closeErr)
			}
		}()

		src, err := file.Open()
		if err != nil {
			return err
		}
		defer func() { _ = src.Close() }()

		written, err := io.Copy(destFile, src)
		if err != nil {
			return wrapError(ErrExtract, err)
		}

		res.FilesExtracted++
		res.BytesExtracted += written
		return nil
	}

	err = extractor.Extract(ctx, srcFile, func(hctx context.Context, info archives.FileInfo) error {
		if err := handle(hctx, info); err != nil {
			if e.cfg.ContinueOnError && hctx.Err() == nil {
				res.Errors = append(res.Errors, err.Error())
				e.warn("continuing after error: %v", err)
				return nil
			}
			return err
		}
		return nil
	})
	if err != nil {
		return wrapError(ErrExtract, err)
	}

	res.Duration = time.Since(start).String()
	return e.resultWriter(res)
}

// TAR hard-link targets are archive-root-relative, not relative to the link's
// directory. Apply the same path options to the target as to entry names.
func (e *executorImpl) extractHardlink(root *os.Root, name, linkname string) error {
	_, target, err := sanitizeArchivePath(linkname, e.cfg.StripComponents, e.cfg.PreservePaths)
	if err != nil {
		return fmt.Errorf("%w: invalid hard link target %q", ErrCorrupted, linkname)
	}
	if target == "" {
		return fmt.Errorf("%w: invalid hard link target %q after path options", ErrCorrupted, linkname)
	}
	info, err := root.Lstat(target)
	if err != nil {
		return fmt.Errorf("%w: hard link target %q: %w", ErrExtract, target, err)
	}
	// Do not turn a hard link to a symlink or a directory into a file entry.
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: hard link target %q is not a regular file", ErrCorrupted, target)
	}
	if e.cfg.Overwrite {
		// The name may already hold the target, as when path options or a
		// linked parent directory lead both to one file. Removing the name
		// would then remove the target.
		if existing, err := root.Lstat(name); err == nil && os.SameFile(info, existing) {
			return nil
		}
		if err := removeInRoot(root, name); err != nil {
			return err
		}
	}
	// Both operands remain beneath the opened extraction root, including when
	// a parent directory is a symbolic link.
	if err := root.Link(target, name); err != nil {
		return wrapError(ErrDestination, err)
	}
	return nil
}

func (e *executorImpl) runCreate(ctx context.Context) error {
	start := time.Now()
	res := creationResult{
		Operation:   opCreate,
		Source:      e.cfg.Source,
		Destination: e.cfg.Destination,
	}

	srcInfo, err := os.Stat(e.sourcePath)
	if err != nil {
		return wrapError(ErrSourceNotFound, err)
	}

	if !e.cfg.DryRun {
		destDir := filepath.Dir(e.destPath)
		if destDir != "" {
			if err := e.ensureDir(destDir); err != nil {
				return err
			}
		}
	}

	format, err := e.archiveFormatForCreate()
	if err != nil {
		return err
	}

	filesMap := map[string]string{
		e.sourcePath: "",
	}

	if srcInfo.IsDir() {
		if root := filepath.Base(e.cfg.Source); root == "." {
			// A source of "." archives the directory's contents at the root.
			// A trailing separator makes FilesFromDisk add the contents only.
			filesMap = map[string]string{e.sourcePath + string(filepath.Separator): ""}
		} else {
			filesMap[e.sourcePath] = root
		}
	}

	files, err := archives.FilesFromDisk(ctx, &archives.FromDiskOptions{
		FollowSymlinks: e.cfg.FollowSymlinks,
	}, filesMap)
	if err != nil {
		return wrapError(ErrCreate, err)
	}

	// An archive from an earlier run may sit inside the source; it is not
	// packed into the archive that replaces it.
	destInfo, _ := os.Stat(e.destPath)
	filtered := make([]archives.FileInfo, 0, len(files))
	for _, f := range files {
		if destInfo != nil && os.SameFile(f.FileInfo, destInfo) {
			continue
		}
		pathInArchive := filepath.ToSlash(f.NameInArchive)
		if pathInArchive == "" {
			pathInArchive = filepath.Base(f.Name())
			f.NameInArchive = pathInArchive
		}
		if !matchesFilters(pathInArchive, e.cfg.Include, e.cfg.Exclude) {
			continue
		}
		filtered = append(filtered, f)
	}

	if e.cfg.DryRun {
		for _, f := range filtered {
			res.FilesAdded++
			res.BytesArchived += f.Size()
		}
		res.Duration = time.Since(start).String()
		return e.resultWriter(res)
	}

	if err := e.writeArchive(ctx, format, filtered); err != nil {
		return err
	}

	for _, f := range filtered {
		res.FilesAdded++
		res.BytesArchived += f.Size()
	}

	if e.cfg.VerifyIntegrity {
		if err := e.verifyArchiveReadable(ctx, e.destPath, nil, format); err != nil {
			return wrapError(ErrCorrupted, err)
		}
		res.VerifyPerformed = true
	}

	res.Duration = time.Since(start).String()
	return e.resultWriter(res)
}

// writeArchive writes files to the destination as an archive in format. The
// destination keeps its earlier content until the new archive is complete.
func (e *executorImpl) writeArchive(ctx context.Context, format archives.Format, files []archives.FileInfo) error {
	archiver, ok := format.(archives.Archiver)
	if !ok {
		return wrapError(ErrCreate, fmt.Errorf("format %T cannot create archives", format))
	}

	// Replacing a symbolic link would leave the file it names untouched.
	destPath := e.destPath
	if resolved, err := filepath.EvalSymlinks(destPath); err == nil {
		destPath = resolved
	}

	mode := fs.FileMode(0o666)
	destInfo, err := os.Lstat(destPath)
	switch {
	case err == nil && !destInfo.Mode().IsRegular():
		// A device or a dangling link cannot be replaced by a rename.
		outFile, err := os.Create(destPath) //nolint:gosec // path is the destination the step names
		if err != nil {
			return destinationError(err)
		}
		return packArchive(ctx, archiver, outFile, files)
	case err == nil:
		// Nobody else reads the new archive before it has the owner and mode
		// of the earlier one. The file is opened no wider than the earlier
		// archive, so a refused mode copy never adds a permission bit.
		mode = 0o600 & destInfo.Mode().Perm()
	}

	tmpPath := filepath.Join(filepath.Dir(destPath), ".archive.tmp."+rand.Text())
	tmpFile, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode) //nolint:gosec // path is beside the destination the step names
	if err != nil {
		return destinationError(err)
	}
	defer func() { _ = fileutil.Remove(tmpPath) }()

	if destInfo != nil {
		// Only a privileged process may give a file away. Without that right
		// the archive belongs to the user who runs the step. The open file is
		// changed, not its path, which another user of the directory could
		// turn into a link to some other file.
		_ = copyOwner(destInfo, tmpFile)
		// Mounts that report one owner for every file, such as CIFS without
		// the posix option, refuse the change for a file this process does
		// not own. The archive then keeps the mode it was opened with, which
		// is never wider than the mode of the earlier one.
		_ = copyMode(destInfo, tmpFile)
	}
	if err := packArchive(ctx, archiver, tmpFile, files); err != nil {
		return err
	}
	if err := fileutil.ReplaceFile(tmpPath, destPath); err != nil {
		return destinationError(err)
	}
	return nil
}

// packArchive writes files to outFile as an archive and closes outFile.
func packArchive(ctx context.Context, archiver archives.Archiver, outFile *os.File, files []archives.FileInfo) (err error) {
	defer func() {
		if closeErr := outFile.Close(); closeErr != nil && err == nil {
			err = wrapError(ErrDestination, closeErr)
		}
	}()

	out := &errWriter{w: outFile}
	if err := archiver.Archive(ctx, out, files); err != nil {
		return wrapError(ErrCreate, err)
	}
	if out.err != nil {
		return wrapError(ErrDestination, out.err)
	}
	return nil
}

// destinationError wraps an error from creating the destination.
func destinationError(err error) error {
	if errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("%w: %v", ErrPermission, err)
	}
	return wrapError(ErrDestination, err)
}

// errWriter keeps the first write error, which archivers drop when they
// flush the archive while closing their writer.
type errWriter struct {
	w   io.Writer
	err error
}

func (w *errWriter) Write(p []byte) (int, error) {
	n, err := w.w.Write(p)
	if err != nil && w.err == nil {
		w.err = err
	}
	return n, err
}

func (e *executorImpl) runList(ctx context.Context) error {
	start := time.Now()
	res := listResult{
		Operation: opList,
		Source:    e.cfg.Source,
	}

	file, err := os.Open(e.sourcePath)
	if err != nil {
		return wrapError(ErrSourceNotFound, err)
	}
	defer func() { _ = file.Close() }()

	format, err := e.determineFormat(ctx, e.sourcePath, file)
	if err != nil {
		return err
	}

	if e.cfg.VerifyIntegrity {
		if err := e.verifyArchiveReadable(ctx, e.sourcePath, file, format); err != nil {
			return wrapError(ErrCorrupted, err)
		}
		res.Verified = true
		if err := resetReader(file); err != nil {
			return wrapError(ErrCorrupted, err)
		}
	}

	entries, err := e.walkArchive(ctx, file, e.sourcePath, format)
	if err != nil {
		return err
	}

	filtered := make([]listEntry, 0, len(entries))
	var filteredSize int64
	for _, entry := range entries {
		if !matchesFilters(filepath.ToSlash(entry.Path), e.cfg.Include, e.cfg.Exclude) {
			continue
		}
		filtered = append(filtered, entry)
		if !entry.IsDir {
			filteredSize += entry.Size
		}
	}

	res.Entries = filtered
	res.TotalFiles = len(filtered)
	res.TotalSize = filteredSize
	res.ElapsedTime = time.Since(start).String()
	return e.resultWriter(res)
}

func (e *executorImpl) determineFormat(ctx context.Context, path string, reader archives.ReaderAtSeeker) (archives.Format, error) {
	if cfgFmt := strings.TrimSpace(e.cfg.Format); cfgFmt != "" {
		format, err := formatFromString(cfgFmt, e.cfg.CompressionLevel)
		if err != nil {
			return nil, wrapError(ErrFormatDetection, err)
		}
		return applyPassword(format, e.cfg.Password), nil
	}

	if _, err := reader.Seek(0, io.SeekStart); err != nil {
		return nil, wrapError(ErrFormatDetection, err)
	}

	format, _, err := archives.Identify(ctx, filepath.Base(path), reader)
	if err != nil {
		return nil, wrapError(ErrFormatDetection, err)
	}
	return applyPassword(format, e.cfg.Password), nil
}

func applyPassword(format archives.Format, password string) archives.Format {
	if password == "" {
		return format
	}

	switch f := format.(type) {
	case archives.SevenZip:
		f.Password = password
		return f
	case *archives.SevenZip:
		f.Password = password
		return f
	case archives.Rar:
		f.Password = password
		return f
	case *archives.Rar:
		f.Password = password
		return f
	}
	return format
}

func (e *executorImpl) archiveFormatForCreate() (archives.Format, error) {
	formatName := strings.TrimSpace(e.cfg.Format)
	if formatName == "" {
		formatName = extensionToFormat(e.cfg.Destination)
	}
	if formatName == "" {
		return nil, wrapError(ErrFormatDetection, fmt.Errorf("could not infer format; specify with.format"))
	}
	return formatFromString(formatName, e.cfg.CompressionLevel)
}

func (e *executorImpl) verifyArchiveReadable(ctx context.Context, path string, stream archives.ReaderAtSeeker, format archives.Format) error {
	var (
		file       *os.File
		needsClose bool
		err        error
		reader     = stream
	)

	if reader == nil {
		file, err = os.Open(path) //nolint:gosec // path is the archive the step just created
		if err != nil {
			return err
		}
		reader = file
		needsClose = true
	}

	defer func() {
		if needsClose {
			_ = file.Close()
		}
	}()

	if format == nil {
		format, err = e.determineFormat(ctx, path, reader)
		if err != nil {
			return err
		}
		if err := resetReader(reader); err != nil {
			return err
		}
	}

	fsys, err := e.openArchiveFS(ctx, path, reader, format)
	if err != nil {
		return err
	}

	return fs.WalkDir(fsys, ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		f, err := fsys.Open(rel)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(io.Discard, f)
		closeErr := f.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
}

func (e *executorImpl) walkArchive(ctx context.Context, file *os.File, path string, format archives.Format) ([]listEntry, error) {
	if err := resetReader(file); err != nil {
		return nil, wrapError(ErrCorrupted, err)
	}

	fsys, err := e.openArchiveFS(ctx, path, file, format)
	if err != nil {
		return nil, wrapError(ErrCorrupted, err)
	}

	var entries []listEntry
	if walkErr := fs.WalkDir(fsys, ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if rel == "." {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		entries = append(entries, listEntry{
			Path:    filepath.ToSlash(rel),
			Size:    info.Size(),
			Mode:    info.Mode().String(),
			ModTime: info.ModTime(),
			IsDir:   d.IsDir(),
		})
		return nil
	}); walkErr != nil {
		return nil, wrapError(ErrCorrupted, walkErr)
	}

	return entries, nil
}

func (e *executorImpl) openArchiveFS(ctx context.Context, path string, stream archives.ReaderAtSeeker, format archives.Format) (fs.FS, error) {
	if format != nil {
		if extraction, ok := format.(archives.Extraction); ok {
			af := &archives.ArchiveFS{
				Format:  extraction,
				Context: ctx,
				Path:    path,
			}
			if stream != nil {
				section, err := newSectionReader(stream)
				if err != nil {
					return nil, err
				}
				af.Stream = section
			}
			return af, nil
		}
	}
	return archives.FileSystem(ctx, path, stream)
}

func extensionToFormat(path string) string {
	name := strings.ToLower(filepath.Base(path))
	switch {
	case strings.HasSuffix(name, ".tar.gz"), strings.HasSuffix(name, ".tgz"):
		return "tar.gz"
	case strings.HasSuffix(name, ".tar.bz2"), strings.HasSuffix(name, ".tbz2"), strings.HasSuffix(name, ".tbz"):
		return "tar.bz2"
	case strings.HasSuffix(name, ".tar.xz"), strings.HasSuffix(name, ".txz"):
		return "tar.xz"
	case strings.HasSuffix(name, ".tar.zst"), strings.HasSuffix(name, ".tar.zstd"):
		return "tar.zst"
	case strings.HasSuffix(name, ".tar"):
		return "tar"
	case strings.HasSuffix(name, ".zip"):
		return "zip"
	case strings.HasSuffix(name, ".gz"):
		return "gz"
	case strings.HasSuffix(name, ".bz2"):
		return "bz2"
	case strings.HasSuffix(name, ".xz"):
		return "xz"
	case strings.HasSuffix(name, ".zst"), strings.HasSuffix(name, ".zstd"):
		return "zst"
	case strings.HasSuffix(name, ".lz4"):
		return "lz4"
	default:
		return ""
	}
}

func formatFromString(name string, compressionLevel int) (archives.Format, error) {
	switch strings.ToLower(name) {
	case "zip":
		return zipWithLevel(compressionLevel), nil
	case "tar":
		return archives.Tar{}, nil
	case "tar.gz", "tgz":
		return archives.CompressedArchive{
			Archival:    archives.Tar{},
			Extraction:  archives.Tar{},
			Compression: gzWithLevel(compressionLevel),
		}, nil
	case "tar.bz2", "tbz2", "tbz":
		return archives.CompressedArchive{
			Archival:    archives.Tar{},
			Extraction:  archives.Tar{},
			Compression: bz2WithLevel(compressionLevel),
		}, nil
	case "tar.xz", "txz":
		return archives.CompressedArchive{
			Archival:    archives.Tar{},
			Extraction:  archives.Tar{},
			Compression: archives.Xz{},
		}, nil
	case "tar.zst", "tar.zstd":
		return archives.CompressedArchive{
			Archival:    archives.Tar{},
			Extraction:  archives.Tar{},
			Compression: archives.Zstd{},
		}, nil
	case "gz":
		return gzWithLevel(compressionLevel), nil
	case "bz2":
		return bz2WithLevel(compressionLevel), nil
	case "xz":
		return archives.Xz{}, nil
	case "zst", "zstd":
		return archives.Zstd{}, nil
	case "lz4":
		return archives.Lz4{}, nil
	case "7z":
		return archives.SevenZip{}, nil
	case "rar":
		return archives.Rar{}, nil
	default:
		return nil, fmt.Errorf("unknown format %q", name)
	}
}

// zipWithLevel compresses with Deflate, because the zero value of archives.Zip
// stores files as they are. Level 0 asks for that; the library takes no other
// level for zip.
func zipWithLevel(level int) archives.Zip {
	if level == 0 {
		return archives.Zip{Compression: zip.Store}
	}
	return archives.Zip{Compression: zip.Deflate}
}

func gzWithLevel(level int) archives.Gz {
	if level < 0 {
		return archives.Gz{}
	}
	return archives.Gz{CompressionLevel: level}
}

func bz2WithLevel(level int) archives.Bz2 {
	if level < 0 {
		return archives.Bz2{}
	}
	return archives.Bz2{CompressionLevel: level}
}

// mkdirInRoot creates dir, relative to root, with its missing parents.
func mkdirInRoot(root *os.Root, dir string) error {
	if err := root.MkdirAll(dir, 0o755); err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return fmt.Errorf("%w: %w", ErrPermission, err)
		}
		return fmt.Errorf("%w: %w", ErrDestination, err)
	}
	return nil
}

// removeInRoot removes the file, link, or empty directory at name, relative
// to root. A missing name is not an error.
func removeInRoot(root *os.Root, name string) error {
	err := root.Remove(name)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("%w: %w", ErrPermission, err)
	}
	return fmt.Errorf("%w: %w", ErrDestination, err)
}

// linkTargetWithin returns linkTarget in clean form relative to linkDir, the
// directory a link is created in, and fails when the target leaves destReal.
// linkDir and the links the target passes through are resolved on disk, so
// neither a link an earlier entry created nor one the destination already held
// can carry the target outside. In clean form, ".." elements only lead, so
// entries extracted later cannot redirect the link.
func linkTargetWithin(destReal, linkDir, linkTarget string) (string, error) {
	dirReal, err := filepath.EvalSymlinks(linkDir)
	if err != nil {
		return "", wrapError(ErrDestination, err)
	}
	rel, err := filepath.Rel(dirReal, filepath.Join(dirReal, linkTarget))
	if err != nil {
		return "", wrapError(ErrExtract, err)
	}
	if !resolvesWithin(destReal, dirReal, rel) {
		return "", fmt.Errorf("%w: symlink target %q escapes destination", ErrCorrupted, linkTarget)
	}
	return rel, nil
}

// maxLinkHops bounds the links resolvesWithin follows, so a cycle of links ends.
const maxLinkHops = 40

// resolvesWithin reports whether target, read from dir, stays inside root at
// every step when the links on disk are followed. Elements that do not exist
// are taken as written. Like os.Root, it treats an absolute link as leaving
// root. root and dir are resolved paths.
func resolvesWithin(root, dir, target string) bool {
	cur := dir
	parts := strings.Split(filepath.ToSlash(target), "/")
	for hops := 0; len(parts) > 0; {
		part := parts[0]
		parts = parts[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
		default:
			next := filepath.Join(cur, part)
			link, err := os.Readlink(next)
			if err != nil {
				// next is not a link, or does not exist yet.
				cur = next
				break
			}
			// On Windows, a link with a volume name or a leading separator
			// is absolute even when filepath.IsAbs reports false.
			link = filepath.ToSlash(link)
			if hops++; hops > maxLinkHops || filepath.VolumeName(link) != "" || strings.HasPrefix(link, "/") {
				return false
			}
			parts = append(strings.Split(link, "/"), parts...)
		}
		if !pathWithin(root, cur) {
			return false
		}
	}
	return true
}

// fileModeFor returns the permission bits to create an entry's file with.
// os.Root takes no other bits, so setuid, setgid, and sticky bits are dropped.
func fileModeFor(info archives.FileInfo) fs.FileMode {
	mode := info.Mode().Perm()
	if mode == 0 {
		return 0o644
	}
	return mode
}

func resetReader(r archives.ReaderAtSeeker) error {
	if r == nil {
		return nil
	}
	_, err := r.Seek(0, io.SeekStart)
	return err
}

func newSectionReader(r archives.ReaderAtSeeker) (*io.SectionReader, error) {
	if r == nil {
		return nil, fmt.Errorf("nil reader")
	}
	current, err := r.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil, err
	}
	size, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, err
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if _, err := r.Seek(current, io.SeekStart); err != nil {
		return nil, err
	}
	return io.NewSectionReader(r, 0, size), nil
}
