// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package llm

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/test/nettest"
)

// transportFunc answers each request in place of a connection.
type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// answer returns an answer with status, the headers of header, and body.
func answer(status int, header map[string]string, body string) *http.Response {
	resp := &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
	for name, value := range header {
		resp.Header.Set(name, value)
	}
	return resp
}

// post sends one request through client with Retry, as a provider does,
// and reads the answer.
func post(ctx context.Context, client *HTTPClient, url string, opts RetryOptions) error {
	_, err := Retry(ctx, opts, func(ctx context.Context) ([]byte, error) {
		body, err := client.Do(ctx, url, []byte(`{}`), nil)
		if err != nil {
			return nil, err
		}
		defer func() { _ = body.Close() }()
		return io.ReadAll(body)
	})
	return err
}

// The line of a retry names the status, the wait, and the try, and never the
// provider's message, which can echo credentials or request data.
func TestHTTPRetry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		sends := 0
		transport := transportFunc(func(*http.Request) (*http.Response, error) {
			if sends++; sends == 1 {
				return answer(statusOverloaded, nil, `{"error":"secret-from-request"}`), nil
			}
			return answer(http.StatusOK, nil, `{"ok":true}`), nil
		})
		var log bytes.Buffer
		err := post(t.Context(), NewHTTPClient(Config{Transport: transport}), "http://provider.test", RetryOptions{Log: &log})
		require.NoError(t, err)
		assert.Equal(t, 2, sends)
		assert.Equal(t, "model request: 529; retrying in 1s (2/6)\n", log.String())
	})
}

// An error answer is sent again by its status, its x-should-retry header, and
// its error code: six sends in all when the provider refused the request, two
// when it may have processed it, and one when waiting cannot help.
func TestAnswerSends(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		header map[string]string
		body   string
		want   int
	}{
		{name: "400", status: http.StatusBadRequest, want: 1},
		{name: "401", status: http.StatusUnauthorized, want: 1},
		{name: "429", status: http.StatusTooManyRequests, want: 6},
		{name: "500", status: http.StatusInternalServerError, want: 6},
		{name: "501", status: http.StatusNotImplemented, want: 1},
		{name: "502", status: http.StatusBadGateway, want: 6},
		{name: "503", status: http.StatusServiceUnavailable, want: 6},
		{name: "504", status: http.StatusGatewayTimeout, want: 2},
		{name: "505", status: http.StatusHTTPVersionNotSupported, want: 1},
		{name: "529", status: statusOverloaded, want: 6},
		{name: "ShouldRetryFalse", status: http.StatusServiceUnavailable, header: map[string]string{"X-Should-Retry": "false"}, want: 1},
		{name: "ShouldRetryTrue", status: http.StatusConflict, header: map[string]string{"X-Should-Retry": "true"}, want: 6},
		{name: "ShouldRetryTrueProcessed", status: http.StatusGatewayTimeout, header: map[string]string{"X-Should-Retry": "true"}, want: 2},
		{name: "AnthropicSpendLimit", status: http.StatusTooManyRequests,
			body: `{"type":"error","error":{"type":"rate_limit_error","message":"limit","details":{"error_code":"enforced_spend_limit_reached"}}}`, want: 1},
		{name: "OpenAIQuota", status: http.StatusTooManyRequests,
			body: `{"error":{"message":"quota","type":"insufficient_quota","code":"credit_balance_exhausted"}}`, want: 1},
		{name: "QuotaShouldRetryTrue", status: http.StatusTooManyRequests, header: map[string]string{"X-Should-Retry": "true"},
			body: `{"error":{"message":"quota","type":"insufficient_quota"}}`, want: 1},
		// Anthropic's timeout_error, whatever its status, comes after the
		// request reached the provider.
		{name: "AnthropicTimeout", status: http.StatusInternalServerError,
			body: `{"type":"error","error":{"type":"timeout_error","message":"timeout"}}`, want: 2},
		// The model gateway's own 502 can follow a connection to the
		// provider that broke after the request was sent.
		{name: "GatewayUpstreamError", status: http.StatusBadGateway,
			body: `{"type":"error","error":{"type":"dagu_relay_error","message":"upstream_error: the call to the upstream failed"}}`, want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				sends := 0
				transport := transportFunc(func(*http.Request) (*http.Response, error) {
					sends++
					return answer(tc.status, tc.header, tc.body), nil
				})
				err := post(t.Context(), NewHTTPClient(Config{Transport: transport}), "http://provider.test", RetryOptions{Log: io.Discard})
				apiErr, ok := errors.AsType[*APIError](err)
				require.True(t, ok, "%v", err)
				assert.Equal(t, tc.status, apiErr.StatusCode)
				assert.Equal(t, tc.want, sends)
			})
		})
	}
}

// A connection that was never made allows six sends; one that broke or timed
// out after the request was sent, two; an invalid certificate, one.
func TestConnectionSends(t *testing.T) {
	t.Parallel()
	refused := func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	}
	untrusted := func(context.Context, string, string) (net.Conn, error) {
		return nil, &tls.CertificateVerificationError{Err: errors.New("unknown authority")}
	}
	// pipe connects to a server that reads the request and then closes the
	// connection, or, with hold, keeps it open without an answer.
	pipe := func(hold bool) func(context.Context, string, string) (net.Conn, error) {
		return func(context.Context, string, string) (net.Conn, error) {
			client, server := net.Pipe()
			go func() {
				defer func() { _ = server.Close() }()
				if _, err := http.ReadRequest(bufio.NewReader(server)); err == nil && hold {
					_, _ = io.Copy(io.Discard, server)
				}
			}()
			return client, nil
		}
	}
	for _, tc := range []struct {
		name string
		dial func(context.Context, string, string) (net.Conn, error)
		tls  bool
		want int
	}{
		{name: "Refused", dial: refused, want: 6},
		{name: "Certificate", dial: untrusted, tls: true, want: 1},
		{name: "LostAfterSending", dial: pipe(false), want: 2},
		{name: "Timeout", dial: pipe(true), want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				dials := 0
				dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
					dials++
					return tc.dial(ctx, network, addr)
				}
				transport, url := &http.Transport{DialContext: dial}, "http://provider.test"
				if tc.tls {
					transport, url = &http.Transport{DialTLSContext: dial}, "https://provider.test"
				}
				defer transport.CloseIdleConnections()
				client := NewHTTPClient(Config{Transport: transport})
				require.Error(t, post(t.Context(), client, url, RetryOptions{Log: io.Discard}))
				assert.Equal(t, tc.want, dials)
			})
		})
	}
}

// An answer whose body breaks after the provider took the request allows two
// sends, whatever the error of the transport. A cancellation of the caller
// ends the request at once.
func TestAnswerCutOff(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		cancel bool
		want   int
	}{
		{name: "Broken", want: 2},
		{name: "Canceled", cancel: true, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				ended := errors.New("the model gateway ended the answer")
				sends := 0
				transport := transportFunc(func(*http.Request) (*http.Response, error) {
					sends++
					if tc.cancel {
						cancel()
					}
					body := io.MultiReader(strings.NewReader(`{"choices":`), iotest.ErrReader(ended))
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(body)}, nil
				})
				err := post(ctx, NewHTTPClient(Config{Transport: transport}), "http://provider.test", RetryOptions{Log: io.Discard})
				require.ErrorIs(t, err, ended)
				assert.Equal(t, tc.want, sends)
			})
		})
	}
}

// never is a wait of the provider in TestTimeouts that ends only with the
// request.
const never time.Duration = -1

// A request ends after an hour in all, not when the provider is silent: a
// model can think for long before its answer starts, or between two parts of
// it. A request that runs into the hour is a timeout, sent once more.
func TestTimeouts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		disable bool
		// start is the wait for the answer, and gaps the wait before each
		// byte of its body.
		start time.Duration
		gaps  []time.Duration
		// stuck makes the close of the body wait for the end of the request,
		// as HTTP/2 does for a stream that is still being written.
		stuck bool
		// want names the limit that ends the request, and cut how long the
		// first send lasts then; a request without want completes.
		want string
		cut  time.Duration
	}{
		{name: "LongAnswer", gaps: slices.Repeat([]time.Duration{4 * time.Minute}, 4)},
		{name: "LateAnswer", start: 50 * time.Minute, gaps: []time.Duration{0}},
		{name: "Pause", gaps: []time.Duration{0, 40 * time.Minute, 0}},
		{name: "TooLong", gaps: slices.Repeat([]time.Duration{4 * time.Minute}, 20), want: "the request took more than 1 hour", cut: time.Hour},
		{name: "StuckClose", gaps: []time.Duration{0}, stuck: true},
		{name: "Disabled", disable: true, start: 2 * time.Hour, gaps: []time.Duration{2 * time.Hour, 2 * time.Hour}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				sends := 0
				var cut time.Duration
				transport := transportFunc(func(req *http.Request) (*http.Response, error) {
					sends++
					ctx, sent := req.Context(), time.Now()
					// wait ends early when the request ends, and fails after
					// it, as a connection does.
					wait := func(d time.Duration) error {
						var after <-chan time.Time
						if d != never {
							after = time.After(d)
						}
						select {
						case <-after:
						case <-ctx.Done():
						}
						if err := ctx.Err(); err != nil && sends == 1 {
							cut = time.Since(sent)
						}
						return ctx.Err()
					}
					if err := wait(tc.start); err != nil {
						return nil, err
					}
					body := &pacedBody{wait: wait, gaps: tc.gaps, stuck: tc.stuck}
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: body}, nil
				})
				client := NewHTTPClient(Config{Transport: transport, DisableTimeouts: tc.disable})
				err := post(t.Context(), client, "http://provider.test", RetryOptions{Log: io.Discard})
				if tc.want == "" {
					require.NoError(t, err)
					assert.Equal(t, 1, sends)
					return
				}
				require.ErrorIs(t, err, ErrTimeout)
				assert.ErrorContains(t, err, tc.want)
				assert.Equal(t, 2, sends)
				assert.Equal(t, tc.cut, cut)
			})
		})
	}
}

// pacedBody brings one byte after each of its gaps.
type pacedBody struct {
	wait  func(time.Duration) error
	gaps  []time.Duration
	stuck bool
}

func (b *pacedBody) Read(p []byte) (int, error) {
	if len(b.gaps) == 0 {
		return 0, io.EOF
	}
	if err := b.wait(b.gaps[0]); err != nil {
		return 0, err
	}
	b.gaps = b.gaps[1:]
	return copy(p, "x"), nil
}

func (b *pacedBody) Close() error {
	if b.stuck {
		_ = b.wait(never)
	}
	return nil
}

// A provider that is silent for many minutes on a live HTTP/2 connection
// answers. A connection that stops carrying data without closing is found
// dead by a ping within a minute, and the request is sent once more.
func TestSilentConnection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// freeze stops the connection of the first request once the provider
		// has read it; the provider then never answers on it.
		freeze bool
		sends  int
		log    string
	}{
		{name: "Thinking", sends: 1},
		{name: "Frozen", freeze: true, sends: 2, log: "model request: connection lost; retrying in 1s (2/2)\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				listener := nettest.NewPipeListener()
				// last is the client side of the latest connection.
				var last atomic.Pointer[freezingConn]
				sends := 0
				provider := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					if sends++; sends == 1 {
						think := time.After(20 * time.Minute)
						if tc.freeze {
							last.Load().freeze()
							think = nil
						}
						select {
						case <-think:
						case <-r.Context().Done():
							return
						}
					}
					_, _ = io.WriteString(w, `{"ok":true}`)
				}))
				_ = provider.Listener.Close()
				provider.Listener = listener
				provider.EnableHTTP2 = true
				provider.StartTLS()
				defer provider.Close()

				transport := newTransport()
				defer transport.CloseIdleConnections()
				transport.Proxy = nil
				transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
					conn, err := listener.Dial(ctx, network, addr)
					if err != nil {
						return nil, err
					}
					freezing := &freezingConn{Conn: conn, closed: make(chan struct{})}
					last.Store(freezing)
					return freezing, nil
				}
				transport.TLSClientConfig.RootCAs = x509.NewCertPool()
				transport.TLSClientConfig.RootCAs.AddCert(provider.Certificate())

				var log bytes.Buffer
				start := time.Now()
				// The certificate of httptest names example.com.
				err := post(t.Context(), NewHTTPClient(Config{Transport: transport}), "https://example.com", RetryOptions{Log: &log})
				require.NoError(t, err)
				assert.Equal(t, tc.sends, sends)
				assert.Equal(t, tc.log, log.String())
				if tc.freeze {
					assert.Less(t, time.Since(start), time.Minute)
				}
			})
		})
	}
}

// freezingConn is a connection that, once frozen, carries no more data and
// does not close, as one whose network drops every packet: a write still
// succeeds, and a read waits until the connection is closed.
type freezingConn struct {
	net.Conn
	frozen    atomic.Bool
	closed    chan struct{}
	closeOnce sync.Once
}

func (c *freezingConn) freeze() { c.frozen.Store(true) }

func (c *freezingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if c.frozen.Load() {
		<-c.closed
		return 0, net.ErrClosed
	}
	return n, err
}

func (c *freezingConn) Write(p []byte) (int, error) {
	if c.frozen.Load() {
		return len(p), nil
	}
	return c.Conn.Write(p)
}

func (c *freezingConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func TestHTTPErrorBodyLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, strings.Repeat("x", 65*1024))
	}))
	defer server.Close()
	_, err := NewHTTPClient(Config{}).Do(t.Context(), server.URL, nil, nil)
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, 64*1024, len(apiErr.Message))
}

// A request waits as long as Retry-After asks, and fails at once when that
// wait would pass the bound on waiting. Jitter only adds to such a wait, and
// moves a backoff by up to a quarter either way, but never past the bound.
func TestRetryAfter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		after    func(now time.Time) string
		fallback bool
		want     int
		// minWait and maxWait bound the wait before the second send.
		minWait, maxWait time.Duration
	}{
		{name: "Seconds", after: func(time.Time) string { return "60" }, want: 2, minWait: time.Minute, maxWait: 75 * time.Second},
		// A date drops the fraction of a second, so two waits of a minute can
		// just fit the bound of two minutes. Two waits of 90 seconds never do.
		{name: "Date", after: func(now time.Time) string { return now.Add(90 * time.Second).UTC().Format(http.TimeFormat) },
			want: 2, minWait: 90 * time.Second, maxWait: 113 * time.Second},
		{name: "PastBound", after: func(time.Time) string { return "3600" }, want: 1},
		{name: "PastFallbackBound", after: func(time.Time) string { return "60" }, fallback: true, want: 1},
		{name: "AtBound", after: func(time.Time) string { return "120" }, want: 2, minWait: 2 * time.Minute, maxWait: 2 * time.Minute},
		{name: "AtFallbackBound", after: func(time.Time) string { return "30" }, fallback: true, want: 2, minWait: 30 * time.Second, maxWait: 30 * time.Second},
		{name: "FarDate", after: func(time.Time) string { return "Fri, 31 Dec 9999 23:59:59 GMT" }, want: 1},
		{name: "Invalid", after: func(time.Time) string { return "soon" }, want: 6, minWait: 750 * time.Millisecond, maxWait: 1250 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var sent []time.Time
				transport := transportFunc(func(*http.Request) (*http.Response, error) {
					sent = append(sent, time.Now())
					return answer(http.StatusTooManyRequests, map[string]string{"Retry-After": tc.after(time.Now())}, ""), nil
				})
				opts := RetryOptions{Log: io.Discard, Fallback: tc.fallback}
				require.Error(t, post(t.Context(), NewHTTPClient(Config{Transport: transport}), "http://provider.test", opts))
				require.Len(t, sent, tc.want)
				if tc.want > 1 {
					assert.GreaterOrEqual(t, sent[1].Sub(sent[0]), tc.minWait)
					assert.LessOrEqual(t, sent[1].Sub(sent[0]), tc.maxWait)
				}
			})
		})
	}
}

// A request whose next wait would pass the deadline of its context fails at
// once with the provider's answer.
func TestRetryDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		sends := 0
		transport := transportFunc(func(*http.Request) (*http.Response, error) {
			sends++
			return answer(http.StatusServiceUnavailable, nil, ""), nil
		})
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		start := time.Now()
		err := post(ctx, NewHTTPClient(Config{Transport: transport}), "http://provider.test", RetryOptions{Log: io.Discard})
		apiErr, ok := errors.AsType[*APIError](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, http.StatusServiceUnavailable, apiErr.StatusCode)
		// Waits of about 1, 2 and 4 seconds fit; the next of about 8 does not.
		assert.Equal(t, 4, sends)
		assert.Less(t, time.Since(start), 10*time.Second)
	})
}

// After a failure that the provider may have processed, one more send is
// left, whatever the failures before it.
func TestProcessedBudget(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		statuses := []int{http.StatusServiceUnavailable, http.StatusServiceUnavailable, http.StatusGatewayTimeout}
		sends := 0
		transport := transportFunc(func(*http.Request) (*http.Response, error) {
			status := http.StatusServiceUnavailable
			if sends < len(statuses) {
				status = statuses[sends]
			}
			sends++
			return answer(status, nil, ""), nil
		})
		var log bytes.Buffer
		err := post(t.Context(), NewHTTPClient(Config{Transport: transport}), "http://provider.test", RetryOptions{Log: &log})
		require.Error(t, err)
		assert.Equal(t, 4, sends)
		lines := strings.Split(strings.TrimSpace(log.String()), "\n")
		require.Len(t, lines, 3)
		assert.True(t, strings.HasSuffix(lines[2], "(4/4)"), lines[2])
		assert.True(t, strings.HasPrefix(lines[2], "model request: "+strconv.Itoa(http.StatusGatewayTimeout)+";"), lines[2])
	})
}
