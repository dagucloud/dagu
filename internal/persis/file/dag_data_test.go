// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

// A new collection of a namespace belongs in one of the two lists. One that
// keeps anything for a DAG under the name of its file must be in
// store.DAGData too, or a renamed DAG loses what it has there.
func TestNamespaceCollectionsKeepNamesOfDAGFiles(t *testing.T) {
	movedByDAGData := []string{
		persis.CollectionDAGPins,
		persis.CollectionDAGSettings,
		persis.CollectionIncidents,
		persis.CollectionNotifications,
		persis.CollectionSchedulerState,
		persis.CollectionWebhookDAGClaims,
		persis.CollectionWebhooks,
	}
	withoutDAGFileNames := []string{
		persis.CollectionAgentSessionCleanups,
		persis.CollectionDAGState, // by the DAG's name field
		persis.CollectionGitSync,
		persis.CollectionHostKeys,
		persis.CollectionInventories,
		persis.CollectionProfiles,
		persis.CollectionQueue,
		persis.CollectionSecrets,
		persis.CollectionViews,
		persis.CollectionWatchState, // by the DAG's name field
	}

	collections := slices.Collect(maps.Keys(namespaceCollectionSpecs(config.NamespacePaths{})))
	assert.ElementsMatch(t, slices.Concat(movedByDAGData, withoutDAGFileNames), collections)
}
