// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package a2ainbound

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
)

// ContextKey derives a storage-safe key from the authenticated subject,
// namespace (empty while namespaces are off), agent, and effective context ID.
func ContextKey(subject Subject, namespaceID, agentID, contextID string) string {
	data, _ := json.Marshal([]string{subject.Type, subject.ID, namespaceID, agentID, contextID})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}
