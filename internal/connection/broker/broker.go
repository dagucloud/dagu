// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package broker hands out the access tokens of connections. A process
// that has the connection store refreshes a token under the connection's
// lock, so callers on one host that need the same refresh cause one
// provider request:
//
//	Token -> in-process cache, in run processes and for notifications
//	           |  miss
//	           v
//	         token state usable? -- yes --> return it
//	           |  no: one caller per connection and resource
//	           v  in this process at a time
//	         TryLock -- held by another --> wait for release,
//	           |                            read the state once
//	           v
//	         read again, refresh, CAS write, unlock
package broker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"github.com/dagucloud/dagu/v2/internal/cloudconn"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/oauthrefresh"
)

// ExportMinTTL is the minTTL that a token exported to a step's environment
// asks for, since the step cannot ask again when the token runs low.
const ExportMinTTL = 50 * time.Minute

// OAuth error codes that the broker handles apart from transient failures.
const (
	codeInvalidGrant       = "invalid_grant"
	codeInvalidClient      = "invalid_client"
	codeUnauthorizedClient = "unauthorized_client"
)

// redacted replaces a secret in a provider's error text.
const redacted = "[redacted]"

// keyRejectedReason is the status reason of a model connection whose key
// the provider rejected.
const keyRejectedReason = "the provider rejected the key"

// StepMinTTL is the minTTL that a step using a token in process asks for.
const StepMinTTL = 5 * time.Minute

// rejectedRefreshFloor is how long after a token was obtained its
// rejection causes no refresh. A server that refuses a token this new
// refuses it for a reason a refresh does not fix, such as a wrong
// username, and would otherwise cause a refresh on every call.
const rejectedRefreshFloor = time.Minute

// ErrReconnectRequired reports a connection that cannot hand out tokens
// until it is reconnected or its app is fixed: it is pending or needs a
// reconnect, or its app is invalid.
var ErrReconnectRequired = errors.New("reconnect required")

// ErrNeedsAttention reports an ErrReconnectRequired connection that needs
// reconnecting or whose app is invalid: the states that send
// connection.needs_attention. A pending connection's error is not one.
var ErrNeedsAttention = errors.New("connection needs attention")

// ErrRefreshFailed reports a refresh that failed for a reason that may
// pass, such as a provider error or a network failure. The error's text
// holds the provider's error, without secrets, and the status stays.
var ErrRefreshFailed = errors.New("token refresh failed")

// ErrKeyMissing reports a model connection of the api_key grant that holds
// no key: key_missing.
var ErrKeyMissing = errors.New("the connection has no key")

var (
	// errStartOver drops a refresh result that a concurrent change made
	// stale, so the call reads the token state again.
	errStartOver = errors.New("token state changed during the refresh")
	// errNoChange skips a status write that another process already made.
	errNoChange = errors.New("status already set")
	// errStaleKey skips the status write of a rejected key that a rotation
	// or a change of base URLs has replaced.
	errStaleKey = errors.New("the rejected key is no longer stored")
)

// Source hands out the access tokens of connections. The local Broker
// refreshes them; a process without the connection store asks one that
// has it. A model connection has no token: both methods fail for it with
// connection.ErrModelConnection. Its key is handed out only by the
// Broker's ModelKey, which is not part of Source. Likewise a static mcp
// connection fails with connection.ErrStaticConnection; only the connect
// engine sends its values. An identity connection fails with
// connection.ErrIdentityConnection.
type Source interface {
	// Token returns an access token of conn, valid at resource, that stays
	// valid for at least minTTL, and how long it stays valid. An empty
	// resource selects the connection's only resource; a resource the
	// connection does not serve fails. A minTTL longer than half the
	// token's lifetime is cut to half. expiresIn is zero when the provider
	// reported no expiry.
	Token(ctx context.Context, conn *connection.Connection, resource string, minTTL time.Duration) (token string, expiresIn time.Duration, err error)
	// Rejected reports that resource rejected token, and returns a token as
	// Token does. It refreshes only while token is still the stored token
	// and was obtained over a minute ago; otherwise it returns the stored
	// token.
	Rejected(ctx context.Context, conn *connection.Connection, resource, token string, minTTL time.Duration) (string, time.Duration, error)
}

// Connections hands out the connections that a run's DAG declares, and
// their tokens.
type Connections interface {
	Source
	// Connection returns the connection named name in the run's namespace,
	// with every host that may receive its token.
	Connection(ctx context.Context, name string) (*connection.Connection, error)
}

// StatusChange is a status change that a broker's write made. Of the
// processes that see the same failure, only the one whose write changed the
// status reports it. It holds no secret.
type StatusChange struct {
	Connection   connection.Key
	ConnectionID string
	// App is the ID of the connection's app.
	App string
	// ConnectionFrom and ConnectionTo are set when the connection's status
	// changed.
	ConnectionFrom, ConnectionTo connection.TokenStatus
	// AppFrom and AppTo are set when the app's status changed.
	AppFrom, AppTo connection.AppStatus
	// Reason is the provider's error, without secrets.
	Reason string
	// KeyRejected marks a model connection, or a shared key, whose
	// provider refused its key, which a rotation fixes, not a reconnect.
	KeyRejected bool
	// CredentialRejected marks a static mcp connection whose server
	// refused its credential, which a rotation fixes, not a reconnect.
	CredentialRejected bool
	// Restored marks a connect of a static mcp connection whose rotation
	// followed a rejection: it ends that rejection, through the pending
	// status of the rotation.
	Restored bool
}

// ModelKey is what the gateway sends a model connection's requests with.
type ModelKey struct {
	// Credential holds the key, empty for the none grant, and the full
	// base URL and auth form of each protocol.
	Credential connection.ModelCredential
	// Generation names the stored credential, for ModelKeyRejected.
	Generation int64
}

// Config is what a Broker needs.
type Config struct {
	Store connection.Store
	Locks connection.Locks
	// CacheTokens keeps tokens in memory per connection and resource, so a
	// request that the cached token serves reads no state. A cached token
	// counts as one the process holds: it is handed out until it falls
	// below the minTTL asked for or is rejected, even after a reconnect or
	// a status change. A run process sets it, and so does the broker of a
	// process's notifications, which come in bursts; the rest of a
	// long-lived process reads the state on each request.
	CacheTokens bool
	// OnStatusChange, when set, receives each status change that the
	// broker's own writes make, after the connection's lock is released.
	// StaticRejected reports while it holds the lock, as the connect
	// engine does for the same connections.
	OnStatusChange func(context.Context, StatusChange)
	// Cloud hands out the tokens of connections that Dagu Cloud holds. Such
	// a connection gets no token while it is nil.
	Cloud CloudTokens
}

// CloudTokens hands out the tokens of connections that Dagu Cloud holds.
type CloudTokens interface {
	Token(ctx context.Context, req cloudconn.TokenRequest) (cloudconn.Token, error)
}

var _ Source = (*Broker)(nil)

// Broker is the Source of a process that has the connection store.
type Broker struct {
	store          connection.Store
	locks          connection.Locks
	cache          bool
	onStatusChange func(context.Context, StatusChange)
	cloud          CloudTokens

	mu    sync.Mutex
	gates map[gateKey]*gateEntry
}

type gateKey struct {
	connectionID string
	resource     string
}

// gateEntry is the gate of one connection and resource, and how many calls
// use it.
type gateEntry struct {
	gate  *oauthrefresh.Gate
	users int
}

// request is what one call needs: a token for resource that stays valid
// for minTTL and is not the rejected one.
type request struct {
	// resource is the token's key in the token state.
	resource string
	// named is the resource as the caller named it. GitHub may match a
	// repository's name by its case, so Dagu Cloud gets this one.
	named    string
	minTTL   time.Duration
	rejected string
	// failures is the count of failed refreshes of resource that the call
	// read first. A higher count is the failure of a refresh the call
	// waited for.
	failures int64
}

// New returns a broker over cfg's store and locks.
func New(cfg Config) (*Broker, error) {
	if cfg.Store == nil || cfg.Locks == nil {
		return nil, errors.New("token broker: store and locks are required")
	}
	return &Broker{
		store:          cfg.Store,
		locks:          cfg.Locks,
		cache:          cfg.CacheTokens,
		onStatusChange: cfg.OnStatusChange,
		cloud:          cfg.Cloud,
		gates:          make(map[gateKey]*gateEntry),
	}, nil
}

func (b *Broker) Token(ctx context.Context, conn *connection.Connection, resource string, minTTL time.Duration) (string, time.Duration, error) {
	return b.token(ctx, conn, resource, request{minTTL: minTTL})
}

func (b *Broker) Rejected(ctx context.Context, conn *connection.Connection, resource, token string, minTTL time.Duration) (string, time.Duration, error) {
	return b.token(ctx, conn, resource, request{minTTL: minTTL, rejected: token})
}

// Connected reports whether conn, an OAuth connection, can get a token: it
// fails with ErrReconnectRequired while conn is not connected or its app
// is invalid. It reads the stored state alone, and never refreshes a token.
func (b *Broker) Connected(ctx context.Context, conn *connection.Connection) error {
	if conn == nil {
		return connection.ErrNotFound
	}
	app, state, err := b.read(ctx, conn)
	if err != nil {
		return err
	}
	if app.Status == connection.AppStatusInvalid {
		return appInvalid(conn, app.Name, app.StatusReason)
	}
	switch state.Status {
	case connection.TokenStatusConnected:
	case connection.TokenStatusPending:
		return reconnectRequired(conn, "the connection was never connected")
	case connection.TokenStatusNeedsReconnect:
		return needsReconnect(conn, state.StatusReason)
	}
	return nil
}

func (b *Broker) token(ctx context.Context, conn *connection.Connection, resource string, req request) (string, time.Duration, error) {
	if conn == nil {
		return "", 0, connection.ErrNotFound
	}
	// A stored record may name a provider this build does not have. Its
	// connection gets no token, and an admin can remove it.
	if !conn.Provider.Known() {
		return "", 0, fmt.Errorf("connection %q: provider %q is not supported; remove the connection", conn.Name, conn.Provider)
	}
	if err := conn.Provider.NoToken(); err != nil {
		return "", 0, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	if conn.Grant == connection.GrantStatic {
		return "", 0, fmt.Errorf("connection %q: %w", conn.Name, connection.ErrStaticConnection)
	}
	// Without Dagu Cloud, as in a run or on the coordinator, a stored
	// token of a connection it holds is not handed out either.
	if conn.Provider.CloudHeld() && b.cloud == nil {
		return "", 0, fmt.Errorf("connection %q: %w", conn.Name, cloudconn.ErrNotConnected)
	}
	key, err := resourceKey(conn, resource)
	if err != nil {
		return "", 0, err
	}
	req.resource, req.named = key, resource
	gate, release := b.acquire(gateKey{connectionID: conn.ID, resource: key})
	defer release()

	// A rejection is settled against the stored token, never the cache,
	// and the rejected token leaves the cache. The token of a connection
	// that Dagu Cloud holds is settled against its scopes, which only the
	// stored token keeps.
	cached := b.cache && req.rejected == "" && !conn.Provider.CloudHeld()
	if req.rejected != "" {
		gate.Forget(req.rejected)
	}
	if token := gate.Cached(); cached && req.usableCached(token) {
		return result(token)
	}
	// The state is read before queuing behind a refresh of this process,
	// so that the call takes that refresh's failure as its own.
	app, state, err := b.read(ctx, conn)
	if err != nil {
		return "", 0, err
	}
	req.failures = state.RefreshErrors[key].Failures
	stored, done, err := req.settle(conn, app, state)
	if err != nil {
		return "", 0, err
	}
	if done && !cached {
		return result(toCached(stored))
	}

	usable := func(*oauth2.Token) bool { return false }
	if cached {
		usable = req.usableCached
	}
	var change *StatusChange
	token, err := gate.TokenIf(ctx, usable, func(ctx context.Context, _ *oauth2.Token) (*oauth2.Token, error) {
		// The stored token was read before this call's turn came.
		if done && req.usable(stored) {
			return toCached(stored), nil
		}
		at, c, err := b.fetch(ctx, conn, req)
		change = c
		if err != nil {
			return nil, err
		}
		return toCached(at), nil
	})
	// The report waits until the lock and this process's turn are released.
	if change != nil && b.onStatusChange != nil {
		b.onStatusChange(context.WithoutCancel(ctx), *change)
	}
	if err != nil {
		return "", 0, err
	}
	return result(token)
}

// ModelKey returns the stored key of conn, a model connection, with the
// base URLs and auth forms saved with it and its generation. It is not
// part of Source, so no step and no worker reaches it: only the gateway
// of a process with the connection store calls it.
//
// It hands out a key only while conn is connected: it fails with
// ErrReconnectRequired while conn is pending or needs a reconnect, and
// fails for a status it does not know. It also fails with ErrKeyMissing
// for the api_key grant without a key, and when a base URL is not on one
// of conn's bound hosts. A connection of another provider fails with
// connection.ErrNotModelConnection.
//
// A connection on a shared key gets the key that the app holds, with its
// generation, only while the app is ok, and reads no token state.
func (b *Broker) ModelKey(ctx context.Context, conn *connection.Connection) (ModelKey, error) {
	if err := modelConnection(conn); err != nil {
		return ModelKey{}, err
	}
	if conn.App != "" {
		return b.sharedModelKey(ctx, conn)
	}
	state, err := b.store.TokenState(ctx, conn)
	if err != nil {
		return ModelKey{}, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	switch state.Status {
	case connection.TokenStatusConnected:
	case connection.TokenStatusPending:
		return ModelKey{}, reconnectRequired(conn, "the connection was never connected")
	case connection.TokenStatusNeedsReconnect:
		return ModelKey{}, needsReconnect(conn, state.StatusReason)
	default:
		// A status this build does not know, such as one a newer binary
		// wrote, hands out no key.
		return ModelKey{}, fmt.Errorf("connection %q: unknown status %q", conn.Name, state.Status)
	}
	return boundModelKey(conn, state.ModelCredential, state.Generation)
}

// sharedModelKey returns the key of the shared key that conn uses. The key
// is checked against the bound hosts of the app read with it, so a change of
// the app's base URLs after conn was read applies at once.
func (b *Broker) sharedModelKey(ctx context.Context, conn *connection.Connection) (ModelKey, error) {
	app, err := b.store.GetApp(ctx, conn.App)
	if err != nil {
		return ModelKey{}, fmt.Errorf("connection %q: shared key: %w", conn.Name, err)
	}
	if !app.Provider.HoldsModelKey() {
		return ModelKey{}, fmt.Errorf("connection %q: app %q is not a shared key", conn.Name, app.Name)
	}
	if app.Status == connection.AppStatusInvalid {
		return ModelKey{}, needsReconnect(conn, fmt.Sprintf("shared key %q: %s", app.Name, app.StatusReason))
	}
	current := *conn
	current.UseSharedKey(app)
	return boundModelKey(&current, app.ModelCredential, app.Generation)
}

// boundModelKey returns cred, the stored credential of conn, with its
// generation, once each base URL is on conn's bound hosts.
func boundModelKey(conn *connection.Connection, cred *connection.ModelCredential, generation int64) (ModelKey, error) {
	switch {
	case conn.Grant == connection.GrantAPIKey && (cred == nil || cred.Key == ""):
		return ModelKey{}, fmt.Errorf("connection %q: %w", conn.Name, ErrKeyMissing)
	case cred == nil:
		return ModelKey{}, fmt.Errorf("connection %q has no stored base URLs", conn.Name)
	}
	for _, protocol := range slices.Sorted(maps.Keys(cred.Endpoints)) {
		u, err := url.Parse(cred.Endpoints[protocol].BaseURL)
		if err != nil || !conn.BindsModelURL(protocol, u) {
			// The record's origins are the bound hosts; a credential that
			// a change wrote before its record fails until the record
			// follows.
			return ModelKey{}, fmt.Errorf("connection %q: the base URL of %s is not on one of its bound hosts (%s)",
				conn.Name, protocol, strings.Join(conn.AllBoundHosts(), ", "))
		}
	}
	return ModelKey{Credential: *cred, Generation: generation}, nil
}

// ModelKeyRejected reports that the provider rejected the key of conn, a
// model connection, that ModelKey returned with generation: the one
// cause of a rejected key (Spec 093 "Connection Status"). It sets
// needs_reconnect once and only while generation is still stored, so a
// rejection from before a rotation or a change of base URLs changes
// nothing. The process whose write changed the status reports it. A
// connection of the none grant holds no key, so its status never changes.
// Like ModelKey, it is not part of Source.
//
// For a connection on a shared key, it sets the app invalid in place of the
// connection's status, under the same rules, against the app's generation.
//
// The status, the connection event, its notification, and the audit entry
// carry one fixed reason, so no request or answer data reaches them.
func (b *Broker) ModelKeyRejected(ctx context.Context, conn *connection.Connection, generation int64) error {
	if err := modelConnection(conn); err != nil {
		return err
	}
	if conn.Grant == connection.GrantNone {
		return nil
	}
	if conn.App != "" {
		return b.sharedModelKeyRejected(ctx, conn, generation)
	}
	var from connection.TokenStatus
	_, err := b.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		if st.Generation != generation {
			return errStaleKey
		}
		if st.Status == connection.TokenStatusNeedsReconnect {
			return errNoChange
		}
		from = st.Status
		st.Status = connection.TokenStatusNeedsReconnect
		st.StatusReason = keyRejectedReason
		return nil
	})
	switch {
	case errors.Is(err, errStaleKey), errors.Is(err, errNoChange):
		return nil
	case err != nil:
		return fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	if b.onStatusChange != nil {
		change := newStatusChange(conn, keyRejectedReason)
		change.ConnectionFrom, change.ConnectionTo = from, connection.TokenStatusNeedsReconnect
		change.KeyRejected = true
		b.onStatusChange(context.WithoutCancel(ctx), *change)
	}
	return nil
}

// sharedModelKeyRejected sets the shared key of conn invalid once, while
// generation is still its credential's.
func (b *Broker) sharedModelKeyRejected(ctx context.Context, conn *connection.Connection, generation int64) error {
	var from connection.AppStatus
	_, err := b.store.UpdateApp(ctx, conn.App, func(a *connection.App) error {
		if a.Generation != generation {
			return errStaleKey
		}
		if a.Status == connection.AppStatusInvalid {
			return errNoChange
		}
		from = a.Status
		a.Status = connection.AppStatusInvalid
		a.StatusReason = keyRejectedReason
		return nil
	})
	switch {
	case errors.Is(err, errStaleKey), errors.Is(err, errNoChange):
		return nil
	case err != nil:
		return fmt.Errorf("connection %q: shared key: %w", conn.Name, err)
	}
	if b.onStatusChange != nil {
		change := newStatusChange(conn, keyRejectedReason)
		change.AppFrom, change.AppTo = from, connection.AppStatusInvalid
		change.KeyRejected = true
		b.onStatusChange(context.WithoutCancel(ctx), *change)
	}
	return nil
}

// modelConnection reports why conn is not a model connection.
func modelConnection(conn *connection.Connection) error {
	switch {
	case conn == nil:
		return connection.ErrNotFound
	case !conn.Provider.HoldsModelKey():
		return fmt.Errorf("connection %q: %w", conn.Name, connection.ErrNotModelConnection)
	}
	return nil
}

// acquire returns the gate of key. Without the cache a gate only coalesces
// the calls in flight, so release drops it after the last of them.
func (b *Broker) acquire(key gateKey) (*oauthrefresh.Gate, func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	entry, ok := b.gates[key]
	if !ok {
		entry = &gateEntry{gate: oauthrefresh.NewGate()}
		b.gates[key] = entry
	}
	entry.users++
	return entry.gate, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		entry.users--
		if entry.users == 0 && !b.cache {
			delete(b.gates, key)
		}
	}
}

func (b *Broker) read(ctx context.Context, conn *connection.Connection) (*connection.App, *connection.TokenState, error) {
	// Dagu Cloud holds the client of a cloud-held connection.
	app := &connection.App{}
	if !conn.Provider.CloudHeld() {
		var err error
		if app, err = b.store.GetApp(ctx, conn.App); err != nil {
			return nil, nil, fmt.Errorf("connection %q: %w", conn.Name, err)
		}
	}
	state, err := b.store.TokenState(ctx, conn)
	if err != nil {
		return nil, nil, err
	}
	return app, state, nil
}

// fetch returns a token from the token state, refreshing it under the
// connection's lock when it is not usable, and the status change that its
// refresh made, if any. A caller that finds the lock held waits for the
// holder and takes its outcome instead of calling the provider.
func (b *Broker) fetch(ctx context.Context, conn *connection.Connection, req request) (connection.AccessToken, *StatusChange, error) {
	var change *StatusChange
	for {
		app, state, err := b.read(ctx, conn)
		if err != nil {
			return connection.AccessToken{}, change, err
		}
		if at, done, err := req.settle(conn, app, state); done || err != nil {
			return at, change, err
		}
		if !conn.Provider.CloudHeld() && !fetchesTokens(conn.Grant) {
			return connection.AccessToken{}, change, fmt.Errorf("connection %q: the %s grant cannot fetch tokens", conn.Name, conn.Grant)
		}

		// A refresh, once started, runs to its end even when the caller
		// gives up, so a token the provider rotated is never lost. The
		// token call's timeout bounds it.
		heldCtx := context.WithoutCancel(ctx)
		lock, err := b.locks.TryLock(heldCtx, conn.Key())
		if errors.Is(err, connection.ErrLocked) {
			if err := b.locks.WaitUnlocked(ctx, conn.Key()); err != nil {
				return connection.AccessToken{}, change, err
			}
			// An app the holder made invalid fails on the next iteration's
			// read, so this read is of the token state alone.
			state, err := b.store.TokenState(ctx, conn)
			if err != nil {
				return connection.AccessToken{}, change, err
			}
			if at, done, err := req.settle(conn, app, state); done || err != nil {
				return at, change, err
			}
			// The holder refreshed another resource, failed for its app, or
			// stopped without an outcome.
			continue
		}
		if err != nil {
			return connection.AccessToken{}, change, err
		}
		at, c, err := b.refreshLocked(heldCtx, conn, lock, req)
		change = cmp.Or(c, change)
		if !errors.Is(err, errStartOver) {
			return at, change, err
		}
	}
}

// refreshLocked refreshes while holding lock and releases it.
func (b *Broker) refreshLocked(
	ctx context.Context,
	conn *connection.Connection,
	lock connection.Lock,
	req request,
) (connection.AccessToken, *StatusChange, error) {
	defer lock.Unlock()
	at, change, err := b.refreshHeld(ctx, conn, lock, req)
	if err == nil && !req.usable(at) {
		err = fmt.Errorf("connection %q: the refreshed token expires before the minimum lifetime asked for", conn.Name)
	}
	return at, change, err
}

// refreshHeld refreshes the token of req.resource while lock is held, and
// returns the status change it made, if any.
func (b *Broker) refreshHeld(
	ctx context.Context,
	conn *connection.Connection,
	lock connection.Lock,
	req request,
) (connection.AccessToken, *StatusChange, error) {
	// Another process may have refreshed, or made the app invalid, between
	// the first read and the lock.
	app, state, err := b.read(ctx, conn)
	if err != nil {
		return connection.AccessToken{}, nil, err
	}
	if conn.Provider.CloudHeld() {
		// The caller's record may predate a change of the services'
		// access, so the token serves the stored record, read under the
		// lock.
		current, err := b.store.Get(ctx, conn.Key())
		if err == nil && current.ID != conn.ID {
			err = connection.ErrNotFound
		}
		if err != nil {
			return connection.AccessToken{}, nil, fmt.Errorf("connection %q: %w", conn.Name, err)
		}
		conn = current
	}
	retriedGrant, retriedClient := false, false
	for {
		if at, done, err := req.settle(conn, app, state); done || err != nil {
			return at, nil, err
		}
		if conn.Provider.CloudHeld() {
			return b.cloudToken(ctx, conn, lock, state, req)
		}
		if state.RefreshToken == "" && conn.Grant != connection.GrantClientCredentials {
			return connection.AccessToken{}, nil, reconnectRequired(conn, "the connection has no refresh token")
		}
		token, granted, err := b.refresh(ctx, conn, app, state)
		if err == nil {
			at, err := b.save(ctx, conn, lock, state, req.resource, token, granted)
			return at, nil, err
		}
		reason := redact(err.Error(), state.RefreshToken, app.ClientSecret)

		var tokenErr *oauthrefresh.TokenError
		if !errors.As(err, &tokenErr) {
			return connection.AccessToken{}, nil, b.recordFailure(ctx, conn, lock, state, req.resource, reason)
		}
		switch code := tokenErr.Code; {
		case code == codeInvalidGrant && conn.Grant == connection.GrantClientCredentials:
			// The grant has no refresh token to reconnect, and the error is
			// about this connection's request, such as its scopes, not the
			// app, so it is recorded as a failure that may pass.
			return connection.AccessToken{}, nil, b.recordFailure(ctx, conn, lock, state, req.resource, reason)
		case code == codeInvalidGrant:
			// Another process may have rotated the refresh token, or a
			// reconnect replaced it, since this one read it.
			current, err := b.store.TokenState(ctx, conn)
			if err != nil {
				return connection.AccessToken{}, nil, err
			}
			if !retriedGrant && (current.RefreshToken != state.RefreshToken || current.Generation != state.Generation) {
				retriedGrant, state = true, current
				continue
			}
			change, err := b.markNeedsReconnect(ctx, conn, lock, state, reason)
			return connection.AccessToken{}, change, err
		case code == codeInvalidClient, code == codeUnauthorizedClient:
			// An admin may have fixed the client during the refresh.
			current, err := b.store.GetApp(ctx, app.ID)
			if err != nil {
				return connection.AccessToken{}, nil, fmt.Errorf("connection %q: %w", conn.Name, err)
			}
			if !retriedClient && !sameCredentials(current, app) {
				retriedClient, app = true, current
				continue
			}
			change, err := b.markAppInvalid(ctx, conn, app, reason)
			return connection.AccessToken{}, change, err
		default:
			return connection.AccessToken{}, nil, b.recordFailure(ctx, conn, lock, state, req.resource, reason)
		}
	}
}

// cloudToken asks Dagu Cloud for the token of req.resource of conn, a
// cloud-held connection, while lock is held, and saves it. A token restores a
// connection that needed a reconnect, which someone did in Dagu Console, and
// a refusal of the account marks the connection as needing one.
func (b *Broker) cloudToken(
	ctx context.Context,
	conn *connection.Connection,
	lock connection.Lock,
	base *connection.TokenState,
	req request,
) (connection.AccessToken, *StatusChange, error) {
	// The bound covers the call alone, so a failure is still recorded
	// after the call timed out.
	callCtx, cancel := context.WithTimeout(ctx, b.locks.StaleThreshold()/2)
	defer cancel()
	scopes := conn.RequestedScopes()
	token, err := b.cloud.Token(callCtx, cloudconn.TokenRequest{
		Provider:  conn.Provider,
		AccountID: conn.CloudAccount,
		Resource:  req.named,
		Scopes:    scopes,
		MinTTL:    req.minTTL,
		Rejected:  req.rejected,
	})
	if refusal, ok := errors.AsType[*cloudconn.RefusalError](err); ok && refusal.AccountGone() {
		change, err := b.markNeedsReconnect(ctx, conn, lock, base, refusal.Error())
		return connection.AccessToken{}, change, err
	}
	if err != nil {
		return connection.AccessToken{}, nil, b.recordFailure(ctx, conn, lock, base, req.resource, err.Error())
	}
	now := time.Now()
	at := connection.AccessToken{Token: token.AccessToken, IssuedAt: now, Scopes: scopes}
	if token.ExpiresIn > 0 {
		at.ExpiresAt = now.Add(time.Duration(token.ExpiresIn) * time.Second)
	}
	var restored bool
	_, err = b.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		if err := lock.Held(); err != nil {
			return err
		}
		if st.Generation != base.Generation {
			return errStartOver
		}
		if st.AccessTokens == nil {
			st.AccessTokens = make(map[string]connection.AccessToken, 1)
		}
		st.AccessTokens[req.resource] = at
		st.Account, st.AccountID, st.GrantedScopes = token.Account, token.AccountID, token.Scopes
		if e, ok := st.RefreshErrors[req.resource]; ok {
			e.Reason = ""
			st.RefreshErrors[req.resource] = e
		}
		st.RefreshedAt = now
		restored = st.Status == connection.TokenStatusNeedsReconnect
		if restored {
			st.Status, st.StatusReason = connection.TokenStatusConnected, ""
		}
		return nil
	})
	if err != nil {
		return connection.AccessToken{}, nil, fmt.Errorf("connection %q: save the token from Dagu Cloud: %w", conn.Name, err)
	}
	var change *StatusChange
	if restored {
		change = newStatusChange(conn, "")
		change.ConnectionFrom, change.ConnectionTo = connection.TokenStatusNeedsReconnect, connection.TokenStatusConnected
	}
	return at, change, nil
}

// refresh asks the provider for a new token of conn: with the refresh
// token of state, or, for the client credentials grant, with the client's
// credentials alone. It also returns the scopes a client credentials token
// grants, which replace the stored ones, and nil for a refresh, which
// keeps them.
func (b *Broker) refresh(ctx context.Context, conn *connection.Connection, app *connection.App, state *connection.TokenState) (*oauth2.Token, []string, error) {
	grant, err := tokenGrant(app)
	if err != nil {
		return nil, nil, err
	}
	// The call ends before three quarters of the stale threshold, after
	// which a holder whose renewals failed may no longer write, and a
	// hanging endpoint delays only this connection's callers.
	ctx, cancel := context.WithTimeout(ctx, b.locks.StaleThreshold()/2)
	defer cancel()
	if conn.Grant == connection.GrantClientCredentials {
		// The caller's record may predate a change of scopes, so the token
		// is fetched for the stored ones, read under the lock. A change of
		// scopes after this read increases the generation, which save
		// checks.
		current, err := b.store.Get(ctx, conn.Key())
		if err == nil && current.ID != conn.ID {
			err = connection.ErrNotFound
		}
		if err != nil {
			return nil, nil, fmt.Errorf("connection %q: %w", conn.Name, err)
		}
		grant.Scopes = current.RequestedScopes()
		token, err := grant.ClientCredentials(ctx)
		if err != nil {
			return nil, nil, err
		}
		return token, GrantedScopes(token, grant.Scopes), nil
	}
	token, err := refreshGrant(grant, app, conn, state.RefreshToken).Refresh(ctx, nil)
	return token, nil, err
}

// refreshGrant returns grant, the requests of app's client, set to refresh
// refreshToken of conn.
func refreshGrant(grant oauthrefresh.Grant, app *connection.App, conn *connection.Connection, refreshToken string) oauthrefresh.Grant {
	grant.RefreshToken = refreshToken
	// The MCP authorization spec asks for the resource in every token
	// request, so the server keeps issuing tokens for the MCP server alone.
	if app.Provider.ResourceBound() {
		grant.Resource = conn.Resource
	}
	return grant
}

// Refresh asks app's token endpoint for a token of conn with refreshToken,
// a grant that conn does not hold yet, as an import does. The token keeps
// refreshToken unless the endpoint rotated it. Its error holds no secret.
func Refresh(ctx context.Context, app *connection.App, conn *connection.Connection, refreshToken string) (*oauth2.Token, error) {
	grant, err := tokenGrant(app)
	if err != nil {
		return nil, err
	}
	token, err := refreshGrant(grant, app, conn, refreshToken).Refresh(ctx, nil)
	if err != nil {
		return nil, errors.New(redact(err.Error(), refreshToken, app.ClientSecret))
	}
	return token, nil
}

// GrantedScopes returns the scopes that token, an answer to a request for
// requested, grants. An answer without scope grants the requested ones
// (RFC 6749, section 5.1).
func GrantedScopes(token *oauth2.Token, requested []string) []string {
	if scope, ok := token.Extra("scope").(string); ok && scope != "" {
		return strings.Fields(scope)
	}
	return requested
}

// ClientCredentials asks app's token endpoint for a token of conn, a
// connection with the client credentials grant, for conn's scopes. Its
// error holds no secret.
func ClientCredentials(ctx context.Context, app *connection.App, conn *connection.Connection) (*oauth2.Token, error) {
	grant, err := tokenGrant(app)
	if err != nil {
		return nil, err
	}
	grant.Scopes = conn.RequestedScopes()
	token, err := grant.ClientCredentials(ctx)
	if err != nil {
		return nil, errors.New(redact(err.Error(), app.ClientSecret))
	}
	return token, nil
}

// tokenGrant returns the requests of app's client to its provider's token
// endpoint.
func tokenGrant(app *connection.App) (oauthrefresh.Grant, error) {
	grant := oauthrefresh.Grant{ClientID: app.ClientID, ClientSecret: app.ClientSecret, TokenURL: app.TokenEndpoint()}
	if grant.TokenURL == "" {
		return oauthrefresh.Grant{}, fmt.Errorf("OAuth app %q has no token endpoint", app.Name)
	}
	// An app that names its token endpoint says how its client sends the
	// secret, which the exchange also follows (generic.Provider).
	if app.TokenURL() != "" {
		grant.BasicAuth = app.UsesBasicAuth()
	}
	return grant, nil
}

// fetchesTokens reports whether the broker obtains new tokens for a
// connection of grant.
func fetchesTokens(grant connection.Grant) bool {
	switch grant {
	case connection.GrantAuthorizationCode, connection.GrantDeviceCode, connection.GrantClientCredentials:
		return true
	case connection.GrantAPIKey, connection.GrantNone, connection.GrantStatic, connection.GrantWorkloadIdentity:
		// A model, static mcp, or identity connection has no token.
		return false
	}
	return false
}

// save writes the refreshed token of resource, and granted, when not nil,
// as the granted scopes. A concurrent write, such as a connect session, is
// kept: only the token fields are reapplied.
func (b *Broker) save(
	ctx context.Context,
	conn *connection.Connection,
	lock connection.Lock,
	base *connection.TokenState,
	resource string,
	token *oauth2.Token,
	granted []string,
) (connection.AccessToken, error) {
	// An empty access token fails the refresh, but a refresh token that
	// the provider rotated is kept all the same.
	const emptyReason = "token endpoint returned an empty access token"
	empty := strings.TrimSpace(token.AccessToken) == ""
	now := time.Now()
	at := connection.AccessToken{Token: token.AccessToken, ExpiresAt: token.Expiry, IssuedAt: now}
	_, err := b.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		// A reconnect confirmed during the refresh wins over its result.
		if st.Generation != base.Generation {
			return errStartOver
		}
		// The provider has accepted the refresh, so a lost lock refuses
		// the result only when another holder has rotated the refresh
		// token since: the result may then be older than the stored one.
		if err := lock.Held(); err != nil && st.RefreshToken != base.RefreshToken {
			return err
		}
		if token.RefreshToken != base.RefreshToken {
			st.RefreshToken = token.RefreshToken
		}
		if empty {
			addFailure(st, resource, emptyReason)
			return nil
		}
		if st.AccessTokens == nil {
			st.AccessTokens = make(map[string]connection.AccessToken, 1)
		}
		st.AccessTokens[resource] = at
		if granted != nil {
			st.GrantedScopes = granted
		}
		if e, ok := st.RefreshErrors[resource]; ok {
			e.Reason = ""
			st.RefreshErrors[resource] = e
		}
		st.RefreshedAt = now
		return nil
	})
	if err != nil {
		return connection.AccessToken{}, fmt.Errorf("connection %q: save the refreshed token: %w", conn.Name, err)
	}
	if empty {
		return connection.AccessToken{}, refreshFailed(conn, emptyReason)
	}
	return at, nil
}

// recordFailure records a transient refresh failure of resource for the
// callers that waited on the refresh, and returns it. The status stays.
func (b *Broker) recordFailure(
	ctx context.Context,
	conn *connection.Connection,
	lock connection.Lock,
	base *connection.TokenState,
	resource, reason string,
) error {
	failure := refreshFailed(conn, reason)
	_, err := b.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		if err := lock.Held(); err != nil {
			return err
		}
		if st.Generation != base.Generation {
			return errStartOver
		}
		addFailure(st, resource, reason)
		return nil
	})
	switch {
	case errors.Is(err, errStartOver):
		return errStartOver
	case err != nil:
		return errors.Join(failure, err)
	}
	return failure
}

// addFailure records a failed refresh of resource in st.
func addFailure(st *connection.TokenState, resource, reason string) {
	if st.RefreshErrors == nil {
		st.RefreshErrors = make(map[string]connection.RefreshError, 1)
	}
	e := st.RefreshErrors[resource]
	e.Reason = reason
	e.Failures++
	st.RefreshErrors[resource] = e
}

// markNeedsReconnect sets needs_reconnect once for the refresh token that
// base holds and the provider refused, and returns the call's error.
func (b *Broker) markNeedsReconnect(
	ctx context.Context,
	conn *connection.Connection,
	lock connection.Lock,
	base *connection.TokenState,
	reason string,
) (*StatusChange, error) {
	var from connection.TokenStatus
	_, err := b.store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		if err := lock.Held(); err != nil {
			return err
		}
		// A reconnect or a rotation since the refused refresh wins.
		if st.Generation != base.Generation || st.RefreshToken != base.RefreshToken {
			return errStartOver
		}
		if st.Status == connection.TokenStatusNeedsReconnect {
			return errNoChange
		}
		from = st.Status
		st.Status = connection.TokenStatusNeedsReconnect
		st.StatusReason = reason
		return nil
	})
	var change *StatusChange
	switch {
	case err == nil:
		change = newStatusChange(conn, reason)
		change.ConnectionFrom, change.ConnectionTo = from, connection.TokenStatusNeedsReconnect
	case !errors.Is(err, errNoChange):
		return nil, err
	}
	return change, needsReconnect(conn, reason)
}

// markAppInvalid sets the app invalid once, unless an admin changed its
// client since used was read, and returns the call's error.
func (b *Broker) markAppInvalid(
	ctx context.Context,
	conn *connection.Connection,
	used *connection.App,
	reason string,
) (*StatusChange, error) {
	var from connection.AppStatus
	_, err := b.store.UpdateApp(ctx, used.ID, func(a *connection.App) error {
		if !sameCredentials(a, used) {
			return errStartOver
		}
		if a.Status == connection.AppStatusInvalid {
			return errNoChange
		}
		from = a.Status
		a.Status = connection.AppStatusInvalid
		a.StatusReason = reason
		return nil
	})
	var change *StatusChange
	switch {
	case err == nil:
		change = newStatusChange(conn, reason)
		change.AppFrom, change.AppTo = from, connection.AppStatusInvalid
	case !errors.Is(err, errNoChange):
		return nil, err
	}
	return change, appInvalid(conn, used.Name, reason)
}

func newStatusChange(conn *connection.Connection, reason string) *StatusChange {
	return &StatusChange{Connection: conn.Key(), ConnectionID: conn.ID, App: conn.App, Reason: reason}
}

// settle decides the call from the app and the token state. It returns the
// stored token with done set, or the call's error. With neither, the token
// needs a refresh.
func (r request) settle(conn *connection.Connection, app *connection.App, state *connection.TokenState) (connection.AccessToken, bool, error) {
	if app.Status == connection.AppStatusInvalid {
		return connection.AccessToken{}, false, appInvalid(conn, app.Name, app.StatusReason)
	}
	switch state.Status {
	case connection.TokenStatusConnected:
	case connection.TokenStatusPending:
		return connection.AccessToken{}, false, reconnectRequired(conn, "the connection was never connected")
	case connection.TokenStatusNeedsReconnect:
		// The account of a cloud-held connection is reconnected in Dagu
		// Console, which only Dagu Cloud's answer tells, so the call asks
		// it, unless a call that asked since this one began failed.
		if conn.Provider.CloudHeld() {
			return connection.AccessToken{}, false, r.sharedFailure(conn, state)
		}
		return connection.AccessToken{}, false, needsReconnect(conn, state.StatusReason)
	}
	if at, ok := state.AccessTokens[r.resource]; ok && r.usable(at) && servesScopes(conn, at) {
		return at, true, nil
	}
	return connection.AccessToken{}, false, r.sharedFailure(conn, state)
}

// sharedFailure returns the failure to get r.resource's token that another
// call recorded in state since this call read it, or nil.
func (r request) sharedFailure(conn *connection.Connection, state *connection.TokenState) error {
	if e := state.RefreshErrors[r.resource]; e.Failures > r.failures && e.Reason != "" {
		return refreshFailed(conn, e.Reason)
	}
	return nil
}

// usable reports whether at serves the call without a refresh. A rejected
// token serves it only while it is newer than rejectedRefreshFloor.
func (r request) usable(at connection.AccessToken) bool {
	if at.Token == "" {
		return false
	}
	if at.Token == r.rejected && (at.IssuedAt.IsZero() || time.Since(at.IssuedAt) >= rejectedRefreshFloor) {
		return false
	}
	if at.ExpiresAt.IsZero() {
		return true
	}
	minTTL := r.minTTL
	if lifetime := at.Lifetime(); lifetime > 0 {
		minTTL = min(minTTL, lifetime/2)
	}
	return time.Until(at.ExpiresAt) >= minTTL
}

// servesScopes reports whether at was asked for the scopes that conn asks
// for. A connection that Dagu Cloud holds asks for its services' access,
// which can change while its tokens last; another connection's tokens
// carry what its grant gives.
func servesScopes(conn *connection.Connection, at connection.AccessToken) bool {
	return !conn.Provider.CloudHeld() || slices.Equal(at.Scopes, conn.RequestedScopes())
}

func (r request) usableCached(token *oauth2.Token) bool {
	return token != nil && r.usable(fromCached(token))
}

// resourceKey returns the key under which conn keeps the token of
// resource.
func resourceKey(conn *connection.Connection, resource string) (string, error) {
	if conn.Provider == connection.ProviderGitHub {
		return connection.GitHubRepository(resource)
	}
	if resource == "" || conn.Provider.ResourceBound() && resource == conn.Resource {
		return "", nil
	}
	return "", fmt.Errorf("connection %q does not serve resource %q", conn.Name, resource)
}

// toCached keeps at in the gate, with its lifetime in ExpiresIn.
func toCached(at connection.AccessToken) *oauth2.Token {
	return &oauth2.Token{
		AccessToken: at.Token,
		Expiry:      at.ExpiresAt,
		ExpiresIn:   int64(at.Lifetime() / time.Second),
	}
}

func fromCached(token *oauth2.Token) connection.AccessToken {
	at := connection.AccessToken{Token: token.AccessToken, ExpiresAt: token.Expiry}
	if token.ExpiresIn > 0 {
		at.IssuedAt = token.Expiry.Add(-time.Duration(token.ExpiresIn) * time.Second)
	}
	return at
}

func result(token *oauth2.Token) (string, time.Duration, error) {
	var expiresIn time.Duration
	if !token.Expiry.IsZero() {
		expiresIn = time.Until(token.Expiry)
	}
	return token.AccessToken, expiresIn, nil
}

// sameCredentials reports whether apps a and b authenticate their client
// alike: the same ID and secret, sent the same way to the same token URL.
func sameCredentials(a, b *connection.App) bool {
	return a.ClientID == b.ClientID && a.ClientSecret == b.ClientSecret && a.TokenAuth == b.TokenAuth &&
		a.TokenURL() == b.TokenURL()
}

// redact removes the secrets a refresh sent from a provider's error text,
// which is stored and shown to people. A secret is also removed in the form
// encoding the request carried it in.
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

func reconnectRequired(conn *connection.Connection, reason string) error {
	return &reconnectError{text: fmt.Sprintf("%v: connection %q: %s", ErrReconnectRequired, conn.Name, reason)}
}

func needsReconnect(conn *connection.Connection, reason string) error {
	return &reconnectError{text: fmt.Sprintf("%v: connection %q: %s", ErrReconnectRequired, conn.Name, reason), needsAttention: true}
}

func appInvalid(conn *connection.Connection, app, reason string) error {
	return needsReconnect(conn, fmt.Sprintf("OAuth app %q is invalid: %s", app, reason))
}

// reconnectError is an ErrReconnectRequired, and an ErrNeedsAttention when
// needsAttention is set.
type reconnectError struct {
	text           string
	needsAttention bool
}

func (e *reconnectError) Error() string { return e.text }

func (e *reconnectError) Is(target error) bool {
	return target == ErrReconnectRequired || e.needsAttention && target == ErrNeedsAttention
}

func refreshFailed(conn *connection.Connection, reason string) error {
	return &refreshError{text: fmt.Sprintf("refresh connection %q: %s", conn.Name, reason)}
}

// refreshError is an ErrRefreshFailed whose text names the connection and
// the provider's error alone.
type refreshError struct{ text string }

func (e *refreshError) Error() string { return e.text }

func (e *refreshError) Is(target error) bool { return target == ErrRefreshFailed }
