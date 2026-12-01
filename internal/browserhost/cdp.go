// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Package browserhost manages Chrome processes that browser steps keep alive
// between step executions: their durable records, reachability probes, and
// cleanup.
package browserhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// StagehandExtensionName is the name the Stagehand runtime extension reports
// to Chrome.
const StagehandExtensionName = "Stagehand Runtime"

const (
	probeTimeout      = 3 * time.Second
	exitPollInterval  = 100 * time.Millisecond
	cdpReadLimitBytes = 16 << 20
)

// exitTimeout bounds the wait for a browser asked to close to stop
// answering. It is a variable so tests of a browser that never stops can
// shorten it.
var exitTimeout = 5 * time.Second

// ErrExtensionNotFound reports that the connected browser has no enabled
// Stagehand runtime extension.
var ErrExtensionNotFound = errors.New("stagehand runtime extension is not loaded")

// Extension describes an unpacked extension loaded into a browser.
type Extension struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Path    string `json:"path"`
	Enabled bool   `json:"enabled"`
}

// Probe reports whether a browser answers on its DevTools endpoint.
func Probe(ctx context.Context, cdpURL string) error {
	_, err := BrowserID(ctx, cdpURL)
	return err
}

// BrowserID identifies the browser answering at cdpURL. A browser started
// later on the same address has another identity. The error wraps
// ErrUnreachable when nothing accepts connections there.
func BrowserID(ctx context.Context, cdpURL string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	return browserWebSocketURL(ctx, cdpURL)
}

// Version is what a browser reports about itself.
type Version struct {
	// Product names the browser and its version, such as
	// Chrome/155.0.8059.80, whatever user agent the browser was given.
	Product string
	// UserAgent is the user agent the browser's pages send.
	UserAgent string
}

// BrowserVersion reports what the browser at cdpURL says about itself. The
// error wraps ErrUnreachable when nothing accepts connections there.
func BrowserVersion(ctx context.Context, cdpURL string) (Version, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	version, err := readVersion(ctx, cdpURL)
	if err != nil {
		return Version{}, err
	}
	if version.Browser == "" || version.UserAgent == "" {
		return Version{}, errors.New("browser DevTools endpoint did not report its product and user agent")
	}
	return Version{Product: version.Browser, UserAgent: version.UserAgent}, nil
}

// StagehandExtension returns the enabled Stagehand runtime extension loaded
// into the browser at cdpURL.
func StagehandExtension(ctx context.Context, cdpURL string) (Extension, error) {
	var response struct {
		Extensions []Extension `json:"extensions"`
	}
	if err := call(ctx, cdpURL, "Extensions.getExtensions", map[string]any{}, &response); err != nil {
		return Extension{}, err
	}
	for _, extension := range response.Extensions {
		if extension.Name == StagehandExtensionName && extension.Enabled {
			return extension, nil
		}
	}
	return Extension{}, ErrExtensionNotFound
}

// BrowserProcessID returns the process ID of the browser at cdpURL.
func BrowserProcessID(ctx context.Context, cdpURL string) (int, error) {
	var response struct {
		ProcessInfo []struct {
			Type string `json:"type"`
			ID   int    `json:"id"`
		} `json:"processInfo"`
	}
	if err := call(ctx, cdpURL, "SystemInfo.getProcessInfo", map[string]any{}, &response); err != nil {
		return 0, err
	}
	for _, process := range response.ProcessInfo {
		if process.Type == "browser" && process.ID > 0 {
			return process.ID, nil
		}
	}
	return 0, errors.New("browser process not reported")
}

// UsesProfile reports whether the browser at cdpURL was started with dir as
// its user data directory. Each launch uses its own directory, so a match
// identifies the browser that launch started.
func UsesProfile(ctx context.Context, cdpURL, dir string) (bool, error) {
	var info struct {
		CommandLine string `json:"commandLine"`
	}
	if err := call(ctx, cdpURL, "SystemInfo.getInfo", map[string]any{}, &info); err != nil {
		return false, err
	}
	return passesProfile(info.CommandLine, dir), nil
}

// passesProfile reports whether commandLine passes dir as the user data
// directory. On Windows, Chromium quotes a switch value that holds a space,
// tab, backslash, or quote, as every Windows path does.
func passesProfile(commandLine, dir string) bool {
	for _, flag := range []string{"--user-data-dir=" + dir, "--user-data-dir=" + quoteArgv(dir)} {
		rest := commandLine
		for {
			i := strings.Index(rest, flag)
			if i < 0 {
				break
			}
			rest = rest[i+len(flag):]
			// A longer path that starts with dir names another directory.
			if rest == "" || rest[0] == ' ' || rest[0] == '"' {
				return true
			}
		}
	}
	return false
}

// quoteArgv quotes s as Chromium quotes a command-line value on Windows, for
// CommandLineToArgvW to read back: backslashes before a quote or the closing
// quote are doubled, and a quote is escaped.
func quoteArgv(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	backslashes := 0
	for _, r := range s {
		switch r {
		case '\\':
			backslashes++
			continue
		case '"':
			b.WriteString(strings.Repeat(`\`, 2*backslashes+1))
		default:
			b.WriteString(strings.Repeat(`\`, backslashes))
		}
		backslashes = 0
		b.WriteRune(r)
	}
	b.WriteString(strings.Repeat(`\`, 2*backslashes))
	b.WriteByte('"')
	return b.String()
}

// CloseBrowser asks the browser at cdpURL to exit. A browser that no longer
// answers is treated as already closed.
func CloseBrowser(ctx context.Context, cdpURL string) error {
	err := call(ctx, cdpURL, "Browser.close", map[string]any{}, nil)
	if errors.Is(err, ErrUnreachable) {
		return nil
	}
	// The browser often exits before it acknowledges the command.
	if waitForExit(ctx, cdpURL) {
		return nil
	}
	if err == nil {
		err = errors.New("browser did not exit after Browser.close")
	}
	return err
}

// waitForExit reports whether the browser at cdpURL stops accepting
// connections within exitTimeout. It outlives ctx, because a caller that
// stopped waiting for the close still needs its outcome.
func waitForExit(ctx context.Context, cdpURL string) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), exitTimeout)
	defer cancel()
	for {
		if errors.Is(Probe(ctx, cdpURL), ErrUnreachable) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(exitPollInterval):
		}
	}
}

// ErrUnreachable reports that nothing accepts connections at a browser's
// DevTools address, so the browser is no longer running.
var ErrUnreachable = errors.New("browser is not running")

// classifyDialError marks a refused connection as ErrUnreachable. Timeouts
// and other failures leave the browser's state unknown.
func classifyDialError(err error) error {
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" && !opErr.Timeout() {
		return fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	return err
}

// devToolsVersion is what a browser's DevTools endpoint reports about it.
type devToolsVersion struct {
	Browser              string `json:"Browser"`
	UserAgent            string `json:"User-Agent"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

func readVersion(ctx context.Context, cdpURL string) (devToolsVersion, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(cdpURL, "/")+"/json/version", nil)
	if err != nil {
		return devToolsVersion{}, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return devToolsVersion{}, classifyDialError(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return devToolsVersion{}, fmt.Errorf("browser DevTools endpoint returned %s", response.Status)
	}
	var version devToolsVersion
	if err := json.NewDecoder(response.Body).Decode(&version); err != nil {
		return devToolsVersion{}, fmt.Errorf("decode browser DevTools version: %w", err)
	}
	return version, nil
}

func browserWebSocketURL(ctx context.Context, cdpURL string) (string, error) {
	version, err := readVersion(ctx, cdpURL)
	if err != nil {
		return "", err
	}
	if version.WebSocketDebuggerURL == "" {
		return "", errors.New("browser DevTools endpoint did not report a WebSocket URL")
	}
	return version.WebSocketDebuggerURL, nil
}

// dialBrowser opens a browser-level DevTools connection.
func dialBrowser(ctx context.Context, cdpURL string) (*websocket.Conn, error) {
	webSocketURL, err := browserWebSocketURL(ctx, cdpURL)
	if err != nil {
		return nil, err
	}
	conn, response, err := websocket.Dial(ctx, webSocketURL, nil)
	if response != nil && response.Body != nil {
		_ = response.Body.Close()
	}
	if err != nil {
		return nil, classifyDialError(err)
	}
	conn.SetReadLimit(cdpReadLimitBytes)
	return conn, nil
}

// call sends one browser-level DevTools command and decodes its result.
func call(ctx context.Context, cdpURL, method string, params, result any) error {
	conn, err := dialBrowser(ctx, cdpURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.CloseNow() }()

	const requestID = 1
	message, err := json.Marshal(map[string]any{"id": requestID, "method": method, "params": params})
	if err != nil {
		return err
	}
	if err := conn.Write(ctx, websocket.MessageText, message); err != nil {
		return err
	}
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		var response struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(data, &response); err != nil || response.ID != requestID {
			continue
		}
		if response.Error != nil {
			return fmt.Errorf("%s: %s", method, response.Error.Message)
		}
		if result == nil {
			return nil
		}
		return json.Unmarshal(response.Result, result)
	}
}

// cdpMessage is a command reply or an event read from a DevTools connection.
type cdpMessage struct {
	ID        int64           `json:"id"`
	SessionID string          `json:"sessionId"`
	Method    string          `json:"method"`
	Params    json.RawMessage `json:"params"`
	Error     *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// autoAttachParams makes Target.setAutoAttach attach the connection to every
// target, existing and future, without pausing them.
func autoAttachParams() map[string]any {
	return map[string]any{"autoAttach": true, "waitForDebuggerOnStart": false, "flatten": true}
}

// writeCommand sends one command on conn, to a target session when sessionID
// is set.
func writeCommand(ctx context.Context, conn *websocket.Conn, id int64, sessionID, method string, params map[string]any) error {
	message := map[string]any{"id": id, "method": method, "params": params}
	if sessionID != "" {
		message["sessionId"] = sessionID
	}
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	return conn.Write(ctx, websocket.MessageText, data)
}
