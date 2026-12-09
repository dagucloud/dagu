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
// values with the store key counts, whether the default project, a
// registered project, or every project keeps it, and that the records of
// other stores do not.
func TestHoldsEncryptedValues(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{project.DefaultName, "weather"} {
		t.Run(name, func(t *testing.T) {
			cfg := projectStoresConfig(t)
			if name != project.DefaultName {
				_, err := projectregistry.New(cfg.Paths.DataDir).Create(ctx, project.CreateInput{Name: name})
				require.NoError(t, err)
			}
			stores, err := persisfile.NewProjectStores(ctx, cfg, persisfile.NewServerStores(cfg), project.Project{Name: name}, persisfile.ProjectStoreOptions{})
			require.NoError(t, err)
			writeRunState(t, stores, "plain")
			assertEncryptedValues(t, cfg, false)

			writeSecret(t, stores, "hunter2")
			assertEncryptedValues(t, cfg, true)
		})
	}

	t.Run("Server", func(t *testing.T) {
		cfg := projectStoresConfig(t)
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
