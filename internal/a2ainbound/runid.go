// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package a2ainbound

import (
	"encoding/json"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/google/uuid"
)

// runNamespace scopes the UUIDv5 run IDs derived from A2A messages.
var runNamespace = uuid.MustParse("5b1e7c4a-2d93-5f0b-8a6e-91c3d7e2f405")

// RunID derives the run ID of a message: the base62 form of a UUIDv5 over
// (subject type, subject ID, messageId). The JSON array is length-delimited,
// so no field boundary is ambiguous. Run IDs are scoped to a DAG, so the
// agent is not part of the hash.
func RunID(subject Subject, messageID string) string {
	key, _ := json.Marshal([]string{subject.Type, subject.ID, messageID})
	return ir.DAGRunIDFromUUID(uuid.NewSHA1(runNamespace, key))
}
