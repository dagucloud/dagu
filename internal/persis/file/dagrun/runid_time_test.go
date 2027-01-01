// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

func TestRunIDTime(t *testing.T) {
	created := time.Date(2026, 12, 29, 9, 30, 0, 0, time.UTC)
	slot := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name string
		id   string
		want time.Time
		ok   bool
	}{
		{name: "UUIDv7", id: uuidV7RunIDAt(t, created), want: created, ok: true},
		{name: "Scheduled", id: "sched-4afabf0185aa-20260207T120000", want: slot, ok: true},
		{name: "LegacyScheduled", id: "catchup-my_dag-4afabf01-20260207T120000", want: slot, ok: true},
		{name: "RestartWithoutTime", id: "restart-4afabf0185aa"},
		{name: "UUIDv4", id: ir.DAGRunIDFromUUID(uuid.New())},
		{name: "CanonicalUUIDv7", id: uuid.Must(uuid.NewV7()).String()},
		{name: "Named", id: "nightly-build"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := runIDTime(tt.id)
			assert.Equal(t, tt.ok, ok)
			assert.True(t, tt.want.Equal(got), "got %s, want %s", got, tt.want)
		})
	}
}

// uuidV7RunIDAt returns a run ID in the form of ir.NewDAGRunID that carries t.
func uuidV7RunIDAt(t *testing.T, at time.Time) string {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	ms := at.UnixMilli()
	for i := 5; i >= 0; i-- {
		id[i] = byte(ms)
		ms >>= 8
	}
	return ir.DAGRunIDFromUUID(id)
}
