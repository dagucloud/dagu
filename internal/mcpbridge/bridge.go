// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Package mcpbridge relays MCP between a client on standard input and output
// and the Streamable HTTP endpoint of a Dagu server, which authenticates each
// request as the client's API key.
//
//	client --line--> bridge --POST <basePath>/mcp----------> server
//	client <-line--- bridge <--JSON or event stream--------- server
//	client <-line--- bridge <--GET event stream (sessions)-- server
package mcpbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

const (
	// sessionlessRevision is the first MCP protocol revision that has no
	// sessions and whose requests carry the standard headers.
	sessionlessRevision = "2026-07-28"
	// endSessionTimeout bounds the request that ends the session at exit.
	endSessionTimeout = 5 * time.Second

	protocolVersionHeader = "Mcp-Protocol-Version"
	sessionIDHeader       = "Mcp-Session-Id"
	methodHeader          = "Mcp-Method"
	nameHeader            = "Mcp-Name"

	methodInitialize  = "initialize"
	methodInitialized = "notifications/initialized"
	methodCancelled   = "notifications/cancelled"
	methodListen      = "subscriptions/listen"
)

// initializedNotification follows a replayed initialize request.
var initializedNotification = []byte(`{"jsonrpc":"2.0","method":"` + methodInitialized + `"}`)

// Options configure a bridge.
type Options struct {
	// APIKey authenticates every request to the MCP endpoint.
	APIKey string
	// Locator finds the server.
	Locator Locator
	// In carries the messages of the client, one per line.
	In io.Reader
	// Out receives the messages of the server, one per line.
	Out io.Writer
	// Diagnostics receives what the bridge reports about itself.
	Diagnostics io.Writer
}

// Locator finds the server that a bridge relays to.
type Locator interface {
	// Locate returns the server. The bridge calls it before its first
	// request, and again after a request fails to reach the server.
	Locate(ctx context.Context) (*Server, error)
}

// Server is a Dagu server that a bridge relays to.
type Server struct {
	// Endpoint is the URL of the MCP endpoint.
	Endpoint string
	// Client sends the requests to the server.
	Client *http.Client
}

// bridge relays the messages of one client.
type bridge struct {
	opts Options
	// ctx ends the requests and streams of the bridge.
	ctx    context.Context
	cancel context.CancelFunc

	// writeMu keeps the lines of the client whole.
	writeMu sync.Mutex
	// renewMu lets one request at a time renew a lost session.
	renewMu sync.Mutex
	// calls are the requests whose replies the client waits for; streams
	// are the event streams, which end only with the bridge.
	calls   sync.WaitGroup
	streams sync.WaitGroup

	mu     sync.Mutex
	server *Server
	// session is the session the server assigned, or empty.
	session string
	// revision is the protocol revision the client uses, as its messages
	// state it or as its initialize request negotiated.
	revision string
	// initialize is the last initialize request of the client, which a lost
	// session replays.
	initialize *message
	// endStream ends the standalone event stream of the session.
	endStream context.CancelFunc
	// inflight cancels the request of each ID in flight.
	inflight map[string]context.CancelFunc
}

// Run relays the messages of the client to the server that opts.Locator
// finds, and the messages of the server to the client, until opts.In ends or
// ctx ends. When opts.In ends, it waits for the replies the client waits for,
// except those of open event streams. A request that the bridge cannot
// deliver gets a JSON-RPC error.
func Run(ctx context.Context, opts Options) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	b := &bridge{opts: opts, ctx: ctx, cancel: cancel, inflight: make(map[string]context.CancelFunc)}
	lines := make(chan []byte)
	go b.read(lines)
	for {
		select {
		case <-ctx.Done():
			b.stop()
			return nil
		case line, ok := <-lines:
			if !ok {
				b.calls.Wait()
				b.stop()
				return nil
			}
			b.handle(parseMessage(line))
		}
	}
}

// read sends each line of the client to lines, and closes lines when the
// input ends.
func (b *bridge) read(lines chan<- []byte) {
	defer close(lines)
	reader := bufio.NewReader(b.opts.In)
	for {
		line, err := reader.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			select {
			case lines <- line:
			case <-b.ctx.Done():
				return
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				b.diagnose("Reading the client failed: %v", err)
			}
			return
		}
	}
}

// handle relays msg. An initialize request, a notification, and a response
// are relayed before the next line is read, so that the server gets them in
// order; other requests are relayed at once.
func (b *bridge) handle(msg *message) {
	switch {
	case msg.method == methodInitialize && msg.isCall():
		b.mu.Lock()
		b.initialize = msg
		b.mu.Unlock()
		start, err := b.handshake(b.ctx, msg)
		if err != nil {
			if b.ctx.Err() == nil {
				b.fail(msg, err)
			}
			return
		}
		if start.revision != "" {
			b.useSession(start.session, start.revision)
		}
		b.writeLine(start.reply)
	case msg.isCall():
		group := &b.calls
		if msg.method == methodListen {
			group = &b.streams
		}
		ctx, cancel := context.WithCancel(b.ctx)
		b.track(msg.id, cancel)
		group.Go(func() {
			defer b.untrack(msg.id)
			defer cancel()
			b.call(ctx, msg)
		})
	default:
		b.notify(msg)
		if msg.method == methodCancelled {
			b.cancelCall(msg.cancels)
		}
	}
}

// call relays the request msg and the reply of the server. A request that
// the client cancelled gets no reply.
func (b *bridge) call(ctx context.Context, msg *message) {
	resp, err := b.send(ctx, msg)
	if err == nil {
		err = b.relayReply(resp, msg, nil)
		_ = resp.Body.Close()
	}
	if err != nil && ctx.Err() == nil {
		b.fail(msg, err)
	}
}

// notify relays msg, which expects no reply: a notification, a response to
// a request of the server, or a line that is not one JSON-RPC message. The
// replies to a batch of requests go to the client.
func (b *bridge) notify(msg *message) {
	resp, err := b.send(b.ctx, msg)
	if err == nil {
		switch {
		case !succeeded(resp):
			err = refusal(resp)
		case resp.StatusCode == http.StatusOK:
			err = readMessages(resp, b.writeLine)
		}
		_ = resp.Body.Close()
	}
	if err != nil && b.ctx.Err() == nil {
		b.diagnose("Relaying %s failed: %v", msg.describe(), err)
	}
}

// sessionStart is what the server answered to an initialize request.
type sessionStart struct {
	reply []byte
	// session is the session that the server assigned, or empty.
	session string
	// revision is the revision that the server negotiated, or empty when
	// it refused the request.
	revision string
}

// handshake sends the initialize request msg without a session. It returns
// once the standalone event stream of a revision with sessions is open,
// since the server drops what it sends while no stream is open.
func (b *bridge) handshake(ctx context.Context, msg *message) (sessionStart, error) {
	resp, err := b.post(ctx, msg, "", "")
	if err != nil {
		return sessionStart{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	var start sessionStart
	if err := b.relayReply(resp, msg, func(data []byte) { start.reply = data }); err != nil {
		return sessionStart{}, err
	}
	revision, ok := negotiatedRevision(start.reply)
	if !ok {
		return start, nil
	}
	start.session, start.revision = resp.Header.Get(sessionIDHeader), revision
	select {
	case <-b.openStream(start.session, start.revision):
		return start, nil
	case <-ctx.Done():
		return sessionStart{}, ctx.Err()
	}
}

// relayReply writes the messages of resp, the reply of the server to msg, to
// the client, and fails unless one of them is the reply to msg. onReply, when
// set, takes the reply to msg in place of the client.
func (b *bridge) relayReply(resp *http.Response, msg *message, onReply func([]byte)) error {
	if !succeeded(resp) {
		return refusal(resp)
	}
	replied := false
	err := readMessages(resp, func(data []byte) {
		if !replied && repliesTo(data, msg.id) {
			replied = true
			if onReply != nil {
				onReply(data)
				return
			}
		}
		b.writeLine(data)
	})
	switch {
	case replied:
		return nil
	case err != nil:
		return err
	default:
		return errNoReply
	}
}

// useSession makes session, which may be empty, the session of the bridge,
// with revision.
func (b *bridge) useSession(session, revision string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.session, b.revision = session, revision
}

// openStream opens the standalone event stream of session, in place of the
// one before. The channel it returns is closed once the server has answered
// the request for the stream, or at once when the session has none.
func (b *bridge) openStream(session, revision string) <-chan struct{} {
	opened := make(chan struct{})
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.endStream != nil {
		b.endStream()
		b.endStream = nil
	}
	if session == "" || revision >= sessionlessRevision {
		close(opened)
		return opened
	}
	ctx, cancel := context.WithCancel(b.ctx)
	b.endStream = cancel
	b.streams.Go(func() {
		defer cancel()
		b.listen(ctx, session, revision, opened)
	})
	return opened
}

// listen relays the standalone event stream of session until it ends, and
// closes opened once the server has answered the request for it. A stream
// that ends, as when the server stops, opens again when a request renews the
// session.
func (b *bridge) listen(ctx context.Context, session, revision string, opened chan<- struct{}) {
	resp, err := b.do(ctx, func(endpoint string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", eventStreamType)
		req.Header.Set(sessionIDHeader, session)
		req.Header.Set(protocolVersionHeader, revision)
		return req, nil
	})
	close(opened)
	if err != nil {
		if ctx.Err() == nil {
			b.diagnose("Opening the event stream failed: %v", err)
		}
		return
	}
	defer func() { _ = resp.Body.Close() }()
	// A server may offer no standalone stream.
	if resp.StatusCode != http.StatusOK || mediaType(resp) != eventStreamType {
		return
	}
	if err := readEvents(resp.Body, b.writeLine); err != nil && ctx.Err() == nil {
		b.diagnose("Reading the event stream failed: %v", err)
	}
}

// send posts msg in the session of the bridge. When the server answers 404
// for the session, as after a restart, it renews the session and posts msg
// once more.
func (b *bridge) send(ctx context.Context, msg *message) (*http.Response, error) {
	session := b.sessionOf(msg)
	resp, err := b.post(ctx, msg, session, b.revisionOf(msg))
	if err != nil || resp.StatusCode != http.StatusNotFound || session == "" {
		return resp, err
	}
	_ = resp.Body.Close()
	if err := b.renew(ctx, session); err != nil {
		return nil, err
	}
	return b.post(ctx, msg, b.sessionOf(msg), b.revisionOf(msg))
}

// renew replaces the lost session stale: it replays the client's initialize
// request, which reopens the event stream, and notifications/initialized.
// The new session becomes the bridge's only then, so that other requests
// wait for it here. A session that another request renewed already is kept.
func (b *bridge) renew(ctx context.Context, stale string) error {
	b.renewMu.Lock()
	defer b.renewMu.Unlock()
	b.mu.Lock()
	current, initialize := b.session, b.initialize
	b.mu.Unlock()
	if current != stale {
		return nil
	}
	start, err := b.handshake(ctx, initialize)
	if err != nil {
		return err
	}
	if start.revision == "" {
		return errInitializeRefused
	}
	resp, err := b.post(ctx, parseMessage(initializedNotification), start.session, start.revision)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if !succeeded(resp) {
		return refusal(resp)
	}
	b.useSession(start.session, start.revision)
	return nil
}

// sessionOf returns the session that msg goes in. An initialize request
// starts a new one, and a request of a revision without sessions goes in
// none.
func (b *bridge) sessionOf(msg *message) string {
	if msg.method == methodInitialize || msg.revision >= sessionlessRevision {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.session
}

// post sends msg in session with revision, either of which may be empty.
func (b *bridge) post(ctx context.Context, msg *message, session, revision string) (*http.Response, error) {
	return b.do(ctx, func(endpoint string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(msg.raw))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", jsonType)
		req.Header.Set("Accept", jsonType+", "+eventStreamType)
		if revision != "" {
			req.Header.Set(protocolVersionHeader, revision)
		}
		if session != "" {
			req.Header.Set(sessionIDHeader, session)
		}
		if revision >= sessionlessRevision && msg.method != "" {
			req.Header.Set(methodHeader, msg.method)
			if msg.name != "" {
				req.Header.Set(nameHeader, msg.name)
			}
		}
		return req, nil
	})
}

// revisionOf returns the protocol revision that msg goes with: the one its
// _meta states, which the client uses from then on, or the one the client
// uses. An initialize request goes with none, as it negotiates one.
func (b *bridge) revisionOf(msg *message) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case msg.revision != "":
		b.revision = msg.revision
	case msg.method == methodInitialize:
		return ""
	}
	return b.revision
}

// do sends the request that build makes for the endpoint of the server,
// with the API key. A request that fails to reach the server makes the
// bridge locate the server again, and is sent once more when the connection
// it needed failed, such as to a server that restarted with other paths.
func (b *bridge) do(ctx context.Context, build func(endpoint string) (*http.Request, error)) (*http.Response, error) {
	for retried := false; ; retried = true {
		server, err := b.locate(ctx)
		if err != nil {
			return nil, err
		}
		req, err := build(server.Endpoint)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+b.opts.APIKey)
		resp, err := server.Client.Do(req)
		if err == nil || ctx.Err() != nil {
			return resp, err
		}
		b.forget(server)
		var dial *dialError
		if retried || !errors.As(err, &dial) {
			return nil, err
		}
	}
}

func (b *bridge) locate(ctx context.Context) (*Server, error) {
	b.mu.Lock()
	server := b.server
	b.mu.Unlock()
	if server != nil {
		return server, nil
	}
	server, err := b.opts.Locator.Locate(ctx)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.server == nil {
		b.server = server
	}
	return b.server, nil
}

// forget makes the bridge locate the server again, unless another request
// did so already.
func (b *bridge) forget(server *Server) {
	b.mu.Lock()
	if b.server == server {
		b.server = nil
	}
	b.mu.Unlock()
	server.Client.CloseIdleConnections()
}

// stop ends the requests and streams of the bridge, and its session.
func (b *bridge) stop() {
	b.cancel()
	b.calls.Wait()
	b.streams.Wait()
	b.mu.Lock()
	session, revision := b.session, b.revision
	b.mu.Unlock()
	if session == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(b.ctx), endSessionTimeout)
	defer cancel()
	resp, err := b.do(ctx, func(endpoint string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set(sessionIDHeader, session)
		req.Header.Set(protocolVersionHeader, revision)
		return req, nil
	})
	if err == nil {
		_ = resp.Body.Close()
	}
}

func (b *bridge) track(id json.RawMessage, cancel context.CancelFunc) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.inflight[string(id)] = cancel
}

func (b *bridge) untrack(id json.RawMessage) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.inflight, string(id))
}

// cancelCall ends the request id that the client cancelled, which on a
// revision without sessions also ends its call on the server.
func (b *bridge) cancelCall(id json.RawMessage) {
	b.mu.Lock()
	cancel := b.inflight[string(id)]
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// fail tells the client that its request msg failed with err: with the
// JSON-RPC reply of the server when err carries one, or with an error of
// its own.
func (b *bridge) fail(msg *message, err error) {
	var reply *replyError
	if errors.As(err, &reply) && repliesTo(reply.body, msg.id) {
		b.writeLine(reply.body)
		return
	}
	b.diagnose("Relaying %s failed: %v", msg.describe(), err)
	if data, marshalErr := json.Marshal(undeliveredReply(msg.id, err)); marshalErr == nil {
		b.writeLine(data)
	}
}

// writeLine writes the message data to the client, on one line.
func (b *bridge) writeLine(data []byte) {
	var line bytes.Buffer
	if err := json.Compact(&line, data); err != nil {
		b.diagnose("Dagu sent a message that is not JSON: %v", err)
		return
	}
	line.WriteByte('\n')
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	_, _ = b.opts.Out.Write(line.Bytes())
}

func (b *bridge) diagnose(format string, args ...any) {
	_, _ = fmt.Fprintf(b.opts.Diagnostics, "dagu mcp: "+format+"\n", args...)
}
