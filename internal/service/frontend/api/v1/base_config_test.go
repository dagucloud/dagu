// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"net/http"
	"testing"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
)

// Saving the base config follows permissions.write_dags in every namespace,
// while reading it stays allowed.
func TestBaseConfigSaveNeedsWriteDAGs(t *testing.T) {
	t.Parallel()
	server, token := setupNamespaceDAGsServerWith(t, func(cfg *config.Config) {
		cfg.Server.Permissions[config.PermissionWriteDAGs] = false
	})

	for _, path := range []string{"/api/v1/settings/base-config", "/api/v1/settings/base-config?namespace=infra"} {
		saved := baseConfigSpec(t, server, token, path)
		server.Client().Put(path, api.UpdateBaseConfigJSONBody{Spec: "env: []\n"}).
			WithBearerToken(token).ExpectStatus(http.StatusForbidden).Send(t)
		assert.Equal(t, saved, baseConfigSpec(t, server, token, path), path)
	}
}

// Git sync does not manage the default namespace's base config, so its
// read-only mode leaves that file editable.
func TestBaseConfigSaveInReadOnlySync(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.GitSync.Enabled = true
		cfg.GitSync.PushEnabled = false
	}))

	server.Client().Put("/api/v1/settings/base-config", api.UpdateBaseConfigJSONBody{Spec: "env: []\n"}).
		ExpectStatus(http.StatusOK).Send(t)
}
