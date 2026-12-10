// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Package audit provides a file-based implementation of the audit Store interface.
package audit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

const (
	// auditDirName is the audit log directory under the admin logs directory.
	auditDirName = "audit"
	// auditFileExtension is the file extension for audit log files.
	auditFileExtension = ".jsonl"
	// auditDirPermissions is the permission mode for the audit logs directory.
	auditDirPermissions = 0750
	// auditFilePermissions is the permission mode for audit log files.
	auditFilePermissions = 0640
	// dateFormat is the format used for daily log file names.
	dateFormat = "2006-01-02"
)

// Dir returns the audit log directory under adminLogsDir.
func Dir(adminLogsDir string) string {
	return filepath.Join(adminLogsDir, auditDirName)
}

// Store implements audit.Store using the local filesystem.
// Audit entries are stored as JSON lines in daily log files.
type Store struct {
	baseDir string
	masker  *audit.Masker
	mu      sync.Mutex
	cleaner *cleaner
}

var _ audit.Store = (*Store)(nil)

// Option configures a Store.
type Option func(*Store)

// WithMasker sets the masker Append runs on every entry. Without it, Append
// masks common token formats only and marks no entry masked.
func WithMasker(m *audit.Masker) Option {
	return func(s *Store) {
		s.masker = m
	}
}

// New creates a new file-based audit store.
// If retentionDays > 0, a background cleaner goroutine is started to purge
// expired audit log files. Use Close() to stop the cleaner on shutdown.
func New(baseDir string, retentionDays int, opts ...Option) (*Store, error) {
	if baseDir == "" {
		return nil, errors.New("fileaudit: baseDir cannot be empty")
	}

	// Create base directory if it doesn't exist
	if err := os.MkdirAll(baseDir, auditDirPermissions); err != nil {
		return nil, fmt.Errorf("fileaudit: failed to create directory %s: %w", baseDir, err)
	}

	s := &Store{baseDir: baseDir, masker: audit.NewMasker(nil)}
	for _, opt := range opts {
		opt(s)
	}

	if retentionDays > 0 {
		s.cleaner = newCleaner(baseDir, retentionDays, s.appendDurable)
	}

	return s, nil
}

// Close stops the background cleaner if running.
func (s *Store) Close() error {
	if s.cleaner != nil {
		s.cleaner.stop()
	}
	return nil
}

// auditFilePath returns the file path for a given date.
func (s *Store) auditFilePath(date time.Time) string {
	return filepath.Join(s.baseDir, date.Format(dateFormat)+auditFileExtension)
}

// Append masks the entry and adds it to the store. The caller's entry is
// left unchanged.
func (s *Store) Append(ctx context.Context, entry *audit.Entry) error {
	return s.append(ctx, entry, false)
}

// appendDurable is Append that returns only once the entry is on disk.
func (s *Store) appendDurable(ctx context.Context, entry *audit.Entry) error {
	return s.append(ctx, entry, true)
}

func (s *Store) append(ctx context.Context, entry *audit.Entry, durable bool) error {
	if entry == nil {
		return errors.New("fileaudit: entry cannot be nil")
	}
	masked := *entry
	s.masker.Mask(ctx, &masked)

	s.mu.Lock()
	defer s.mu.Unlock()

	// Determine file path based on entry timestamp
	filePath := s.auditFilePath(masked.Timestamp)

	// Marshal entry to JSON
	data, err := json.Marshal(&masked)
	if err != nil {
		return fmt.Errorf("fileaudit: failed to marshal entry: %w", err)
	}

	// Append to file
	f, err := os.OpenFile(filePath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, auditFilePermissions) //nolint:gosec // controlled path
	if err != nil {
		return fmt.Errorf("fileaudit: failed to open file %s: %w", filePath, err)
	}
	defer func() { _ = f.Close() }()

	// Write JSON line
	if _, err := f.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("fileaudit: failed to write entry: %w", err)
	}
	if !durable {
		return nil
	}

	if err := fileutil.Sync(f); err != nil {
		return fmt.Errorf("fileaudit: failed to sync file %s: %w", filePath, err)
	}
	// The write may have created the file, so its directory entry is synced too.
	if err := fileutil.SyncDir(s.baseDir); err != nil {
		return fmt.Errorf("fileaudit: failed to sync directory %s: %w", s.baseDir, err)
	}
	return nil
}

// Query retrieves audit entries matching the filter.
func (s *Store) Query(_ context.Context, filter audit.QueryFilter) (*audit.QueryResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Determine date range to scan
	startDate := filter.StartTime
	endDate := filter.EndTime

	// Default to last 7 days if no time range specified
	if startDate.IsZero() && endDate.IsZero() {
		endDate = time.Now().UTC()
		startDate = endDate.AddDate(0, 0, -7)
	} else if startDate.IsZero() {
		startDate = endDate.AddDate(0, 0, -7)
	} else if endDate.IsZero() {
		endDate = time.Now().UTC()
	}

	// Collect all matching entries
	var allEntries []*audit.Entry

	// Get day boundaries for file iteration, preserving the original timezone.
	// Using time.Date() instead of Truncate(24h) ensures correct day boundaries
	// for non-UTC timezones. Convert endDate to the same location as startDate
	// before extracting date components to ensure consistent day boundaries.
	// Individual entries are still filtered by exact timestamps in readEntriesFromFile.
	loc := startDate.Location()
	endDateInLoc := endDate.In(loc)
	fileStartDate := time.Date(startDate.Year(), startDate.Month(), startDate.Day(), 0, 0, 0, 0, loc)
	fileEndDate := time.Date(endDateInLoc.Year(), endDateInLoc.Month(), endDateInLoc.Day(), 0, 0, 0, 0, loc)

	// Iterate through each day in the range
	for d := fileStartDate; !d.After(fileEndDate); d = d.AddDate(0, 0, 1) {
		filePath := s.auditFilePath(d)
		entries, err := s.readEntriesFromFile(filePath, filter)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue // Skip missing files
			}
			return nil, err
		}
		allEntries = append(allEntries, entries...)
	}

	// Sort by timestamp descending (newest first)
	sort.Slice(allEntries, func(i, j int) bool {
		return allEntries[i].Timestamp.After(allEntries[j].Timestamp)
	})

	total := len(allEntries)

	// Apply pagination
	limit := filter.Limit
	if limit <= 0 {
		limit = 100 // Default limit
	}
	offset := max(filter.Offset, 0)

	// Apply offset
	if offset >= len(allEntries) {
		return &audit.QueryResult{
			Entries: []*audit.Entry{},
			Total:   total,
		}, nil
	}
	allEntries = allEntries[offset:]

	// Apply limit
	if limit < len(allEntries) {
		allEntries = allEntries[:limit]
	}

	return &audit.QueryResult{
		Entries: allEntries,
		Total:   total,
	}, nil
}

// readEntriesFromFile reads and filters entries from a single file.
func (s *Store) readEntriesFromFile(filePath string, filter audit.QueryFilter) ([]*audit.Entry, error) {
	f, err := os.Open(filePath) //nolint:gosec // controlled path
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var entries []*audit.Entry
	scanner := bufio.NewScanner(f)
	fileutil.ConfigureScanner(scanner)
	scanner.Split(skipLongLines(fileutil.ScannerMaxTokenSize))
	lineNum := 0

	for scanner.Scan() {
		lineNum++
		entry := new(audit.Entry) // Allocate on heap to avoid pointer escaping issues
		if err := json.Unmarshal(scanner.Bytes(), entry); err != nil {
			slog.Warn("fileaudit: skipping malformed entry",
				slog.String("file", filePath),
				slog.Int("line", lineNum),
				slog.String("error", err.Error()))
			continue
		}

		// Apply filters
		if filter.Category != "" && entry.Category != filter.Category {
			continue
		}
		if filter.Action != "" && entry.Action != filter.Action {
			continue
		}
		if filter.Source != "" && entry.Source != filter.Source {
			continue
		}
		if filter.Surface != "" && entry.Surface != filter.Surface {
			continue
		}
		if filter.Result != "" && entry.Result != filter.Result {
			continue
		}
		if filter.CorrelationID != "" && entry.CorrelationID != filter.CorrelationID {
			continue
		}
		if filter.ResourceType != "" && entry.ResourceType != filter.ResourceType {
			continue
		}
		if filter.ResourceID != "" && entry.ResourceID != filter.ResourceID {
			continue
		}
		if filter.Workspace != "" && entry.Workspace != filter.Workspace {
			continue
		}
		if filter.CredentialID != "" && entry.CredentialID != filter.CredentialID {
			continue
		}
		if filter.CredentialType != "" && entry.CredentialType != filter.CredentialType {
			continue
		}
		if filter.MCPTool != "" && entry.MCPTool != filter.MCPTool {
			continue
		}
		if filter.UserID != "" && entry.UserID != filter.UserID {
			continue
		}
		if filter.IPAddress != "" && entry.IPAddress != filter.IPAddress {
			continue
		}
		if !filter.StartTime.IsZero() && entry.Timestamp.Before(filter.StartTime) {
			continue
		}
		if !filter.EndTime.IsZero() && entry.Timestamp.After(filter.EndTime) {
			continue
		}

		entries = append(entries, entry)
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("fileaudit: failed to read file %s: %w", filePath, err)
	}

	return entries, nil
}

// skipLongLines splits lines as bufio.ScanLines does, except that a line of
// limit bytes or more becomes an empty token, which reads as a malformed
// entry, instead of stopping the scan. Entries keep their fields whole, so
// one oversized entry must not hide the rest of its day.
func skipLongLines(limit int) bufio.SplitFunc {
	skipping := false
	return func(data []byte, atEOF bool) (int, []byte, error) {
		if !skipping {
			advance, token, err := bufio.ScanLines(data, atEOF)
			if advance == 0 && token == nil && err == nil && len(data) >= limit {
				skipping = true
				return len(data), nil, nil
			}
			return advance, token, err
		}
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			skipping = false
			return i + 1, []byte{}, nil
		}
		if atEOF {
			skipping = false
			return len(data), []byte{}, nil
		}
		return len(data), nil, nil
	}
}
