// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package persis

import (
	"context"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// A published Clear records publication time in StartedAt until its owner starts.
func ClearStartupExpired(st *ir.DAGRunStatus, now time.Time) bool {
	if st.ClearSource == "" || st.Status != ir.NotStarted || st.PID != 0 {
		return false
	}
	published, err := stringutil.ParseTime(st.StartedAt)
	return err != nil || !now.Before(published.Add(30*time.Second))
}

// FailClearStartup runs under the process group lock before ownership is acquired.
func (r *DAGRunRepository) FailClearStartup(ctx context.Context, ref ir.DAGRunRef, id, reason string) (*ir.DAGRunStatus, error) {
	st, _, err := r.CompareAndSwapLatestAttemptStatus(ctx, ref, id, ir.NotStarted, func(st *ir.DAGRunStatus) error {
		if st.ClearSource == "" || st.PID != 0 {
			return dagrun.ErrDAGRunActive
		}
		st.Status = ir.Failed
		st.Error = reason
		st.FinishedAt = stringutil.FormatTime(time.Now())
		st.AutoRetryLimit = st.AutoRetryCount
		return nil
	}, DAGRunCompareAndSwapOptions{})
	if err == nil && st.AttemptID != id {
		return nil, dagrun.ErrDAGRunActive
	}
	return st, err
}

type clearProcesses interface {
	WithLock(context.Context, string, func() error) error
	IsAttemptAlive(context.Context, string, ir.DAGRunRef, string) (bool, error)
}

// RecoverClearStartup settles an abandoned publication on demand. Ownership
// and expiration must still hold when the caller wins the process group lock.
func (r *DAGRunRepository) RecoverClearStartup(ctx context.Context, st *ir.DAGRunStatus, processes clearProcesses) (*ir.DAGRunStatus, error) {
	if !ClearStartupExpired(st, time.Now()) {
		return st, nil
	}
	ref, group := st.DAGRun(), st.ProcGroup
	err := processes.WithLock(ctx, group, func() error {
		att, err := r.FindAttempt(ctx, ref)
		if err != nil {
			return err
		}
		if att.ID() != st.AttemptID {
			return dagrun.ErrDAGRunActive
		}
		st, err = att.ReadStatusUncached(ctx)
		if err != nil || !ClearStartupExpired(st, time.Now()) {
			return err
		}
		alive, err := processes.IsAttemptAlive(ctx, group, ref, att.ID())
		if err != nil || alive {
			return err
		}
		st, err = r.FailClearStartup(ctx, ref, att.ID(), "Clear startup timed out")
		return err
	})
	return st, err
}
