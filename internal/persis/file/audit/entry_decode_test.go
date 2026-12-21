// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package audit

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/audit"
)

// An entry that a release with projects wrote keeps its namespace, and one
// with both keys takes the current ones.
func TestDecodeLegacyEntry(t *testing.T) {
	var entry audit.Entry
	require.NoError(t, decodeEntry([]byte(`{"id":"e1","action":"run","project_id":"p1","project":"ops"}`), &entry))
	assert.Equal(t, "e1", entry.ID)
	assert.Equal(t, "run", entry.Action)
	assert.Equal(t, "p1", entry.NamespaceID)
	assert.Equal(t, "ops", entry.Namespace)

	require.NoError(t, decodeEntry([]byte(`{"id":"e2","project_id":"p1","project":"ops","namespace_id":"n1","namespace":"web"}`), &entry))
	assert.Equal(t, "n1", entry.NamespaceID)
	assert.Equal(t, "web", entry.Namespace)
}
