// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	cmnconfig "github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient"
	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agentstep"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

var closeTimeout = 5 * time.Second

// idleConnTimeout closes a connection of a call's transport that stays
// idle, such as one whose DELETE was abandoned. No later call reuses it.
const idleConnTimeout = 5 * time.Second

// newBaseTransport returns the transport that one call's requests go
// through.
var newBaseTransport = func() *http.Transport {
	return http.DefaultTransport.(*http.Transport).Clone()
}

var (
	_ executor.Executor          = (*caller)(nil)
	_ executor.SecretMaskerAware = (*caller)(nil)
)

type caller struct {
	mu     sync.Mutex
	stdout io.Writer
	stderr io.Writer
	cfg    config
	// files stores binary content when save_binary is set; nil otherwise.
	files  *agentstep.ArtifactStore
	cancel context.CancelFunc
	killed bool
	// maskSecrets masks a token in the step's logs from the moment the
	// call takes it; nil outside a step.
	maskSecrets func(...string)
	// conns hands out the call's connection in place of the run's; nil in
	// a step.
	conns broker.Connections
	// answer answers the server's confirmation requests; nil declines
	// them, as a step does.
	answer mcpclient.Answer
	// maxResponseBytes bounds the response bytes of the call's session; 0,
	// as in a step, sets no bound.
	maxResponseBytes int64
	// arguments, when set, is sent as the tool's arguments as written, in
	// place of cfg.Arguments.
	arguments json.RawMessage
	// closed, when set, lets the call return before its session closes: the
	// close finishes in the background, so that the output does not wait
	// up to closeTimeout for it, and closed is closed once it ends. A step
	// waits for the close.
	closed chan struct{}
	// static, when set, opens the access of a call through a static mcp
	// connection, which takes no token; nil in a step.
	static func(context.Context) (StaticAccess, error)
	// mask, once a static access is open, masks its stored values in the
	// output.
	mask func(string) string
}

func newCaller(ctx context.Context, step ir.Step) (executor.Executor, error) {
	cfg, err := decodeConfig(step, false)
	if err != nil {
		return nil, err
	}
	c := &caller{stdout: os.Stdout, stderr: os.Stderr, cfg: cfg}
	if cfg.SaveBinary {
		env := runtime.GetEnv(ctx)
		dir := ""
		if env.Scope != nil {
			dir, _ = env.Scope.Get(runenv.EnvKeyDAGRunArtifactsDir)
		}
		if dir == "" {
			return nil, errors.New("mcp.call: with.save_binary requires artifacts, which are disabled for this DAG")
		}
		stepKey := cmp.Or(step.ID, step.Name)
		c.files = agentstep.NewArtifactStore(dir, binarySubdir, stepKey)
	}
	return c, nil
}

func (c *caller) SetStdout(out io.Writer) { c.stdout = out }
func (c *caller) SetStderr(out io.Writer) { c.stderr = out }

func (c *caller) SetSecretMasker(mask func(...string)) { c.maskSecrets = mask }

func (c *caller) Kill(_ os.Signal) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.killed = true
	if c.cancel != nil {
		c.cancel()
	}
	return nil
}

// Run performs exactly one connect, initialize, tools/call and close
// sequence. It never retries; retry policy belongs to the step. Through a
// connection, a request whose token the server refused is sent once more
// with the token the source returns.
func (c *caller) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c.mu.Lock()
	c.cancel = cancel
	killed := c.killed
	c.mu.Unlock()
	if killed {
		cancel()
	}

	res, redact, cerr := c.call(ctx)
	if cerr == nil {
		out, err := newOutput(res, c.cfg.IncludeRaw, c.files)
		if err != nil {
			return err
		}
		if err := writeRedacted(c.stdout, out, redact); err != nil {
			return fmt.Errorf("mcp.call: writing output: %w", err)
		}
		if res.IsError {
			return &callError{kind: kindTool, message: redact.apply(toolMessage(res))}
		}
		return nil
	}
	_ = writeJSON(c.stdout, errorOutput{Error: cerr.body()})
	return cerr
}

// call returns the tool's result or the call's error, and the redactor of
// the call's secrets, which include each token the call took.
func (c *caller) call(ctx context.Context) (*sdk.CallToolResult, redactor, *callError) {
	redact := newRedactor(c.cfg.Headers, c.cfg.URL)
	var end teardown
	defer func() {
		if c.closed == nil {
			end.run()
			return
		}
		go func() {
			end.run()
			close(c.closed)
		}()
	}()
	base := newBaseTransport()
	base.IdleConnTimeout = idleConnTimeout
	end.add(base.CloseIdleConnections)
	// Every request of the session ends once the session closes, so that a
	// request that go-sdk sends on a context that never ends, such as the
	// POST of a reply to the server, cannot outlive the call.
	session, endSession := context.WithCancel(context.WithoutCancel(ctx))
	end.add(endSession)
	obs := &observingTransport{base: base, headers: c.cfg.Headers, limit: c.maxResponseBytes, session: session, closeWait: closeTimeout}

	transport := &sdk.StreamableClientTransport{
		Endpoint: c.cfg.URL,
		HTTPClient: &http.Client{
			Transport: obs,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		DisableStandaloneSSE: true,
	}
	client := sdk.NewClient(&sdk.Implementation{Name: "dagu", Version: cmnconfig.Version}, nil)
	var cc *connectionCall
	var sc *staticCall
	sessionCtx := ctx
	switch {
	case c.static != nil:
		var cerr *callError
		if sc, cerr = c.connectStatic(ctx); cerr != nil {
			return nil, redact, cerr
		}
		obs.base = sc.access.Transport()
		transport.Endpoint = sc.access.Endpoint()
		var answer mcpclient.Answer
		if c.answer != nil {
			answer, sessionCtx = askPerson(ctx, sc.scrubbed(c.answer), &end)
		}
		client = mcpclient.NewClient(answer)
	case c.cfg.Connection != "":
		var cerr *callError
		cc, cerr = c.connect(ctx, base)
		redact = redact.with(cc.seen()...)
		if cerr != nil {
			cerr.message = redact.apply(cerr.message)
			return nil, redact, cerr
		}
		obs.base = cc.bearer
		transport.Endpoint = cc.endpoint
		transport.OAuthHandler = cc.bearer
		answer := mcpclient.Answer(cc.decline)
		if c.answer != nil {
			answer, sessionCtx = askPerson(ctx, cc.redacted(c.answer, redact), &end)
		}
		client = mcpclient.NewClient(answer)
	}

	res, err := c.callTool(ctx, sessionCtx, client, transport, &end)
	if sc != nil {
		if cerr := sc.formError(); cerr != nil {
			return nil, redact, cerr
		}
		if err != nil {
			if cerr := sc.rejected(ctx, obs); cerr != nil {
				return nil, redact, cerr
			}
		}
	}
	if cc != nil {
		redact = redact.with(cc.seen()...)
		if cerr := cc.confirmationError(redact); cerr != nil {
			return nil, redact, cerr
		}
	}
	if err != nil {
		return nil, redact, classify(ctx, err, obs, cc, redact)
	}
	return res, redact, nil
}

// askPerson returns answer, made to dismiss a form still pending when ctx
// ends, and the context of the call's session, which outlives ctx until
// that dismissal reaches the server. The session's stop is added to end.
func askPerson(ctx context.Context, answer mcpclient.Answer, end *teardown) (mcpclient.Answer, context.Context) {
	forms := &pendingForms{}
	session, stop := forms.sessionContext(ctx)
	end.add(stop)
	return forms.answer(ctx, answer), session
}

// pendingForms counts the confirmation requests that wait for a person's
// answer, so that a call that ends with one pending tells the server that
// the form was dismissed before its session closes. go-sdk refuses to send
// a reply once the session is closing, which would leave the server's tool
// waiting for an answer that never comes:
//
//	call ends -- no form pending --> session ends now
//	     \------- form pending ----> answer cancel, session ends when the
//	                                 server returns or closeTimeout passes
type pendingForms struct {
	mu      sync.Mutex
	pending int
	// dismissed records that a form was answered cancel because the call
	// ended. It is set in the same step that stops counting the form, so a
	// look at the forms after the call ended sees one or the other.
	dismissed bool
}

// answer returns answer, given a context that also ends with ctx, since
// go-sdk never cancels a client handler's context. Once ctx ends, the
// server gets cancel, whatever answer returns. A form that comes after ctx
// ended gets cancel without reaching answer.
func (f *pendingForms) answer(ctx context.Context, answer mcpclient.Answer) mcpclient.Answer {
	return func(hctx context.Context, req *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
		f.mu.Lock()
		if ctx.Err() != nil {
			f.dismissed = true
			f.mu.Unlock()
			return &sdk.ElicitResult{Action: "cancel"}, nil
		}
		f.pending++
		f.mu.Unlock()
		actx, cancel := context.WithCancel(hctx)
		defer cancel()
		defer context.AfterFunc(ctx, cancel)()
		res, err := answer(actx, req)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.pending--
		if ctx.Err() != nil {
			f.dismissed = true
			return &sdk.ElicitResult{Action: "cancel"}, nil
		}
		return res, err
	}
}

// waiting reports whether a form waits for its answer, or was dismissed
// because the call ended, so that its cancel has yet to reach the server.
func (f *pendingForms) waiting() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pending > 0 || f.dismissed
}

// sessionContext returns the context of the call's session, which ends
// with ctx, or up to closeTimeout later when a form is pending as ctx
// ends, so that its cancel reaches the server.
func (f *pendingForms) sessionContext(ctx context.Context) (context.Context, context.CancelFunc) {
	session, cancel := context.WithCancel(context.WithoutCancel(ctx))
	wait := closeTimeout
	var mu sync.Mutex
	var grace *time.Timer
	stop := context.AfterFunc(ctx, func() {
		if !f.waiting() {
			cancel()
			return
		}
		mu.Lock()
		// A session already released arms no timer.
		if session.Err() == nil {
			grace = time.AfterFunc(wait, cancel)
		}
		mu.Unlock()
	})
	return session, func() {
		stop()
		cancel()
		mu.Lock()
		if grace != nil {
			grace.Stop()
		}
		mu.Unlock()
	}
}

// callTool makes the tools/call in a session on sessionCtx. With an answer
// set, a result that comes after ctx ended fails with ctx's error: the
// session outlived the call only to dismiss a pending form. The check runs
// before the session closes, so a slow close cannot fail a call that the
// server answered in time. The session's close is added to end.
func (c *caller) callTool(ctx, sessionCtx context.Context, client *sdk.Client, transport sdk.Transport, end *teardown) (*sdk.CallToolResult, error) {
	session, err := client.Connect(sessionCtx, transport, nil)
	if err != nil {
		return nil, err
	}
	wait := closeTimeout
	end.add(func() { closeSession(session, wait) })

	params := &sdk.CallToolParams{Name: c.cfg.Tool}
	switch {
	case c.arguments != nil:
		params.Arguments = c.arguments
	case c.cfg.Arguments != nil:
		params.Arguments = c.cfg.Arguments
	}
	res, err := session.CallTool(sessionCtx, params)
	if c.answer != nil && err == nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return res, err
}

// teardown holds the cleanups of one call, which run last first.
type teardown []func()

func (t *teardown) add(f func()) { *t = append(*t, f) }

func (t teardown) run() {
	for _, cleanup := range slices.Backward(t) {
		cleanup()
	}
}

// closeSession closes s, waiting for it at most wait.
func closeSession(s *sdk.ClientSession, wait time.Duration) {
	done := make(chan struct{})
	go func() {
		_ = s.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(wait):
	}
}

// classify returns the error of a failed call. cc is nil for a call without
// a connection.
func classify(ctx context.Context, err error, obs *observingTransport, cc *connectionCall, redact redactor) *callError {
	msg := redact.apply(err.Error())
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return &callError{kind: kindTimeout, message: "call timed out"}
	case errors.Is(ctx.Err(), context.Canceled):
		return &callError{kind: kindCanceled, message: "call canceled"}
	}
	if obs.overLimit() {
		return &callError{kind: kindTooLarge, message: fmt.Sprintf("the server's responses are larger than %d KiB", obs.limit>>10)}
	}
	if cc != nil {
		// A refresh after a refusal can find the connection needs
		// reconnecting.
		if errors.Is(err, broker.ErrReconnectRequired) {
			cerr := authError(cc.name, err)
			cerr.message = redact.apply(cerr.message)
			return cerr
		}
		if cerr := cc.refusal(err, redact); cerr != nil {
			return cerr
		}
	} else if status := obs.authStatus(); status != 0 {
		return &callError{kind: kindAuth, message: "server rejected credentials (HTTP " + strconv.Itoa(status) + ")"}
	}
	if obs.redirectStatus() != 0 {
		return &callError{kind: kindProtocol, message: "server responded with HTTP " + strconv.Itoa(obs.redirectStatus()) + "; redirects are not followed, configure the final URL"}
	}
	if limit := obs.rateLimit(); limit != nil {
		return limit.callError(redact)
	}
	if status := obs.unavailableStatus(); status != 0 {
		return &callError{kind: kindTransport, message: "server responded with HTTP " + strconv.Itoa(status) + " " + http.StatusText(status)}
	}
	// The SDK wraps network failures in a JSON-RPC error, so check them first.
	if obs.networkError() != nil || errors.Is(err, sdk.ErrConnectionClosed) {
		return &callError{kind: kindTransport, message: msg}
	}
	return &callError{kind: kindProtocol, message: msg}
}

func toolMessage(res *sdk.CallToolResult) string {
	for _, content := range res.Content {
		if text, ok := content.(*sdk.TextContent); ok && text.Text != "" {
			return text.Text
		}
	}
	return "tool reported an error"
}

func init() {
	executor.RegisterExecutor(executorType, newCaller, validateStep, registry.ExecutorCapabilities{
		Connection: func(_ *ir.DAG, step ir.Step) string { return stepConnection(step) },
	})
}
