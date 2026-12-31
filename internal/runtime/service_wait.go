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
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/netutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

// serviceCheckInterval is the pause after a check of a service that does not
// answer, before the next one. Tests shorten it.
var serviceCheckInterval = 5 * time.Second

// serviceCheckTimeout is the longest time of one check, as the default
// request_timeout of wait.http.
const serviceCheckTimeout = 10 * time.Second

// errNoAnswer ends a check that reached serviceCheckTimeout.
var errNoAnswer = fmt.Errorf("no answer within %v", serviceCheckTimeout)

// errServiceWaitTimeout marks a wait that reached the timeout_sec of its
// wait_for. The step fails and is not retried.
var errServiceWaitTimeout = errors.New("the service did not answer in time")

// serviceWait is what the runner gives the wait of a node for its service.
type serviceWait struct {
	// stopped is closed once the run is stopped. A handler has none, since a
	// stop does not end it.
	stopped <-chan struct{}
	// report saves the state of the node when the wait begins and ends.
	report func()
}

// waitForService waits until the service in the wait_for of the node's step
// answers (Spec 119). It returns at once for a step without wait_for, for a
// command step with nodes, which waits in the child run of each node, and in
// a run that skips waits. It returns ctx.Err() when ctx ends or the run is
// stopped, and an error that wraps errServiceWaitTimeout once the wait reaches
// its timeout_sec.
func waitForService(ctx context.Context, node *Node, hooks serviceWait) error {
	step := node.Step()
	if step.WaitFor == nil || runsOnEachNode(step) || skipsWaits(ctx) || preRunAbortErr(ctx, node) != nil {
		return nil
	}
	target, err := resolveServiceURL(ctx, node)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if hooks.stopped != nil {
		go func() {
			select {
			case <-hooks.stopped:
				cancel()
			case <-ctx.Done():
			}
		}()
	}
	checkCtx := ctx
	if step.WaitFor.Timeout > 0 {
		var cancelTimeout context.CancelFunc
		checkCtx, cancelTimeout = context.WithTimeoutCause(ctx, step.WaitFor.Timeout, errServiceWaitTimeout)
		defer cancelTimeout()
	}

	// answered ends a wait whose service answered. A stop requested during
	// the check wins over the answer.
	answered := func() error {
		select {
		case <-hooks.stopped:
			return context.Canceled
		default:
			return ctx.Err()
		}
	}

	check := newServiceCheck(target)
	defer check.close()
	since := time.Now()
	failure := check.run(checkCtx)
	if failure == "" {
		return answered()
	}
	// ended tells why the wait ended before the service answered, with the
	// reason of the last check that the end of the wait did not cut off.
	ended := func(reason string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		text := fmt.Sprintf("wait_for: %s did not answer within %v", target.Host, step.WaitFor.Timeout)
		if reason != "" {
			text += ": " + reason
		}
		return fmt.Errorf("%s: %w", text, errServiceWaitTimeout)
	}
	if checkCtx.Err() != nil {
		return ended("")
	}

	node.setWaitingFor(&ir.ServiceWait{Host: target.Host, Since: stringutil.FormatTime(since)})
	hooks.saveState()
	defer func() {
		node.setWaitingFor(nil)
		hooks.saveState()
	}()
	logServiceWait(node, fmt.Sprintf("waiting for %s: %s", target.Host, failure))

	timer := time.NewTimer(serviceCheckInterval)
	defer timer.Stop()
	for {
		select {
		case <-checkCtx.Done():
			return ended(failure)
		case <-timer.C:
		}
		latest := check.run(checkCtx)
		switch {
		case latest == "":
			if err := answered(); err != nil {
				return err
			}
			logServiceWait(node, fmt.Sprintf("%s answered after %v", target.Host, time.Since(since).Truncate(time.Second)))
			return nil
		case checkCtx.Err() != nil:
			// A check that the end of the wait cut off says nothing of the service.
			return ended(failure)
		case latest != failure:
			failure = latest
			logServiceWait(node, fmt.Sprintf("waiting for %s: %s", target.Host, failure))
		}
		timer.Reset(serviceCheckInterval)
	}
}

// resolveServiceURL resolves the references in the URL of the node's
// wait_for, and parses the result.
func resolveServiceURL(ctx context.Context, node *Node) (*url.URL, error) {
	raw := node.Step().WaitFor.URL
	resolved, err := resolveRuntimeString(ctx, raw, cmnvalue.WorkflowField("wait_for.url"))
	// An output restored masked leaves starred text in the URL.
	if readErr := maskedReadError(ctx, node); readErr != nil {
		return nil, readErr
	}
	if err != nil {
		return nil, fmt.Errorf("wait_for: failed to evaluate url: %w", err)
	}
	target, err := ir.ParseServiceURL(resolved)
	if err != nil {
		hint := ""
		if cmnvalue.HasAnyReference(raw) {
			// The value is left out, as it may hold resolved secrets.
			hint = " (value holds an unresolved reference)"
		}
		return nil, fmt.Errorf("wait_for: url %w%s", err, hint)
	}
	return target, nil
}

func (h serviceWait) saveState() {
	if h.report != nil {
		h.report()
	}
}

// logServiceWait writes msg to the step's standard error, readable at once:
// the log is flushed on its own only while a command runs. msg names no more
// of the service than its host and port, since its URL can hold a token.
func logServiceWait(node *Node, msg string) {
	_ = node.outputs.writeStderr("wait_for: " + msg + "\n")
	_ = node.outputs.flushWriters()
}

// serviceCheck checks whether a service answers.
type serviceCheck struct {
	target *url.URL
	// transport sends the requests to an http:// or https:// service, and is
	// nil for a tcp:// one.
	transport *http.Transport
	// proxy is the host and port of the proxy of the requests, or "".
	proxy string
}

func newServiceCheck(target *url.URL) serviceCheck {
	check := serviceCheck{target: target}
	if target.Scheme == ir.ServiceSchemeTCP {
		return check
	}
	// The transport dials apart from the request, so its dials need limits of
	// their own. A custom dialer turns HTTP/2 off unless it is forced.
	check.transport = &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: serviceCheckTimeout}).DialContext,
		TLSHandshakeTimeout: serviceCheckTimeout,
		ForceAttemptHTTP2:   true,
	}
	if proxyURL, err := http.ProxyFromEnvironment(&http.Request{URL: target}); err == nil && proxyURL != nil {
		check.proxy = proxyURL.Host
	}
	return check
}

// run checks the service once. It returns why the service does not answer,
// or "" when it does: an HTTP service with any response, whatever its status,
// and a TCP service with an open connection.
func (c serviceCheck) run(ctx context.Context) string {
	ctx, cancel := context.WithTimeoutCause(ctx, serviceCheckTimeout, errNoAnswer)
	defer cancel()
	err := c.send(ctx)
	if err == nil {
		return ""
	}
	// The transport goes on with a dial that the check gave up on. This ends
	// it before the next check.
	c.close()
	reason := netutil.RequestError(err)
	if errors.Is(context.Cause(ctx), errNoAnswer) {
		reason = errNoAnswer.Error()
	}
	if c.proxy != "" {
		return "via proxy " + c.proxy + ": " + reason
	}
	return reason
}

// send opens one connection to a TCP service, or sends one HEAD request to
// an HTTP service. The request goes through the transport alone, so that
// neither a redirect nor the credentials of the URL play a part.
func (c serviceCheck) send(ctx context.Context) error {
	if c.transport == nil {
		var dialer net.Dialer
		conn, err := dialer.DialContext(ctx, "tcp", c.target.Host)
		if err != nil {
			return err
		}
		_ = conn.Close()
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, c.target.String(), nil)
	if err != nil {
		return err
	}
	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

func (c serviceCheck) close() {
	if c.transport != nil {
		c.transport.CloseIdleConnections()
	}
}
