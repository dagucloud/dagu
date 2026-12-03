// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package http

import (
	"context"
	"errors"
	"fmt"
	nethttp "net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

// httpsPort is the port of an HTTPS URL that names none.
const httpsPort = "443"

// connectionFields are the with fields that decide whether a step may send
// its connection's token.
var connectionFields = []string{"connection", "debug", "skip_tls_verify", "headers"}

// stepConnection returns the connection that an http.request step names,
// or "".
func stepConnection(step ir.Step) string {
	name, _ := step.ExecutorConfig.Config["connection"].(string)
	return name
}

// validateStep rejects, when the DAG loads, a step whose with fields would
// expose its connection's token or replace it.
func validateStep(step ir.Step) error {
	if step.ExecutorConfig.Type != executorType || stepConnection(step) == "" {
		return nil
	}
	if err := checkConnectionTarget(step); err != nil {
		return err
	}
	// Only the fields the check reads are decoded, so a reference in
	// another field, which resolves at run time, hides no conflict.
	fields := make(map[string]any, len(connectionFields))
	for _, field := range connectionFields {
		if v, ok := step.ExecutorConfig.Config[field]; ok {
			fields[field] = v
		}
	}
	var cfg httpConfig
	if err := decodeHTTPConfig(fields, &cfg); err != nil {
		// A field that is not yet a value is checked once resolved.
		return nil
	}
	return cfg.checkConnection()
}

// checkConnectionTarget rejects a step with a connection whose URL comes
// from command or args, since a run checks only with.url before its first
// step.
func checkConnectionTarget(step ir.Step) error {
	if stepConnection(step) != "" && (len(step.Commands) > 0 || step.Command != "" || len(step.Args) > 0) {
		return errors.New("http.request: with.connection takes its URL from with.url, not from command or args")
	}
	return nil
}

// checkConnection rejects a config that would expose the token of its
// connection or send it elsewhere: debug output shows request headers, a
// skipped certificate check lets any server receive the token, an
// Authorization header takes the token's place, and a Host header sends the
// request to another virtual host than the URL's.
func (c *httpConfig) checkConnection() error {
	if c.Connection == "" {
		return nil
	}
	if c.Debug {
		return errors.New("http.request: with.debug cannot be combined with with.connection")
	}
	if c.SkipTLSVerify {
		return errors.New("http.request: with.skip_tls_verify cannot be combined with with.connection")
	}
	for name := range c.Headers {
		if strings.EqualFold(name, "Authorization") {
			return errors.New("http.request: with.headers must not set Authorization with with.connection")
		}
		if strings.EqualFold(name, "Host") {
			return errors.New("http.request: with.headers must not set Host with with.connection")
		}
	}
	return nil
}

var _ nethttp.RoundTripper = (*connectionAuth)(nil)

// connectionAuth sends the requests of one http.request attempt with its
// connection's token. It sends the token only over HTTPS to a bound host,
// and follows a redirect only to HTTPS on the request's host and port
// (Spec 107 §Binding).
type connectionAuth struct {
	source broker.Source
	conn   *connection.Connection
	base   nethttp.RoundTripper
	// mask, when set, receives each token before a request carries it.
	mask func(...string)

	mu    sync.Mutex
	token string
	// sent is the token of the latest request.
	sent string
	// followed reports that a redirect was followed.
	followed bool
}

// newConnectionAuth resolves the connection named name and takes its
// token, refusing a target that is not HTTPS on one of its bound hosts
// before any request is sent.
func newConnectionAuth(ctx context.Context, name, target string, base nethttp.RoundTripper, mask func(...string)) (*connectionAuth, error) {
	conns := runtime.GetDAGContext(ctx).Connections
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
	u, err := url.Parse(target)
	if err != nil || !conn.BindsURL(u) {
		return nil, fmt.Errorf("connection %q: the token is sent only over HTTPS to the connection's bound hosts, and %s is not one", name, origin(target))
	}
	a := &connectionAuth{source: conns, conn: conn, base: base, mask: mask}
	// A step's token is for the connection's only resource.
	token, _, err := conns.Token(ctx, conn, "", broker.StepMinTTL)
	if err != nil {
		return nil, connectionError(name, err)
	}
	a.keep(token)
	return a, nil
}

func (a *connectionAuth) keep(token string) {
	if a.mask != nil {
		a.mask(token)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.token = token
}

func (a *connectionAuth) RoundTrip(req *nethttp.Request) (*nethttp.Response, error) {
	// A Host that differs from the URL's would route the token to another
	// virtual host behind the bound address.
	if !a.conn.BindsURL(req.URL) || (req.Host != "" && !strings.EqualFold(req.Host, req.URL.Host)) {
		return nil, fmt.Errorf("refused to send connection %q's token to %s://%s, which is not HTTPS on a bound host", a.conn.Name, req.URL.Scheme, req.URL.Host)
	}
	a.mu.Lock()
	token := a.token
	a.sent = token
	a.mu.Unlock()
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+token)
	return a.base.RoundTrip(req)
}

// checkRedirect follows a redirect only to HTTPS on the host and port of
// the first request, since every hop carries the token.
func (a *connectionAuth) checkRedirect(req *nethttp.Request, via []*nethttp.Request) error {
	if len(via) == 0 {
		return nil
	}
	if strings.EqualFold(req.URL.Scheme, "https") && hostPort(req.URL) == hostPort(via[0].URL) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.followed = true
		return nil
	}
	return fmt.Errorf("refused a redirect to %s://%s: a request with connection %q's token follows a redirect only to HTTPS on the same host and port", req.URL.Scheme, req.URL.Host, a.conn.Name)
}

// redirected reports whether a request followed a redirect.
func (a *connectionAuth) redirected() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.followed
}

// renew reports the token that a 401 refused and keeps the token the
// source returns. The source refreshes only while the refused token is
// still the stored one.
func (a *connectionAuth) renew(ctx context.Context) error {
	a.mu.Lock()
	refused := a.sent
	a.mu.Unlock()
	token, _, err := a.source.Rejected(ctx, a.conn, "", refused, broker.StepMinTTL)
	if err != nil {
		return connectionError(a.conn.Name, err)
	}
	a.keep(token)
	return nil
}

// acceptsProvider reports whether http.request takes a connection of
// provider.
func acceptsProvider(provider connection.Provider) bool {
	return refuseProvider(provider) == nil
}

// refuseProvider returns why http.request takes no connection of
// provider, or nil when it takes one.
func refuseProvider(provider connection.Provider) error {
	// A Microsoft connection has a token per resource, which its service
	// presets select; a step asks for the only one.
	if provider == connection.ProviderMicrosoft {
		return errors.New("http.request cannot use a Microsoft connection yet")
	}
	// An mcp connection's token is minted for its MCP server alone.
	if provider == connection.ProviderMCP {
		return fmt.Errorf("with.connection cannot use an %s connection; its token is only for its MCP server, which mcp.call calls", connection.ProviderMCP)
	}
	return nil
}

// connectionError names the connection in err, unless it does already.
func connectionError(name string, err error) error {
	if strings.Contains(err.Error(), fmt.Sprintf("%q", name)) {
		return err
	}
	return fmt.Errorf("connection %q: %w", name, err)
}

// hostPort returns u's lowercased hostname, without a trailing dot, and
// its port, 443 when it names none.
func hostPort(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = httpsPort
	}
	return strings.ToLower(strings.TrimSuffix(u.Hostname(), ".")) + ":" + port
}

// origin returns the scheme and host of the URL raw, leaving out a path
// or query that may carry values not meant for a message.
func origin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "the request URL"
	}
	return u.Scheme + "://" + u.Host
}
