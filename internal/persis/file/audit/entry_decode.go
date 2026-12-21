// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package audit

import (
	"encoding/json"

	"github.com/dagucloud/dagu/v2/internal/audit"
)

// storedEntry is an entry as an audit file holds it, with the keys that
// older versions wrote for its namespace.
type storedEntry struct {
	audit.Entry
	LegacyNamespaceID string `json:"project_id"`
	LegacyNamespace   string `json:"project"`
}

// decodeEntry decodes the audit file line data into entry. The keys that
// older versions wrote for the namespace are read when the current ones are
// absent.
func decodeEntry(data []byte, entry *audit.Entry) error {
	var stored storedEntry
	if err := json.Unmarshal(data, &stored); err != nil {
		return err
	}
	*entry = stored.Entry
	if entry.NamespaceID == "" {
		entry.NamespaceID = stored.LegacyNamespaceID
	}
	if entry.Namespace == "" {
		entry.Namespace = stored.LegacyNamespace
	}
	return nil
}
