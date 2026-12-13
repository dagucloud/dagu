// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/connection"
)

// relaySecretBytes is the size of the secret of one attempt.
const relaySecretBytes = 32

// RelayTransport carries one request of a relay to the model gateway.
type RelayTransport interface {
	http.RoundTripper
	// Failure returns the reason that the gateway gave the request, or nil.
	Failure() error
}

// Relay is the loopback relay of one attempt of a step whose CLI uses a model
// connection (Spec 094 "The Relay"). It listens on 127.0.0.1, takes only
// requests that carry its secret, and passes each one to the gateway. It holds
// no key.
type Relay struct {
	protocol     connection.Protocol
	newTransport func() RelayTransport
	stepLog      io.Writer
	secret       string
	secretSum    [sha256.Size]byte
	port         string

	cancel context.CancelFunc
	server *http.Server
	served chan struct{}

	// mu guards closed and the count of open requests, so Close waits for
	// every request that it lets in.
	mu       sync.Mutex
	closed   bool
	open     sync.WaitGroup
	closeErr error
	once     sync.Once

	failureMu sync.Mutex
	failure   error

	// turns is the limit of model turns of the attempt, or nil for none, and
	// taken counts the turns that the relay passed.
	turns   *TurnLimit
	turnsMu sync.Mutex
	taken   int
}

// TurnLimit is the limit of model turns of an attempt whose CLI has none of
// its own (Spec 091, max_tool_iterations).
type TurnLimit struct {
	// Max is the number of model turns that the relay passes.
	Max int
	// IsTurn reports whether a POST request with body asks the model for a
	// turn.
	IsTurn func(body []byte) bool
}

// StartRelay starts the relay of an attempt on a random free port of
// 127.0.0.1, for protocol, with a secret of 32 random bytes. newTransport
// gives the transport of each request. Each refused request writes one line
// to stepLog, which must take concurrent writes. With turns, the relay
// refuses each model turn after the first turns.Max with
// max_tool_iterations. The relay ends when ctx ends or Close is called.
func StartRelay(ctx context.Context, protocol connection.Protocol, newTransport func() RelayTransport, stepLog io.Writer, turns *TurnLimit) (*Relay, error) {
	raw := make([]byte, relaySecretBytes)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("the model relay cannot make its secret: %w", err)
	}
	secret := base64.RawURLEncoding.EncodeToString(raw)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("the model relay cannot listen on 127.0.0.1: %w", err)
	}
	_, port, _ := net.SplitHostPort(listener.Addr().String())

	serveCtx, cancel := context.WithCancel(ctx)
	r := &Relay{
		protocol:     protocol,
		newTransport: newTransport,
		stepLog:      stepLog,
		secret:       secret,
		secretSum:    sha256.Sum256([]byte(secret)),
		port:         port,
		turns:        turns,
		cancel:       cancel,
		served:       make(chan struct{}),
	}
	r.server = &http.Server{
		Handler:           r,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return serveCtx },
	}
	go func() {
		defer close(r.served)
		if err := r.server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Warn(serveCtx, "The model relay stopped serving", slog.String("error", err.Error()))
		}
	}()
	context.AfterFunc(ctx, func() { _ = r.Close() })
	// The line names the address, never the secret.
	logger.Info(ctx, "Model relay started", slog.String("address", listener.Addr().String()))
	return r, nil
}

// URL returns the base URL of the relay, http://127.0.0.1:<port>. It holds
// no secret.
func (r *Relay) URL() string { return "http://127.0.0.1:" + r.port }

// Secret returns the secret of the attempt, which the CLI sends as its key.
// It must not enter a log, an error, or the arguments of a process.
func (r *Relay) Secret() string { return r.secret }

// Failure returns the reason that the gateway gave the latest request that
// carried the secret, or nil when it gave none. An answer can reach the
// client before its reason is settled; once Close returns, every request's
// reason is.
func (r *Relay) Failure() error {
	r.failureMu.Lock()
	defer r.failureMu.Unlock()
	return r.failure
}

// Close stops the relay: the secret no longer opens it, the open requests
// end, and the listener and its connections close. It returns once no
// request is open. It can run more than once.
func (r *Relay) Close() error {
	r.once.Do(func() {
		r.mu.Lock()
		r.closed = true
		r.mu.Unlock()
		r.cancel()
		if err := r.server.Close(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			r.closeErr = err
		}
		<-r.served
		r.open.Wait()
	})
	return r.closeErr
}

// ServeHTTP checks the form, the Host header and the secret of a request,
// then passes it to the gateway and streams the answer back.
func (r *Relay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if !r.enter() {
		r.refuse(w, Fail(ReasonRelayUnauthorized, "the attempt of the relay ended"))
		return
	}
	defer r.open.Done()
	// A request with no secret can come from any local process, so its
	// refusal never becomes the reason of the attempt.
	if failure := r.check(req); failure != nil {
		writeRefusalLine(r.stepLog, req.Method, req.URL.Path, failure)
		r.refuse(w, failure)
		return
	}
	body := io.Reader(req.Body)
	if r.turns != nil && req.Method == http.MethodPost {
		read, failure, err := r.countTurn(http.NewResponseController(w), req)
		if err != nil {
			// The client went away while it sent the body.
			panic(http.ErrAbortHandler)
		}
		if failure != nil {
			writeRefusalLine(r.stepLog, req.Method, req.URL.Path, failure)
			r.setFailure(failure)
			r.refuse(w, failure)
			return
		}
		body = io.MultiReader(bytes.NewReader(read), req.Body)
	}

	rc := http.NewResponseController(w)
	// The answer can start while the body still arrives, so a refusal reaches
	// a client that stopped sending its body.
	_ = rc.EnableFullDuplex()
	header := req.Header.Clone()
	header.Del("X-Api-Key")
	header.Del("Authorization")
	out := req.Clone(req.Context())
	out.Header = header
	// The server closes the request body after the answer, so no unread
	// byte of it is read before a refusal goes out.
	out.Body = io.NopCloser(body)
	transport := r.newTransport()
	resp, err := transport.RoundTrip(out)
	if err != nil {
		// The client went away or the attempt ended before any answer.
		panic(http.ErrAbortHandler)
	}
	refused := transport.Failure()
	if refused != nil {
		// A refusal before the call: the attempt has its reason before the
		// client sees the answer, and the connection closes after it.
		r.setFailure(refused)
		w.Header().Set("Connection", "close")
	}
	maps.Copy(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	err = copyAnswer(rc, w, resp.Body)
	if refused != nil {
		endRead(w)
	}
	// Closing the body ends the call. A read after it returns once the
	// gateway is done with the request, so the request stays open, and Close
	// waits, until then, and the reason that the gateway recorded is final.
	_ = resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	r.setFailure(transport.Failure())
	if err != nil && !errors.Is(err, errClientWrite) {
		// The answer is cut: the client sees a broken connection, not an end.
		panic(http.ErrAbortHandler)
	}
}

// enter counts a request as open, unless the relay is closed.
func (r *Relay) enter() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	r.open.Add(1)
	return true
}

// countTurn reads the body of req up to the request limit of the gateway,
// within its idle and total timeouts, and counts it when it asks the model
// for a turn. It returns the bytes that it read, or the refusal of a turn
// over the limit, of a body that stalls, or, as the gateway refuses it from
// its headers, of a body that declares more than the request limit. A body
// that brings more than the limit does not count: the gateway refuses it.
func (r *Relay) countTurn(rc *http.ResponseController, req *http.Request) ([]byte, *Failure, error) {
	limits := defaultLimits()
	if req.ContentLength > limits.MaxRequestBytes {
		return nil, Fail(ReasonRequestTooLarge, "the request body has more than %d bytes", limits.MaxRequestBytes), nil
	}
	read, err := readWithin(rc, req.Body, limits)
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return nil, Fail(ReasonUpstreamTimeout, "the request body did not come within %s of idle time or %s in all",
			limits.IdleTimeout, limits.TotalTimeout), nil
	}
	if err != nil {
		return nil, nil, err
	}
	if int64(len(read)) > limits.MaxRequestBytes || !r.turns.IsTurn(read) {
		return read, nil, nil
	}
	r.turnsMu.Lock()
	defer r.turnsMu.Unlock()
	if r.taken >= r.turns.Max {
		return nil, Fail(ReasonTurnLimit, "the attempt reached its limit of %d model turns", r.turns.Max), nil
	}
	r.taken++
	return read, nil, nil
}

// readWithin reads body up to one byte over the request limit of limits.
// Each read must bring a byte within the idle timeout, and the whole read
// must end within the total timeout. The rest of the body reads with no
// deadline, as the gateway applies its own.
func readWithin(rc *http.ResponseController, body io.Reader, limits Limits) ([]byte, error) {
	defer func() { _ = rc.SetReadDeadline(time.Time{}) }()
	end := time.Now().Add(limits.TotalTimeout)
	var read bytes.Buffer
	chunk := make([]byte, chunkBytes)
	for int64(read.Len()) <= limits.MaxRequestBytes {
		deadline := time.Now().Add(limits.IdleTimeout)
		if deadline.After(end) {
			deadline = end
		}
		_ = rc.SetReadDeadline(deadline)
		n, err := body.Read(chunk[:min(int64(len(chunk)), limits.MaxRequestBytes+1-int64(read.Len()))])
		read.Write(chunk[:n])
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	return read.Bytes(), nil
}

// setFailure records err as the reason of the latest request. The refusal
// of a turn over the limit stays the reason of the attempt: a request that
// was still open when it came, such as the stream of the turn before, does
// not replace it.
func (r *Relay) setFailure(err error) {
	r.failureMu.Lock()
	defer r.failureMu.Unlock()
	if failure, ok := errors.AsType[*Failure](r.failure); ok && failure.Reason == ReasonTurnLimit {
		return
	}
	r.failure = err
}

// check refuses a request in absolute form, a CONNECT, a Host header other
// than 127.0.0.1:<port> or localhost:<port>, and a request without the
// secret in exactly one of x-api-key and authorization: Bearer.
func (r *Relay) check(req *http.Request) *Failure {
	if req.Method == http.MethodConnect {
		return Fail(ReasonHostNotAllowed, "the method CONNECT is not allowed")
	}
	if req.URL.IsAbs() || req.URL.Host != "" || !strings.HasPrefix(req.RequestURI, "/") {
		return Fail(ReasonHostNotAllowed, "the relay serves the origin form only")
	}
	switch strings.ToLower(req.Host) {
	case "127.0.0.1:" + r.port, "localhost:" + r.port:
	default:
		return Fail(ReasonHostNotAllowed, "the Host header is not the address of the relay")
	}
	if !r.authorized(req) {
		return Fail(ReasonRelayUnauthorized, "the request has no valid relay secret")
	}
	return nil
}

// authorized reports whether the request carries the secret as its only
// credential: one x-api-key, or one authorization with the scheme Bearer,
// and no other line of either header. The comparison takes the same time
// for each wrong value.
func (r *Relay) authorized(req *http.Request) bool {
	keys, auths := req.Header.Values("X-Api-Key"), req.Header.Values("Authorization")
	var candidate string
	switch {
	case len(keys) == 1 && len(auths) == 0:
		candidate = keys[0]
	case len(keys) == 0 && len(auths) == 1:
		scheme, token, ok := strings.Cut(auths[0], " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") {
			return false
		}
		candidate = strings.TrimSpace(token)
	default:
		return false
	}
	sum := sha256.Sum256([]byte(candidate))
	return subtle.ConstantTimeCompare(sum[:], r.secretSum[:]) == 1
}

// refuse answers a refusal of the relay in the error format of its protocol.
func (r *Relay) refuse(w http.ResponseWriter, failure *Failure) {
	status, header, body := refusal(r.protocol, failure)
	maps.Copy(w.Header(), header)
	w.Header().Set("Connection", "close")
	w.WriteHeader(status)
	_, _ = w.Write(body) //nolint:gosec // G705: the body is JSON that errorBody builds, and its content type is application/json
	endRead(w)
}

// endRead flushes the refusal, then ends the read of its request. The
// server closes the request body once the handler returns, and would read
// the rest of a body that the client announced, with no time limit, so a
// client that sent none would hold the connection. With the read deadline
// passed, that close reads nothing more from the client, and the
// connection closes after the answer.
func endRead(w http.ResponseWriter) {
	rc := http.NewResponseController(w)
	_ = rc.Flush()
	_ = rc.SetReadDeadline(time.Now())
}

// errClientWrite marks a write to the client that failed.
var errClientWrite = errors.New("the client did not take the answer")

// copyAnswer writes body to the client and flushes each chunk at once. A
// write that the client does not take within the idle timeout of Spec 094
// fails.
func copyAnswer(rc *http.ResponseController, w io.Writer, body io.Reader) error {
	idle := defaultLimits().IdleTimeout
	write := func(chunk []byte) error {
		_ = rc.SetWriteDeadline(time.Now().Add(idle))
		if _, err := w.Write(chunk); err != nil {
			return errClientWrite
		}
		if err := rc.Flush(); err != nil {
			return errClientWrite
		}
		return nil
	}
	// The head goes out at once, before the first chunk of a stream.
	if err := write(nil); err != nil {
		return err
	}
	buf := make([]byte, chunkBytes)
	for {
		n, readErr := body.Read(buf)
		if n > 0 {
			if err := write(buf[:n]); err != nil {
				return err
			}
		}
		if readErr == io.EOF {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}

// writeRefusalLine writes the step log line of a refused request. The path
// comes from the client, so a control character in it cannot add a line.
func writeRefusalLine(stepLog io.Writer, method, path string, failure *Failure) {
	if stepLog == nil {
		return
	}
	_, _ = fmt.Fprintf(stepLog, "model request %s %s: %s [kind: %s]\n", method, logSafe(path), failure, failure.Reason.Kind())
}

// logSafe replaces each control character of text that a client sent.
func logSafe(text string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, text)
}
