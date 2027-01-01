// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package wait

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	cmnconfig "github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/netutil"
	"github.com/dagucloud/dagu/v2/internal/executor/registry"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

const (
	executorType = "wait"

	opDuration = "duration"
	opUntil    = "until"
	opFile     = "file"
	opHTTP     = "http"

	stateExists  = "exists"
	stateMissing = "missing"
)

var _ executor.Executor = (*executorImpl)(nil)

type executorImpl struct {
	mu      sync.Mutex
	stdout  io.Writer
	stderr  io.Writer
	op      string
	cfg     parsedConfig
	workDir string
	proxy   func(*http.Request) (*url.URL, error)
	kill    context.Context
	cancel  context.CancelFunc
}

func newExecutor(ctx context.Context, step ir.Step) (executor.Executor, error) {
	cfg := defaultConfig()
	if err := decodeConfig(step.ExecutorConfig.Config, &cfg); err != nil {
		return nil, err
	}

	op := stepOperation(step)
	parsed, err := parseConfig(op, cfg, false)
	if err != nil {
		return nil, err
	}

	kill, cancel := context.WithCancel(ctx)
	env := runtime.GetEnv(ctx)
	return &executorImpl{
		stdout:  os.Stdout,
		stderr:  os.Stderr,
		op:      op,
		cfg:     parsed,
		workDir: env.WorkingDir,
		proxy:   http.ProxyFromEnvironment,
		kill:    kill,
		cancel:  cancel,
	}, nil
}

func validateStep(step ir.Step) error {
	if step.ExecutorConfig.Type != executorType {
		return nil
	}
	cfg := defaultConfig()
	if err := decodeConfig(step.ExecutorConfig.Config, &cfg); err != nil {
		return err
	}
	_, err := parseConfig(stepOperation(step), cfg, true)
	return err
}

func stepOperation(step ir.Step) string {
	if len(step.Commands) == 0 {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(step.Commands[0].Command))
}

func (e *executorImpl) SetStdout(out io.Writer) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stdout = out
}

func (e *executorImpl) SetStderr(out io.Writer) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stderr = out
}

func (e *executorImpl) Kill(_ os.Signal) error {
	e.cancel()
	return nil
}

func (e *executorImpl) Run(ctx context.Context) error {
	ctx, stop := e.runContext(ctx)
	defer stop()

	// An operation whose condition already holds returns without reading
	// ctx, so a stop that came before Run takes effect here.
	if err := ctx.Err(); err != nil {
		return err
	}

	switch e.op {
	case opDuration:
		return waitFor(ctx, e.cfg.duration)
	case opUntil:
		return e.waitUntil(ctx)
	case opFile:
		return e.waitFile(ctx)
	case opHTTP:
		return e.waitHTTP(ctx)
	default:
		return fmt.Errorf("wait: unsupported operation %q", e.op)
	}
}

// runContext returns a context that ends with parent or with Kill. It is
// already done when Kill came before Run, since AfterFunc would cancel it
// only later, on its own goroutine.
func (e *executorImpl) runContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	if e.kill.Err() != nil {
		cancel()
		return ctx, cancel
	}
	stop := context.AfterFunc(e.kill, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

func waitFor(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()

	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *executorImpl) waitUntil(ctx context.Context) error {
	deadline := e.deadline(ctx)
	e.logDeadline(deadline)
	switch e.cfg.ifPast {
	case ifPastFail:
		if !time.Now().Before(deadline) {
			return fmt.Errorf("wait: until %q resolved to %s which is in the past", e.cfg.Until, deadline.Format(time.RFC3339Nano))
		}
	case ifPastWindow:
		if time.Since(deadline) > e.cfg.window {
			return fmt.Errorf("wait: until %q resolved to %s outside window %s", e.cfg.Until, deadline.Format(time.RFC3339Nano), e.cfg.Window)
		}
	}
	return waitUntil(ctx, deadline)
}

func waitUntil(ctx context.Context, until time.Time) error {
	duration := time.Until(until)
	if duration <= 0 {
		return ctx.Err()
	}
	return waitFor(ctx, duration)
}

// deadline returns the instant with.until and with.offset resolve to.
func (e *executorImpl) deadline(ctx context.Context) time.Time {
	if e.cfg.clock == nil {
		return e.cfg.until.Add(e.cfg.offset)
	}
	loc := e.cfg.location
	if loc == nil {
		loc = configuredLocation(ctx)
	}
	return clockDeadline(logicalDay(ctx, loc), *e.cfg.clock, loc, e.cfg.offset)
}

// clockDeadline maps clock onto base's day in loc and applies offset. A
// deadline that already passed stays on that day for if_past to handle.
func clockDeadline(base time.Time, clock clockTime, loc *time.Location, offset time.Duration) time.Time {
	return wallClock(base, clock, loc).Add(offset)
}

// wallClock returns the instant loc's clocks read clock on day. As in RFC
// 5545, a time skipped by a daylight-saving transition is read with the UTC
// offset before the gap, and a time repeated by one resolves to its first
// occurrence.
func wallClock(day time.Time, clock clockTime, loc *time.Location) time.Time {
	t := time.Date(day.Year(), day.Month(), day.Day(), clock.hour, clock.minute, clock.second, 0, loc)
	wall := time.Date(day.Year(), day.Month(), day.Day(), clock.hour, clock.minute, clock.second, 0, time.UTC)
	// time.Date leaves the zone ambiguous near a transition, and the one that
	// affects wall is a bound of the zone it picked.
	start, end := t.ZoneBounds()
	for _, transition := range []time.Time{start, end} {
		if transition.IsZero() {
			continue
		}
		_, before := transition.Add(-time.Nanosecond).Zone()
		_, after := transition.Zone()
		from := transition.UTC().Add(time.Duration(min(before, after)) * time.Second)
		to := transition.UTC().Add(time.Duration(max(before, after)) * time.Second)
		if !wall.Before(from) && wall.Before(to) {
			return wall.Add(-time.Duration(before) * time.Second).In(loc)
		}
	}
	return t
}

// logicalDay returns the run's logical day in loc: the schedule time when
// present, otherwise when the current attempt started, otherwise now.
func logicalDay(ctx context.Context, loc *time.Location) time.Time {
	rCtx := runtime.GetDAGContext(ctx)
	for _, raw := range []string{rCtx.ScheduleTime, rCtx.RunStartedAt} {
		if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(raw)); err == nil {
			return t.In(loc)
		}
	}
	return time.Now().In(loc)
}

func (e *executorImpl) logDeadline(deadline time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	zone, _ := deadline.Zone()
	_, _ = fmt.Fprintf(e.stderr, "wait: deadline %s (zone %s, if_past %s)\n",
		deadline.Format(time.RFC3339Nano), zone, e.cfg.ifPast)
}

// configuredLocation returns the run-configured zone (core.tz) when the
// executor context carries it, falling back to the process local zone.
func configuredLocation(ctx context.Context) *time.Location {
	if loc := cmnconfig.GetConfig(ctx).Core.Location; loc != nil {
		return loc
	}
	return time.Local
}

func (e *executorImpl) waitFile(ctx context.Context) error {
	return poll(ctx, e.cfg.pollInterval, func() (bool, error) {
		path := e.resolvePath(e.cfg.Path)
		_, err := os.Stat(path)
		switch e.cfg.State {
		case stateExists:
			if err == nil {
				return true, nil
			}
			if errors.Is(err, os.ErrNotExist) {
				return false, nil
			}
			return false, err
		case stateMissing:
			if errors.Is(err, os.ErrNotExist) {
				return true, nil
			}
			if err == nil {
				return false, nil
			}
			return false, err
		default:
			return false, fmt.Errorf("wait: unsupported file state %q", e.cfg.State)
		}
	})
}

func (e *executorImpl) waitHTTP(ctx context.Context) error {
	var transport *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = base.Clone()
	} else {
		transport = &http.Transport{}
	}
	transport.Proxy = e.proxy
	if e.cfg.SkipTLSVerify {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // explicit opt-in
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
		Timeout:   e.cfg.requestTimeout,
		// A 3xx is a status the step may wait for, so compare the redirect
		// response itself instead of following it to the target.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	method := strings.ToUpper(e.cfg.Method)
	var last string
	return poll(ctx, e.cfg.pollInterval, func() (bool, error) {
		req, err := http.NewRequestWithContext(ctx, method, e.cfg.URL, strings.NewReader(e.cfg.Body))
		if err != nil {
			return false, err
		}
		netutil.SetRequestHeaders(req, e.cfg.Headers)

		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() == nil {
				e.logPollResult(&last, fmt.Sprintf("wait: http %s request%s failed: %v", method, e.viaProxy(req), requestError(err)))
			}
			return false, nil
		}
		defer func() { _ = resp.Body.Close() }()
		_, _ = io.Copy(io.Discard, resp.Body)
		if resp.StatusCode != e.cfg.expectedStatus {
			e.logPollResult(&last, fmt.Sprintf("wait: http %s%s got status %d, want %d", method, e.viaProxy(req), resp.StatusCode, e.cfg.expectedStatus))
			return false, nil
		}
		return true, nil
	})
}

// requestError describes a failed request without text that may carry a
// token. *url.Error adds the full URL, and net/http quotes text from the
// server in some errors (a Location header it can't parse, a malformed status
// line). So only errors whose text holds at most a host and port are printed.
func requestError(err error) string {
	if opErr, ok := errors.AsType[*net.OpError](err); ok {
		return withoutSource(opErr).Error()
	}
	if tlsErr, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return tlsErr.Error()
	}
	if urlErr, ok := errors.AsType[*url.Error](err); ok && urlErr.Timeout() {
		return urlErr.Err.Error()
	}
	for _, known := range []error{io.EOF, io.ErrUnexpectedEOF, http.ErrSchemeMismatch} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return "details left out, they may contain the URL or response text"
}

// withoutSource returns a copy of opErr, and of each *net.OpError it wraps
// directly, with the local address cleared. That address holds an ephemeral
// port that changes on every poll, and behind an https:// proxy the failing
// error sits inside a proxyconnect one.
func withoutSource(opErr *net.OpError) *net.OpError {
	op := *opErr
	op.Source = nil
	if inner, ok := op.Err.(*net.OpError); ok {
		op.Err = withoutSource(inner)
	}
	return &op
}

// viaProxy names the proxy req goes through, if any, without its credentials.
func (e *executorImpl) viaProxy(req *http.Request) string {
	proxyURL, err := e.proxy(req)
	if err != nil || proxyURL == nil {
		return ""
	}
	return " via proxy " + proxyURL.Host
}

// logPollResult writes msg to stderr when it differs from the previous
// poll's, so a short poll_interval does not repeat the same line.
func (e *executorImpl) logPollResult(last *string, msg string) {
	if msg == *last {
		return
	}
	*last = msg
	e.mu.Lock()
	defer e.mu.Unlock()
	_, _ = fmt.Fprintln(e.stderr, msg)
}

func (e *executorImpl) resolvePath(path string) string {
	if filepath.IsAbs(path) || e.workDir == "" {
		return path
	}
	// On Windows a path such as \ready has no drive, so filepath.IsAbs rejects
	// it, but a command reads it at the root of the working directory's drive.
	// Joining it with the working directory would put it below that directory.
	if volume := filepath.VolumeName(e.workDir); volume != "" && rootedWithoutVolume(path) {
		return filepath.Join(volume+string(filepath.Separator), path)
	}
	return filepath.Join(e.workDir, path)
}

// rootedWithoutVolume reports whether path starts at the root of a drive but
// names no drive of its own, as \ready and /ready do on Windows.
func rootedWithoutVolume(path string) bool {
	if path == "" || filepath.VolumeName(path) != "" {
		return false
	}
	return os.IsPathSeparator(path[0])
}

func poll(ctx context.Context, interval time.Duration, check func() (bool, error)) error {
	for {
		ok, err := check()
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		if err := waitFor(ctx, interval); err != nil {
			return err
		}
	}
}

func init() {
	executor.RegisterExecutor(executorType, newExecutor, validateStep, registry.ExecutorCapabilities{
		Command:    true,
		PathInputs: []string{"path"},
	})
}
