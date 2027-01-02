// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"io"

	"github.com/dagucloud/dagu/v3/internal/agentcli"
	"github.com/dagucloud/dagu/v3/internal/aigateway"
	"github.com/dagucloud/dagu/v3/internal/sandbox/client"
)

// cliAttempt is one attempt of a CLI, in harness.run and in agent.run: the
// options of its provider with those that point it at the relay of a model
// connection, its files, its relay, and its step log. What Dagu serves the
// CLI listens on 127.0.0.1 of this host, and access gives it to a CLI in a
// sandbox.
type cliAttempt struct {
	cfg   providerConfig
	files *attemptFiles
	// conn is the relay of an attempt on a model connection, or nil.
	conn *modelConnection
	// usage reads the usage of the models of an attempt on the CLI's own
	// sign-in, or is nil.
	usage *usageReceiver
	// gateway serves the MCP servers of a harness.run attempt, or is nil.
	gateway *attemptGateway
	// stepLog takes the lines of the relay, the loopback servers, and the
	// stderr of the CLI, which arrive from several goroutines.
	stepLog io.Writer
}

// startAttempt starts an attempt of cfg and, on a model connection, its
// relay with the limit of model turns turns, or nil for none. close ends
// the attempt.
func (e *harnessExecutor) startAttempt(ctx context.Context, cfg providerConfig, turns *aigateway.TurnLimit) (*cliAttempt, error) {
	at := &cliAttempt{cfg: cfg, files: newAttemptFiles(cfg), stepLog: &lockedWriter{w: e.stderrWriter()}}
	if cfg.connection == "" {
		return at, nil
	}
	conn, err := e.startModelConnection(ctx, cfg, turns, at.files, at.stepLog)
	if err != nil {
		at.files.close(at.stepLog)
		return nil, err
	}
	at.conn = conn
	// The adapter's options point the CLI at the relay.
	attempt := conn.attempt(cfg)
	at.cfg.flags, at.cfg.args = attempt.Options, attempt.Args
	return at, nil
}

// environ returns env, the variables of the step, with those by which the
// CLI finds what Dagu serves the attempt.
func (at *cliAttempt) environ(env []string) []string {
	if at.conn != nil {
		env = at.conn.environ(env)
	}
	if at.usage != nil {
		env = at.usage.environ(env)
	}
	if at.gateway != nil {
		env = agentcli.LoopbackNoProxy(append(env, at.gateway.env...))
	}
	return env
}

// secrets returns the secrets by which the CLI reaches what Dagu serves the
// attempt.
func (at *cliAttempt) secrets() []string {
	var secrets []string
	if at.conn != nil {
		secrets = append(secrets, at.conn.relay.Secret())
	}
	if at.gateway != nil {
		for _, server := range at.gateway.servers {
			secrets = append(secrets, server.listener.Secret())
		}
	}
	return secrets
}

// access returns what the CLI of the attempt reaches of this host from a
// sandbox, at the same paths and the same addresses as on the host: the
// folders of its files, and what Dagu serves it.
func (at *cliAttempt) access() client.Access {
	access := client.Access{Shares: at.files.shares()}
	if at.conn != nil {
		access.Services = append(access.Services, at.conn.relay.Port())
	}
	if at.usage != nil {
		access.Services = append(access.Services, at.usage.port)
	}
	if at.gateway != nil {
		for _, server := range at.gateway.servers {
			access.Services = append(access.Services, server.listener.Port())
		}
	}
	return access
}

// close stops the relay and the usage receiver of the attempt, and removes
// its files.
func (at *cliAttempt) close(ctx context.Context) {
	if at.usage != nil {
		at.usage.close()
	}
	if at.conn != nil {
		at.conn.close(ctx)
	}
	at.files.close(at.stepLog)
}
