// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"google.golang.org/grpc/connectivity"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
)

// RuntimeDispatcherConfigForTest exposes the coordinator client config for external tests.
func RuntimeDispatcherConfigForTest(dispatcher dispatch.Dispatcher) (*Config, bool) {
	client, ok := dispatcher.(*clientImpl)
	if !ok {
		return nil, false
	}
	return client.config, true
}

// ConnectForTest opens the connection of client to member and waits until it
// is ready, or until ctx ends.
func ConnectForTest(ctx context.Context, client Client, member serviceregistry.HostInfo) error {
	c, err := client.(*clientImpl).getOrCreateDiscoveredClient(member)
	if err != nil {
		return err
	}
	for state := c.conn.GetState(); state != connectivity.Ready; state = c.conn.GetState() {
		c.conn.Connect()
		if !c.conn.WaitForStateChange(ctx, state) {
			return ctx.Err()
		}
	}
	return nil
}

// SetDispatchPollWaitForTest overrides distributed poll wait timing.
func SetDispatchPollWaitForTest(t testing.TB, h *Handler, initial, maxWait time.Duration) {
	t.Helper()
	previousInitial := h.dispatchPollInitialWait
	previousMax := h.dispatchPollMaxWait
	h.dispatchPollInitialWait = initial
	h.dispatchPollMaxWait = maxWait
	t.Cleanup(func() {
		h.dispatchPollInitialWait = previousInitial
		h.dispatchPollMaxWait = previousMax
	})
}

// NotifyDispatchAvailableForTest wakes distributed pollers.
func NotifyDispatchAvailableForTest(h *Handler) {
	h.notifyDispatchAvailable()
}

// ExpireHeldDispatchesForTest fails held dispatches whose wait passed at now.
func ExpireHeldDispatchesForTest(h *Handler, now time.Time) {
	h.expireHeldDispatches(context.Background(), now)
}

// DropOrphanedDispatchesForTest drops the pending dispatches, long pending at
// now, whose runs no longer await them.
func DropOrphanedDispatchesForTest(h *Handler, now time.Time) {
	h.dropOrphanedDispatches(context.Background(), now)
}

// SetCheckProxyForTest makes Check dial through proxy, as gRPC does when
// the environment names one.
func SetCheckProxyForTest(t testing.TB, proxy *url.URL) {
	t.Helper()
	previous := proxyFromEnvironment
	proxyFromEnvironment = func(*http.Request) (*url.URL, error) { return proxy, nil }
	t.Cleanup(func() { proxyFromEnvironment = previous })
}

// RereadRemovalsForTest runs the 30-second reread of the certificates in
// removal once.
func RereadRemovalsForTest(h *Handler) {
	h.rereadRemovals(context.Background())
}

// SetRelayRecheckIntervalForTest sets how often an open model relay stream
// checks its lease again.
func SetRelayRecheckIntervalForTest(h *Handler, interval time.Duration) {
	h.relayRecheckInterval = interval
}

// SetMCPAttemptCheckForTest sets how often h reads the lease of an attempt
// with state of the MCP gateway.
func SetMCPAttemptCheckForTest(h *Handler, every time.Duration) {
	h.mcpAttempts.every = every
}

// SetMCPStepWaitForTest sets how long a request of the MCP gateway waits
// for the report that its step runs.
func SetMCPStepWaitForTest(h *Handler, wait time.Duration) {
	h.mcpStepWait = wait
}

// SetSkillFilesTimeoutForTest sets how long a source of skill files that
// NewSkillFiles returns waits for the transfer of one skill.
func SetSkillFilesTimeoutForTest(files runctx.SkillFiles, timeout time.Duration) {
	files.(*skillFiles).timeout = timeout
}

// SetSandboxCallWaitForTest sets how long a sandbox call of h waits for its
// worker.
func SetSandboxCallWaitForTest(h *Handler, wait time.Duration) {
	h.sandboxCallWait = wait
}

// SetRelayOpenTimeoutForTest sets how long a model relay stream may take to
// send its open message.
func SetRelayOpenTimeoutForTest(h *Handler, timeout time.Duration) {
	h.relayOpenTimeout = timeout
}

// AllowRelayLocalURLsForTest lets the model relay call a provider on this
// host, where the fake provider of a test listens.
func AllowRelayLocalURLsForTest(h *Handler) {
	h.relayLocalURLs = true
}
