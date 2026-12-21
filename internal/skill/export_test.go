// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package skill

import (
	"context"
	"io/fs"
	"testing"
	"time"
)

// MaxFrontMatterBytes is the size limit of the front matter.
const MaxFrontMatterBytes = maxFrontMatterBytes

// HashFiles computes the hash of a list of files with the canonical form of
// Hash. Each file gives its path and its SHA-256.
func HashFiles(files []File) string {
	lines := make([]hashLine, len(files))
	for i, f := range files {
		lines[i] = hashLine{path: f.Path, sum: f.SHA256}
	}
	return hashLines(lines)
}

// ChangeTime is the status change time that the cache records for a file.
func ChangeTime(info fs.FileInfo) time.Time { return changeTime(info) }

// CacheCost is the memory that the cache counts for a read.
func CacheCost(s *Skill) int64 { return cacheCost("", s) }

// AroundReadFiles runs before and after each attempt of Read reads the files of
// the folder. It changes a package variable, so the test must not be parallel.
func AroundReadFiles(t *testing.T, before, after func()) {
	t.Helper()
	orig := readFiles
	readFiles = func(ctx context.Context, loc location, name string, entries []entry, issues []Issue) (*Skill, error) {
		before()
		defer after()
		return orig(ctx, loc, name, entries, issues)
	}
	t.Cleanup(func() { readFiles = orig })
}

// SetBeforeHeldCheck sets fn to run right before a write checks that it still
// holds the lock of the skill.
func SetBeforeHeldCheck(s *Store, fn func()) { s.beforeHeldCheck = fn }

// Root returns the skills directory of the store.
func Root(s *Store) string { return s.root }

// SettleClock moves the clock of the cache one hour forward, so the cache
// sees every entry as settled. It changes a package variable, so the test
// must not be parallel.
func SettleClock(t *testing.T) {
	t.Helper()
	orig := now
	now = func() time.Time { return orig().Add(time.Hour) }
	t.Cleanup(func() { now = orig })
}
