// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An attempt has at most maxSkillStreamsPerAttempt transfers of skill files
// open at once; one that ends frees its place. Other attempts count apart.
func TestSkillTransfersOpen(t *testing.T) {
	t.Parallel()
	var transfers skillTransfers
	var releases []func()
	for range maxSkillStreamsPerAttempt {
		release, ok := transfers.open("attempt-1")
		require.True(t, ok)
		releases = append(releases, release)
	}
	_, ok := transfers.open("attempt-1")
	assert.False(t, ok, "the attempt has its open transfers")
	release, ok := transfers.open("attempt-2")
	require.True(t, ok, "another attempt counts apart")
	release()

	releases[0]()
	release, ok = transfers.open("attempt-1")
	require.True(t, ok, "an ended transfer frees its place")
	release()
}

// A full ledger forgets an attempt that has no open transfer, so its size
// stays bounded, and keeps those with one.
func TestSkillTransfersBounded(t *testing.T) {
	t.Parallel()
	var transfers skillTransfers
	held, ok := transfers.open("held")
	require.True(t, ok)
	defer held()
	require.True(t, transfers.fetch("held", skillFetch{step: "review", skill: "guide"}, 1))
	for i := range maxSkillLedgers * 2 {
		release, ok := transfers.open(fmt.Sprintf("attempt-%d", i))
		require.True(t, ok)
		release()
	}
	assert.LessOrEqual(t, len(transfers.attempts), maxSkillLedgers)
	assert.False(t, transfers.fetch("held", skillFetch{step: "review", skill: "guide"}, 1), "the attempt with an open transfer keeps its count")
}
