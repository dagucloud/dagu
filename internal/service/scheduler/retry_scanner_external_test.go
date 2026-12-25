// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/service/scheduler"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type retryCandidateDAGRunStore struct {
	testutil.DAGRunStoreStub

	candidateCalls int
	candidateFrom  persis.TimeInUTC
	listCalls      int
}

func (s *retryCandidateDAGRunStore) ListRetryCandidates(_ context.Context, from persis.TimeInUTC) ([]*ir.DAGRunStatus, error) {
	s.candidateCalls++
	s.candidateFrom = from
	return nil, nil
}

func (s *retryCandidateDAGRunStore) QueryStatuses(context.Context, persis.DAGRunStatusQuery) (persis.DAGRunStatusPage, error) {
	s.listCalls++
	return persis.DAGRunStatusPage{}, nil
}

// markedRetryDAGRunStore records which lister each scan calls.
type markedRetryDAGRunStore struct {
	testutil.DAGRunStoreStub

	calls []string
	// fullFailures is how many full listings fail before one succeeds.
	fullFailures int
	markedErr    error
}

func (s *markedRetryDAGRunStore) ListRetryCandidates(context.Context, persis.TimeInUTC) ([]*ir.DAGRunStatus, error) {
	s.calls = append(s.calls, "full")
	if s.fullFailures > 0 {
		s.fullFailures--
		return nil, errors.New("read failed")
	}
	return nil, nil
}

func (s *markedRetryDAGRunStore) ListMarkedRetryCandidates(context.Context, persis.TimeInUTC) ([]*ir.DAGRunStatus, error) {
	s.calls = append(s.calls, "marked")
	return nil, s.markedErr
}

type fallbackRetryDAGRunStore struct {
	testutil.DAGRunStoreStub

	listCalls   int
	listOptions persis.DAGRunStatusQuery
}

func (s *fallbackRetryDAGRunStore) QueryStatuses(_ context.Context, query persis.DAGRunStatusQuery) (persis.DAGRunStatusPage, error) {
	s.listCalls++
	s.listOptions = query
	return persis.DAGRunStatusPage{}, nil
}

func TestRetryScannerUsesRetryCandidateListerWhenAvailable(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
	store := &retryCandidateDAGRunStore{}
	scanner, err := scheduler.NewRetryScanner(
		persis.NewDAGRunRepository(store, nil, persis.DAGRunRepositoryOptions{}),
		nil,
		nil,
		time.Hour,
		func() time.Time { return now },
	)
	require.NoError(t, err)

	require.NoError(t, scanner.ScanForTest(context.Background()))

	assert.Equal(t, 1, store.candidateCalls)
	assert.Equal(t, now.Add(-time.Hour), store.candidateFrom.Time)
	assert.Equal(t, 0, store.listCalls)
}

func TestRetryScannerFallsBackToStatusListingWithoutCandidateLister(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
	store := &fallbackRetryDAGRunStore{}
	scanner, err := scheduler.NewRetryScanner(
		persis.NewDAGRunRepository(store, nil, persis.DAGRunRepositoryOptions{}),
		nil,
		nil,
		time.Hour,
		func() time.Time { return now },
	)
	require.NoError(t, err)

	require.NoError(t, scanner.ScanForTest(context.Background()))

	assert.Equal(t, 1, store.listCalls)
	assert.Equal(t, now.Add(-time.Hour), store.listOptions.From.Time)
	assert.Equal(t, []ir.Status{ir.Failed}, store.listOptions.Statuses)
	assert.Zero(t, store.listOptions.Limit)
}

func TestRetryScannerFullScanInterval(t *testing.T) {
	t.Parallel()

	store := &markedRetryDAGRunStore{fullFailures: 1}
	scanner, err := scheduler.NewRetryScanner(
		persis.NewDAGRunRepository(store, nil, persis.DAGRunRepositoryOptions{}),
		nil,
		nil,
		time.Hour,
		nil,
	)
	require.NoError(t, err)

	// A failed full scan is repeated by the next scan. Scans are 30 seconds
	// apart, so a full scan every 10 minutes leaves 19 marked scans between.
	require.Error(t, scanner.ScanForTest(context.Background()))
	for range 21 {
		require.NoError(t, scanner.ScanForTest(context.Background()))
	}

	want := slices.Concat([]string{"full", "full"}, slices.Repeat([]string{"marked"}, 19), []string{"full"})
	assert.Equal(t, want, store.calls)
}

// A scan whose marked listing fails lists every candidate instead, so an
// unreadable marker folder delays no retry that the full scan finds.
func TestRetryScannerFallsBackWhenMarkedScanFails(t *testing.T) {
	t.Parallel()

	store := &markedRetryDAGRunStore{markedErr: errors.New("marker folder unreadable")}
	scanner, err := scheduler.NewRetryScanner(
		persis.NewDAGRunRepository(store, nil, persis.DAGRunRepositoryOptions{}),
		nil,
		nil,
		time.Hour,
		nil,
	)
	require.NoError(t, err)

	for range 3 {
		require.NoError(t, scanner.ScanForTest(context.Background()))
	}

	assert.Equal(t, []string{"full", "marked", "full", "marked", "full"}, store.calls)
}
