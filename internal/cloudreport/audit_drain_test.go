// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cloudreport

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	fileaudit "github.com/dagucloud/dagu/v2/internal/persis/file/audit"
	filemonitor "github.com/dagucloud/dagu/v2/internal/persis/file/monitor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeCommands appends n terminal command entries, masked as the store
// writes them, in one write: a store append per entry opens the file each
// time, which makes a backlog of thousands slow to write.
func writeCommands(t *testing.T, d *auditDir, n int) {
	t.Helper()
	var lines []byte
	for range n {
		entry := audit.NewEntry(audit.CategoryTerminal, "command", "u1", "ops")
		entry.Timestamp, entry.Masked = testClockStart, true
		line, err := json.Marshal(entry)
		require.NoError(t, err)
		lines = append(append(lines, line...), '\n')
	}
	appendRaw(t, d, string(lines))
}

// sentIDs returns the distinct entry IDs the requests carried, and the gaps.
func sentIDs(requests []auditReceived) (map[string]bool, []*auditGap) {
	ids := map[string]bool{}
	var gaps []*auditGap
	for _, request := range requests {
		for _, id := range request.ids() {
			ids[id] = true
		}
		if request.body.Gap != nil {
			gaps = append(gaps, request.body.Gap)
		}
	}
	return ids, gaps
}

// drainFor drains s, sending batches for send and ending by end from now, and
// returns when the drain must end.
func drainFor(s *AuditShipper, send, end time.Duration) time.Time {
	now := time.Now()
	s.Drain(now.Add(send), now.Add(end))
	return now.Add(end)
}

// requireEndedAt checks that a drain whose stopped gap waits on an unreachable
// Console ended at end: not before, as the gap waits until then, and not long
// after.
func requireEndedAt(t *testing.T, end time.Time) {
	t.Helper()
	now := time.Now()
	require.False(t, now.Before(end), "the drain ended %v early", end.Sub(now))
	require.WithinDuration(t, end, now, time.Second)
}

// A stopping server with a backlog and a reachable Console sends all of it
// before it exits (RFC 021 Verification 9). The drain sends for a real 22
// seconds, so the test runs alone rather than beside others that load the CPU.
func TestAuditDrainSendsTheBacklog(t *testing.T) {
	d := newAuditDir(t)
	console := newAuditFakeConsole(t)
	s, _ := startSendingShipper(t, d, console)
	writeCommands(t, d, 8000)

	drainFor(s, 22*time.Second, 25*time.Second)

	ids, gaps := sentIDs(console.requests())
	assert.Len(t, ids, 8000)
	assert.Empty(t, gaps)
}

// Draining is the last chance to send, so the backoff after a failure gives
// way to it.
func TestAuditDrainRetriesAfterAFailure(t *testing.T) {
	t.Parallel()

	d := newAuditDir(t)
	console := newAuditFakeConsole(t)
	failed := false
	console.answer = func(auditReceived) (int, string) {
		if !failed {
			failed = true
			return http.StatusInternalServerError, ""
		}
		return http.StatusOK, ""
	}
	writeCommands(t, d, 1)
	s, _ := startSendingShipper(t, d, console)
	require.Len(t, console.requests(), 1)

	drainFor(s, 22*time.Second, 25*time.Second)

	ids, _ := sentIDs(console.requests())
	assert.Len(t, ids, 1)
}

// A hold Console asks for that ends before the send time is waited out, and
// the entries go.
func TestAuditDrainWaitsOutAShortHold(t *testing.T) {
	t.Parallel()

	d := newAuditDir(t)
	console := newAuditFakeConsole(t)
	held := false
	console.answer = func(auditReceived) (int, string) {
		if !held {
			held = true
			return http.StatusTooManyRequests, "1"
		}
		return http.StatusOK, ""
	}
	writeCommands(t, d, 3)
	s, clock := startSendingShipper(t, d, console)
	require.Len(t, console.requests(), 1)

	drained := make(chan struct{})
	go func() {
		defer close(drained)
		drainFor(s, 22*time.Second, 25*time.Second)
	}()
	require.Equal(t, time.Second, clock.wait())
	clock.elapse()
	<-drained

	ids, gaps := sentIDs(console.requests())
	assert.Len(t, ids, 3)
	assert.Empty(t, gaps)
}

// With Console unreachable, a stopping server still ends its drain in time
// (RFC 021 Verification 11).
func TestAuditDrainEndsInTime(t *testing.T) {
	t.Parallel()

	d := newAuditDir(t)
	console := newAuditFakeConsole(t)
	s, _ := startSendingShipper(t, d, console)
	writeCommands(t, d, 1)
	console.unreachable.Store(true)

	end := drainFor(s, 250*time.Millisecond, time.Second)

	requireEndedAt(t, end)
}

// A batch already in flight when the drain starts ends with the drain's send
// time, not the request timeout, so the drain still ends in time.
func TestAuditDrainEndsABatchInFlight(t *testing.T) {
	t.Parallel()

	d := newAuditDir(t)
	writeCommands(t, d, 1)
	console := newAuditFakeConsole(t)
	console.unreachable.Store(true)
	s := newAuditShipper(fileaudit.NewFeed(d.dir), d.state, filemonitor.NewLease(d.stateFile, nil),
		config.AuditAll, newAuditSender(noSecrets{}).send)
	s.credentials, s.licensed = console.credentials, func() bool { return true }
	clock := &fakeClock{t: t, waits: make(chan time.Duration, 16), fire: make(chan time.Time), at: testClockStart}
	s.after, s.now = clock.after, clock.now
	s.start(t.Context())
	t.Cleanup(s.Stop)
	require.Eventually(t, func() bool { return console.hanging.Load() > 0 }, testTimeout, 10*time.Millisecond)

	end := drainFor(s, 250*time.Millisecond, time.Second)

	requireEndedAt(t, end)
}

// What a stopping server could not send goes as one stopped gap, which is not
// saved: the entries stay on disk and go after the next start.
func TestAuditDrainReportsWhatIsLeft(t *testing.T) {
	t.Parallel()

	d := newAuditDir(t)
	console := newAuditFakeConsole(t)
	s, _ := startSendingShipper(t, d, console)
	first := d.write(t, testClockStart.Add(time.Second), audit.NewEntry(audit.CategoryTerminal, "command", "u1", "ops"))
	writeCommands(t, d, 1)

	// No time is left to send.
	drainFor(s, 0, 3*time.Second)

	ids, gaps := sentIDs(console.requests())
	assert.Empty(t, ids)
	require.Len(t, gaps, 1)
	assert.Equal(t, auditGapStopped, gaps[0].Reason)
	assert.Equal(t, first.Timestamp, gaps[0].From)

	startSendingShipper(t, d, console)
	ids, _ = sentIDs(console.requests())
	assert.Len(t, ids, 2)
}

// A stopping server over Console's quota keeps its entries, sends no gap
// against Console's wish, and the entries go after the next start (RFC 021
// Verification 10). The drain ends without waiting out the hold.
func TestAuditDrainKeepsEntriesOverQuota(t *testing.T) {
	t.Parallel()

	d := newAuditDir(t)
	console := newAuditFakeConsole(t)
	overQuota := true
	console.answer = func(auditReceived) (int, string) {
		if overQuota {
			return http.StatusTooManyRequests, "3600"
		}
		return http.StatusOK, ""
	}
	writeCommands(t, d, 3)
	s, clock := startSendingShipper(t, d, console)
	require.Len(t, console.requests(), 1)

	drainFor(s, 22*time.Second, 25*time.Second)

	assert.Len(t, clock.waits, 0, "the drain waited out the hold")
	assert.Empty(t, console.requests())
	overQuota = false
	startSendingShipper(t, d, console)
	ids, _ := sentIDs(console.requests())
	assert.Len(t, ids, 3)
}

// The backlog is what waits past the saved position: while Console holds the
// server, the bytes on disk and the oldest entry; once all is stored, nothing.
// A process standing by reads it from the same state.
func TestAuditShipperBacklog(t *testing.T) {
	t.Parallel()

	d := newAuditDir(t)
	first := d.write(t, testClockStart, audit.NewEntry(audit.CategoryTerminal, "command", "u1", "ops"))
	writeCommands(t, d, 2)
	console := newAuditFakeConsole(t)
	overQuota := true
	console.answer = func(auditReceived) (int, string) {
		if overQuota {
			return http.StatusTooManyRequests, "3600"
		}
		return http.StatusOK, ""
	}
	s, clock := startSendingShipper(t, d, console)
	onDisk, err := fileaudit.NewFeed(d.dir).Unsent(t.Context(), nil)
	require.NoError(t, err)

	unsent, oldest, ok := s.Backlog(t.Context())
	require.True(t, ok)
	assert.Equal(t, onDisk, unsent)
	assert.Equal(t, first.Timestamp, oldest)

	standby := newTestShipper(fileaudit.NewFeed(d.dir), d.state, filemonitor.NewLease(d.stateFile, nil), config.AuditAll, nil)
	unsent, oldest, ok = standby.Backlog(t.Context())
	require.True(t, ok)
	assert.Equal(t, onDisk, unsent)
	assert.Equal(t, first.Timestamp, oldest)

	overQuota = false
	clock.shift(time.Hour)
	clock.next()
	require.Len(t, console.requests(), 2)
	unsent, oldest, ok = s.Backlog(t.Context())
	require.True(t, ok)
	assert.Zero(t, unsent)
	assert.True(t, oldest.IsZero())
}

// A report spends one read looking for the oldest entry that waits: behind
// more than a read of entries the level skips, it leaves the time out and
// still counts the bytes.
func TestAuditShipperBacklogReadsBounded(t *testing.T) {
	t.Parallel()

	d := newAuditDir(t)
	feed := &endlessFeed{unsent: 10 << 20}
	s := newTestShipper(feed, d.state, filemonitor.NewLease(d.stateFile, nil), config.AuditAll, nil)

	unsent, oldest, ok := s.Backlog(t.Context())

	require.True(t, ok)
	assert.Equal(t, feed.unsent, unsent)
	assert.True(t, oldest.IsZero())
	assert.Equal(t, int32(auditBacklogReads), feed.reads.Load())
}
