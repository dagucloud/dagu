// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The listener of the MCP gateway of Spec 095 gives the tools of the
// gateway's session of one attempt to the CLI of the attempt. It serves only
// tools, and passes each call to the session, which applies the policy of the
// gateway.

const (
	// maxGatewayRequestBytes bounds the body of one request of the CLI, and
	// maxGatewayHeaderBytes its headers.
	maxGatewayRequestBytes = 1 << 20
	maxGatewayHeaderBytes  = 32 << 10
)

// MCPListener serves the tools of an MCPSession to a CLI on the loopback
// address. It refuses every request that does not carry the secret of the
// attempt.
type MCPListener struct {
	*loopbackServer

	session   *MCPSession
	resultMax int
	// cliInputs are the inputs that a call drops.
	cliInputs []string
	tools     []*mcpsdk.Tool
	server    *mcpsdk.Server
	// log records each admitted call, in its order.
	log *CallLog

	ctx    context.Context
	cancel context.CancelFunc
	// calls tracks the open calls, so that Close returns after their end.
	calls sync.WaitGroup

	closeOnce sync.Once
	closeErr  error
}

// StartMCPListener starts the listener of session on a random free port of
// 127.0.0.1 with a new secret. ctx is the context of the step, and a call
// ends when the listener closes. A result fits resultMax bytes; 0 sets no
// limit. calls records each call that the listener admits, or is nil.
// cliInputs are the inputs that the CLI adds to each tool, which the
// listener drops from each call.
func StartMCPListener(ctx context.Context, session *MCPSession, resultMax int, calls *CallLog, cliInputs []string) (*MCPListener, error) {
	srv, listener, err := listenLoopback("the MCP gateway")
	if err != nil {
		return nil, err
	}
	l := &MCPListener{loopbackServer: srv, session: session, resultMax: resultMax, cliInputs: cliInputs, log: calls, tools: []*mcpsdk.Tool{}}
	for _, tool := range session.offered() {
		l.tools = append(l.tools, &mcpsdk.Tool{
			Name:        tool.Name,
			Description: tool.Tool.Description,
			InputSchema: inputSchema(tool.Tool.InputSchema),
		})
	}
	// The list of tools never changes within the attempt.
	l.server = mcpsdk.NewServer(&mcpsdk.Implementation{Name: agentcli.GatewayServer, Version: "v1"},
		&mcpsdk.ServerOptions{Capabilities: &mcpsdk.ServerCapabilities{Tools: &mcpsdk.ToolCapabilities{}}})
	l.server.AddReceivingMiddleware(l.route)
	l.ctx, l.cancel = context.WithCancel(ctx)
	// A stateless server keeps no session, so a request holds nothing of the
	// listener after its response.
	mcpHandler := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return l.server },
		&mcpsdk.StreamableHTTPOptions{Stateless: true, MaxRequestBodyBytes: maxGatewayRequestBytes})
	l.serve(l.ctx, tooLargeListener{listener}, screenGatewayRequest(l.authenticate(keepRequestContext(mcpHandler))), "the MCP gateway")
	return l, nil
}

// ToolNames lists the tools of the listener in the order of the session.
func (l *MCPListener) ToolNames() []string {
	names := make([]string, 0, len(l.tools))
	for _, tool := range l.tools {
		names = append(names, tool.Name)
	}
	return names
}

// Close stops the listener: it refuses each later request and answers 401 to
// each open request whose response has not started, ends the open calls, and
// closes the listener and the connections. Close returns once no call is open
// and no listener remains. It can run more than once.
func (l *MCPListener) Close() error {
	l.closeOnce.Do(func() {
		l.markClosed()
		l.cancel()
		l.closeErr = l.shutdown()
		l.calls.Wait()
	})
	return l.closeErr
}

// route records the listener as reached, answers initialize, ping, and
// tools/list itself, passes tools/call to the session, and refuses any other
// request, such as one for resources, prompts, completion, or logging (Spec
// 095 Calls). server/discover is the initialize of the newer protocol.
func (l *MCPListener) route(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
	return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
		l.markReached()
		switch method {
		case "tools/list":
			// The SDK sets cacheScope only on the results that it builds, and
			// the list is of this attempt alone, so only its client may cache it.
			return &mcpsdk.ListToolsResult{Tools: l.tools, Cacheable: mcpsdk.Cacheable{CacheScope: "private"}}, nil
		case "tools/call":
			if call, ok := req.(*mcpsdk.CallToolRequest); ok {
				return l.call(ctx, call), nil
			}
		case "initialize", "ping", "server/discover":
			return next(ctx, method, req)
		}
		if strings.HasPrefix(method, "notifications/") {
			return next(ctx, method, req)
		}
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: fmt.Sprintf("the MCP gateway serves only tools, not %q", method)}
	}
}

// call makes one tool call through the session. It ends when the CLI closes
// its HTTP request or the listener closes.
func (l *MCPListener) call(ctx context.Context, req *mcpsdk.CallToolRequest) *mcpsdk.CallToolResult {
	if !l.begin() {
		return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "the MCP gateway is closed"}}, IsError: true}
	}
	defer l.calls.Done()
	l.log.add(agentcli.GatewayServer, req.Params.Name)
	callCtx, cancel := context.WithCancel(l.ctx)
	defer cancel()
	// The SDK detaches the context of a request from its HTTP request, so a
	// call follows the HTTP request itself.
	if httpCtx, ok := ctx.Value(httpRequestKey{}).(context.Context); ok {
		stop := context.AfterFunc(httpCtx, cancel)
		defer stop()
	}
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	text, isError := l.session.CallTool(callCtx, req.Params.Name, withoutInputs(req.Params.Arguments, l.cliInputs), l.resultMax)
	return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: text}}, IsError: isError}
}

// begin admits a call, and reports false once the listener closed. An
// admitted call ends with calls.Done.
func (l *MCPListener) begin() bool {
	l.connMu.Lock()
	defer l.connMu.Unlock()
	if l.closed.Load() {
		return false
	}
	l.calls.Add(1)
	return true
}

// httpRequestKey holds the context of the HTTP request of an MCP request.
type httpRequestKey struct{}

// keepRequestContext keeps the context of each HTTP request as a value, which
// the MCP request that it carries inherits.
func keepRequestContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), httpRequestKey{}, r.Context())))
	})
}

// screenGatewayRequest refuses, before it reads the secret, a request whose
// headers are over maxGatewayHeaderBytes, whose Host is not a loopback name
// or address, or that has an Origin header (Spec 095 Loopback Listener).
func screenGatewayRequest(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case headerBytes(r) > maxGatewayHeaderBytes:
			refuse(w, http.StatusRequestEntityTooLarge, headerTooLargeText)
		case !loopbackHost(r.Host):
			refuse(w, http.StatusForbidden, "forbidden: the Host is not a loopback name or address")
		case len(r.Header.Values("Origin")) > 0:
			refuse(w, http.StatusForbidden, "forbidden: a request with Origin")
		default:
			next.ServeHTTP(w, r)
		}
	})
}

// headerBytes returns the size of the headers of r, Host included, as the
// request wrote them.
func headerBytes(r *http.Request) int {
	size := len("Host: ") + len(r.Host) + len("\r\n")
	for name, values := range r.Header {
		for _, value := range values {
			size += len(name) + len(": ") + len(value) + len("\r\n")
		}
	}
	return size
}

// loopbackHost reports whether host, the Host of a request with or without
// its port, is localhost or a loopback address.
func loopbackHost(host string) bool {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// headerTooLargeText is the text of the answer 413 to headers over the limit.
const headerTooLargeText = "request headers too large"

// netHTTPHeaderTooLarge is the answer that net/http writes on its own to a
// request whose headers pass the MaxHeaderBytes of the server, and
// headerTooLargeAnswer the answer of the listener in its place.
const (
	netHTTPHeaderTooLarge = "HTTP/1.1 431 Request Header Fields Too Large\r\nContent-Type: text/plain; charset=utf-8\r\nConnection: close\r\n\r\n431 Request Header Fields Too Large"
	headerTooLargeAnswer  = "HTTP/1.1 413 Request Entity Too Large\r\nContent-Type: text/plain; charset=utf-8\r\nConnection: close\r\n\r\n" + headerTooLargeText + "\n"
)

// tooLargeListener gives each request with headers over the limit the status
// 413 of Spec 095 Limits, also past the ceiling of the HTTP server, which
// screenGatewayRequest never sees.
type tooLargeListener struct{ net.Listener }

func (l tooLargeListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return tooLargeConn{Conn: conn}, nil
}

// tooLargeConn writes headerTooLargeAnswer in place of netHTTPHeaderTooLarge.
type tooLargeConn struct{ net.Conn }

func (c tooLargeConn) Write(p []byte) (int, error) {
	if string(p) == netHTTPHeaderTooLarge {
		if _, err := io.WriteString(c.Conn, headerTooLargeAnswer); err != nil {
			return 0, err
		}
		return len(p), nil
	}
	return c.Conn.Write(p)
}
