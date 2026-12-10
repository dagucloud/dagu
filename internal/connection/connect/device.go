// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connect

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
)

const (
	// maxDeviceSessions bounds the device code sessions whose polls run in
	// one process at once.
	maxDeviceSessions = 16
	// minDeviceInterval is the wait between polls when the provider names
	// none (RFC 8628, section 3.2), and the least wait whatever it names,
	// which bounds the polls of a session.
	minDeviceInterval = 5 * time.Second
	// slowDownStep is what each slow_down answer adds to the wait between
	// polls (RFC 8628, section 3.5).
	slowDownStep = 5 * time.Second
	// maxBackoffInterval bounds the wait that failures that may pass
	// double.
	maxBackoffInterval = time.Minute
)

// The token endpoint's answers to a poll whose authorization the user has
// not finished (RFC 8628, section 3.5).
const (
	errAuthorizationPending = "authorization_pending"
	errSlowDown             = "slow_down"
)

// deviceSession is what the poll of one device code session needs.
type deviceSession struct {
	id string
	// expected is the email the starter expects to sign in.
	expected   string
	deviceCode string
	interval   time.Duration
}

// startDevice starts a device code session of conn. It asks the provider
// for a device code and stores the waiting session, as Start does, then
// polls the token endpoint in this process until the session ends. The
// device code stays in the poll's memory and is never stored or returned.
func (e *Engine) startDevice(ctx context.Context, conn *connection.Connection, opts StartOptions) (*Authorization, error) {
	if opts.Redirect.Mode != RedirectDeviceCode {
		return nil, fmt.Errorf("%w: a %s connection signs in only in %s mode", ErrRedirectUnavailable, connection.GrantDeviceCode, RedirectDeviceCode)
	}
	provider, app, err := e.client(ctx, conn)
	if err != nil {
		return nil, err
	}
	device, ok := provider.(DeviceAuthorizer)
	if !ok {
		return nil, fmt.Errorf("%w: device code for provider %q", ErrUnsupported, conn.Provider)
	}
	redirect, err := ChooseRedirect(app, opts.Redirect)
	if err != nil {
		return nil, err
	}
	cfg, err := oauthConfig(provider, app, conn, "")
	if err != nil {
		return nil, err
	}
	select {
	case e.devicePolls <- struct{}{}:
	default:
		return nil, fmt.Errorf("%w: at most %d wait at once on this server", ErrTooManySessions, maxDeviceSessions)
	}
	polling := false
	defer func() {
		if !polling {
			<-e.devicePolls
		}
	}()
	sessionID, err := newSessionID()
	if err != nil {
		return nil, err
	}
	callCtx, cancel := e.callContext(ctx)
	auth, err := device.DeviceAuth(callCtx, cfg)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("%w: ask for a device code: %s", ErrConsentFailed, deviceError(provider, app, err))
	}
	if auth.DeviceCode == "" || auth.UserCode == "" || auth.VerificationURI == "" {
		return nil, fmt.Errorf("%w: the device authorization response lacks a device code, user code, or verification URI", ErrConsentFailed)
	}
	// A client opens the URI, so it must be a web page.
	if !webURI(auth.VerificationURI) || (auth.VerificationURIComplete != "" && !webURI(auth.VerificationURIComplete)) {
		return nil, fmt.Errorf("%w: the verification URI must be HTTPS, or plain HTTP to a loopback address", ErrConsentFailed)
	}
	lifetime := sessionTTL
	if !auth.Expiry.IsZero() {
		lifetime = min(lifetime, time.Until(auth.Expiry))
	}
	// The poll ends with the stored session at the latest. Its deadline is
	// on this host's clock, which tests may replace for the session's.
	expiresAt, pollDeadline := e.now().Add(lifetime), time.Now().Add(lifetime)
	if err := e.replaceSession(ctx, conn, sessionID, opts.User, expiresAt); err != nil {
		return nil, err
	}
	session := deviceSession{
		id: sessionID, expected: opts.ExpectedAccount, deviceCode: auth.DeviceCode,
		interval: max(minDeviceInterval, time.Duration(auth.Interval)*time.Second),
	}
	// The poll outlives the request that started it. A cancel or a new
	// start in this process ends it at once, so its slot frees.
	pollCtx, cancelPoll := context.WithDeadline(context.WithoutCancel(ctx), pollDeadline)
	e.pollStops.Store(sessionID, cancelPoll)
	polling = true
	go func() {
		defer func() { <-e.devicePolls }()
		defer e.stopPoll(sessionID)
		e.pollDevice(pollCtx, conn, provider, device, app, cfg, session)
	}()
	uri := auth.VerificationURIComplete
	if uri == "" {
		uri = auth.VerificationURI
	}
	return &Authorization{
		SessionID:       sessionID,
		URL:             uri,
		Redirect:        redirect,
		ClientID:        app.ClientID,
		ExpiresAt:       expiresAt,
		UserCode:        auth.UserCode,
		VerificationURI: auth.VerificationURI,
	}, nil
}

// pollDevice asks the token endpoint for the tokens of session s of conn
// once per interval, which each slow_down lengthens by five seconds and
// each failure that may pass doubles. Before each poll it reads the token
// state, and stops once the session no longer waits, as after a cancel or
// a new start on any replica. It also stops when ctx ends with the
// session's lifetime, and on the endpoint's answer: tokens, which go to
// confirm as a callback's do, or an OAuth error other than
// authorization_pending and slow_down, such as access_denied or
// expired_token, or a failure that cannot pass, which fails the session.
// Only those answers write the token state.
func (e *Engine) pollDevice(ctx context.Context, conn *connection.Connection, provider Provider, device DeviceAuthorizer, app *connection.App, cfg *oauth2.Config, s deviceSession) {
	interval := s.interval
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.after(interval):
		}
		// A failed read skips only the check: the write after the tokens
		// checks the session again.
		if state, err := e.store.TokenState(ctx, conn); err == nil && e.waiting(state.Session, s.id) != nil {
			return
		}
		token, err := device.DeviceToken(ctx, cfg, s.deviceCode)
		var re *oauth2.RetrieveError
		switch {
		case err == nil:
			e.finishDevice(ctx, conn, provider, app, cfg, s, token)
			return
		case errors.As(err, &re) && re.ErrorCode == errAuthorizationPending:
		case errors.As(err, &re) && re.ErrorCode == errSlowDown:
			interval += slowDownStep
		case ctx.Err() != nil:
			return
		case errors.Is(err, ErrTransient):
			// RFC 8628, section 3.5: back off, doubling the interval, up to
			// a bound that leaves the session more polls before it ends.
			interval = max(interval, min(2*interval, maxBackoffInterval))
		default:
			e.failDevice(ctx, conn, s.id, deviceError(provider, app, err, s.deviceCode))
			return
		}
	}
}

// stopPoll ends the poll of session sessionID, if one runs in this
// process.
func (e *Engine) stopPoll(sessionID string) {
	if stop, ok := e.pollStops.LoadAndDelete(sessionID); ok {
		stop.(context.CancelFunc)()
	}
}

// finishDevice checks the tokens that the poll of session s received, and
// moves the session to confirm, or makes them live at once for the
// expected account, as a callback does.
func (e *Engine) finishDevice(ctx context.Context, conn *connection.Connection, provider Provider, app *connection.App, cfg *oauth2.Config, s deviceSession, token *oauth2.Token) {
	receivedAt := e.now()
	callCtx, cancel := e.callContext(context.WithoutCancel(ctx))
	defer cancel()
	tokens, checks, err := e.check(callCtx, provider, app, conn, token, cfg.Scopes, receivedAt, []string{s.deviceCode, app.ClientSecret})
	if err != nil {
		e.failDevice(ctx, conn, s.id, err.Error())
		return
	}
	_, err = e.stage(ctx, conn, s.expected, tokens, checks, func(st *connection.Session) error {
		return e.waiting(st, s.id)
	})
	if err != nil && !errors.Is(err, ErrCallbackRefused) && !errors.Is(err, connection.ErrNotFound) {
		logger.Warn(ctx, "Failed to store the tokens of a device code sign-in", tag.Name(conn.Name), tag.Error(err))
	}
}

// failDevice fails the session sessionID of conn with reason while it
// still waits.
func (e *Engine) failDevice(ctx context.Context, conn *connection.Connection, sessionID, reason string) {
	reason = truncate(reason, maxReasonBytes)
	writeCtx, cancel := writeContext(ctx)
	defer cancel()
	_, err := e.store.UpdateTokenState(writeCtx, conn, func(st *connection.TokenState) error {
		if err := e.waiting(st.Session, sessionID); err != nil {
			return err
		}
		failSession(st.Session, reason)
		return nil
	})
	if err != nil && !errors.Is(err, ErrCallbackRefused) && !errors.Is(err, connection.ErrNotFound) {
		logger.Warn(ctx, "Failed to record a failed device code sign-in", tag.Name(conn.Name), tag.Error(err))
	}
}

// webURI reports whether raw is HTTPS, or plain HTTP to a loopback
// address, so that a provider never makes a client open another kind of
// link.
func webURI(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		host := u.Hostname()
		if strings.EqualFold(host, "localhost") {
			return true
		}
		addr, err := netip.ParseAddr(host)
		return err == nil && addr.IsLoopback()
	}
	return false
}

// deviceError is the reason of a device code request that failed with
// err, without secrets: the provider's error code, with its fix and
// description, or the error's text.
func deviceError(provider Provider, app *connection.App, err error, secrets ...string) string {
	secrets = append(secrets, app.ClientSecret)
	var re *oauth2.RetrieveError
	if errors.As(err, &re) && re.ErrorCode != "" {
		return redact(fixedConsentError(provider, app, "", re.ErrorCode, re.ErrorDescription), secrets...)
	}
	return redact(err.Error(), secrets...)
}
