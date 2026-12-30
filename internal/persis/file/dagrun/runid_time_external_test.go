// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun_test

import (
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v3/internal/service/scheduler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The store bounds a lookup by the slot time at the end of a scheduled run
// ID, so it has to read every form that the scheduler makes.
func TestScheduledRunIDTime(t *testing.T) {
	slot := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	ids := map[string]string{
		"Slot":    scheduler.GenerateSlotRunID("seed", "etl", slot),
		"Catchup": scheduler.GenerateCatchupRunID("etl", slot),
		"OneOff":  scheduler.GenerateOneOffRunID("etl", "fingerprint", slot),
		"Restart": scheduler.GenerateRestartRunID("etl", "previous", slot),
	}
	for name, id := range ids {
		t.Run(name, func(t *testing.T) {
			got, ok := dagrun.RunIDTimeForTest(id)
			require.True(t, ok, id)
			assert.True(t, slot.Equal(got), "got %s from %s", got, id)
		})
	}
}
