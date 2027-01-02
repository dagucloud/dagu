// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package a2ainbound

import (
	"encoding/json"
	"time"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/google/uuid"
)

// runNamespace scopes the hash of the run IDs derived from A2A messages.
var runNamespace = uuid.MustParse("5b1e7c4a-2d93-5f0b-8a6e-91c3d7e2f405")

// RunID returns the run ID of a message that Dagu receives on day. The same
// caller and messageId give the same ID on the same UTC day. Like the IDs of
// ir.NewDAGRunID, the ID is a UUIDv7, and its time, the start of that day,
// lets the run store look for the run in that day and later ones only. Run
// IDs are scoped to a DAG, so the agent is not part of the ID.
func RunID(subject Subject, messageID string, day time.Time) string {
	// The JSON array is length-delimited, so no field boundary is ambiguous.
	key, _ := json.Marshal([]string{subject.Type, subject.ID, messageID})
	id := uuid.NewSHA1(runNamespace, key)
	y, m, d := day.UTC().Date()
	ms := time.Date(y, m, d, 0, 0, 0, 0, time.UTC).UnixMilli()
	for i := 5; i >= 0; i-- {
		id[i] = byte(ms)
		ms >>= 8
	}
	id[6] = id[6]&0x0f | 0x70 // version 7; NewSHA1 already set the variant
	return ir.DAGRunIDFromUUID(id)
}
