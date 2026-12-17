// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
)

const (
	recentAttemptWindow = 16
	attemptReadPage     = 64
	attemptRefreshPage  = 1024
	attemptIndexFile    = ".recent-attempts.json"
)

var errAttemptWindowUnavailable = errors.New("recent attempt window unavailable")

// A visible slot exists before its first status write. Index directory names,
// not attempt IDs (which can be reused) or the set of readable statuses.
type recentAttemptIndex struct {
	RunModTime int64    `json:"runModTime"`
	Names      []string `json:"names"`
	More       bool     `json:"more,omitempty"`
}

// The reserved filename cannot be a child run ID. Using the child container
// keeps both index replacement and first child creation from changing the
// run directory timestamp used to detect older writers.
func loadRecentAttempts(dir string) *recentAttemptIndex {
	f, err := fileutil.Open(filepath.Join(dir, SubDAGRunsDir, attemptIndexFile))
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	const maxIndexSize = 32 << 10
	data, err := io.ReadAll(io.LimitReader(f, maxIndexSize+1))
	var index recentAttemptIndex
	if err != nil || len(data) > maxIndexSize || json.Unmarshal(data, &index) != nil || len(index.Names) > recentAttemptWindow ||
		(index.More && len(index.Names) != recentAttemptWindow) {
		return nil
	}
	for i, name := range index.Names {
		if !reAttemptDir.MatchString(name) || strings.ContainsAny(name, `/\`) ||
			(i > 0 && !attemptDirNewer(index.Names[i-1], name)) {
			return nil
		}
	}
	info, err := fileutil.Stat(dir)
	if err != nil || info.ModTime().UnixNano() != index.RunModTime {
		return nil
	}
	return &index
}

// A page of directory entries is not ordered. Only use it if it covers
// the whole directory; otherwise neither the newest slot nor the absence
// of a later saved status can be inferred from it.
func attemptPage(dir string, limit int) ([]string, error) {
	f, err := fileutil.Open(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var names []string
	for {
		entries, err := f.ReadDir(limit + 1)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		limit -= len(entries)
		if limit < 0 {
			return nil, errAttemptWindowUnavailable
		}
		for _, entry := range entries {
			if entry.IsDir() && reAttemptDir.MatchString(entry.Name()) {
				names = append(names, entry.Name())
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}
	sort.Slice(names, func(i, j int) bool { return attemptDirNewer(names[i], names[j]) })
	return names, nil
}

func (dr DAGRun) recentAttemptDirs(ctx context.Context) ([]string, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if index := loadRecentAttempts(dr.baseDir); index != nil {
		// A hide can race the advisory refresh. Do not serve a removed
		// directory from the status cache or follow a substituted symlink.
		for _, name := range index.Names {
			info, err := os.Lstat(filepath.Join(dr.baseDir, name))
			if err != nil || !info.IsDir() {
				return nil, false, errAttemptWindowUnavailable
			}
		}
		return index.Names, index.More, nil
	}
	names, err := attemptPage(dr.baseDir, attemptReadPage)
	return names, false, err
}

// Retry creation already holds the DAG's run lock. Extend its previous
// window or bootstrap a bounded page after an upgrade or a visibility change.
// A failed index update must not turn a successful retry or hide into a failure.
func refreshRecentAttempts(ctx context.Context, dir string, previous *recentAttemptIndex, added string) {
	if err := writeRecentAttempts(dir, previous, added); err != nil {
		logger.Debug(ctx, "Failed to refresh recent attempts", tag.Error(err))
	}
}

func writeRecentAttempts(dir string, index *recentAttemptIndex, added string) error {
	indexDir := filepath.Join(dir, SubDAGRunsDir)
	if index == nil {
		if err := fileutil.MkdirAll(indexDir, 0o750); err != nil {
			return err
		}
	}
	info, err := fileutil.Stat(dir)
	if err != nil {
		return err
	}
	if index == nil {
		names, err := attemptPage(dir, attemptRefreshPage)
		if err != nil {
			return err
		}
		index = &recentAttemptIndex{Names: names}
	} else {
		index.Names = append(index.Names, added)
		sort.Slice(index.Names, func(i, j int) bool { return attemptDirNewer(index.Names[i], index.Names[j]) })
	}
	if len(index.Names) > recentAttemptWindow {
		index.Names = index.Names[:recentAttemptWindow]
		index.More = true
	}
	index.RunModTime = info.ModTime().UnixNano()
	data, err := json.Marshal(index)
	if err != nil {
		return err
	}
	return fileutil.WriteFileAtomic(filepath.Join(indexDir, attemptIndexFile), data, 0o600)
}
