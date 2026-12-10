// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Package connect runs the connect flow, which gives a connection the
// tokens of a consent. A session lives in the connection's token state, so
// any frontend replica serves any request of it, and every move between
// phases is one compare-and-swap write:
//
//	Start ----------> waiting --- Callback: code exchanged ---> confirm
//	(replaces any      |  \                                       |
//	 earlier session)  |   `-- Callback: expected account,        | Confirm by
//	                   |       vouched for, same account_id --.   | the starter
//	                   |                                      v   v
//	                   |                        tokens live, generation + 1,
//	                   |                        connected, session cleared
//	                   v
//	                failed: consent error, cancel; expired after 10 minutes
//
// A callback first claims the waiting session in its own write, so that
// a second callback is refused before it exchanges a code. A device code
// session has no callback: the process that started it polls the token
// endpoint, and the poll's tokens take the callback's path.
package connect

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/oauth2"

	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/toolcatalog"
)

const (
	// sessionTTL is how long a session waits for consent and confirmation.
	sessionTTL = 10 * time.Minute
	// consentTimeout bounds the provider calls of one callback: the code
	// exchange, the identity, and the probes, with the duplicate check's
	// store reads between them.
	consentTimeout = 45 * time.Second
	// writeTimeout bounds each token state write after the provider calls,
	// which runs on its own deadline once those calls have used theirs.
	writeTimeout = 5 * time.Second
	// claimMargin keeps a callback's claim past its last write, also for
	// replicas whose clocks differ a little.
	claimMargin = 10 * time.Second
	// maxReasonBytes bounds a failed session's reason, which a provider's
	// error description fills.
	maxReasonBytes = 512
	sessionIDBytes = 16
	// refreshTokenExpiresIn is the token response field in which a
	// provider reports the refresh token's lifetime, in seconds.
	refreshTokenExpiresIn = "refresh_token_expires_in"
	redacted              = "[redacted]"
)

// Reasons for a failed session that do not come from the provider.
const (
	ReasonExpired   = "expired"
	ReasonCancelled = "cancelled"
	ReasonReplaced  = "replaced"
)

// errUnchanged skips a token state write that would change nothing.
var errUnchanged = errors.New("token state already changed")

var (
	// ErrUnsupported reports a provider or grant the engine cannot connect.
	ErrUnsupported = errors.New("connect is not supported")
	// ErrCallbackRefused reports a callback whose state is not valid, has
	// expired, or names a session that no longer waits for consent. It
	// changes nothing.
	ErrCallbackRefused = errors.New("callback refused")
	// ErrConsentFailed reports a consent that the provider refused or that
	// Dagu could not check. The session fails with the provider's error.
	ErrConsentFailed = errors.New("consent failed")
	// ErrSessionNotFound reports a session handle that names no session.
	ErrSessionNotFound = errors.New("connect session not found")
	// ErrSessionEnded reports a session that was confirmed, failed,
	// expired, was cancelled, or was replaced.
	ErrSessionEnded = errors.New("connect session has ended")
	// ErrAwaitingConsent reports a confirm of a session whose consent has
	// not completed.
	ErrAwaitingConsent = errors.New("connect session is waiting for consent")
	// ErrNotStarter reports a confirm by a user other than the starter.
	ErrNotStarter = errors.New("only the user who started the session may confirm it")
	// ErrTooManySessions reports a device code session refused because the
	// most that may wait at once already do.
	ErrTooManySessions = errors.New("too many device code sessions are waiting")
)

// Config is what an Engine needs.
type Config struct {
	Store connection.Store
	// Locks are the connection locks that the token broker refreshes
	// under, which Remove takes.
	Locks connection.Locks
	// Providers are keyed by the provider each connects.
	Providers map[connection.Provider]Provider
	// Encryptor holds the server's key, which seals the state parameter.
	Encryptor *crypto.Encryptor
	// Tokens hands out the live access tokens that Test probes with. Test
	// fails with ErrUnsupported without it.
	Tokens broker.Source
	// Catalog saves the tools that a static mcp connection lists when it is
	// created, rotated, or tested. Those fail with ErrUnsupported without
	// it.
	Catalog *toolcatalog.Reader
	// Transport sends the requests of those listings, or
	// http.DefaultTransport when nil.
	Transport http.RoundTripper
	// AnyUserConfirms lets any caller confirm any session. It is set when
	// authentication is off.
	AnyUserConfirms bool
	// OnStatusChange, when set, receives each change from needs_reconnect
	// to connected that the engine's own writes make. A first connect, from
	// pending, is not reported.
	OnStatusChange func(context.Context, broker.StatusChange)
	// OnRevoke, when set, receives the outcome of each revocation the
	// engine attempts, once, from the process whose write dropped the
	// token. It runs on the path of the call that dropped the token,
	// never under a connection's lock, so it must return promptly.
	OnRevoke func(context.Context, Revocation)

	// now, callContext, and after replace the defaults in tests.
	now         func() time.Time
	callContext func(context.Context) (context.Context, context.CancelFunc)
	after       func(time.Duration) <-chan time.Time
}

// CallbackServer receives the redirects to apps' recorded localhost
// callbacks, at addresses that the server's own listener may not hold.
type CallbackServer interface {
	// Serve receives the redirects to uri for session until Release or
	// expires. It fails when it cannot listen at uri's address.
	Serve(uri, session string, expires time.Time) error
	// Release stops receiving the redirects for session. It does nothing
	// for a session that Serve did not take.
	Release(session string)
}

// Engine runs connect sessions and removes connections. A refresh token
// that leaves use is revoked when its provider is a Revoker: a removed
// connection's token, unless another connection on this server holds the
// same account on the same client, and a token that a reconnect replaced
// or that a session held unconfirmed, under RevokesToken only. Revocation
// is best-effort: a failure is logged and reported to OnRevoke, and never
// fails the call that dropped the token.
type Engine struct {
	store           connection.Store
	locks           connection.Locks
	providers       map[connection.Provider]Provider
	enc             *crypto.Encryptor
	tokens          broker.Source
	catalog         *toolcatalog.Reader
	transport       http.RoundTripper
	anyUserConfirms bool
	onStatusChange  func(context.Context, broker.StatusChange)
	onRevoke        func(context.Context, Revocation)
	now             func() time.Time
	// callContext bounds the provider calls of one callback.
	callContext func(context.Context) (context.Context, context.CancelFunc)
	// after waits between the polls of a device code session.
	after func(time.Duration) <-chan time.Time
	// devicePolls holds one slot for each device code session whose poll
	// runs in this process.
	devicePolls chan struct{}
	// pollStops end the device code polls of this process, keyed by
	// session ID.
	pollStops sync.Map
	// mcpApps serializes the creation of cimd apps.
	mcpApps sync.Mutex
	// imports serializes imports, from their check of held tokens to
	// their write.
	imports sync.Mutex
	// callbacks receives the redirects to recorded callbacks, or is nil.
	callbacks CallbackServer
}

// StartOptions are what a starter gives for a session.
type StartOptions struct {
	// User is the starter.
	User     string
	Redirect RedirectOptions
	// ExpectedAccount is the email address the starter expects to sign
	// in, or empty.
	ExpectedAccount string
}

// Authorization is a started session.
type Authorization struct {
	// SessionID is the session handle.
	SessionID string
	// URL opens the provider's consent page. In device code mode it is the
	// verification URI, with the user code when the provider gives one.
	URL      string
	Redirect Redirect
	// ClientID is the app's client ID, which an organization admin may
	// have to trust before consent.
	ClientID  string
	ExpiresAt time.Time
	// UserCode and VerificationURI are set in device code mode: the code
	// that the user enters at the URI on another device.
	UserCode        string
	VerificationURI string
}

// CallbackParams are the query parameters of a provider's redirect after
// consent.
type CallbackParams struct {
	State string
	Code  string
	// Iss is the issuer that the authorization server named (RFC 9207), or
	// empty.
	Iss string
	// Error and ErrorDescription are set when consent failed.
	Error            string
	ErrorDescription string
}

// Phase is how far a session has come, as its starter sees it.
type Phase string

const (
	PhaseWaiting   Phase = "waiting"
	PhaseConfirm   Phase = "confirm"
	PhaseConnected Phase = "connected"
	PhaseFailed    Phase = "failed"
)

// SessionStatus is what the starter sees of a session. It holds no secret.
type SessionStatus struct {
	Phase Phase
	// Account and the fields after it are set in PhaseConfirm.
	Account               string
	AccountID             string
	GrantedScopes         []string
	RefreshTokenExpiresAt time.Time
	// RefreshTokenFix says what to do about the end that
	// RefreshTokenExpiresAt shows, when the provider has advice.
	RefreshTokenFix string
	Probes          []connection.Probe
	// Duplicates name the other connections of the workspace that hold
	// the same account through the same app.
	Duplicates []string
	// Reason is set in PhaseFailed: the provider's error, ReasonExpired,
	// ReasonCancelled, or ReasonReplaced.
	Reason    string
	ExpiresAt time.Time
}

// New returns an engine over cfg.
func New(cfg Config) (*Engine, error) {
	if cfg.Store == nil || cfg.Locks == nil || cfg.Encryptor == nil {
		return nil, errors.New("connect engine: store, locks, and encryptor are required")
	}
	now := cfg.now
	if now == nil {
		now = time.Now
	}
	callContext := cfg.callContext
	if callContext == nil {
		callContext = func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithTimeout(ctx, consentTimeout)
		}
	}
	after := cfg.after
	if after == nil {
		after = time.After
	}
	return &Engine{
		store:           cfg.Store,
		locks:           cfg.Locks,
		providers:       cfg.Providers,
		enc:             cfg.Encryptor,
		tokens:          cfg.Tokens,
		catalog:         cfg.Catalog,
		transport:       cfg.Transport,
		anyUserConfirms: cfg.AnyUserConfirms,
		onStatusChange:  cfg.OnStatusChange,
		onRevoke:        cfg.OnRevoke,
		now:             now,
		callContext:     callContext,
		after:           after,
		devicePolls:     make(chan struct{}, maxDeviceSessions),
	}, nil
}

// ServeCallbacks makes s receive the redirects of sessions that use an
// app's recorded callback. It is called before the engine starts sessions.
func (e *Engine) ServeCallbacks(s CallbackServer) {
	e.callbacks = s
}

// releaseCallback stops receiving the redirects for session sessionID.
func (e *Engine) releaseCallback(sessionID string) {
	if e.callbacks != nil {
		e.callbacks.Release(sessionID)
	}
}

// ParseClientFile returns the app that a client file of provider
// describes, without an ID or status. The provider may refuse a file whose
// redirect URIs lack the one that opts choose for the app.
func (e *Engine) ParseClientFile(provider connection.Provider, data []byte, opts RedirectOptions) (*connection.App, error) {
	p, ok := e.providers[provider]
	if !ok {
		return nil, fmt.Errorf("%w: provider %q", ErrUnsupported, provider)
	}
	return p.ParseClientFile(data, opts)
}

// Start starts a session of conn, which replaces and fails an earlier one.
// The live tokens stay as they are until the session is confirmed. The
// earlier session's tokens are dropped, and revoked as Engine states. A
// device_code connection starts only in device code mode, and the server
// then polls for the tokens until the session ends.
func (e *Engine) Start(ctx context.Context, conn *connection.Connection, opts StartOptions) (*Authorization, error) {
	if conn.Grant == connection.GrantDeviceCode {
		return e.startDevice(ctx, conn, opts)
	}
	if conn.Grant != connection.GrantAuthorizationCode {
		return nil, fmt.Errorf("%w: the %s grant", ErrUnsupported, conn.Grant)
	}
	if opts.Redirect.Mode == RedirectDeviceCode {
		return nil, fmt.Errorf("%w: %s: it needs a %s connection", ErrRedirectUnavailable, RedirectDeviceCode, connection.GrantDeviceCode)
	}
	provider, app, err := e.client(ctx, conn)
	if err != nil {
		return nil, err
	}
	redirect, err := ChooseRedirect(app, opts.Redirect)
	if err != nil {
		return nil, err
	}
	cfg, err := oauthConfig(provider, app, conn, redirect.URI)
	if err != nil {
		return nil, err
	}
	if cfg.Endpoint.AuthURL == "" {
		return nil, fmt.Errorf("OAuth app %q names no authorize URL", app.Name)
	}
	sessionID, err := newSessionID()
	if err != nil {
		return nil, err
	}
	// An oauth2 app may turn PKCE off for a server that rejects it. The
	// state then holds no verifier.
	var verifier string
	var authOpts []oauth2.AuthCodeOption
	if !app.DisablePKCE {
		verifier = oauth2.GenerateVerifier()
		authOpts = append(authOpts, oauth2.S256ChallengeOption(verifier))
	}
	expiresAt := e.now().Add(sessionTTL)
	state, err := sealState(e.enc, authState{
		Workspace:       conn.Workspace,
		Name:            conn.Name,
		ConnectionID:    conn.ID,
		SessionID:       sessionID,
		Verifier:        verifier,
		Mode:            redirect.Mode,
		RedirectURI:     redirect.URI,
		ExpectedAccount: opts.ExpectedAccount,
		ExpiresAt:       expiresAt,
	})
	if err != nil {
		return nil, fmt.Errorf("connection %q: seal the state parameter: %w", conn.Name, err)
	}
	// A recorded callback may be an address that only a listener of this
	// process takes, so the session starts only once it listens there. One
	// at the starter's own origin arrives the way the start did, also
	// through a port that a container or an SSH tunnel forwards.
	recorded := redirect.Mode == RedirectServerCallback && redirect.URI == app.CallbackURI
	if e.callbacks != nil && opts.Redirect.Localhost && recorded && redirect.URI != callbackUnder(opts.Redirect.PublicURL) {
		if err := e.callbacks.Serve(redirect.URI, sessionID, expiresAt); err != nil {
			return nil, fmt.Errorf("%w: OAuth app %q receives its sign-in at %s, where this server cannot listen: %w. Free that address and try again",
				ErrRedirectUnavailable, app.Name, redirect.URI, err)
		}
	}
	if err := e.replaceSession(ctx, conn, sessionID, opts.User, expiresAt); err != nil {
		e.releaseCallback(sessionID)
		return nil, err
	}
	authOpts = append(authOpts, provider.AuthorizationParams(app, conn)...)
	return &Authorization{
		SessionID: sessionID,
		URL:       cfg.AuthCodeURL(state, authOpts...),
		Redirect:  redirect,
		ClientID:  app.ClientID,
		ExpiresAt: expiresAt,
	}, nil
}

// replaceSession stores a waiting session of conn, which replaces and fails
// an earlier one. The earlier session's tokens are dropped, and revoked as
// Engine states, and its device code poll in this process ends.
func (e *Engine) replaceSession(ctx context.Context, conn *connection.Connection, sessionID, user string, expiresAt time.Time) error {
	var dropped, replaced string
	_, err := e.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		dropped, replaced = stagedToken(st), ""
		if st.Session != nil {
			replaced = st.Session.ID
		}
		st.Session = &connection.Session{
			ID:        sessionID,
			User:      user,
			Phase:     connection.SessionPhaseWaiting,
			ExpiresAt: expiresAt,
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("connection %q: start the session: %w", conn.Name, err)
	}
	e.stopPoll(replaced)
	e.releaseCallback(replaced)
	e.revoke(ctx, conn, dropped, RevokedUnconfirmed)
	return nil
}

// Callback completes a server callback session from the provider's
// redirect to the public callback route. See Complete for the rules.
func (e *Engine) Callback(ctx context.Context, p CallbackParams) error {
	_, err := e.complete(ctx, p, nil, RedirectServerCallback)
	return err
}

// Complete completes a loopback or paste session of conn from the redirect
// that the CLI received or the user pasted. The session must wait for
// consent. Complete exchanges the code, reads the account, and probes the
// services, then moves the session to confirm. An expected account that
// the provider vouches for, with the account ID the connection already
// has, if any, is confirmed at once, and Complete then reports true.
func (e *Engine) Complete(ctx context.Context, conn *connection.Connection, p CallbackParams) (bool, error) {
	return e.complete(ctx, p, conn, RedirectLoopback, RedirectPaste)
}

// complete completes the session that p.State names, when its redirect is
// one of modes and, with want set, it is a session of want. It reports
// whether it confirmed the session at once.
func (e *Engine) complete(ctx context.Context, p CallbackParams, want *connection.Connection, modes ...RedirectMode) (bool, error) {
	st, err := openState(e.enc, p.State)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrCallbackRefused, err)
	}
	if !slices.Contains(modes, st.Mode) {
		return false, fmt.Errorf("%w: the session uses the %s redirect", ErrCallbackRefused, st.Mode)
	}
	// A callback with a valid state ends the wait for the redirect. One
	// without cannot close the listener of a session that still waits.
	defer e.releaseCallback(st.SessionID)
	if !e.now().Before(st.ExpiresAt) {
		return false, fmt.Errorf("%w: the session has expired", ErrCallbackRefused)
	}
	conn, err := e.store.Get(ctx, st.key())
	if errors.Is(err, connection.ErrNotFound) || (err == nil && conn.ID != st.ConnectionID) {
		return false, fmt.Errorf("%w: the connection was removed", ErrCallbackRefused)
	}
	if err != nil {
		return false, err
	}
	if want != nil && want.ID != conn.ID {
		return false, fmt.Errorf("%w: the state names another connection", ErrCallbackRefused)
	}

	// A code that the provider accepted is spent, so the provider calls run
	// to their end even when the browser goes away. Their deadline starts
	// before the claim, so the claim outlives them and the write after them.
	callCtx, cancel := e.callContext(context.WithoutCancel(ctx))
	defer cancel()
	claim, err := e.claim(ctx, conn, st.SessionID)
	if err != nil {
		return false, err
	}
	if p.Error != "" {
		return false, e.fail(ctx, conn, st.SessionID, claim, e.consentFailure(ctx, conn, st.RedirectURI, p.Error, p.ErrorDescription))
	}
	tokens, checks, err := e.consent(callCtx, conn, st, p.Code, p.Iss)
	if err != nil {
		return false, e.fail(ctx, conn, st.SessionID, claim, err.Error())
	}
	return e.stage(ctx, conn, st.ExpectedAccount, tokens, checks, func(s *connection.Session) error {
		return e.claimed(s, st.SessionID, claim)
	})
}

// stage moves conn's session to confirm with the tokens and checks of its
// consent, or makes the tokens live at once when they are of the expected
// account, and reports whether it did. valid refuses the write unless the
// stored session is still the one whose consent completed. A session that
// ended, or a connection removed, meanwhile leaves the consent's tokens
// unused, and they are revoked as Engine states.
func (e *Engine) stage(ctx context.Context, conn *connection.Connection, expected string, tokens consentTokens, checks consentChecks, valid func(*connection.Session) error) (bool, error) {
	writeCtx, cancelWrite := writeContext(ctx)
	defer cancelWrite()
	var from connection.TokenStatus
	confirmed := false
	// live is the refresh token as this write reads it: the one that a
	// confirm at once replaces.
	live := ""
	_, err := e.store.UpdateTokenState(writeCtx, conn, func(s *connection.TokenState) error {
		live = s.RefreshToken
		if err := valid(s.Session); err != nil {
			return err
		}
		from = s.Status
		confirmed = confirmsAtOnce(expected, tokens, s.AccountID)
		if confirmed {
			goLive(s, tokens.Tokens)
			return nil
		}
		s.Session.Phase = connection.SessionPhaseConfirm
		s.Session.Tokens = tokens.Tokens
		s.Session.Probes = checks.probes
		s.Session.Duplicates = checks.duplicates
		return nil
	})
	if errors.Is(err, ErrCallbackRefused) || errors.Is(err, connection.ErrNotFound) {
		if tokens.RefreshToken != live {
			e.revoke(ctx, conn, tokens.RefreshToken, RevokedUnconfirmed)
		}
		return false, err
	}
	if err != nil {
		return false, err
	}
	if confirmed {
		e.reportConnected(ctx, conn, from)
		if live != tokens.RefreshToken {
			e.revoke(ctx, conn, live, RevokedReplaced)
		}
	}
	return confirmed, nil
}

// Confirm makes the tokens of a session in confirm live, in one write that
// also sets the account, increases the generation, sets connected, and
// clears the session. Only the starter confirms, unless any user may. The
// refresh token it replaces is revoked as Engine states.
func (e *Engine) Confirm(ctx context.Context, conn *connection.Connection, sessionID, user string) error {
	var from connection.TokenStatus
	var replaced string
	err := e.updateSession(ctx, conn, sessionID, func(st *connection.TokenState) error {
		s := st.Session
		if s.Phase == connection.SessionPhaseWaiting {
			return ErrAwaitingConsent
		}
		if !e.anyUserConfirms && s.User != user {
			return ErrNotStarter
		}
		from = st.Status
		// The token is read in this write, so one that a refresh rotated
		// just before is the one replaced.
		replaced = ""
		if st.RefreshToken != s.Tokens.RefreshToken {
			replaced = st.RefreshToken
		}
		goLive(st, s.Tokens)
		return nil
	})
	if err != nil {
		return fmt.Errorf("connection %q: confirm: %w", conn.Name, err)
	}
	e.reportConnected(ctx, conn, from)
	e.revoke(ctx, conn, replaced, RevokedReplaced)
	return nil
}

// Cancel fails a session that has not ended. The live tokens stay. The
// session's tokens are dropped, and revoked as Engine states, and its
// device code poll in this process ends.
func (e *Engine) Cancel(ctx context.Context, conn *connection.Connection, sessionID string) error {
	var dropped string
	err := e.updateSession(ctx, conn, sessionID, func(st *connection.TokenState) error {
		dropped = stagedToken(st)
		failSession(st.Session, ReasonCancelled)
		return nil
	})
	if err != nil {
		return fmt.Errorf("connection %q: cancel: %w", conn.Name, err)
	}
	e.stopPoll(sessionID)
	e.releaseCallback(sessionID)
	e.revoke(ctx, conn, dropped, RevokedUnconfirmed)
	return nil
}

// updateSession applies fn to conn's token state in one write while its
// session is sessionID and has not ended. Otherwise it returns the reason,
// and when the stored session expired holding a consent's tokens, the
// write fails that session instead, which drops and revokes the tokens.
func (e *Engine) updateSession(ctx context.Context, conn *connection.Connection, sessionID string, fn func(*connection.TokenState) error) error {
	var ended error
	var dropped string
	_, err := e.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		ended, dropped = e.current(st.Session, sessionID), ""
		if ended == nil {
			return fn(st)
		}
		if !e.expiredHolding(st.Session) {
			return ended
		}
		dropped = stagedToken(st)
		failSession(st.Session, ReasonExpired)
		return nil
	})
	if err != nil {
		return err
	}
	e.revoke(ctx, conn, dropped, RevokedUnconfirmed)
	return ended
}

// expireSession fails conn's session when it expired holding a consent's
// tokens, which it drops and revokes, and returns the token state.
func (e *Engine) expireSession(ctx context.Context, conn *connection.Connection) (*connection.TokenState, error) {
	var dropped string
	st, err := e.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		if !e.expiredHolding(st.Session) {
			return errUnchanged
		}
		dropped = stagedToken(st)
		failSession(st.Session, ReasonExpired)
		return nil
	})
	if errors.Is(err, errUnchanged) {
		return e.store.TokenState(ctx, conn)
	}
	if err != nil {
		return nil, err
	}
	e.revoke(ctx, conn, dropped, RevokedUnconfirmed)
	return st, nil
}

// Session returns the status of the session that sessionID names. The
// last confirmed session reads as connected, and any other session that is
// no longer stored as replaced. Without a session, stored or confirmed, it
// returns ErrSessionNotFound. The first read of a session that expired
// holding a consent's tokens drops them, and revokes them as Engine states.
func (e *Engine) Session(ctx context.Context, conn *connection.Connection, sessionID string) (SessionStatus, error) {
	state, err := e.store.TokenState(ctx, conn)
	if err == nil && e.expiredHolding(state.Session) {
		state, err = e.expireSession(ctx, conn)
	}
	if err != nil {
		return SessionStatus{}, err
	}
	s := state.Session
	switch {
	case state.ConfirmedSession != "" && sameID(state.ConfirmedSession, sessionID):
		return SessionStatus{Phase: PhaseConnected}, nil
	case s == nil && state.ConfirmedSession == "":
		return SessionStatus{}, ErrSessionNotFound
	case s == nil || !sameID(s.ID, sessionID):
		return SessionStatus{Phase: PhaseFailed, Reason: ReasonReplaced}, nil
	}
	status := SessionStatus{ExpiresAt: s.ExpiresAt}
	switch {
	case s.Phase == connection.SessionPhaseFailed:
		status.Phase, status.Reason = PhaseFailed, s.Reason
	case e.expired(s):
		status.Phase, status.Reason = PhaseFailed, ReasonExpired
	case s.Phase == connection.SessionPhaseWaiting:
		status.Phase = PhaseWaiting
	default:
		status.Phase = PhaseConfirm
		status.Account = s.Tokens.Account
		status.AccountID = s.Tokens.AccountID
		status.GrantedScopes = s.Tokens.GrantedScopes
		status.RefreshTokenExpiresAt = s.Tokens.RefreshTokenExpiresAt
		status.Probes = s.Probes
		status.Duplicates = s.Duplicates
		if advisor, ok := e.providers[conn.Provider].(Advisor); ok && !status.RefreshTokenExpiresAt.IsZero() {
			status.RefreshTokenFix = advisor.RefreshTokenFix(status.RefreshTokenExpiresAt.Sub(e.now()))
		}
	}
	return status, nil
}

// consentTokens are the tokens of a consent and the account they signed
// in, with how far the provider vouches for its email.
type consentTokens struct {
	connection.Tokens
	vouchedEmail string
}

// consentChecks are the results of the checks after a consent that a
// session in confirm shows.
type consentChecks struct {
	probes     []connection.Probe
	duplicates []string
}

// consent exchanges code, which the authorization server iss issued, and
// checks the result. A response from another authorization server than
// the app's, as in a mix-up, fails before its code reaches the token
// endpoint; the check and the exchange read one app record, and a failed
// read fails the consent. Its error is shown to people, so it carries no
// secret.
func (e *Engine) consent(ctx context.Context, conn *connection.Connection, st authState, code, iss string) (consentTokens, consentChecks, error) {
	provider, app, err := e.client(ctx, conn)
	if err != nil {
		return consentTokens{}, consentChecks{}, err
	}
	if err := checkIssuer(app, iss); err != nil {
		return consentTokens{}, consentChecks{}, err
	}
	cfg, err := oauthConfig(provider, app, conn, st.RedirectURI)
	if err != nil {
		return consentTokens{}, consentChecks{}, err
	}
	secrets := []string{code, st.Verifier, app.ClientSecret}
	var exchangeOpts []oauth2.AuthCodeOption
	if st.Verifier != "" {
		exchangeOpts = append(exchangeOpts, oauth2.VerifierOption(st.Verifier))
	}
	token, err := provider.Exchange(ctx, cfg, conn, code, exchangeOpts...)
	if err != nil {
		var re *oauth2.RetrieveError
		if errors.As(err, &re) && re.ErrorCode != "" {
			reason := fixedConsentError(provider, app, st.RedirectURI, re.ErrorCode, re.ErrorDescription)
			return consentTokens{}, consentChecks{}, errors.New(redact(reason, secrets...))
		}
		return consentTokens{}, consentChecks{}, fmt.Errorf("exchange the code: %s", redact(err.Error(), secrets...))
	}
	return e.check(ctx, provider, app, conn, token, cfg.Scopes, e.now(), secrets)
}

// check reads the account of token, which a consent of conn through app
// returned at exchangedAt for the requested scopes, and runs the checks
// after consent. Its error is shown to people, so secrets, with the
// token's own, are redacted from it.
func (e *Engine) check(ctx context.Context, provider Provider, app *connection.App, conn *connection.Connection, token *oauth2.Token, requested []string, exchangedAt time.Time, secrets []string) (consentTokens, consentChecks, error) {
	// An access token that expires needs a refresh token to outlive its
	// first hour; one that never expires serves on its own.
	if token.RefreshToken == "" && !token.Expiry.IsZero() {
		return consentTokens{}, consentChecks{}, errors.New("the provider returned no refresh token for an access token that expires")
	}
	secrets = append(secrets, token.AccessToken, token.RefreshToken)
	id, err := provider.Identity(ctx, app, token)
	if err != nil {
		return consentTokens{}, consentChecks{}, fmt.Errorf("read the account: %s", redact(err.Error(), secrets...))
	}
	// The duplicate check reads only the store, so it runs before the
	// probes, which may use up the calls' deadline.
	duplicates := e.duplicates(ctx, conn, app, id.AccountID)
	probes := provider.Probe(ctx, app, conn, token)
	for i := range probes {
		probes[i].Error = redact(probes[i].Error, secrets...)
	}
	return consentTokens{
		Tokens:       tokensOf(token, id, requested, exchangedAt),
		vouchedEmail: id.VouchedEmail,
	}, consentChecks{probes: probes, duplicates: duplicates}, nil
}

// duplicates returns the names of the other connections in conn's
// workspace whose live tokens are of accountID through the client of app,
// which may be held by another app record. Connections of other
// workspaces never count, so the check reveals none of them. The check
// only warns, so a record it cannot read is skipped and logged.
func (e *Engine) duplicates(ctx context.Context, conn *connection.Connection, app *connection.App, accountID string) []string {
	// A consent whose provider names no account matches none.
	if accountID == "" {
		return nil
	}
	conns, err := e.store.List(ctx, conn.Workspace)
	if err != nil {
		logger.Warn(ctx, "Duplicate connection check skipped", tag.Name(conn.Name), tag.Error(err))
		return nil
	}
	onClient := map[string]bool{app.ID: true}
	var names []string
	for _, other := range conns {
		if other.ID == conn.ID || other.Provider != app.Provider {
			continue
		}
		same, seen := onClient[other.App]
		if !seen {
			otherApp, err := e.store.GetApp(ctx, other.App)
			if err != nil {
				logger.Warn(ctx, "Duplicate connection check skipped a connection", tag.Name(other.Name), tag.Error(err))
				continue
			}
			same = sameClient(otherApp, app)
			onClient[other.App] = same
		}
		if !same {
			continue
		}
		state, err := e.store.TokenState(ctx, other)
		if err != nil {
			logger.Warn(ctx, "Duplicate connection check skipped a connection", tag.Name(other.Name), tag.Error(err))
			continue
		}
		if state.AccountID == accountID {
			names = append(names, other.Name)
		}
	}
	return names
}

// tokensOf returns the tokens of a consent whose exchange returned token
// at exchangedAt.
func tokensOf(token *oauth2.Token, id Identity, requested []string, exchangedAt time.Time) connection.Tokens {
	tokens := connection.Tokens{
		Account:       id.Account,
		AccountID:     id.AccountID,
		RefreshToken:  token.RefreshToken,
		GrantedScopes: broker.GrantedScopes(token, requested),
	}
	if token.AccessToken != "" {
		tokens.AccessTokens = map[string]connection.AccessToken{
			"": {Token: token.AccessToken, ExpiresAt: token.Expiry, IssuedAt: exchangedAt},
		}
	}
	if secs := extraSeconds(token, refreshTokenExpiresIn); secs > 0 {
		tokens.RefreshTokenExpiresAt = exchangedAt.Add(time.Duration(secs) * time.Second)
	}
	return tokens
}

// extraSeconds reads a number of seconds from a token response, which is
// a JSON number or, in a form-encoded response, a string.
func extraSeconds(token *oauth2.Token, field string) int64 {
	switch v := token.Extra(field).(type) {
	case float64:
		return int64(v)
	case string:
		n, _ := strconv.ParseInt(v, 10, 64)
		return n
	}
	return 0
}

// claim marks the session sessionID as being completed by one callback,
// and returns the claim's time. It refuses a session that does not wait
// for consent, or that another callback holds.
func (e *Engine) claim(ctx context.Context, conn *connection.Connection, sessionID string) (time.Time, error) {
	now := e.now()
	_, err := e.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		if err := e.waiting(st.Session, sessionID); err != nil {
			return err
		}
		if c := st.Session.ClaimedAt; !c.IsZero() && now.Before(c.Add(consentTimeout+writeTimeout+claimMargin)) {
			return fmt.Errorf("%w: another callback is completing the session", ErrCallbackRefused)
		}
		st.Session.ClaimedAt = now
		return nil
	})
	return now, err
}

// claimed returns nil when s is the session sessionID, waits for consent,
// and is held by claim.
func (e *Engine) claimed(s *connection.Session, sessionID string, claim time.Time) error {
	if err := e.waiting(s, sessionID); err != nil {
		return err
	}
	if !s.ClaimedAt.Equal(claim) {
		return fmt.Errorf("%w: another callback took over the session", ErrCallbackRefused)
	}
	return nil
}

// fail fails the session sessionID that claim holds, and returns the
// callback's error: ErrConsentFailed once the failure is stored, and the
// write's error otherwise.
func (e *Engine) fail(ctx context.Context, conn *connection.Connection, sessionID string, claim time.Time, reason string) error {
	reason = truncate(reason, maxReasonBytes)
	ctx, cancel := writeContext(ctx)
	defer cancel()
	_, err := e.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		if err := e.claimed(st.Session, sessionID, claim); err != nil {
			return err
		}
		failSession(st.Session, reason)
		return nil
	})
	if err != nil {
		return err
	}
	return fmt.Errorf("%w: %s", ErrConsentFailed, reason)
}

// checkIssuer refuses an authorization response whose issuer, iss, is not
// that of app's authorization server, or that names none when the server
// promises to name it (RFC 9207). An app whose issuer Dagu does not know
// takes any response.
func checkIssuer(app *connection.App, iss string) error {
	e := app.Endpoints
	switch {
	case e == nil || e.Issuer == "":
		return nil
	case iss == "" && e.IssuerInResponse:
		return fmt.Errorf("the authorization response names no issuer, which authorization server %s names in every response (RFC 9207)", e.Issuer)
	case iss != "" && iss != e.Issuer:
		return fmt.Errorf("the authorization response came from issuer %q, not the app's authorization server %s (RFC 9207)", iss, e.Issuer)
	}
	return nil
}

// writeContext returns the context of a write after the provider calls,
// which keeps its own deadline when theirs or the request's has ended.
func writeContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
}

func (e *Engine) client(ctx context.Context, conn *connection.Connection) (Provider, *connection.App, error) {
	provider, ok := e.providers[conn.Provider]
	if !ok {
		return nil, nil, fmt.Errorf("%w: provider %q", ErrUnsupported, conn.Provider)
	}
	app, err := e.store.GetApp(ctx, conn.App)
	if err != nil {
		return nil, nil, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	return provider, app, nil
}

// current returns nil when s is the session sessionID and has not ended.
func (e *Engine) current(s *connection.Session, sessionID string) error {
	switch {
	case s == nil || !sameID(s.ID, sessionID):
		return fmt.Errorf("%w: it was confirmed or replaced", ErrSessionEnded)
	case s.Phase == connection.SessionPhaseFailed:
		return fmt.Errorf("%w: %s", ErrSessionEnded, s.Reason)
	case e.expired(s):
		return fmt.Errorf("%w: %s", ErrSessionEnded, ReasonExpired)
	}
	return nil
}

// waiting returns nil when s is the session sessionID and waits for
// consent, and the callback's refusal otherwise.
func (e *Engine) waiting(s *connection.Session, sessionID string) error {
	if err := e.current(s, sessionID); err != nil {
		return fmt.Errorf("%w: %w", ErrCallbackRefused, err)
	}
	if s.Phase != connection.SessionPhaseWaiting {
		return fmt.Errorf("%w: the session already received its callback", ErrCallbackRefused)
	}
	return nil
}

func (e *Engine) expired(s *connection.Session) bool {
	return !e.now().Before(s.ExpiresAt)
}

// expiredHolding reports whether s expired in confirm, so that it still
// holds a consent's tokens.
func (e *Engine) expiredHolding(s *connection.Session) bool {
	return s != nil && s.Phase == connection.SessionPhaseConfirm && e.expired(s)
}

// stagedToken returns the refresh token that st's session holds, unless
// it is the live one, as when a provider returns the same refresh token on
// each consent.
func stagedToken(st *connection.TokenState) string {
	if st.Session == nil || st.Session.Tokens.RefreshToken == st.RefreshToken {
		return ""
	}
	return st.Session.Tokens.RefreshToken
}

// reportConnected reports a confirm that restored a connection from
// needs_reconnect. A first connect records no event.
func (e *Engine) reportConnected(ctx context.Context, conn *connection.Connection, from connection.TokenStatus) {
	if e.onStatusChange == nil || from != connection.TokenStatusNeedsReconnect {
		return
	}
	e.onStatusChange(context.WithoutCancel(ctx), broker.StatusChange{
		Connection:     conn.Key(),
		ConnectionID:   conn.ID,
		App:            conn.App,
		ConnectionFrom: from,
		ConnectionTo:   connection.TokenStatusConnected,
	})
}

// goLive makes tokens the live tokens of st, with their account, in the
// one write that confirms its session.
func goLive(st *connection.TokenState, tokens connection.Tokens) {
	st.ConfirmedSession = st.Session.ID
	st.Tokens = tokens
	st.Generation++
	st.Status = connection.TokenStatusConnected
	st.StatusReason = ""
	st.Session = nil
}

// confirmsAtOnce reports whether a consent needs no confirm: its account
// is the expected one, by an email that the provider vouches for, and has
// the account ID that the connection already has, if any.
func confirmsAtOnce(expected string, tokens consentTokens, liveAccountID string) bool {
	if expected == "" || tokens.vouchedEmail == "" || !asciiEqualFold(expected, tokens.vouchedEmail) {
		return false
	}
	return liveAccountID == "" || liveAccountID == tokens.AccountID
}

// asciiEqualFold compares a and b ignoring the case of ASCII letters only,
// so that no Unicode look-alike, such as the Kelvin sign for k, matches.
func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		if lowerASCII(a[i]) != lowerASCII(b[i]) {
			return false
		}
	}
	return true
}

func lowerASCII(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

// truncate cuts s to at most n bytes without splitting a character.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func failSession(s *connection.Session, reason string) {
	s.Phase = connection.SessionPhaseFailed
	s.Reason = reason
	s.Tokens = connection.Tokens{}
	s.Probes = nil
	s.Duplicates = nil
}

func oauthConfig(provider Provider, app *connection.App, conn *connection.Connection, redirectURI string) (*oauth2.Config, error) {
	endpoint, err := provider.Endpoint(app)
	if err != nil {
		return nil, fmt.Errorf("OAuth app %q: %w", app.Name, err)
	}
	return &oauth2.Config{
		ClientID:     app.ClientID,
		ClientSecret: app.ClientSecret,
		Endpoint:     endpoint,
		RedirectURL:  redirectURI,
		Scopes:       conn.RequestedScopes(),
	}, nil
}

func newSessionID() (string, error) {
	b := make([]byte, sessionIDBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate a session ID: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// sameID compares session IDs in constant time, since a session handle
// lets its holder act on the session.
func sameID(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// consentFailure is the reason of a consent of conn that the provider
// reported as failed, as consentError returns it, with the provider's fix.
// Without the app, the reason has no fix.
func (e *Engine) consentFailure(ctx context.Context, conn *connection.Connection, redirectURI, code, description string) string {
	provider, app, err := e.client(ctx, conn)
	if err != nil {
		return consentError(code, description)
	}
	return fixedConsentError(provider, app, redirectURI, code, description)
}

// fixedConsentError is consentError with the fix that provider gives for
// code, when it gives one.
func fixedConsentError(provider Provider, app *connection.App, redirectURI, code, description string) string {
	advisor, ok := provider.(Advisor)
	if !ok {
		return consentError(code, description)
	}
	fix := advisor.ConsentFix(code, app, redirectURI)
	if fix == "" {
		return consentError(code, description)
	}
	// The fix comes before the provider's description, so the bound on a
	// reason cuts the description first.
	return consentError(code, fix+" "+description)
}

// consentError is the reason of a consent that the provider reported as
// failed, such as access_denied.
func consentError(code, description string) string {
	description, _, _ = strings.Cut(strings.TrimSpace(description), "\n")
	if description == "" {
		return code
	}
	return code + ": " + description
}

// redact removes secrets from a provider's error text, which is stored and
// shown to people, also in the form encoding that carried them.
func redact(text string, secrets ...string) string {
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		for _, form := range []string{secret, url.QueryEscape(secret), url.PathEscape(secret)} {
			text = strings.ReplaceAll(text, form, redacted)
		}
	}
	return text
}
