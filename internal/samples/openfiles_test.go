// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package samples

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// openFiles returns the count of the open file descriptors of the process.
func openFiles(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/dev/fd")
	require.NoError(t, err)
	return len(entries)
}

// The scheduler keeps a run history open for each service DAG, so a run
// history holds no file open between two calls: after an open that repairs
// the store, after runs that write every tier, and after a flush. The
// descriptors are counted for the whole process, so the test runs alone.
func TestRunHistoryHoldsNoOpenFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	clk := &clock{t: t0}
	// The first listing can start descriptors that the runtime keeps, so the
	// count starts from the second one.
	openFiles(t)
	want := openFiles(t)

	r := openWith(t, dir, runOpts(clk))
	// Runs over the end of a day write the samples and the uptime of each tier.
	start := t0.Add(-2 * time.Hour)
	for i := range 240 {
		recordRun(t, r, clk, start.Add(time.Duration(i)*time.Minute), 20*time.Second)
	}
	require.Equal(t, want, openFiles(t), "after Record")

	require.NoError(t, r.Flush(ctx))
	require.Equal(t, want, openFiles(t), "after Flush")

	// A second recorder on the store without a close, as after a crash,
	// writes the aggregates of the minute that the first one left open.
	clk.t = clk.t.Add(5 * time.Minute)
	openWith(t, dir, runOpts(clk))
	require.Equal(t, want, openFiles(t), "after OpenRecorder")
}
