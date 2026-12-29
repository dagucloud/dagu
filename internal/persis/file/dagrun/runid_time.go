// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"math/big"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/google/uuid"
)

// runIDClockSkew is how long before the time its ID carries a run can be
// created, as when the host that made the ID runs ahead of the host that
// stores the run.
const runIDClockSkew = 24 * time.Hour

// dayDirFormat is a day directory's year, month, and day names joined.
const dayDirFormat = "20060102"

// scheduledRunIDPrefixes are the schemes of the run IDs that the scheduler
// derives from a slot (internal/service/scheduler/catchup_runid.go). Such an
// ID ends with "-" and the UTC time of its slot.
var scheduledRunIDPrefixes = []string{"sched-", "catchup-", "oneoff-", "restart-"}

// scheduledRunIDTimeLayout is the time at the end of a scheduled run ID.
const scheduledRunIDTimeLayout = "20060102T150405"

// oldestRunDay returns the oldest day, in dayDirFormat, whose directory can
// hold the run that dagRunID names. It returns false when the ID bounds no
// day.
//
// Dagu creates a run no earlier than the time its ID carries: a UUIDv7 ID
// just before its run, and a scheduled run at or after its slot. A time
// further ahead of now than runIDClockSkew is not such a time.
func oldestRunDay(dagRunID string, now time.Time) (string, bool) {
	t, ok := runIDTime(dagRunID)
	if !ok || t.After(now.Add(runIDClockSkew)) {
		return "", false
	}
	return t.Add(-runIDClockSkew).UTC().Format(dayDirFormat), true
}

// runIDTime returns the time a run ID carries: the creation time of a UUIDv7
// ID in the form of ir.NewDAGRunID, or the slot time of a scheduled run ID.
func runIDTime(dagRunID string) (time.Time, bool) {
	if t, ok := uuidV7RunIDTime(dagRunID); ok {
		return t, true
	}
	return scheduledRunIDTime(dagRunID)
}

func uuidV7RunIDTime(dagRunID string) (time.Time, bool) {
	var value big.Int
	base := big.NewInt(62)
	for i := 0; i < len(dagRunID); i++ {
		digit, ok := base62Digit(dagRunID[i])
		if !ok {
			return time.Time{}, false
		}
		value.Mul(&value, base)
		value.Add(&value, big.NewInt(digit))
	}
	if value.BitLen() > 8*len(uuid.UUID{}) {
		return time.Time{}, false
	}
	var id uuid.UUID
	value.FillBytes(id[:])
	// The round trip rejects any string that ir does not make from a UUID.
	if id.Version() != 7 || id.Variant() != uuid.RFC4122 || ir.DAGRunIDFromUUID(id) != dagRunID {
		return time.Time{}, false
	}
	var ms int64
	for _, b := range id[:6] {
		ms = ms<<8 | int64(b)
	}
	return time.UnixMilli(ms).UTC(), true
}

func base62Digit(c byte) (int64, bool) {
	switch {
	case c >= '0' && c <= '9':
		return int64(c - '0'), true
	case c >= 'A' && c <= 'Z':
		return int64(c-'A') + 10, true
	case c >= 'a' && c <= 'z':
		return int64(c-'a') + 36, true
	}
	return 0, false
}

func scheduledRunIDTime(dagRunID string) (time.Time, bool) {
	suffixLen := len("-") + len(scheduledRunIDTimeLayout)
	for _, prefix := range scheduledRunIDPrefixes {
		if !strings.HasPrefix(dagRunID, prefix) || len(dagRunID) <= len(prefix)+suffixLen {
			continue
		}
		suffix := dagRunID[len(dagRunID)-suffixLen:]
		if suffix[0] != '-' {
			return time.Time{}, false
		}
		t, err := time.Parse(scheduledRunIDTimeLayout, suffix[1:])
		if err != nil {
			return time.Time{}, false
		}
		return t, true
	}
	return time.Time{}, false
}
