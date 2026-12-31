// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"

	"github.com/dagucloud/dagu/v3/internal/cmn/netutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

// errNoAnswer ends a check that reached waitCheckTimeout.
var errNoAnswer = fmt.Errorf("no answer within %v", waitCheckTimeout)

// unavailableStatus is a status with which a proxy or a load balancer says
// that it cannot reach the service behind it, or a service that it cannot
// serve yet. It is no answer of the service.
type unavailableStatus int

func (s unavailableStatus) Error() string {
	return fmt.Sprintf("got status %d", int(s))
}

// serviceCondition is met once a service answers.
type serviceCondition struct {
	address *url.URL
	// transport sends the requests to an http:// or https:// service, and is
	// nil for a tcp:// one.
	transport *http.Transport
	// proxy is the host and port of the proxy of the requests, or "".
	proxy string
}

func newServiceCondition(address *url.URL) serviceCondition {
	condition := serviceCondition{address: address}
	if address.Scheme == ir.ServiceSchemeTCP {
		return condition
	}
	// The transport dials apart from the request, so its dials need limits of
	// their own. A custom dialer turns HTTP/2 off unless it is forced. Only a
	// new connection shows that the service can be reached now, and one that
	// is not kept closes with its request, over HTTP/2 too.
	condition.transport = &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: waitCheckTimeout}).DialContext,
		TLSHandshakeTimeout: waitCheckTimeout,
		ForceAttemptHTTP2:   true,
		DisableKeepAlives:   true,
	}
	if proxyURL, err := http.ProxyFromEnvironment(&http.Request{URL: address}); err == nil && proxyURL != nil {
		condition.proxy = proxyURL.Host
	}
	return condition
}

func (c serviceCondition) target() ir.StepWait {
	return ir.StepWait{Kind: ir.WaitService, Target: c.address.Host}
}

// check is met by a response of an HTTP service with any status but 502, 503
// and 504, and by an open connection to a TCP service.
func (c serviceCondition) check(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, waitCheckTimeout, errNoAnswer)
	defer cancel()
	err := c.send(ctx)
	if err == nil {
		return "", nil
	}
	if c.transport != nil {
		// The transport goes on with a dial that the check gave up on. This
		// ends it with the check.
		c.transport.CloseIdleConnections()
	}
	var reason string
	switch status, ok := errors.AsType[unavailableStatus](err); {
	case ok:
		reason = status.Error()
	case errors.Is(context.Cause(ctx), errNoAnswer):
		reason = errNoAnswer.Error()
	default:
		reason = netutil.RequestError(err)
	}
	if c.proxy != "" {
		return "via proxy " + c.proxy + ": " + reason, nil
	}
	return reason, nil
}

// send opens one connection to a TCP service, or sends one HEAD request to
// an HTTP service. The request goes through the transport alone, so that
// neither a redirect nor the credentials of the URL play a part.
func (c serviceCondition) send(ctx context.Context) error {
	if c.transport == nil {
		var dialer net.Dialer
		conn, err := dialer.DialContext(ctx, "tcp", c.address.Host)
		if err != nil {
			return err
		}
		_ = conn.Close()
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, c.address.String(), nil)
	if err != nil {
		return err
	}
	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return unavailableStatus(resp.StatusCode)
	}
	return nil
}

// close has nothing to release, as no connection outlives a check.
func (serviceCondition) close() {}
