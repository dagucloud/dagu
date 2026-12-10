// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package intake

import "sync/atomic"

// Gate tells the paths of a service that admit runs whether they may: the
// schedules and the queues that the scheduler serves, the API's starts,
// enqueues, and retries, and the tasks that the coordinator hands out. A nil
// Gate admits.
type Gate struct {
	reason atomic.Pointer[string]
}

// Close makes the gate refuse admission, with reason as the message that a
// refused request gets.
func (g *Gate) Close(reason string) {
	g.reason.Store(&reason)
}

// Closed returns the message of a refused request and true while the gate
// refuses admission, and false while it admits.
func (g *Gate) Closed() (string, bool) {
	if g == nil {
		return "", false
	}
	reason := g.reason.Load()
	if reason == nil {
		return "", false
	}
	return *reason, true
}
