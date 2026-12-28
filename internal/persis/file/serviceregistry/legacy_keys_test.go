// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package serviceregistry

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An instance file that a release with projects wrote keeps the namespaces
// it released.
func TestInstanceInfoLegacyKey(t *testing.T) {
	var info instanceInfo
	require.NoError(t, json.Unmarshal([]byte(`{"id":"i1","releasedProjects":["m1"]}`), &info))
	assert.Equal(t, "i1", info.ID)
	assert.Equal(t, []string{"m1"}, info.ReleasedNamespaces)

	require.NoError(t, json.Unmarshal([]byte(`{"releasedProjects":["m1"],"releasedNamespaces":["m2"]}`), &info))
	assert.Equal(t, []string{"m2"}, info.ReleasedNamespaces)
}
