// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// countingServiceCatalog has a saved service DAG listing and counts the reads
// of the DAG directory.
type countingServiceCatalog struct {
	persis.DAGDefinitionStore
	directoryReads int
}

func (s *countingServiceCatalog) Catalog(context.Context) (persis.DAGCatalog, error) {
	s.directoryReads++
	return persis.DAGCatalog{}, nil
}

func (*countingServiceCatalog) SavedServiceDAGs(context.Context) ([]persis.DAGListItem, bool) {
	return nil, true
}

func TestCloudReportServicesReadDirectoryOncePerInterval(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	store := &countingServiceCatalog{}
	source := cloudReportServices{
		dags: persis.NewDAGRepository(store, persis.DAGRepositoryOptions{}),
		now:  func() time.Time { return now },
	}
	list := func() {
		_, err := source.List(t.Context())
		require.NoError(t, err)
	}

	list()
	now = now.Add(cloudReportServicesDirectoryReadInterval - time.Second)
	list()
	assert.Equal(t, 1, store.directoryReads, "a report within the interval reads the saved listing")

	now = now.Add(time.Second)
	list()
	assert.Equal(t, 2, store.directoryReads, "a report after the interval reads the directory")
}
