// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connect_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
)

const (
	deviceCode = "device-code-secret"
	userCode   = "WDJB-MJHT"
	// maxDeviceSessions is the engine's bound on device code sessions that
	// wait at once.
	maxDeviceSessions = 16
)

var deviceMode = connect.StartOptions{User: starter, Redirect: connect.RedirectOptions{Mode: connect.RedirectDeviceCode}}

// The poll waits the provider's interval before each request, at least
// five seconds, five seconds more after each slow_down, and twice as long
// after a failure that may pass. Tokens move the session to confirm, as a
// callback does, and the starter's confirm makes them live. An
// access_denied or expired_token answer, or a failure that cannot pass,
// fails the session with the provider's error, without the device code.
func TestDeviceCodePoll(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		interval   int64
		answers    []string
		wantPhase  connect.Phase
		wantWaits  []time.Duration
		wantReason string
	}{
		{
			name:     "Approved",
			interval: 2,
			answers: []string{
				"authorization_pending", "slow_down",
				answerTransient, answerTransient, answerTransient, answerTransient, "",
			},
			wantPhase: connect.PhaseConfirm,
			// The doubling stops at one minute.
			wantWaits: []time.Duration{
				5 * time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second,
				40 * time.Second, time.Minute, time.Minute,
			},
		},
		{
			name:      "LongInterval",
			interval:  8,
			answers:   []string{"authorization_pending", ""},
			wantPhase: connect.PhaseConfirm,
			wantWaits: []time.Duration{8 * time.Second, 8 * time.Second},
		},
		{name: "Denied", answers: []string{"access_denied"}, wantPhase: connect.PhaseFailed, wantReason: "access_denied"},
		{name: "Expired", answers: []string{"expired_token"}, wantPhase: connect.PhaseFailed, wantReason: "expired_token"},
		{name: "Permanent", answers: []string{answerPermanent}, wantPhase: connect.PhaseFailed, wantReason: "no access token"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			waits := &pollWaits{}
			p := &deviceProvider{answers: tt.answers, interval: tt.interval}
			f, conn := newDeviceFixture(t, p, waits.after)

			auth, err := f.engine.Start(t.Context(), conn, deviceMode)
			require.NoError(t, err)
			assert.Equal(t, userCode, auth.UserCode)
			assert.Equal(t, "https://provider.example/device", auth.VerificationURI)
			assert.Equal(t, connect.Redirect{Mode: connect.RedirectDeviceCode}, auth.Redirect)
			status := awaitPhase(t, f, conn, auth.SessionID)

			assert.Equal(t, tt.wantPhase, status.Phase)
			assert.Equal(t, len(tt.answers), p.pollCount())
			if tt.wantReason != "" {
				assert.Contains(t, status.Reason, tt.wantReason)
				assert.NotContains(t, status.Reason, deviceCode)
				return
			}
			assert.Equal(t, tt.wantWaits, waits.list())
			assert.Equal(t, "user@example.com", status.Account)
			require.NoError(t, f.engine.Confirm(t.Context(), conn, auth.SessionID, starter))
			st, err := f.store.TokenState(t.Context(), conn)
			require.NoError(t, err)
			assert.Equal(t, connection.TokenStatusConnected, st.Status)
			assert.Equal(t, "rt-1", st.RefreshToken)
		})
	}
}

// A cancel or a new start in the process ends the poll at once, without
// another request, so its slot frees while it would still wait. No tick
// arrives after the first, so a poll that kept waiting would hold
// AwaitPolls.
func TestDeviceCodeStopsOnCancel(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name       string
		wantReason string
	}{
		{name: "Cancel", wantReason: connect.ReasonCancelled},
		{name: "NewStart", wantReason: connect.ReasonReplaced},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ticks := make(chan time.Time)
			p := &deviceProvider{fallback: "authorization_pending"}
			f, conn := newDeviceFixture(t, p, func(time.Duration) <-chan time.Time { return ticks })
			auth, err := f.engine.Start(t.Context(), conn, deviceMode)
			require.NoError(t, err)
			ticks <- time.Time{}
			require.Eventually(t, func() bool { return p.pollCount() == 1 }, 5*time.Second, 5*time.Millisecond)

			if tt.name == "NewStart" {
				next, err := f.engine.Start(t.Context(), conn, deviceMode)
				require.NoError(t, err)
				// The new session's own poll ends with its cancel.
				defer func() { require.NoError(t, f.engine.Cancel(t.Context(), conn, next.SessionID)) }()
			} else {
				require.NoError(t, f.engine.Cancel(t.Context(), conn, auth.SessionID))
			}
			status, err := f.engine.Session(t.Context(), conn, auth.SessionID)
			require.NoError(t, err)
			assert.Equal(t, tt.wantReason, status.Reason)
			assert.Equal(t, 1, p.pollCount())
		})
	}
}

// A server runs at most 16 device code polls at once. Another start is
// refused before it asks the provider for a code or stores a session.
func TestDeviceCodeSessionCap(t *testing.T) {
	t.Parallel()
	ticks := make(chan time.Time)
	p := &deviceProvider{fallback: "expired_token"}
	f, first := newDeviceFixture(t, p, func(time.Duration) <-chan time.Time { return ticks })
	conns := []*connection.Connection{first}
	for i := 1; i <= maxDeviceSessions; i++ {
		conns = append(conns, f.deviceConnection(t, "lab-"+strconv.Itoa(i)))
	}
	for _, conn := range conns[:maxDeviceSessions] {
		_, err := f.engine.Start(t.Context(), conn, deviceMode)
		require.NoError(t, err)
	}

	last := conns[maxDeviceSessions]
	_, err := f.engine.Start(t.Context(), last, deviceMode)
	require.ErrorIs(t, err, connect.ErrTooManySessions)
	assert.Equal(t, maxDeviceSessions, p.authCount())
	st, err := f.store.TokenState(t.Context(), last)
	require.NoError(t, err)
	assert.Nil(t, st.Session)

	// Each poll then gets expired_token and ends.
	close(ticks)
	connect.AwaitPolls(f.engine)
}

// A device_code connection starts only in device code mode, and no other
// connection starts in it.
func TestDeviceCodeMode(t *testing.T) {
	t.Parallel()
	f, conn := newDeviceFixture(t, &deviceProvider{}, (&pollWaits{}).after)
	_, err := f.engine.Start(t.Context(), conn, connect.StartOptions{User: starter})
	assert.ErrorIs(t, err, connect.ErrRedirectUnavailable)
	_, err = f.engine.Start(t.Context(), f.conn, deviceMode)
	assert.ErrorIs(t, err, connect.ErrRedirectUnavailable)
}

// A verification URI that is not a web page, which a client would open,
// is refused, and no session starts.
func TestDeviceCodeRefusesVerificationURI(t *testing.T) {
	t.Parallel()
	p := &deviceProvider{verificationURI: "javascript:alert(document.cookie)"}
	f, conn := newDeviceFixture(t, p, (&pollWaits{}).after)
	_, err := f.engine.Start(t.Context(), conn, deviceMode)
	assert.ErrorIs(t, err, connect.ErrConsentFailed)
	st, err := f.store.TokenState(t.Context(), conn)
	require.NoError(t, err)
	assert.Nil(t, st.Session)
}

// newDeviceFixture returns a fixture whose engine signs in through p and
// waits between polls on what wait returns, with a device_code connection
// on a public client. Its cleanup waits for the polls to end.
func newDeviceFixture(t *testing.T, p *deviceProvider, wait func(time.Duration) <-chan time.Time) (*fixture, *connection.Connection) {
	t.Helper()
	f := newFixture(t, func(cfg *connect.Config) {
		p.fakeProvider = cfg.Providers[connection.ProviderOAuth2].(*fakeProvider)
		cfg.Providers = map[connection.Provider]connect.Provider{connection.ProviderOAuth2: p}
		connect.SetPollWait(cfg, wait)
	})
	_, err := f.store.UpdateApp(t.Context(), f.conn.App, func(app *connection.App) error {
		app.ClientType, app.ClientSecret = connection.ClientTypePublic, ""
		return nil
	})
	require.NoError(t, err)
	t.Cleanup(func() { connect.AwaitPolls(f.engine) })
	return f, f.deviceConnection(t, "lab")
}

func (f *fixture) deviceConnection(t *testing.T, name string) *connection.Connection {
	t.Helper()
	conn, err := f.store.Create(t.Context(), &connection.Connection{
		Workspace: "ops", Name: name, Provider: connection.ProviderOAuth2, App: f.conn.App,
		Grant: connection.GrantDeviceCode, Scopes: []string{"scope-a"}, BoundHosts: []string{"api.example.com"},
	})
	require.NoError(t, err)
	return conn
}

// awaitPhase waits until the session sessionID of conn no longer waits,
// and returns its status.
func awaitPhase(t *testing.T, f *fixture, conn *connection.Connection, sessionID string) connect.SessionStatus {
	t.Helper()
	var status connect.SessionStatus
	require.Eventually(t, func() bool {
		var err error
		status, err = f.engine.Session(t.Context(), conn, sessionID)
		return err == nil && status.Phase != connect.PhaseWaiting
	}, 5*time.Second, 5*time.Millisecond)
	return status
}

// Answers of deviceProvider's token endpoint that are not OAuth errors.
const (
	answerTransient = "transient"
	answerPermanent = "permanent"
)

// deviceProvider is fakeProvider with the device authorization grant. Each
// poll gets the next of answers: an OAuth error code, "" for tokens, or
// answerTransient or answerPermanent for a failure that may or cannot
// pass. It gets fallback once they run out. An error names the device
// code, as a careless server's might.
type deviceProvider struct {
	*fakeProvider
	// interval is the wait between polls the provider asks for.
	interval int64
	// verificationURI replaces the provider's HTTPS verification URI when
	// set.
	verificationURI string

	mu       sync.Mutex
	answers  []string
	fallback string
	auths    int
	polls    int
}

func (p *deviceProvider) DeviceAuth(context.Context, *oauth2.Config) (*oauth2.DeviceAuthResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.auths++
	return &oauth2.DeviceAuthResponse{
		DeviceCode: deviceCode, UserCode: userCode, Interval: p.interval,
		VerificationURI: cmp.Or(p.verificationURI, "https://provider.example/device"),
	}, nil
}

func (p *deviceProvider) DeviceToken(_ context.Context, _ *oauth2.Config, code string) (*oauth2.Token, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.polls++
	answer := p.fallback
	if len(p.answers) > 0 {
		answer, p.answers = p.answers[0], p.answers[1:]
	}
	switch answer {
	case "":
		return &oauth2.Token{AccessToken: "at-1", RefreshToken: "rt-1", Expiry: time.Now().Add(time.Hour)}, nil
	case answerTransient:
		return nil, fmt.Errorf("%w: connection reset", connect.ErrTransient)
	case answerPermanent:
		return nil, errors.New("token endpoint returned no access token")
	}
	return nil, &oauth2.RetrieveError{ErrorCode: answer, ErrorDescription: "for " + code}
}

func (p *deviceProvider) pollCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.polls
}

func (p *deviceProvider) authCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.auths
}

// pollWaits records each wait between polls and ends it at once.
type pollWaits struct {
	mu   sync.Mutex
	seen []time.Duration
}

func (w *pollWaits) after(d time.Duration) <-chan time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seen = append(w.seen, d)
	ch := make(chan time.Time, 1)
	ch <- time.Time{}
	return ch
}

func (w *pollWaits) list() []time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.seen
}
