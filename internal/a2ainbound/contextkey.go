// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package a2ainbound

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
)

// ContextKey derives a storage-safe key from the authenticated subject,
// project (empty while projects are off), agent, and effective context ID.
func ContextKey(subject Subject, projectID, agentID, contextID string) string {
	data, _ := json.Marshal([]string{subject.Type, subject.ID, projectID, agentID, contextID})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}
