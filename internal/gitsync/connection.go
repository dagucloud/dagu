// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync

import (
	"context"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/secret"
)

// connectionTokens hands out the tokens of a connection, as a
// broker.Source does.
type connectionTokens interface {
	Token(ctx context.Context, conn *connection.Connection, resource string, minTTL time.Duration) (string, time.Duration, error)
}

// DefaultConnectionOwner returns the owner of the connections that the
// default namespace's git sync authenticates with: the default namespace while
// namespaces are on, and otherwise the global workspace, which holds the
// connections of DAGs without a workspace label.
func DefaultConnectionOwner(cfg *config.Config) string {
	if cfg.NamespacesEnabled {
		return namespace.DefaultName
	}
	return secret.GlobalWorkspace
}

// ConnectionTokens returns the tokens that a git sync authenticates with:
// those tokens hands out for the GitHub connection of owner that the sync
// names.
func ConnectionTokens(conns connection.Store, tokens connectionTokens, owner string) TokenSource {
	return func(ctx context.Context, name, repository string) (string, error) {
		conn, err := conns.Get(ctx, connection.Key{Workspace: owner, Name: name})
		if err != nil {
			return "", err
		}
		if conn.Provider != connection.ProviderGitHub {
			return "", fmt.Errorf("connection %q is not a GitHub connection", name)
		}
		token, _, err := tokens.Token(ctx, conn, repository, broker.StepMinTTL)
		return token, err
	}
}
