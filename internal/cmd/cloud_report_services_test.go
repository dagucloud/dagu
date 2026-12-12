// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Between reads of the DAG directory, reports take the service DAGs from the
// listing that the DAG store saved. A DAG file written outside Dagu shows once
// the interval has passed; a DAG saved through Dagu shows in the next report.
func TestCloudReportServicesReadDirectoryOncePerInterval(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())
	dir := helper.Config.Paths.DAGsDir
	spec := []byte("restart_policy: always\nsteps:\n  - run: echo ok\n")
	helper.CreateDAGFile(t, dir, "svc-a", spec)
	now := time.Now()
	source := cloudReportServices{
		dags: helper.DAGRepository, runs: helper.DAGRunRepository, history: helper.DAGRunMgr,
		now: func() time.Time { return now },
	}
	list := func() []string {
		t.Helper()
		dags, err := source.List(t.Context())
		require.NoError(t, err)
		names := make([]string, 0, len(dags))
		for _, dag := range dags {
			names = append(names, dag.Name)
		}
		return names
	}
	assert.Equal(t, []string{"svc-a"}, list())

	helper.CreateDAGFile(t, dir, "svc-b", spec)
	now = now.Add(cloudReportServicesDirectoryReadInterval - time.Second)
	assert.Equal(t, []string{"svc-a"}, list())

	now = now.Add(time.Second)
	assert.Equal(t, []string{"svc-a", "svc-b"}, list())

	require.NoError(t, helper.DAGRepository.Create(t.Context(), "svc-c", spec))
	now = now.Add(time.Second)
	assert.Equal(t, []string{"svc-a", "svc-b", "svc-c"}, list())
}
