// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentsession

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/dagucloud/dagu/v3/internal/agentsession/host"
	"github.com/dagucloud/dagu/v3/internal/browserhost"
	"github.com/dagucloud/dagu/v3/internal/computerhost"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/opencodehost"
)

// Waits reports whether the session that step of run left on this host
// can still take input. An error means that its state is unknown. dataDir
// is the data directory of the host, and openCode returns the connection to its OpenCode
// server.
func Waits(ctx context.Context, session *ir.AgentSession, run host.Run, step, dataDir string, openCode func() (opencodehost.Config, error)) (bool, error) {
	switch session.Provider {
	case browserhost.AgentProvider:
		return browserWaits(ctx, dataDir, run, step, time.Now())
	case computerhost.AgentProvider:
		return computerWaits(dataDir, run, step, session.LastExpiry(), time.Now())
	}
	host, err := openCode()
	if err != nil {
		return false, err
	}
	available, err := opencodehost.SessionAvailable(ctx, host, session.Directory, session.SessionID)
	// OpenCode stores its sessions, but only the server that asked knows the question.
	return available && host.InstanceID == session.HostInstanceID, err
}

// browserWaits reports whether the browser of a step is still open and waiting to be
// resumed.
func browserWaits(ctx context.Context, dataDir string, run host.Run, step string, now time.Time) (bool, error) {
	store := browserhost.NewStore(filepath.Join(dataDir, browserhost.DataDirName))
	record, err := browserhost.StepKey(run, "", step).Load(store)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if record.State != browserhost.StateDetached || !now.Before(record.Deadline) {
		return false, nil
	}
	err = browserhost.Probe(ctx, record.CDPURL)
	if errors.Is(err, browserhost.ErrUnreachable) {
		return false, nil
	}
	return err == nil, err
}

// computerWaits reports whether a paused computer step can still be resumed.
func computerWaits(dataDir string, run host.Run, step, expiresAt string, now time.Time) (bool, error) {
	store := computerhost.NewStore(filepath.Join(dataDir, computerhost.DataDirName))
	record, err := store.Load(computerhost.Step{Run: run, StepName: step}, expiresAt)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return record.Waiting(now), nil
}
