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
		store := browserhost.NewStore(filepath.Join(dataDir, browserhost.DataDirName))
		record, err := browserhost.StepKey(run, "", step).Load(store, session.LastExpiry())
		return browserWaits(ctx, record, err)
	case computerhost.AgentProvider:
		store := computerhost.NewStore(filepath.Join(dataDir, computerhost.DataDirName))
		return computerWaits(store.Load(computerhost.Step{Run: run, StepName: step}, session.LastExpiry()))
	}
	host, err := openCode()
	if err != nil {
		return false, err
	}
	available, err := opencodehost.SessionAvailable(ctx, host, session.Directory, session.SessionID)
	// OpenCode stores its sessions, but only the server that asked knows the question.
	return available && host.InstanceID == session.HostInstanceID, err
}

// WaitsChild checks a child answer from a coordinator that omitted the
// child DAG name. The root limits the search to its own waiting steps.
func WaitsChild(ctx context.Context, session *ir.AgentSession, root host.Run, childID, step, dataDir string, openCode func() (opencodehost.Config, error)) (bool, error) {
	switch session.Provider {
	case browserhost.AgentProvider:
		store := browserhost.NewStore(filepath.Join(dataDir, browserhost.DataDirName))
		record, err := store.WaitingChild(root, childID, step, time.Now())
		return browserWaits(ctx, record, err)
	case computerhost.AgentProvider:
		store := computerhost.NewStore(filepath.Join(dataDir, computerhost.DataDirName))
		return computerWaits(store.WaitingChild(root, childID, step, time.Now()))
	}
	return Waits(ctx, session, root, step, dataDir, openCode)
}

func browserWaits(ctx context.Context, record browserhost.Record, err error) (bool, error) {
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !record.Waiting(time.Now()) {
		return false, nil
	}
	err = browserhost.Probe(ctx, record.CDPURL)
	if errors.Is(err, browserhost.ErrUnreachable) {
		return false, nil
	}
	return err == nil, err
}

// computerWaits reports whether a paused computer step can still be resumed.
func computerWaits(record computerhost.Record, err error) (bool, error) {
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return record.Waiting(time.Now()), nil
}
