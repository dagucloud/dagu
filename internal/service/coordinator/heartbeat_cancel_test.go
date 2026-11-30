// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestMissingTracker(t *testing.T) {
	t.Parallel()

	const grace = time.Minute
	start := time.Now()

	// Heartbeats can pause for longer than the grace period. A pause does not
	// restart the wait, even when other attempts are observed during it.
	t.Run("KeepsWaitAcrossHeartbeatGaps", func(t *testing.T) {
		t.Parallel()

		var m missingTracker
		first, expired := m.observe("attempt-a", start, grace)
		assert.True(t, first)
		assert.False(t, expired)

		m.observe("attempt-b", start.Add(2*grace), grace)
		first, expired = m.observe("attempt-a", start.Add(2*grace), grace)
		assert.False(t, first)
		assert.True(t, expired)
	})

	t.Run("RestartsWaitOnceFound", func(t *testing.T) {
		t.Parallel()

		var m missingTracker
		m.observe("attempt-a", start, grace)
		m.found("attempt-a")
		first, expired := m.observe("attempt-a", start.Add(grace), grace)
		assert.True(t, first)
		assert.False(t, expired)
	})

	// An attempt that no heartbeat reports for missingRetention, such as one
	// whose worker stopped running it, is dropped and starts a new wait.
	t.Run("DropsUnreportedAttempts", func(t *testing.T) {
		t.Parallel()

		var m missingTracker
		m.observe("attempt-a", start, grace)
		m.observe("attempt-b", start.Add(missingRetention+time.Second), grace)
		first, expired := m.observe("attempt-a", start.Add(missingRetention+time.Second), grace)
		assert.True(t, first)
		assert.False(t, expired)
	})
}
