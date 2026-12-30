// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"strconv"
	"syscall"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
)

// Limits of the sends of one model request.
const (
	// maxSends bounds the sends of a request that the provider refused or
	// failed before it could process it.
	maxSends = 6
	// firstBackoff is the wait after the first failure when the provider
	// names none. Each later wait doubles it.
	firstBackoff = time.Second
	// maxWait bounds the waits of one request together, and fallbackMaxWait
	// those of a request whose step tries another model next.
	maxWait         = 2 * time.Minute
	fallbackMaxWait = 30 * time.Second
	// Jitter moves a wait by up to one jitterDivisor-th of it, so that
	// clients that failed together do not send again together.
	jitterDivisor = 4
)

// RetryOptions says where the retries of a model request are reported and
// how long the request waits for them.
type RetryOptions struct {
	// Log gets one line for each retry, for the person who watches the
	// step. Without it, the line goes to the logger of the context.
	Log io.Writer
	// Fallback reports that the step tries another model when the request
	// fails, so the request waits less before it fails.
	Fallback bool
}

// Retry calls send until it succeeds, and returns the result. A failure that
// a later send can pass is sent again after a wait:
//
//   - A provider that refused the request, or a connection that was never
//     made, allows six sends in all.
//   - A failure after which the provider may have processed the request, and
//     billed it, allows one more send after it.
//   - Any other failure, or the end of ctx, ends the request at once.
//
// The wait is the one that the provider's Retry-After names, else 1, 2, 4, 8
// and 16 seconds, with jitter. A request whose next wait would pass the end
// of ctx, or two minutes of waits in all, fails at once instead; 30 seconds
// with RetryOptions.Fallback.
func Retry[T any](ctx context.Context, opts RetryOptions, send func(context.Context) (T, error)) (T, error) {
	var zero T
	sends := maxSends
	var waited time.Duration
	for try := 1; ; try++ {
		result, err := send(ctx)
		if err == nil {
			return result, nil
		}
		if ctx.Err() != nil {
			return zero, err
		}
		f := failureOf(err)
		if f.kind == failFinal {
			return zero, err
		}
		if f.kind == failProcessed {
			sends = min(sends, try+1)
		}
		wait, ok := f.wait(try, opts.waitLeft(ctx, waited))
		if try >= sends || !ok {
			return zero, err
		}
		opts.note(ctx, fmt.Sprintf("model request: %s; retrying in %s (%d/%d)", f.cause, wait.Round(time.Second), try+1, sends))
		if err := sleep(ctx, wait); err != nil {
			return zero, err
		}
		waited += wait
	}
}

// ChatWithRetry sends req to provider with Retry.
func ChatWithRetry(ctx context.Context, provider Provider, req *ChatRequest, opts RetryOptions) (*ChatResponse, error) {
	req = NormalizeChatRequest(req)
	return Retry(ctx, opts, func(ctx context.Context) (*ChatResponse, error) {
		return provider.Chat(ctx, req)
	})
}

// waitLeft returns how long a request that has waited for waited may still
// wait: the rest of its bound, and no longer than ctx lasts.
func (o RetryOptions) waitLeft(ctx context.Context, waited time.Duration) time.Duration {
	left := maxWait - waited
	if o.Fallback {
		left = fallbackMaxWait - waited
	}
	if deadline, ok := ctx.Deadline(); ok {
		left = min(left, time.Until(deadline))
	}
	return left
}

// note reports a retry. The line names only the cause, never the provider's
// message, which can echo credentials or request data.
func (o RetryOptions) note(ctx context.Context, line string) {
	if o.Log == nil {
		logger.Warn(ctx, line)
		return
	}
	_, _ = fmt.Fprintln(o.Log, line)
}

// failKind says whether a failed request may be sent again, and how often.
type failKind int

const (
	// failFinal is a failure that no later send can pass.
	failFinal failKind = iota
	// failRefused is a failure before the provider could process the
	// request: a refusal, or a connection that was never made.
	failRefused
	// failProcessed is a failure after the provider got the request, which
	// it may have processed and billed.
	failProcessed
)

// failure is what a failed send says about sending the request again.
type failure struct {
	kind failKind
	// cause names the failure in the retry line, such as "429".
	cause string
	// after is the wait that the provider named in Retry-After, when asked.
	after time.Duration
	asked bool
}

// wait returns the wait after the failure of the try-th send, with jitter
// that keeps it within left. It reports false when the wait that the failure
// asks for does not fit in left.
func (f failure) wait(try int, left time.Duration) (time.Duration, bool) {
	delay := firstBackoff << (try - 1)
	earliest := delay - delay/jitterDivisor
	if f.asked {
		// Never sooner than the provider asked.
		delay, earliest = f.after, f.after
	}
	if delay > left {
		return 0, false
	}
	latest := min(delay+delay/jitterDivisor, left)
	return earliest + jitter(latest-earliest), true
}

// jitter returns a random duration from 0 to d.
func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	return rand.N(d + 1) //nolint:gosec // jitter needs no secure randomness
}

// sendError is the failure of one send: an error answer of the provider, or
// a failure of the connection.
type sendError struct {
	err     error
	failure failure
}

func (e *sendError) Error() string { return e.err.Error() }
func (e *sendError) Unwrap() error { return e.err }

// failureOf returns what err, the failure of a send, says about sending the
// request again. A failure that is not that of the send itself came after
// the provider answered, such as a broken or empty answer.
func failureOf(err error) failure {
	if sent, ok := errors.AsType[*sendError](err); ok {
		return sent.failure
	}
	switch {
	case errors.Is(err, ErrNoAPIKey),
		errors.Is(err, ErrInvalidProvider),
		errors.Is(err, ErrContextTooLong),
		errors.Is(err, ErrModelNotFound),
		errors.Is(err, ErrInvalidRequest),
		errors.Is(err, ErrUnauthorized):
		return failure{kind: failFinal}
	case !IsRetryable(err) && !errors.Is(err, context.Canceled):
		// A canceled read whose own context is live is an interruption of
		// the transport, not a cancellation of the request.
		return failure{kind: failFinal}
	}
	cause := "incomplete answer"
	if apiErr, ok := errors.AsType[*APIError](err); ok && apiErr.StatusCode != 0 {
		cause = strconv.Itoa(apiErr.StatusCode)
	} else if isTimeout(err) {
		cause = "timeout"
	}
	return failure{kind: failProcessed, cause: cause}
}

func sleep(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func isTimeout(err error) bool {
	if errors.Is(err, ErrTimeout) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	netErr, ok := errors.AsType[net.Error](err)
	return ok && netErr.Timeout()
}

func isRetryableTransportError(err error) bool {
	if err == nil {
		return false
	}

	if isTimeout(err) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ECONNABORTED) ||
		errors.Is(err, syscall.EPIPE) {
		return true
	}

	return false
}
