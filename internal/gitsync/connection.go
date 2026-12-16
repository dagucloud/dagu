// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync

import (
	"context"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
)

// connectionTokens hands out the tokens of a connection, as a
// broker.Source does.
type connectionTokens interface {
	Token(ctx context.Context, conn *connection.Connection, resource string, minTTL time.Duration) (string, time.Duration, error)
}

// ConnectionTokens returns the tokens that a git sync of project
// authenticates with: those tokens hands out for the project's GitHub
// connection that the sync names.
func ConnectionTokens(conns connection.Store, tokens connectionTokens, project string) TokenSource {
	return func(ctx context.Context, name, repository string) (string, error) {
		conn, err := conns.Get(ctx, connection.Key{Workspace: project, Name: name})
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
