// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import "context"

// UpdateLatestAttemptPointerForTest exposes latest-attempt pointer updates to external tests.
func UpdateLatestAttemptPointerForTest(ctx context.Context, statusFile string) error {
	return updateLatestAttemptPointer(ctx, statusFile)
}

// LatestAttemptPointerPathForTest exposes latest-attempt pointer paths to external tests.
func LatestAttemptPointerPathForTest(dagRunsDir string) string {
	return latestAttemptPointerPath(dagRunsDir)
}

// RetryCandidateCacheSizeForTest reports retained retry candidate summaries.
func RetryCandidateCacheSizeForTest(store *Store) int {
	store.retryCandidates.mu.Lock()
	defer store.retryCandidates.mu.Unlock()

	return len(store.retryCandidates.entries)
}

// SetBeforeQueuedRunVisibleForTest sets a function that runs after a queued
// run's creation renewed the lock and before the run moves into place.
func SetBeforeQueuedRunVisibleForTest(store *Store, fn func()) {
	store.beforeQueuedRunVisible = fn
}
