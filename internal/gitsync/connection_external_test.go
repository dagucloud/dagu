// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/gitsync"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
)

// A git sync takes the token of the namespace's GitHub connection that it
// names, for the repository it syncs, and of no other namespace's.
func TestConnectionTokens(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	for _, name := range []string{"ops", "weather"} {
		_, err := namespaceregistry.New(dataDir).Create(t.Context(), namespace.CreateInput{Name: name})
		require.NoError(t, err)
	}
	conns, err := file.NewServerStores(&config.Config{Paths: config.PathsConfig{DataDir: dataDir}}).ConnectionStore()
	require.NoError(t, err)
	_, err = conns.Create(t.Context(), &connection.Connection{
		Workspace: "ops", Name: "github-acme", Provider: connection.ProviderGitHub,
		Holder: connection.HolderCloud, CloudAccount: "42",
		Services: []connection.Service{{Name: "repos", Access: connection.AccessRead}},
	})
	require.NoError(t, err)
	tokens := &repositoryTokens{}

	token, err := gitsync.ConnectionTokens(conns, tokens, "ops")(t.Context(), "github-acme", "acme/dags")
	require.NoError(t, err)
	assert.Equal(t, "ghs-acme/dags", token)
	assert.Equal(t, connection.Key{Workspace: "ops", Name: "github-acme"}, tokens.asked)

	_, err = gitsync.ConnectionTokens(conns, tokens, "weather")(t.Context(), "github-acme", "acme/dags")
	assert.ErrorIs(t, err, connection.ErrNotFound)
}

// repositoryTokens hands out a token named after the repository, and
// records the connection asked for.
type repositoryTokens struct {
	asked connection.Key
}

func (r *repositoryTokens) Token(_ context.Context, conn *connection.Connection, resource string, _ time.Duration) (string, time.Duration, error) {
	r.asked = conn.Key()
	return "ghs-" + resource, time.Hour, nil
}
