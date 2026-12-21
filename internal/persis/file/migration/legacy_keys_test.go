// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A report that a release with projects recorded keeps its namespaces and
// the namespaces of each attention item, and one with both keys takes the
// current ones.
func TestReportLegacyKeys(t *testing.T) {
	var report Report
	require.NoError(t, json.Unmarshal([]byte(`{"projects":[{"name":"ops"}],"moves":[{"from":"a","to":"b"}]}`), &report))
	require.Len(t, report.Namespaces, 1)
	assert.Equal(t, "ops", report.Namespaces[0].Name)
	assert.Len(t, report.Moves, 1)

	require.NoError(t, json.Unmarshal([]byte(`{"projects":[{"name":"ops"}],"namespaces":[{"name":"web"}]}`), &report))
	require.Len(t, report.Namespaces, 1)
	assert.Equal(t, "web", report.Namespaces[0].Name)

	var item attentionItem
	require.NoError(t, json.Unmarshal([]byte(`{"kind":"k","dag":"d","projects":["ops"]}`), &item))
	assert.Equal(t, attentionItem{Kind: "k", DAG: "d", Namespaces: []string{"ops"}}, item)
}
