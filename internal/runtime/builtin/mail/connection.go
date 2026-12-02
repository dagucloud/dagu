// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mail

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"

	"golang.org/x/oauth2"

	"github.com/dagucloud/dagu/v2/internal/cmn/mailer"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

// Protocols that a connection's token signs in to.
const (
	protocolIMAP = "IMAP"
	protocolSMTP = "SMTP"
)

// stepConnection returns the connection of the mail account that step
// names in a literal mailbox, or "".
func stepConnection(dag *ir.DAG, step ir.Step) string {
	mailbox, _ := step.ExecutorConfig.Config["mailbox"].(string)
	if dag == nil || mailbox == "" {
		return ""
	}
	if account := dag.MailAccounts[accountAddress(mailbox)]; account != nil {
		return account.Connection
	}
	return ""
}

// connectionToken is the token of a mail account's connection for one
// step. It sends the token only to servers on the connection's bound
// hosts, over TLS with a verified certificate (Spec 107 §Binding).
type connectionToken struct {
	source broker.Source
	conn   *connection.Connection

	mu sync.Mutex
	// mask, when set, receives each token before a server receives it.
	mask func(...string)
	// sent is the token of the latest sign-in.
	sent string
	// seen holds each token the step received, which its errors never
	// show.
	seen []string
}

// redacted takes the place of a token in an error.
const redacted = "***"

// newConnectionToken resolves the connection named name in the run's
// connections.
func newConnectionToken(ctx context.Context, name string) (*connectionToken, error) {
	conns := runtime.GetDAGContext(ctx).Connections
	if conns == nil {
		return nil, fmt.Errorf("connection %q: connections are not available to this run", name)
	}
	conn, err := conns.Connection(ctx, name)
	if err != nil {
		return nil, connectionError(name, err)
	}
	// A Microsoft connection has a token per resource, which its service
	// presets select; a mail account asks for the only one.
	if conn.Provider == connection.ProviderMicrosoft {
		return nil, fmt.Errorf("connection %q: a mail account cannot use a Microsoft connection yet", name)
	}
	return &connectionToken{source: conns, conn: conn}, nil
}

// checkServer refuses a server that may not receive the token: one whose
// certificate is not verified, or that is not on a bound host.
func (t *connectionToken) checkServer(protocol string, host, port string, skipVerify bool, pin string) error {
	bound := t.conn.BindsIMAP
	if protocol == protocolSMTP {
		bound = t.conn.BindsSMTP
	}
	switch {
	case skipVerify || pin != "":
		return fmt.Errorf("connection %q: the token is sent only to a %s server whose certificate is verified", t.conn.Name, protocol)
	case !bound(host, port):
		return fmt.Errorf("connection %q: the token is sent only to the connection's bound hosts, and %s server %s is not one", t.conn.Name, protocol, net.JoinHostPort(host, port))
	}
	return nil
}

// setMask makes each later token reach mask before a server receives it.
func (t *connectionToken) setMask(mask func(...string)) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.mask = mask
}

// token returns the connection's current token. The run's connections
// keep it, so each sign-in of a step reads no token state.
func (t *connectionToken) token(ctx context.Context) (*oauth2.Token, error) {
	// A step's token is for the connection's only resource.
	token, _, err := t.source.Token(ctx, t.conn, "", broker.StepMinTTL)
	if err != nil {
		return nil, connectionError(t.conn.Name, err)
	}
	t.keep(token)
	return &oauth2.Token{AccessToken: token}, nil
}

func (t *connectionToken) keep(token string) {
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

// do runs signIn, and once more when the server rejected the token it
// sent (Spec 107 §Rejected Tokens). The source refreshes only while the
// rejected token is still the stored one. A server may echo the token in
// its refusal, so the error shows none of the step's tokens. A nil t runs
// signIn once.
func (t *connectionToken) do(ctx context.Context, signIn func() error) error {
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
		return connectionError(t.conn.Name, err)
	}
	t.keep(token)
	return t.redact(signIn())
}

// redact returns err with each token the step received replaced, keeping
// what err wraps.
func (t *connectionToken) redact(err error) error {
	if err == nil {
		return nil
	}
	t.mu.Lock()
	tokens := slices.Clone(t.seen)
	t.mu.Unlock()
	message := err.Error()
	for _, token := range tokens {
		message = strings.ReplaceAll(message, token, redacted)
	}
	if message == err.Error() {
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
