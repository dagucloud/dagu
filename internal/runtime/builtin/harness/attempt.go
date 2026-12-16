// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"io"

	"github.com/dagucloud/dagu/v2/internal/aigateway"
)

// cliAttempt is one attempt of a CLI on this host, in harness.run and in
// agent.run: the options of its provider with those that point it at the
// relay of a model connection, its files, its relay, and its step log.
type cliAttempt struct {
	cfg   providerConfig
	files *attemptFiles
	// conn is the relay of an attempt on a model connection, or nil.
	conn *modelConnection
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

// close stops the relay of the attempt and removes its files.
func (at *cliAttempt) close(ctx context.Context) {
	if at.conn != nil {
		at.conn.close(ctx)
	}
	at.files.close(at.stepLog)
}
