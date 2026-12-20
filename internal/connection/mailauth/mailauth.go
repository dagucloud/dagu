// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package mailauth signs in to IMAP and SMTP servers with a connection's
// token (Spec 107 §Binding, §Rejected Tokens).
package mailauth

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"

	"golang.org/x/oauth2"

	"github.com/dagucloud/dagu/v2/internal/cmn/mailbox"
	"github.com/dagucloud/dagu/v2/internal/cmn/mailer"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
)

// Protocols that a connection's token signs in to.
const (
	protocolIMAP = "IMAP"
	protocolSMTP = "SMTP"
)

// smtpsPort is the SMTP port that takes TLS from the first byte.
const smtpsPort = "465"

// redacted takes the place of a token in an error.
const redacted = "***"

// Token is the token of a connection for the sign-ins of one step or
// notification. It goes only to servers on the connection's bound hosts,
// over TLS with a verified certificate.
type Token struct {
	source broker.Source
	conn   *connection.Connection

	mu sync.Mutex
	// mask, when set, receives each token before a server receives it.
	mask func(...string)
	// sent is the token of the latest sign-in.
	sent string
	// seen holds each token received, which errors never show.
	seen []string
}

// Resolve returns the token of the connection named name among conns. It
// fails when conns is nil, when the connection does not resolve, for a
// Microsoft connection, whose service presets select its token, for an
// mcp connection, whose token is for its MCP server alone, and for a model
// connection, which has no token.
func Resolve(ctx context.Context, conns broker.Connections, name string) (*Token, error) {
	if conns == nil {
		return nil, fmt.Errorf("connection %q: connections are not available to this run", name)
	}
	conn, err := conns.Connection(ctx, name)
	if err != nil {
		return nil, connectionError(name, err)
	}
	if err := refuseProvider(conn.Provider); err != nil {
		return nil, fmt.Errorf("connection %q: %w", name, err)
	}
	return &Token{source: conns, conn: conn}, nil
}

// Accepts reports whether mail takes a connection of provider, as Resolve
// does.
func Accepts(provider connection.Provider) bool {
	return refuseProvider(provider) == nil
}

// refuseProvider returns why mail takes no connection of provider, or nil
// when it takes one.
func refuseProvider(provider connection.Provider) error {
	if provider.HoldsModelKey() {
		return connection.ErrModelConnection
	}
	if provider.ResourceBound() {
		return fmt.Errorf("mail cannot use an %s connection; its token is only for its MCP server, which mcp.call calls", provider)
	}
	return nil
}

// CheckIMAP reports why server may not receive the token: its certificate
// is not verified, or it is not on a bound host.
func (t *Token) CheckIMAP(server mailbox.Server) error {
	return t.check(protocolIMAP, t.conn.BindsIMAP(server.Host, server.Port), server.Host, server.Port, server.SkipTLSVerify || server.TLSCertSHA256 != "")
}

// SignSMTP returns cfg signing in with the token, or why its server may
// not receive the token, as CheckIMAP states. A cfg without a security mode
// takes TLS on port 465 and STARTTLS on any other.
func (t *Token) SignSMTP(cfg mailer.Config) (mailer.Config, error) {
	if err := t.check(protocolSMTP, t.conn.BindsSMTP(cfg.Host, cfg.Port), cfg.Host, cfg.Port, cfg.SkipTLSVerify || cfg.TLSCertSHA256 != ""); err != nil {
		return mailer.Config{}, err
	}
	cfg.Token = t.Fetch
	if cfg.Security == "" {
		cfg.Security = mailer.SecurityStartTLS
		if cfg.Port == smtpsPort {
			cfg.Security = mailer.SecurityTLS
		}
	}
	return cfg, nil
}

func (t *Token) check(protocol string, bound bool, host, port string, unverified bool) error {
	switch {
	case unverified:
		return fmt.Errorf("connection %q: the token is sent only to a %s server whose certificate is verified", t.conn.Name, protocol)
	case !bound:
		return fmt.Errorf("connection %q: the token is sent only to the connection's bound hosts, and %s server %s is not one", t.conn.Name, protocol, net.JoinHostPort(host, port))
	}
	return nil
}

// SetMask makes each later token reach mask before a server receives it.
// A nil t ignores it.
func (t *Token) SetMask(mask func(...string)) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.mask = mask
}

// Fetch returns the connection's current token, and passes each token it
// has not returned before to the mask set with SetMask.
func (t *Token) Fetch(ctx context.Context) (*oauth2.Token, error) {
	// A mail sign-in's token is for the connection's only resource.
	token, _, err := t.source.Token(ctx, t.conn, "", broker.StepMinTTL)
	if err != nil {
		return nil, t.redact(connectionError(t.conn.Name, err))
	}
	t.keep(token)
	return &oauth2.Token{AccessToken: token}, nil
}

func (t *Token) keep(token string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if token != "" && !slices.Contains(t.seen, token) {
		t.seen = append(t.seen, token)
		if t.mask != nil {
			t.mask(token)
		}
	}
	t.sent = token
}

// Do runs signIn, and once more when the server rejected the token it
// sent. The source refreshes only while the rejected token is still the
// stored one. A server may echo the token in its refusal, so the error
// shows no token t received. A nil t runs signIn once.
func (t *Token) Do(ctx context.Context, signIn func() error) error {
	err := signIn()
	if t == nil {
		return err
	}
	if !errors.Is(err, mailer.ErrTokenRejected) {
		return t.redact(err)
	}
	t.mu.Lock()
	rejected := t.sent
	t.mu.Unlock()
	token, _, err := t.source.Rejected(ctx, t.conn, "", rejected, broker.StepMinTTL)
	if err != nil {
		return t.redact(connectionError(t.conn.Name, err))
	}
	t.keep(token)
	return t.redact(signIn())
}

// redact returns err with each token t received replaced, keeping what err
// wraps.
func (t *Token) redact(err error) error {
	if err == nil {
		return nil
	}
	t.mu.Lock()
	tokens := slices.Clone(t.seen)
	t.mu.Unlock()
	if len(tokens) == 0 {
		return err
	}
	slices.SortFunc(tokens, func(a, b string) int {
		return cmp.Compare(len(b), len(a))
	})
	pairs := make([]string, 0, len(tokens)*2)
	for _, token := range tokens {
		if token != "" {
			pairs = append(pairs, token, redacted)
		}
	}
	if len(pairs) == 0 {
		return err
	}
	orig := err.Error()
	message := strings.NewReplacer(pairs...).Replace(orig)
	if message == orig {
		return err
	}
	return &redactedError{message: message, err: err}
}

// redactedError shows message in place of err's text.
type redactedError struct {
	message string
	err     error
}

func (e *redactedError) Error() string { return e.message }

func (e *redactedError) Unwrap() error { return e.err }

// connectionError names the connection in err, unless it does already.
func connectionError(name string, err error) error {
	if strings.Contains(err.Error(), fmt.Sprintf("%q", name)) {
		return err
	}
	return fmt.Errorf("connection %q: %w", name, err)
}

// NewNotificationConnections returns the notification connection from
// store, read again on each call so that a change reaches the next
// notification, with its tokens from a broker over store and locks. It
// resolves no other name. onStatusChange, when set, receives the broker's
// status changes.
//
// Notifications come in bursts, so the broker keeps each token and a burst
// reads the token state once. A kept token outlives a reconnect, or a
// change to needs_reconnect, until it falls below broker.StepMinTTL or a
// server rejects it; Do then takes the stored token.
func NewNotificationConnections(store connection.Store, locks connection.Locks, onStatusChange func(context.Context, broker.StatusChange)) (broker.Connections, error) {
	tokens, err := broker.New(broker.Config{
		Store:          store,
		Locks:          locks,
		CacheTokens:    true,
		OnStatusChange: onStatusChange,
	})
	if err != nil {
		return nil, err
	}
	return notificationConnections{Source: tokens, store: store}, nil
}

type notificationConnections struct {
	broker.Source
	store connection.Store
}

func (n notificationConnections) Connection(ctx context.Context, name string) (*connection.Connection, error) {
	if name != connection.NotificationName {
		return nil, connection.ErrNotFound
	}
	return n.store.Get(ctx, connection.NotificationKey())
}
