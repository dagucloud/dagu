// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package file_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/project"
)

// TestHoldsEncryptedValues shows that a record of a store that encrypts
// values with the store key counts, whether v2, a registered project, or
// every project keeps it, and that the records of other stores do not.
func TestHoldsEncryptedValues(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name       string
		projectsOn bool
		project    string
	}{
		{name: "V2", project: project.DefaultName},
		{name: "Project", projectsOn: true, project: "weather"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := projectStoresConfig(t, tc.projectsOn)
			if tc.projectsOn {
				_, err := projectregistry.New(cfg.Paths.DataDir).Create(ctx, project.CreateInput{Name: tc.project})
				require.NoError(t, err)
			}
			stores, err := persisfile.NewProjectStores(ctx, cfg, persisfile.NewServerStores(cfg), project.Project{Name: tc.project}, persisfile.ProjectStoreOptions{})
			require.NoError(t, err)
			writeRunState(t, stores, "plain")
			assertEncryptedValues(t, cfg, false)

			writeSecret(t, stores, "hunter2")
			assertEncryptedValues(t, cfg, true)
			if tc.projectsOn {
				// The project's records stay after projects are turned off.
				cfg.ProjectsEnabled = false
				assertEncryptedValues(t, cfg, true)
			}
		})
	}

	t.Run("Server", func(t *testing.T) {
		cfg := projectStoresConfig(t, true)
		assertEncryptedValues(t, cfg, false)

		apps := persisfile.NewBackend(cfg.Paths).Collection(persis.CollectionOAuthApps)
		require.NoError(t, apps.Put(ctx, &persis.Record{ID: "github", Data: []byte("{}")}))
		assertEncryptedValues(t, cfg, true)
	})
}

func assertEncryptedValues(t *testing.T, cfg *config.Config, want bool) {
	t.Helper()
	got, err := persisfile.HoldsEncryptedValues(context.Background(), cfg)
	require.NoError(t, err)
	assert.Equal(t, want, got)
}
