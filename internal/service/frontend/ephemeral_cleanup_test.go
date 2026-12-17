// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLiveRetryCleanup(t *testing.T) {
	for _, scenario := range []struct {
		name     string
		projects bool
		interval time.Duration
	}{
		{"startup with library", true, time.Hour},
		{"periodic with library", true, 100 * time.Millisecond},
		{"startup without library", false, time.Hour},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			base := t.TempDir()
			cfg := &config.Config{ProjectsEnabled: scenario.projects}
			cfg.Paths.DataDir = filepath.Join(base, "data")
			cfg.Paths.DAGsDir = filepath.Join(base, "dags")
			cfg.Paths.ProjectsDir = filepath.Join(cfg.Paths.DAGsDir, "projects")
			cfg.Paths.DAGRunsDir = filepath.Join(base, "runs")
			registry := projectregistry.New(cfg.Paths.DataDir)
			defaultProject, err := registry.EnsureDefault(ctx)
			require.NoError(t, err)
			stores, err := persisfile.NewProjectStores(ctx, cfg, persisfile.NewServerStores(cfg), defaultProject, persisfile.ProjectStoreOptions{})
			require.NoError(t, err)
			srv := Server{
				dagRunRepository: stores.DAGRunRepository,
				ephemeralCleanup: ephemeralCleanupConfig{interval: scenario.interval},
			}
			runsDirs := []string{stores.Paths.DAGRunsDir}
			if scenario.projects {
				srv.projectStores = persisfile.NewProjectStoreCache(registry, stores, nil, nil)
				require.NoError(t, srv.projectStores.Refresh(ctx))
				runsDirs = append(runsDirs, stores.Library().Paths.DAGRunsDir)
			}

			var inboxes []*persisfile.Collection
			for _, dir := range runsDirs {
				for _, namespace := range []string{".live-retries", ".live-retries-v2", ".live-retries-v3"} {
					inboxes = append(inboxes, persisfile.NewCollection(filepath.Join(dir, namespace)))
				}
			}
			now := time.Now()
			for _, inbox := range inboxes {
				seedLiveRetryRecord(t, ctx, inbox, "root/startup", now.Add(-20*time.Minute))
				seedLiveRetryRecord(t, ctx, inbox, "root/fresh", now)
			}
			srv.startEphemeralRunCleanup(ctx)
			assertLiveRetryCleanup(t, ctx, inboxes, "root/startup")
			if scenario.interval < time.Minute {
				for _, inbox := range inboxes {
					seedLiveRetryRecord(t, ctx, inbox, "root/periodic", now.Add(-20*time.Minute))
				}
				assertLiveRetryCleanup(t, ctx, inboxes, "root/periodic")
			}
		})
	}
}

func seedLiveRetryRecord(t *testing.T, ctx context.Context, inbox *persisfile.Collection, id string, at time.Time) {
	t.Helper()
	require.NoError(t, inbox.Create(ctx, &persis.Record{ID: id, Data: []byte(`{"state":"pending"}`), CreatedAt: at}))
}

func assertLiveRetryCleanup(t *testing.T, ctx context.Context, inboxes []*persisfile.Collection, id string) {
	t.Helper()
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		for _, inbox := range inboxes {
			_, err := inbox.Get(ctx, id)
			assert.ErrorIs(c, err, persis.ErrNotFound)
			_, err = inbox.Get(ctx, "root/fresh")
			assert.NoError(c, err)
		}
	}, 3*time.Second, 25*time.Millisecond)
}
