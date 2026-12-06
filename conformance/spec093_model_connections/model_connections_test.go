// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec093_model_connections_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
)

const modelKey = "sk-ant-conformance-key"

// modelHome stores the model connection anthropic-main of Spec 093's
// example in workspace ops of a new home, connected with its own key, and
// returns the environment that points dagu at that home with connections
// on.
func modelHome(t *testing.T) []string {
	t.Helper()
	ctx := context.Background()
	home := t.TempDir()
	cfg := &config.Config{Paths: config.PathsConfig{DataDir: filepath.Join(home, "data")}}
	store, err := file.NewServerStores(cfg).ConnectionStore()
	require.NoError(t, err)
	endpoints := map[connection.Protocol]connection.ModelEndpoint{
		connection.ProtocolAnthropicMessages: {BaseURL: "https://api.anthropic.com", Auth: connection.AuthXAPIKey},
	}
	conn, err := store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "anthropic-main", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "anthropic", Protocols: connection.ModelProtocols(endpoints)},
	})
	require.NoError(t, err)
	_, err = store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.ModelCredential = &connection.ModelCredential{Key: modelKey, Endpoints: endpoints}
		return nil
	})
	require.NoError(t, err)
	return []string{"DAGU_HOME=" + home, "DAGU_DATA_DIR=" + cfg.Paths.DataDir, "DAGU_EXPERIMENTAL_CONNECTIONS=true"}
}

// Only the model steps use a model connection's key, so an http.request or
// a secrets entry that names one fails admission before the first step,
// and the error names the connection (Spec 093 §Fields, §Errors).
func TestModelConnectionRefusedElsewhere(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"http_request.yaml", "secrets.yaml"} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			env := modelHome(t)
			dagu := harness.NewRunner(t)
			result := dagu.RunWithEnv(env, "start", file)
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(`connection "anthropic-main": a model connection serves only model steps`)
			require.NotContains(t, result.Stdout()+result.Stderr(), modelKey)
			dagu.ExpectNoFile("executed.txt")
		})
	}
}
