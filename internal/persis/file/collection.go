// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package file provides filesystem persistence implementations.
package file

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

const recordLockDirectoryName = ".dagu_record_locks"

// Collection implements [persis.Collection] as a directory of JSON files.
// "/" in record IDs maps to the OS path separator, so hierarchical IDs
// become nested subdirectories on disk.
type Collection struct {
	dir          string
	idPrefixes   []string
	indent       bool
	lockByParent bool
	mu           sync.RWMutex

	// beforeHeldCheck is a test seam. When set, it runs just before a write
	// verifies that the record lock is still held, so tests can lose the lock
	// at that point.
	beforeHeldCheck func()
}

var _ persis.Collection = (*Collection)(nil)

// CollectionOption configures a file-backed [Collection].
type CollectionOption func(*Collection)

// WithIndentedJSON stores records as two-space indented JSON on disk.
func WithIndentedJSON() CollectionOption {
	return func(c *Collection) { c.indent = true }
}

func withIDPrefixes(prefixes ...string) CollectionOption {
	return func(c *Collection) {
		prefixes = append([]string(nil), prefixes...)
		sort.Strings(prefixes)
		c.idPrefixes = c.idPrefixes[:0]
		for _, prefix := range prefixes {
			if len(c.idPrefixes) == 0 || !strings.HasPrefix(prefix, c.idPrefixes[len(c.idPrefixes)-1]) {
				c.idPrefixes = append(c.idPrefixes, prefix)
			}
		}
	}
}

// NewCollection creates a collection backed by dir. The directory is created
// lazily on the first write.
func NewCollection(dir string, opts ...CollectionOption) *Collection {
	c := &Collection{dir: dir}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

func sameRecord(a, b *persis.Record) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ID == b.ID && bytes.Equal(a.Data, b.Data)
}

// ─── Collection methods ───────────────────────────────────────────────────────

func (c *Collection) Get(_ context.Context, id string) (*persis.Record, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	path, err := c.filePath(id)
	if err != nil {
		return nil, err
	}
	return c.readFile(c.existingPath(id, path), id)
}

func (c *Collection) Put(ctx context.Context, rec *persis.Record) error {
	if rec == nil {
		return fmt.Errorf("file backend: nil record")
	}
	return c.withRecordLock(ctx, rec.ID, func() error {
		c.mu.Lock()
		defer c.mu.Unlock()

		path, err := c.writePath(rec.ID)
		if err != nil {
			return err
		}
		if err := c.writeFile(path, rec, false, nil); err != nil {
			return err
		}
		_, err = c.removeFiles(c.rawPath(rec.ID, path))
		return err
	})
}

// Create atomically inserts rec. Returns [persis.ErrConflict] when a
// record with rec.ID already exists.
func (c *Collection) Create(ctx context.Context, rec *persis.Record) error {
	if rec == nil {
		return fmt.Errorf("file backend: nil record")
	}
	return c.withRecordLock(ctx, rec.ID, func() error {
		c.mu.Lock()
		defer c.mu.Unlock()

		path, err := c.writePath(rec.ID)
		if err != nil {
			return err
		}
		if raw := c.rawPath(rec.ID, path); raw != "" {
			if _, err := os.Stat(raw); err == nil {
				return persis.ErrConflict
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return c.writeFile(path, rec, true, writeGuard(ctx))
	})
}

func (c *Collection) Delete(ctx context.Context, id string) error {
	return c.withRecordLock(ctx, id, func() error {
		c.mu.Lock()
		defer c.mu.Unlock()

		path, err := c.writePath(id)
		if err != nil {
			return err
		}
		_, err = c.removeFiles(path, c.rawPath(id, path))
		return err
	})
}

// CompareAndDelete removes expected.ID only when the current record still
// matches expected.
func (c *Collection) CompareAndDelete(ctx context.Context, expected *persis.Record) error {
	if expected == nil {
		return fmt.Errorf("file backend: nil record")
	}
	return c.withHeldRecordLock(ctx, expected.ID, func(held func() error) error {
		c.mu.Lock()
		defer c.mu.Unlock()

		path, err := c.writePath(expected.ID)
		if err != nil {
			return err
		}
		rec, err := c.readFile(c.existingPath(expected.ID, path), expected.ID)
		if err != nil {
			return err
		}
		if !sameRecord(rec, expected) {
			return persis.ErrConflict
		}
		if err := held(); err != nil {
			return err
		}
		removed, err := c.removeFiles(path, c.rawPath(expected.ID, path))
		if err != nil {
			return err
		}
		if !removed {
			return persis.ErrNotFound
		}
		return nil
	})
}

// RecordIDs returns record IDs matching prefix without decoding record payloads.
func (c *Collection) RecordIDs(_ context.Context, prefix string) ([]string, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	ids, err := c.collectIDs(prefix)
	if err != nil {
		return nil, err
	}
	sort.Strings(ids)
	return ids, nil
}

// RecordVersion returns a cheap version token for cache validation.
func (c *Collection) RecordVersion(_ context.Context, id string) (string, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	path, err := c.filePath(id)
	if err != nil {
		return "", err
	}
	info, err := fileutil.Stat(c.existingPath(id, path))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", persis.ErrNotFound
		}
		return "", err
	}
	return fmt.Sprintf("%d/%d", info.ModTime().UTC().UnixNano(), info.Size()), nil
}

// withDirLock runs fn while holding the directory lock in lockDir. fn receives
// a check that returns an error once the lock is no longer held by this
// process, for example because stale-lock recovery handed it to another one.
// A caller that writes shared state calls it right before the write. The
// check followed by the write is not atomic, so it only narrows the window in
// which a lost lock goes unnoticed; it does not close it.
func withDirLock(ctx context.Context, lockDir string, fn func(held func() error) error) error {
	held, unlock, err := lockDirectory(ctx, lockDir)
	if err != nil {
		return err
	}
	defer unlock()
	return fn(held)
}

func lockDirectory(ctx context.Context, lockDir string) (func() error, func(), error) {
	lock := dirlock.New(lockDir, &dirlock.LockOptions{
		StaleThreshold: 30 * time.Second,
		RetryInterval:  50 * time.Millisecond,
	})
	if err := lock.Lock(ctx); err != nil {
		return nil, nil, err
	}
	return func() error {
		if !lock.IsHeldByMe() {
			return fmt.Errorf("file backend: record lock lost before the write: %w", dirlock.ErrLockNotHeld)
		}
		return nil
	}, func() { _ = lock.Unlock() }, nil
}

func (c *Collection) List(_ context.Context, q persis.ListQuery) (*persis.Page, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	recs, err := c.collect(q.Prefix, q.Since, q.Until)
	if err != nil {
		return nil, err
	}

	sort.Slice(recs, func(i, j int) bool {
		ti, tj := recs[i].CreatedAt, recs[j].CreatedAt
		if ti.Equal(tj) {
			return recs[i].ID < recs[j].ID
		}
		return ti.Before(tj)
	})

	recs = applycursor(recs, q.Cursor)

	limit := q.Limit
	if limit <= 0 {
		limit = len(recs)
	}

	var nextCursor string
	if len(recs) > limit {
		nextCursor = encodeCursor(recs[limit-1].CreatedAt, recs[limit-1].ID)
		recs = recs[:limit]
	}

	return &persis.Page{Records: recs, NextCursor: nextCursor}, nil
}

// CompareAndSwap atomically replaces the record's Data only when the current
// Data equals expected. Returns [persis.ErrConflict] on mismatch.
func (c *Collection) CompareAndSwap(ctx context.Context, id string, expected, next []byte) error {
	return c.withHeldRecordLock(ctx, id, func(held func() error) error {
		c.mu.Lock()
		defer c.mu.Unlock()

		path, err := c.writePath(id)
		if err != nil {
			return err
		}
		rec, err := c.readFile(c.existingPath(id, path), id)
		if err != nil {
			return err
		}
		if !bytes.Equal(rec.Data, expected) {
			return persis.ErrConflict
		}
		if err := held(); err != nil {
			return err
		}
		rec.Data = next
		rec.UpdatedAt = time.Now().UTC()
		if err := c.writeFile(path, rec, false, writeGuard(ctx)); err != nil {
			return err
		}
		_, err = c.removeFiles(c.rawPath(id, path))
		return err
	})
}

// RemoveCorrupt removes id only when its file is invalid JSON. A non-zero
// staleBefore restricts removal to files last modified at or before that time.
func (c *Collection) RemoveCorrupt(ctx context.Context, id string, staleBefore time.Time) (bool, error) {
	var removed bool
	err := c.withRecordLock(ctx, id, func() error {
		c.mu.Lock()
		defer c.mu.Unlock()

		path, err := c.writePath(id)
		if err != nil {
			return err
		}
		path = c.existingPath(id, path)
		info, err := os.Stat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return persis.ErrNotFound
			}
			return err
		}
		if !staleBefore.IsZero() && info.ModTime().After(staleBefore) {
			return nil
		}
		raw, err := fileutil.ReadFile(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return persis.ErrNotFound
			}
			return err
		}
		if json.Valid(raw) {
			return persis.ErrConflict
		}
		if err := fileutil.RemoveFileDurable(path); err != nil {
			return err
		}
		removed = true
		return nil
	})
	return removed, err
}

// ─── internal helpers ─────────────────────────────────────────────────────────

func (c *Collection) filePath(id string) (string, error) {
	if !c.acceptsID(id) {
		return "", persis.ErrNotFound
	}
	return pathUnderRoot(c.dir, idToRelPath(id), id, "record ID")
}

func (c *Collection) writePath(id string) (string, error) {
	if !c.acceptsID(id) {
		return "", fmt.Errorf("file backend: record ID %q is outside this collection", id)
	}
	return pathUnderRoot(c.dir, idToRelPath(id), id, "record ID")
}

// rawPath returns where the record id was written before IDs were escaped,
// when that is not path. It is empty when a listing would report a file
// there as another record, so one record never reads or removes another's
// file, and when this OS cannot hold the raw name (see idToRelPath).
func (c *Collection) rawPath(id, path string) string {
	rel := rawRelPath(id)
	if relPathToID(rel) != id || !rawNameUsable(id, false) {
		return ""
	}
	raw, err := pathUnderRoot(c.dir, rel, id, "record ID")
	if err != nil || raw == path {
		return ""
	}
	return raw
}

// existingPath returns path, or the record's raw path unless that is known
// to be missing while path is too. A raw path that cannot be inspected is
// returned, so the caller reports why.
func (c *Collection) existingPath(id, path string) string {
	raw := c.rawPath(id, path)
	if raw == "" {
		return path
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		return path
	}
	if _, err := os.Stat(raw); errors.Is(err, os.ErrNotExist) {
		return path
	}
	return raw
}

// removeFiles removes the files at paths, skipping empty paths and missing
// files, and the directories left empty. It reports whether it removed any.
func (c *Collection) removeFiles(paths ...string) (bool, error) {
	removed := false
	for _, path := range paths {
		if path == "" {
			continue
		}
		if err := fileutil.Remove(path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return removed, err
		}
		removed = true
		removeEmptyDirs(filepath.Dir(path), c.dir)
	}
	return removed, nil
}

func (c *Collection) acceptsID(id string) bool {
	if len(c.idPrefixes) == 0 {
		return true
	}
	for _, prefix := range c.idPrefixes {
		if strings.HasPrefix(id, prefix) {
			return true
		}
	}
	return false
}

func (c *Collection) withRecordLock(ctx context.Context, id string, fn func() error) error {
	return c.withHeldRecordLock(ctx, id, func(func() error) error { return fn() })
}

// withHeldRecordLock is like withRecordLock, but fn also receives the check
// described on withDirLock.
func (c *Collection) withHeldRecordLock(ctx context.Context, id string, fn func(held func() error) error) error {
	held, unlock, err := c.LockRecord(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	return fn(func() error {
		if c.beforeHeldCheck != nil {
			c.beforeHeldCheck()
		}
		return held()
	})
}

// LockRecord excludes writers of id across collection instances. The caller
// can read the record and must release the lock when it has finished.
func (c *Collection) LockRecord(ctx context.Context, id string) (held func() error, unlock func(), err error) {
	bucket, err := c.recordBucket(id)
	if err != nil {
		return nil, nil, err
	}
	return c.lockBucket(ctx, bucket)
}

func (c *Collection) recordBucket(id string) (byte, error) {
	if _, err := c.writePath(id); err != nil {
		return 0, err
	}
	key := id
	if c.lockByParent {
		// Deletion may prune the shared directory of records for one root.
		key, _, _ = strings.Cut(id, "/")
	}
	return sha256.Sum256([]byte(key))[0], nil
}

func (c *Collection) lockBucket(ctx context.Context, bucket byte) (func() error, func(), error) {
	return lockDirectory(ctx, filepath.Join(c.dir, recordLockDirectoryName, fmt.Sprintf("%02x", bucket)))
}

// LockRecords locks the buckets of ids once each in a stable order.
func (c *Collection) LockRecords(ctx context.Context, ids ...string) (held func() error, unlock func(), err error) {
	buckets := make(map[byte]bool, len(ids))
	for _, id := range ids {
		bucket, err := c.recordBucket(id)
		if err != nil {
			return nil, nil, err
		}
		buckets[bucket] = true
	}
	var order []byte
	for bucket := range buckets {
		order = append(order, bucket)
	}
	slices.Sort(order)
	var checks []func() error
	var releases []func()
	unlock = func() {
		for _, release := range slices.Backward(releases) {
			release()
		}
	}
	for _, bucket := range order {
		check, release, err := c.lockBucket(ctx, bucket)
		if err != nil {
			unlock()
			return nil, nil, err
		}
		checks = append(checks, check)
		releases = append(releases, release)
	}
	return func() error {
		for _, check := range checks {
			if err := check(); err != nil {
				return err
			}
		}
		return nil
	}, unlock, nil
}

func pathUnderRoot(root, rel, id, kind string) (string, error) {
	base := filepath.Clean(root)
	full := filepath.Clean(filepath.Join(base, rel))
	rel, err := filepath.Rel(base, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("file backend: %s %q escapes collection root", kind, id)
	}
	return full, nil
}

// readFile reads the record id from path.
func (c *Collection) readFile(path, id string) (*persis.Record, error) {
	raw, err := fileutil.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, persis.ErrNotFound
		}
		return nil, err
	}
	if !json.Valid(raw) {
		return nil, fmt.Errorf("file backend: %w at %q: invalid JSON", persis.ErrCorrupt, path)
	}

	// On Windows, a stat fails with "Access is denied" while another
	// writer is deleting the file; fileutil.Stat retries that error.
	info, err := fileutil.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, persis.ErrNotFound
		}
		return nil, err
	}
	mtime := info.ModTime().UTC()
	data := raw
	if c.indent {
		// Normalize indentation so byte-based comparisons use canonical JSON.
		var buf bytes.Buffer
		_ = json.Compact(&buf, raw)
		data = buf.Bytes()
	}
	return &persis.Record{
		ID:        id,
		Data:      data,
		CreatedAt: mtime,
		UpdatedAt: mtime,
	}, nil
}

// writeGuard returns the check of the write guard that ctx carries.
func writeGuard(ctx context.Context) func() error {
	return func() error { return persis.CheckWriteGuard(ctx) }
}

// writeFile writes rec at path. check, when set, runs once the contents are
// staged and synced, right before they become visible; its error writes
// nothing.
func (c *Collection) writeFile(path string, rec *persis.Record, exclusive bool, check func() error) error {
	if rec == nil {
		return fmt.Errorf("file backend: nil record")
	}
	if !json.Valid(rec.Data) {
		return fmt.Errorf("file backend: invalid JSON record %q", rec.ID)
	}
	body := rec.Data
	if c.indent {
		// Preserve the human-readable format for indented collections.
		var buf bytes.Buffer
		if err := json.Indent(&buf, rec.Data, "", "  "); err != nil {
			return fmt.Errorf("file backend: indent record %q: %w", rec.ID, err)
		}
		body = buf.Bytes()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	if err := fileutil.WriteFileAtomicChecked(path, body, 0o600, exclusive, check); err != nil {
		if exclusive && errors.Is(err, fs.ErrExist) {
			return persis.ErrConflict
		}
		return err
	}
	mtime := rec.UpdatedAt
	if mtime.IsZero() {
		mtime = rec.CreatedAt
	}
	if mtime.IsZero() {
		return nil
	}
	return os.Chtimes(path, mtime, mtime)
}

func (c *Collection) collectIDs(prefix string) ([]string, error) {
	var ids []string
	err := c.walkRecords(prefix, func(_, _, id string) error {
		ids = append(ids, id)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// collect walks the collection directory and returns records matching the
// given prefix and time bounds. Corrupt or missing files are silently skipped.
func (c *Collection) collect(prefix string, since, until *time.Time) ([]*persis.Record, error) {
	var recs []*persis.Record
	err := c.walkRecords(prefix, func(path, _, id string) error {
		r, err := c.readFile(path, id)
		if err != nil {
			return nil // skip corrupt records
		}
		if since != nil && r.CreatedAt.Before(*since) {
			return nil
		}
		if until != nil && !r.CreatedAt.Before(*until) {
			return nil
		}
		recs = append(recs, r)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return recs, nil
}

// walkRecords calls fn with the path, the path relative to the collection,
// and the ID of each record file matching prefix. It skips a file that reads
// of its record do not use: a raw file whose record also has its escaped
// file, as a rewrite that stops between writing one and removing the other
// leaves, and a file at neither path of its record.
func (c *Collection) walkRecords(prefix string, fn func(path, rel, id string) error) error {
	return c.walk(prefix, func(path string) error {
		if !strings.HasSuffix(path, ".json") {
			return nil
		}
		rel, _ := filepath.Rel(c.dir, path)
		id := relPathToID(rel)
		if !c.acceptsID(id) {
			return nil
		}
		if prefix != "" && !strings.HasPrefix(id, prefix) {
			return nil
		}
		if escaped := idToRelPath(id); rel != escaped {
			if rel != rawRelPath(id) {
				return nil
			}
			if _, err := os.Stat(filepath.Join(c.dir, escaped)); !errors.Is(err, os.ErrNotExist) {
				return nil
			}
		}
		return fn(path, rel, id)
	})
}

// walk calls fn with the path of each file in the folders that can hold
// records matching prefix.
func (c *Collection) walk(prefix string, fn func(path string) error) error {
	roots, err := c.walkRoots(prefix)
	if err != nil {
		return err
	}
	for _, root := range roots {
		if err := walkFiles(root, fn); err != nil {
			return err
		}
	}
	return nil
}

// walkFiles calls fn with the path of each file under dir, passing over lock
// folders and a folder that is missing or removed during the walk.
func walkFiles(dir string, fn func(path string) error) error {
	if name := filepath.Base(dir); name == recordLockDirectoryName || dirlock.IsLockDirectoryName(name) {
		return nil
	}
	// On Windows, opening a folder that another process is removing answers
	// "Access is denied"; fileutil waits until it is gone and then reports it
	// missing. A root that is a file, such as a.json for the prefix
	// "a.json/", holds no records either.
	entries, err := fileutil.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if entry.IsDir() {
			err = walkFiles(path, fn)
		} else {
			err = fn(path)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (c *Collection) walkRoots(prefix string) ([]string, error) {
	if len(c.idPrefixes) == 0 {
		return c.prefixWalkRoots(prefix)
	}

	var roots []string
	for _, idPrefix := range c.idPrefixes {
		scanPrefix := idPrefix
		if strings.HasPrefix(prefix, idPrefix) {
			scanPrefix = prefix
		} else if prefix != "" && !strings.HasPrefix(idPrefix, prefix) {
			continue
		}
		prefixRoots, err := c.prefixWalkRoots(scanPrefix)
		if err != nil {
			return nil, err
		}
		for _, root := range prefixRoots {
			if !slices.Contains(roots, root) {
				roots = append(roots, root)
			}
		}
	}
	// The collection directory holds every other root, so walking it alone
	// visits each record once.
	if slices.Contains(roots, c.dir) {
		return []string{c.dir}, nil
	}
	return roots, nil
}

// prefixWalkRoots returns the deepest directory shared by IDs matching
// prefix, and also the directory that held them before IDs were escaped,
// when that differs and this OS can hold it.
func (c *Collection) prefixWalkRoots(prefix string) ([]string, error) {
	// Use everything up to the last "/" as the subdirectory to walk.
	lastSlash := strings.LastIndex(prefix, "/")
	if lastSlash <= 0 {
		return []string{c.dir}, nil
	}
	dirID := prefix[:lastSlash]
	segments := strings.Split(dirID, "/")
	for i, segment := range segments {
		segments[i] = escapeSegment(segment, true)
	}
	root, err := c.walkRootUnder(filepath.Join(segments...), prefix)
	if err != nil {
		return nil, err
	}
	roots := []string{root}
	if rawNameUsable(dirID, true) {
		raw, err := c.walkRootUnder(filepath.FromSlash(dirID), prefix)
		if err != nil {
			return nil, err
		}
		if raw != root {
			roots = append(roots, raw)
		}
	}
	return roots, nil
}

func (c *Collection) walkRootUnder(rel, prefix string) (string, error) {
	root := filepath.Clean(c.dir)
	sub := filepath.Clean(filepath.Join(root, rel))
	relToRoot, err := filepath.Rel(root, sub)
	if err != nil || relToRoot == ".." || strings.HasPrefix(relToRoot, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("file backend: record prefix %q escapes collection root", prefix)
	}
	return sub, nil
}

// ─── cursor helpers ───────────────────────────────────────────────────────────

type cursorVal struct {
	C time.Time `json:"c"`
	I string    `json:"i"`
}

func encodeCursor(createdAt time.Time, id string) string {
	b, _ := json.Marshal(cursorVal{C: createdAt, I: id})
	return base64.RawStdEncoding.EncodeToString(b)
}

func decodeCursor(s string) (cursorVal, bool) {
	b, err := base64.RawStdEncoding.DecodeString(s)
	if err != nil {
		return cursorVal{}, false
	}
	var v cursorVal
	if err := json.Unmarshal(b, &v); err != nil {
		return cursorVal{}, false
	}
	return v, true
}

func applycursor(recs []*persis.Record, cursor string) []*persis.Record {
	if cursor == "" {
		return recs
	}
	cv, ok := decodeCursor(cursor)
	if !ok {
		return recs
	}
	for i, r := range recs {
		after := r.CreatedAt.After(cv.C)
		sameTimeAfterID := r.CreatedAt.Equal(cv.C) && r.ID > cv.I
		if after || sameTimeAfterID {
			return recs[i:]
		}
	}
	return nil
}

// removeEmptyDirs removes dir and its ancestors up to (but not including)
// stopAt if they are empty.
func removeEmptyDirs(dir, stopAt string) {
	for dir != stopAt && strings.HasPrefix(dir, stopAt) {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) > 0 {
			return
		}
		if err := fileutil.Remove(dir); err != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}
