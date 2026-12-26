// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"time"
)

// MaxSilence is how long a server that Dagu downloads an image or a build of
// an agent CLI from may send nothing before the download fails (Spec 117,
// "Images").
const MaxSilence = time.Minute

// BoundSilence returns a RoundTripper that sends each request through next,
// and fails it once its server sent nothing for limit: while the request
// waits for the answer, or while a read of the body waits for more bytes. A
// body that keeps coming, however slowly, is never cut. The error names the
// host of the request.
func BoundSilence(next http.RoundTripper, limit time.Duration) http.RoundTripper {
	return silenceBound{next: next, limit: limit}
}

type silenceBound struct {
	next  http.RoundTripper
	limit time.Duration
}

func (b silenceBound) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancel(req.Context())
	w := &watch{host: req.URL.Host, limit: b.limit, cancel: cancel}
	w.timer = time.AfterFunc(b.limit, w.expire)
	resp, err := b.next.RoundTrip(req.WithContext(ctx))
	w.timer.Stop()
	if err != nil {
		cancel()
		return nil, w.check(err)
	}
	resp.Body = &watchedBody{body: resp.Body, watch: w}
	return resp, nil
}

// watch cancels a request once its timer runs out, which runs only while
// the request waits for its server.
type watch struct {
	host    string
	limit   time.Duration
	cancel  context.CancelFunc
	timer   *time.Timer
	expired atomic.Bool
}

func (w *watch) expire() {
	w.expired.Store(true)
	w.cancel()
}

// check returns err, or, once the watch canceled the request, why.
func (w *watch) check(err error) error {
	if !w.expired.Load() {
		return err
	}
	return fmt.Errorf("%s sent nothing for %s", w.host, w.limit)
}

// watchedBody is the body of a request that its watch bounds.
type watchedBody struct {
	body  io.ReadCloser
	watch *watch
}

func (b *watchedBody) Read(p []byte) (int, error) {
	b.watch.timer.Reset(b.watch.limit)
	n, err := b.body.Read(p)
	b.watch.timer.Stop()
	if err != nil && !errors.Is(err, io.EOF) {
		err = b.watch.check(err)
	}
	return n, err
}

func (b *watchedBody) Close() error {
	b.watch.timer.Stop()
	err := b.body.Close()
	b.watch.cancel()
	return err
}
