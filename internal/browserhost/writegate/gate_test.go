// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package writegate_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/dagucloud/dagu/v2/internal/browserhost"
	"github.com/dagucloud/dagu/v2/internal/browserhost/writegate"
	"github.com/dagucloud/dagu/v2/internal/test/chrometest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// site serves the pages the tests drive and counts the writes it receives
// by path.
type site struct {
	URL    string
	mu     sync.Mutex
	writes map[string]int
	reads  map[string]int
	socket atomic.Int64
}

const sitePage = `<!doctype html><html><head><title>Ledger</title><script>
function post(path, opts) { return fetch(path, Object.assign({method: 'POST', body: 'amount=1000'}, opts || {})).then(r => 'ok ' + r.status, e => 'error ' + e); }
function socket() { return new Promise(res => { const s = new WebSocket(location.origin.replace('http', 'ws') + '/ws'); s.onopen = () => res('open'); s.onerror = () => res('error'); setTimeout(() => res('timeout'), 3000); }); }
</script></head><body><h1>Ledger</h1>
<form id="form" method="post" action="/w/form"><input name="title" value="hello"></form></body></html>`

// siteFrames shows a menu frame whose forms load the body frame, as a
// frameset site moves between its pages.
const siteFrames = `<!doctype html><html><head><title>Frames</title></head>
<frameset cols="30%,70%"><frame name="menu" src="/menu"><frame name="body" src="/"></frameset></html>`

const siteMenu = `<!doctype html><html><head><title>Menu</title></head><body>
<form id="form" method="post" action="/w/frame" target="body"><input name="title" value="next"></form>
<form id="read" method="get" action="/w/menu" target="body"><input name="title" value="next"></form></body></html>`

const siteIframe = `<!doctype html><html><head><title>Outer</title></head><body><iframe name="inner" src="/"></iframe></body></html>`

const siteWorker = `fetch('/w/worker', {method: 'POST', body: 'x'}).then(r => postMessage('ok ' + r.status), e => postMessage('error ' + e));`

// siteStartWorker opens a socket in its first statement.
const siteStartWorker = `new WebSocket(location.origin.replace('http', 'ws') + '/ws?from=start');
self.addEventListener('install', () => self.skipWaiting());`

const siteServiceWorker = `self.addEventListener('install', e => self.skipWaiting());
self.addEventListener('activate', e => e.waitUntil(clients.claim()));
self.addEventListener('message', e => e.waitUntil((async () => {
  const s = new WebSocket(location.origin.replace('http', 'ws') + '/ws?from=sw');
  const opened = await new Promise(res => { s.onopen = () => res('open'); s.onerror = () => res('error'); setTimeout(() => res('timeout'), 3000); });
  const write = await fetch('/w/service-worker', {method: 'POST', body: 'x'}).then(r => 'ok ' + r.status, e => 'error ' + e);
  e.source.postMessage(opened + ' ' + write);
})()));`

func startSite(t *testing.T) *site {
	t.Helper()
	s, stop := serveSite(t)
	t.Cleanup(stop)
	return s
}

// serveSite starts a site and returns it with the function that stops it.
func serveSite(t *testing.T) (*site, func()) {
	t.Helper()
	s := &site{writes: map[string]int{}, reads: map[string]int{}}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	s.URL = "http://" + listener.Addr().String()
	server := &http.Server{Handler: http.HandlerFunc(s.serve), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	return s, func() { _ = server.Close() }
}

func (s *site) serve(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	switch {
	case r.URL.Path == "/ws":
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		s.socket.Add(1)
		_ = conn.CloseNow()
		return
	case strings.HasPrefix(r.URL.Path, "/w/"):
		s.mu.Lock()
		if writegate.IsWrite(r.Method) {
			s.writes[r.URL.Path]++
		} else {
			s.reads[r.URL.Path]++
		}
		s.mu.Unlock()
		if r.URL.Path == "/w/stream" {
			// The stream stays open until the site closes, as a page's event
			// stream does.
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: hi\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	case r.URL.Path == "/worker.js":
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = io.WriteString(w, siteWorker)
	case r.URL.Path == "/sw.js":
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = io.WriteString(w, siteServiceWorker)
	case r.URL.Path == "/sw-start.js":
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = io.WriteString(w, siteStartWorker)
	default:
		page, ok := map[string]string{"/frames": siteFrames, "/menu": siteMenu, "/iframe": siteIframe}[r.URL.Path]
		if !ok {
			page = sitePage
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, page)
	}
}

func (s *site) written() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]int{}
	maps.Copy(out, s.writes)
	return out
}

// browser is a headless Chrome started for a test, as the browser runtime
// starts one: unpacked extensions may be loaded over DevTools.
type browser struct {
	cmd     *exec.Cmd
	cdpURL  string
	profile string
	// ended is closed once the browser process has exited.
	ended <-chan struct{}
}

func startBrowser(t *testing.T) *browser {
	t.Helper()
	return startBrowserOn(t, profileDir(t))
}

// profileDir returns a new browser profile directory. The browser's helper
// processes can write to it for a moment after the browser is ended, so it
// is removed with retries; call it before starting the browser, so it is
// removed after.
func profileDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "writegate-profile-")
	require.NoError(t, err)
	t.Cleanup(func() {
		for range 50 {
			if os.RemoveAll(dir) == nil {
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
	})
	return dir
}

// startupSlot lets one test browser start at a time: parallel Chrome
// startups on a loaded CI host can together outlast the wait for DevTools.
var startupSlot = make(chan struct{}, 1)

// browserSlots bounds how many tests drive a browser at once. Every running
// browser competes for the host's CPU, and on a small CI host enough of them
// together slow a gate's startup past its deadline.
var browserSlots = make(chan struct{}, 2)

// slotHolders records the tests that hold a browser slot, so a test that
// starts another browser after closing its first does not wait on itself.
var slotHolders sync.Map

// holdBrowserSlot takes a browser slot for the test until it ends.
func holdBrowserSlot(t *testing.T) {
	t.Helper()
	if _, held := slotHolders.LoadOrStore(t, struct{}{}); held {
		return
	}
	browserSlots <- struct{}{}
	t.Cleanup(func() {
		<-browserSlots
		slotHolders.Delete(t)
	})
}

// startBrowserOn starts the browser on the profile directory. The browser
// chooses its DevTools port and writes it to the profile, so no other
// process can take the port between choosing and listening.
func startBrowserOn(t *testing.T, profile string) *browser {
	t.Helper()
	path := chrometest.Require(t)
	holdBrowserSlot(t)
	startupSlot <- struct{}{}
	defer func() { <-startupSlot }()
	activePort := filepath.Join(profile, "DevToolsActivePort")
	// A profile used before still names the port of the browser that used it.
	if err := os.Remove(activePort); !errors.Is(err, os.ErrNotExist) {
		require.NoError(t, err)
	}
	// The backgrounding flags match the browser runtime's launch. Without
	// them, the hidden tab a gate probes its socket rule in runs at
	// background priority, which a busy Windows host can starve past the
	// gate's startup deadline.
	cmd := exec.Command(path, "--headless", "--no-sandbox", "--no-first-run", "--no-default-browser-check",
		"--enable-unsafe-extension-debugging", "--remote-allow-origins=*", "--password-store=basic", "--use-mock-keychain",
		"--disable-renderer-backgrounding", "--disable-background-timer-throttling", "--disable-backgrounding-occluded-windows",
		"--remote-debugging-port=0", "--user-data-dir="+profile, "about:blank")
	var out output
	cmd.Stdout, cmd.Stderr = &out, &out
	require.NoError(t, cmd.Start())
	ended := make(chan struct{})
	var endState *os.ProcessState
	go func() {
		endState, _ = cmd.Process.Wait()
		close(ended)
	}()
	// Empty until the browser answers on DevTools.
	var cdpURL string
	t.Cleanup(func() { endBrowser(cmd, cdpURL, ended) })
	cdpURL = waitForDevTools(t, activePort, &out, ended, func() *os.ProcessState { return endState })
	return &browser{cmd: cmd, cdpURL: cdpURL, profile: profile, ended: ended}
}

// browserExitLimit is how long a browser asked to exit has before it is
// killed.
const browserExitLimit = 10 * time.Second

// endBrowser asks the browser at cdpURL to exit and waits for it, killing it
// only when it does not exit in time or never answered on DevTools. On
// macOS a killed Chrome leaves behind the copy of itself it runs from.
func endBrowser(cmd *exec.Cmd, cdpURL string, ended <-chan struct{}) {
	if cdpURL != "" {
		ctx, cancel := context.WithTimeout(context.Background(), browserExitLimit)
		defer cancel()
		_ = browserhost.CloseBrowser(ctx, cdpURL)
		select {
		case <-ended:
			return
		case <-ctx.Done():
		}
	}
	_ = cmd.Process.Kill()
	<-ended
}

// browserStartLimit only guards against a browser that hangs, as no test here
// is about how fast a browser starts. The first browser on a loaded CI host
// can take long, loading its files from a cold disk.
const browserStartLimit = 2 * time.Minute

// waitForDevTools returns the address where the browser answers on DevTools.
// A browser that ended never will, so the wait stops at once. Chrome prints
// nothing on Windows, so a failure says how far the browser came.
func waitForDevTools(t *testing.T, activePort string, out *output, ended <-chan struct{}, endState func() *os.ProcessState) string {
	t.Helper()
	limit := time.After(browserStartLimit)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		data, err := os.ReadFile(activePort) //nolint:gosec // the test's own profile
		port, _, _ := strings.Cut(string(data), "\n")
		if err == nil && port != "" {
			address := "http://127.0.0.1:" + port
			if err = browserhost.Probe(t.Context(), address); err == nil {
				return address
			}
		}
		select {
		case <-ended:
			t.Fatalf("the browser ended before it answered on DevTools (%v); last check: %v; it printed:\n%s", endState(), err, out.String())
		case <-limit:
			t.Fatalf("the browser did not answer on DevTools in %v; last check: %v; it printed:\n%s", browserStartLimit, err, out.String())
		case <-tick.C:
		}
	}
}

// output keeps what a browser prints, to show when it does not start.
type output struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

// guardIn runs a gate in mode on the browser until the test ends, and
// returns where its controls are.
func guardIn(t *testing.T, b *browser, mode string, policy writegate.Policy, secrets map[string]string) (string, context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	readyCh := make(chan writegate.Ready, 1)
	done := make(chan error, 1)
	token := "test-token"
	go func() {
		done <- writegate.Serve(ctx, writegate.Config{
			Token: token, CDPURL: b.cdpURL, Mode: mode, Policy: policy, Secrets: secrets,
			ExtensionDir: filepath.Join(b.profile, "DaguWriteGate"),
		}, func(r writegate.Ready) { readyCh <- r })
	}()
	t.Cleanup(cancel)
	// The gate bounds its own startup, waiting up to 30 seconds for the
	// browser to apply its socket rule, and reports why it failed. This
	// longer wait only guards against a hang, so the gate's own error is
	// what a slow start shows.
	select {
	case r := <-readyCh:
		return fmt.Sprintf("http://127.0.0.1:%d/%s", r.Port, token), cancel, done
	case err := <-done:
		t.Fatalf("the gate did not start: %v", err)
	case <-time.After(2 * time.Minute):
		t.Fatal("the gate did not start in time")
	}
	return "", cancel, done
}

// page is a DevTools session on the browser's first page.
type page struct {
	t      *testing.T
	conn   *websocket.Conn
	target string
	sid    string
	next   int64
	mu     sync.Mutex
	// seen are the methods of the page's events read while waiting for a
	// reply, so a wait for an event that came first still sees it.
	seen []string
}

func openPage(t *testing.T, b *browser) *page {
	t.Helper()
	wsURL, err := browserhost.BrowserID(t.Context(), b.cdpURL)
	require.NoError(t, err)
	conn, response, err := websocket.Dial(t.Context(), wsURL, nil)
	if response != nil && response.Body != nil {
		_ = response.Body.Close()
	}
	require.NoError(t, err)
	conn.SetReadLimit(-1)
	t.Cleanup(func() { _ = conn.CloseNow() })
	p := &page{t: t, conn: conn}
	// The test opens a page of its own: a blank page the browser started
	// with can still be replaced while the browser starts.
	var created struct {
		TargetID string `json:"targetId"`
	}
	p.call("", "Target.createTarget", map[string]any{"url": "about:blank"}, &created)
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	p.call("", "Target.attachToTarget", map[string]any{"targetId": created.TargetID, "flatten": true}, &attached)
	p.target, p.sid = created.TargetID, attached.SessionID
	return p
}

func (p *page) call(sid, method string, params map[string]any, result any) {
	p.t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.next++
	command := map[string]any{"id": p.next, "method": method, "params": params}
	if params == nil {
		command["params"] = map[string]any{}
	}
	if sid != "" {
		command["sessionId"] = sid
	}
	data, _ := json.Marshal(command)
	ctx, cancel := context.WithTimeout(p.t.Context(), time.Minute)
	defer cancel()
	require.NoError(p.t, p.conn.Write(ctx, websocket.MessageText, data))
	for {
		_, data, err := p.conn.Read(ctx)
		require.NoError(p.t, err, method)
		var m struct {
			ID        int64           `json:"id"`
			Method    string          `json:"method"`
			SessionID string          `json:"sessionId"`
			Result    json.RawMessage `json:"result"`
			Error     *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		if m.Method != "" && m.SessionID == p.sid {
			p.seen = append(p.seen, m.Method)
		}
		if m.ID != p.next {
			continue
		}
		require.Nil(p.t, m.Error, "%s: %v", method, m.Error)
		if result != nil {
			require.NoError(p.t, json.Unmarshal(m.Result, result))
		}
		return
	}
}

// eval runs an expression in the page and returns its value as text.
func (p *page) eval(expression string) string {
	p.t.Helper()
	var r struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
	}
	p.call(p.sid, "Runtime.evaluate", map[string]any{"expression": expression, "awaitPromise": true, "returnByValue": true}, &r)
	return fmt.Sprint(r.Result.Value)
}

// goTo loads url and waits until its document is ready.
func (p *page) goTo(url string) {
	p.t.Helper()
	p.call(p.sid, "Page.navigate", map[string]any{"url": url}, nil)
	require.Eventually(p.t, func() bool {
		return p.eval(`location.href === `+quote(url)+` && document.readyState === 'complete'`) == "true"
	}, 30*time.Second, 50*time.Millisecond)
}

// load runs statement, which starts a page load in the page or one of its
// frames, and returns once the load ended, whether or not a document
// loaded.
func (p *page) load(statement string) {
	p.t.Helper()
	p.awaitLoad(func() { p.eval(statement + `; 1`) })
}

// navigate asks the browser to load url in the page, as a goto does, and
// returns once the load ended, whether or not a document loaded.
func (p *page) navigate(url string) {
	p.t.Helper()
	p.awaitLoad(func() { p.call(p.sid, "Page.navigate", map[string]any{"url": url}, nil) })
}

// awaitLoad runs start, which starts a page load, and returns once the load
// ended.
func (p *page) awaitLoad(start func()) {
	p.t.Helper()
	p.call(p.sid, "Page.enable", nil, nil)
	p.mu.Lock()
	p.seen = nil
	p.mu.Unlock()
	start()
	p.await("Page.frameStoppedLoading")
}

// submit submits the form with ID form that frame, an expression such as
// window or frames.menu, shows, and returns once the load it started
// ended.
func (p *page) submit(frame, form string) {
	p.t.Helper()
	p.load(frame + `.document.getElementById(` + quote(form) + `).submit()`)
}

// await returns once the page sent an event of method.
func (p *page) await(method string) {
	p.t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	ctx, cancel := context.WithTimeout(p.t.Context(), 30*time.Second)
	defer cancel()
	for !slices.Contains(p.seen, method) {
		_, data, err := p.conn.Read(ctx)
		require.NoError(p.t, err, "waiting for %s", method)
		var m struct {
			Method    string `json:"method"`
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(data, &m) == nil && m.Method != "" && m.SessionID == p.sid {
			p.seen = append(p.seen, m.Method)
		}
	}
}

func quote(s string) string {
	data, _ := json.Marshal(s)
	return string(data)
}

func events(t *testing.T, controls string) []writegate.Event {
	t.Helper()
	return eventsAfter(t, controls, 0)
}

// eventsAfter returns the events the gate kept after the one numbered seq.
func eventsAfter(t *testing.T, controls string, seq int64) []writegate.Event {
	t.Helper()
	list, err := writegate.Events(t.Context(), controls, seq)
	require.NoError(t, err)
	return list
}

func find(list []writegate.Event, path string) (writegate.Event, bool) {
	for _, e := range list {
		if strings.Contains(e.URL, path) {
			return e, true
		}
	}
	return writegate.Event{}, false
}

// sharedGate is a browser whose writes one gate decides, which the cases of
// a test drive in turn, each on a site and a page of its own. Starting a
// browser and its gate takes far longer than a case, so cases that need the
// same gate share one.
type sharedGate struct {
	owner    *testing.T
	browser  *browser
	controls string
}

// shareGate starts a browser and a gate in mode on it until the test ends.
func shareGate(t *testing.T, mode string, policy writegate.Policy, secrets map[string]string) *sharedGate {
	t.Helper()
	b := startBrowser(t)
	controls, _, _ := guardIn(t, b, mode, policy, secrets)
	return &sharedGate{owner: t, browser: b, controls: controls}
}

// turn is a case's share of a shared gate: the events the gate keeps from
// the case's start on.
type turn struct {
	controls string
	since    int64
}

// take starts a case: a site and a page of its own, and its turn. Once the
// case ends, its page closes and the gate is left as the case found it,
// with no person and no operation. The site runs until the test sharing the
// gate ends, so a later case's site cannot take its address, and with it
// the service workers the browser keeps for that address.
func (g *sharedGate) take(t *testing.T) (*site, *page, *turn) {
	t.Helper()
	s, stop := serveSite(t)
	g.owner.Cleanup(stop)
	var since int64
	if list := events(t, g.controls); len(list) > 0 {
		since = list[len(list)-1].Seq
	}
	p := openPage(t, g.browser)
	t.Cleanup(func() {
		ctx := context.Background()
		assert.NoError(t, closeTarget(ctx, g.browser, p.target))
		assert.NoError(t, writegate.SetPerson(ctx, g.controls, false))
		assert.NoError(t, writegate.End(ctx, g.controls))
	})
	return s, p, &turn{controls: g.controls, since: since}
}

// events returns the events the gate kept since the case started.
func (tn *turn) events(t *testing.T) []writegate.Event {
	t.Helper()
	return eventsAfter(t, tn.controls, tn.since)
}

// closeTarget closes a page of the browser.
func closeTarget(ctx context.Context, b *browser, target string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, b.cdpURL+"/json/close/"+target, nil)
	if err != nil {
		return err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("close page %s: %s", target, response.Status)
	}
	return nil
}

// rehearsalPolicy holds the rules of the rehearsal cases that need one. Each
// rule names a path no other case uses.
var rehearsalPolicy = writegate.Policy{
	SignIn: []writegate.Rule{{Host: "127.0.0.1", Path: "/w/session", Secret: "PORTAL_PASSWORD"}},
	Writes: []writegate.Rule{{Host: "127.0.0.1", Path: "/w/delete"}},
}

// Cases of a gate in mode rehearse, which share one browser and gate.
func TestGateRehearses(t *testing.T) {
	t.Parallel()

	g := shareGate(t, writegate.ModeRehearse, rehearsalPolicy, map[string]string{"PORTAL_PASSWORD": "s3cret pw"})
	for _, tc := range []struct {
		name string
		run  func(*testing.T, *sharedGate)
	}{
		{"BlocksWritesItRehearses", blocksWritesItRehearses},
		{"HoldsAFormOnItsPage", holdsAFormOnItsPage},
		{"LoadsAFormThatReads", loadsAFormThatReads},
		{"HoldsALoadWhoeverStartsIt", holdsALoadWhoeverStartsIt},
		{"SendsSignInAndWhatAPersonDoes", sendsSignInAndWhatAPersonDoes},
		{"RefusesSockets", refusesSockets},
		{"SeesASocketAWorkerOpensAtStart", seesASocketAWorkerOpensAtStart},
		{"CutsLargeBodies", cutsLargeBodies},
		{"LetsAStreamedAnswerThrough", letsAStreamedAnswerThrough},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.run(t, g) })
	}
}

func blocksWritesItRehearses(t *testing.T, g *sharedGate) {
	s, p, tn := g.take(t)
	p.goTo(s.URL + "/")

	assert.Contains(t, p.eval(`post('/w/fetch', {headers: {'Content-Type': 'application/x-www-form-urlencoded'}, body: 'amount=1000&password=hunter2'})`), "error")
	assert.Equal(t, "ok 200", p.eval(`fetch('/w/read').then(r => 'ok ' + r.status)`))
	assert.Equal(t, "true", p.eval(`navigator.sendBeacon('/w/beacon', 'x')`))
	assert.Contains(t, p.eval(`new Promise(res => { const w = new Worker('/worker.js'); w.onmessage = e => res(e.data); })`), "error")
	p.submit("window", "form")

	assert.Empty(t, s.written(), "no write reaches the site")
	list := tn.events(t)
	fetchWrite, ok := find(list, "/w/fetch")
	require.True(t, ok, "%+v", list)
	assert.Equal(t, writegate.ClassWrite, fetchWrite.Class)
	assert.Equal(t, writegate.OutcomeBlocked, fetchWrite.Outcome)
	assert.True(t, fetchWrite.Consequential())
	assert.Equal(t, []string{"amount", "password"}, fetchWrite.Fields)
	assert.NotContains(t, fetchWrite.Body, "hunter2")
	assert.Contains(t, fetchWrite.Body, "amount=1000")
	assert.Equal(t, "POST "+s.URL+"/w/fetch? {amount,password}", fetchWrite.Signature)
	beacon, ok := find(list, "/w/beacon")
	require.True(t, ok)
	assert.Equal(t, writegate.ClassNoise, beacon.Class)
	assert.False(t, beacon.Consequential())
	worker, ok := find(list, "/w/worker")
	require.True(t, ok)
	assert.True(t, worker.Consequential())
	form, ok := find(list, "/w/form")
	require.True(t, ok)
	assert.Equal(t, "Document", form.ResourceType)
	_, read := find(list, "/w/read")
	assert.False(t, read, "a read is not an event")
}

// A form the gate holds leaves the page as the person filled it in,
// whichever frame the form loads, so the page shows what waits to be sent
// and the same form can send it once allowed.
func holdsAFormOnItsPage(t *testing.T, g *sharedGate) {
	for _, tc := range []struct {
		name, path string
		// form is the frame the form is in, shown the frame it loads, and
		// write the path it posts to.
		form, shown, write string
	}{
		{name: "page", path: "/", form: "window", shown: "window", write: "/w/form"},
		{name: "frameset", path: "/frames", form: "frames.menu", shown: "frames.body", write: "/w/frame"},
		{name: "iframe", path: "/iframe", form: "frames.inner", shown: "frames.inner", write: "/w/form"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, p, tn := g.take(t)
			p.goTo(s.URL + tc.path)
			// The form and the frame it loads are both filled in, and both
			// stay so.
			frames := []string{tc.form, tc.shown}
			field := func(frame string) string { return frame + `.document.querySelector('[name=title]').value` }
			for _, frame := range frames {
				p.eval(field(frame) + ` = 'filled in'; 1`)
			}
			p.submit(tc.form, "form")

			assert.Equal(t, s.URL+"/", p.eval(tc.shown+`.location.href`))
			for _, frame := range frames {
				assert.Equal(t, "filled in", p.eval(field(frame)), frame)
			}
			assert.Empty(t, s.written())
			held, ok := find(tn.events(t), tc.write)
			require.True(t, ok)
			assert.Equal(t, writegate.OutcomeBlocked, held.Outcome)
			assert.Equal(t, "Document", held.ResourceType)
		})
	}
}

// A form that reads loads its page in the frame it names, as any read does.
func loadsAFormThatReads(t *testing.T, g *sharedGate) {
	s, p, tn := g.take(t)
	p.goTo(s.URL + "/frames")
	p.submit("frames.menu", "read")

	assert.Equal(t, s.URL+"/w/menu?title=next", p.eval(`frames.body.location.href`))
	_, ok := find(tn.events(t), "/w/menu")
	assert.False(t, ok, "a read is not an event")
}

// A load of an address the policy declares a write keeps the page, as a
// form does, whoever starts it: a link the page follows, with or without
// the page's address as its Referer, or the browser asked for the address,
// as a goto does.
func holdsALoadWhoeverStartsIt(t *testing.T, g *sharedGate) {
	s, p, tn := g.take(t)
	p.goTo(s.URL + "/")

	p.load(`location.href = '/w/delete'`)
	assert.Equal(t, s.URL+"/", p.eval(`location.href`))
	// A link that withholds the page's address names no Referer.
	p.load(`const a = document.createElement('a'); a.href = '/w/delete'; a.rel = 'noreferrer'; document.body.append(a); a.click()`)
	assert.Equal(t, s.URL+"/", p.eval(`location.href`))
	p.navigate(s.URL + "/w/delete")
	assert.Equal(t, s.URL+"/", p.eval(`location.href`))

	var outcomes []string
	for _, e := range tn.events(t) {
		outcomes = append(outcomes, strings.TrimPrefix(e.URL, s.URL)+" "+e.Outcome)
	}
	assert.Equal(t, []string{"/w/delete blocked", "/w/delete blocked", "/w/delete blocked"}, outcomes)
}

func sendsSignInAndWhatAPersonDoes(t *testing.T, g *sharedGate) {
	s, p, tn := g.take(t)
	p.goTo(s.URL + "/")

	assert.Equal(t, "ok 200", p.eval(`post('/w/session', {body: 'user=a&password=s3cret+pw'})`))
	assert.Contains(t, p.eval(`post('/w/session', {body: 'user=a&password=guess'})`), "error", "a sign-in without the secret is a write")
	require.NoError(t, writegate.SetPerson(t.Context(), tn.controls, true))
	assert.Equal(t, "ok 200", p.eval(`post('/w/person')`))
	require.NoError(t, writegate.SetPerson(t.Context(), tn.controls, false))
	assert.Contains(t, p.eval(`post('/w/after')`), "error")

	assert.Equal(t, map[string]int{"/w/session": 1, "/w/person": 1}, s.written())
	var classes []string
	for _, e := range tn.events(t) {
		classes = append(classes, e.Class+" "+e.Outcome)
		assert.NotContains(t, e.Body, "s3cret")
	}
	assert.Equal(t, []string{"sign_in sent", "write blocked", "person sent", "write blocked"}, classes)
}

func refusesSockets(t *testing.T, g *sharedGate) {
	s, p, tn := g.take(t)
	p.goTo(s.URL + "/")

	assert.Equal(t, "error", p.eval(`socket()`))
	assert.Zero(t, s.socket.Load(), "a page's socket is refused")

	// A service worker opens its socket past the extension's rule, so the
	// gate reports it.
	reply := p.eval(`(async () => {
  await navigator.serviceWorker.register('/sw.js');
  await navigator.serviceWorker.ready;
  if (!navigator.serviceWorker.controller) await new Promise(res => navigator.serviceWorker.addEventListener('controllerchange', res, {once: true}));
  return await new Promise(res => { navigator.serviceWorker.addEventListener('message', e => res(e.data), {once: true}); navigator.serviceWorker.controller.postMessage('go'); });
})()`)
	assert.Contains(t, reply, "error", "the service worker's write is blocked: %s", reply)
	assert.Empty(t, s.written())
	require.Eventually(t, func() bool {
		_, ok := find(tn.events(t), "/ws?from=sw")
		return ok
	}, 5*time.Second, 50*time.Millisecond)
	socket, _ := find(tn.events(t), "/ws?from=sw")
	assert.Equal(t, writegate.KindSocket, socket.Kind)
	assert.Equal(t, "service_worker", socket.Target)
}

// A service worker waits for the gate to watch it, so a socket it opens in
// its first statement is reported.
func seesASocketAWorkerOpensAtStart(t *testing.T, g *sharedGate) {
	s, p, tn := g.take(t)
	p.goTo(s.URL + "/")

	p.eval(`navigator.serviceWorker.register('/sw-start.js').then(() => navigator.serviceWorker.ready).then(() => 'ready')`)
	require.Eventually(t, func() bool {
		_, ok := find(tn.events(t), "/ws?from=start")
		return ok
	}, 10*time.Second, 50*time.Millisecond)
	socket, _ := find(tn.events(t), "/ws?from=start")
	assert.Equal(t, writegate.KindSocket, socket.Kind)
}

func cutsLargeBodies(t *testing.T, g *sharedGate) {
	s, p, tn := g.take(t)
	p.goTo(s.URL + "/")

	// Its message is several times the 16 MiB a capped connection reads.
	assert.Contains(t, p.eval(`post('/w/large', {body: new Blob(['x'.repeat(20 << 20)])})`), "error")
	assert.Contains(t, p.eval(`post('/w/next')`), "error", "the gate still decides after a large body")
	assert.Empty(t, s.written())
	large, ok := find(tn.events(t), "/w/large")
	require.True(t, ok)
	assert.Equal(t, int64(20<<20), large.BodyBytes)
	assert.LessOrEqual(t, len(large.Body), 3*writegate.DefaultBodyLimit)
}

// A sent write answered with a stream reaches the page as the stream
// begins, not when it ends.
func letsAStreamedAnswerThrough(t *testing.T, g *sharedGate) {
	s, p, tn := g.take(t)
	p.goTo(s.URL + "/")
	require.NoError(t, writegate.SetPerson(t.Context(), tn.controls, true))

	read := `fetch('/w/stream', {method: 'POST', body: 'x'}).then(r => r.body.getReader().read()).then(c => new TextDecoder().decode(c.value))`
	assert.Equal(t, "data: hi\n\n", p.eval(read))
	var sent writegate.Event
	require.Eventually(t, func() bool {
		var ok bool
		sent, ok = find(tn.events(t), "/w/stream")
		return ok
	}, 5*time.Second, 50*time.Millisecond)
	assert.Equal(t, writegate.OutcomeSent, sent.Outcome)
	assert.Equal(t, 200, sent.Status)
	assert.Empty(t, sent.Response)
}

// A gate in mode record, started on a browser that already shows a page.
// It covers that page, the cases take turns on it, and its end closes the
// browser. Each of these needs a gate to start or end, so they share one
// gate's life instead of starting a browser each.
func TestGateRecords(t *testing.T) {
	t.Parallel()

	profile := profileDir(t)
	b := startBrowserOn(t, profile)
	s := startSite(t)
	p := openPage(t, b)
	p.goTo(s.URL + "/")
	policy := writegate.Policy{SignIn: []writegate.Rule{{Host: "127.0.0.1", Path: "/w/session"}}}
	controls, stop, done := guardIn(t, b, writegate.ModeRecord, policy, nil)

	// It checks the gate's first events, so it runs before the cases.
	coversAPageLoadedBeforeIt(t, s, p, controls)
	g := &sharedGate{owner: t, browser: b, controls: controls}
	t.Run("SendsWhatTheOperationMay", func(t *testing.T) { recordSendsWhatTheOperationMay(t, g) })
	t.Run("CountsAnotherSitesWriteAsNoise", func(t *testing.T) { countsAnotherSitesWriteAsNoise(t, g) })
	closesTheBrowserItLoses(t, b, profile, stop, done)
}

// A page loaded before the gate started is paused at its own target, so
// its writes are decided too. Once the page loads another document, which
// the browser target sees as well, each write is still kept once.
func coversAPageLoadedBeforeIt(t *testing.T, s *site, p *page, controls string) {
	t.Helper()
	assert.Contains(t, p.eval(`post('/w/loaded-before')`), "error")
	assert.Equal(t, "ok 200", p.eval(`fetch('/w/read').then(r => 'ok ' + r.status)`))
	assert.Empty(t, s.written())
	list := events(t, controls)
	require.Len(t, list, 1, "%+v", list)
	assert.True(t, list[0].Consequential())

	p.goTo(s.URL + "/?again")
	assert.Equal(t, "ok 200", p.eval(`post('/w/session')`))
	assert.Contains(t, p.eval(`post('/w/save')`), "error")
	// A write is kept before the page learns its fate, so a second copy of
	// either would be kept by now.
	list = eventsAfter(t, controls, list[0].Seq)
	require.Len(t, list, 2, "%+v", list)
	assert.Equal(t, writegate.ClassSignIn, list[0].Class)
	assert.Equal(t, 200, list[0].Status)
	assert.True(t, list[1].Consequential())
}

// A gate that ends closes the browser it guards. The extension it loaded
// was for that browser alone: a browser started later on the same profile
// without a gate keeps its sockets.
func closesTheBrowserItLoses(t *testing.T, b *browser, profile string, stop context.CancelFunc, done <-chan error) {
	t.Helper()
	require.Contains(t, extensionNames(t, b), "Dagu write gate")
	stop()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("the gate did not end")
	}
	assert.ErrorIs(t, browserhost.Probe(context.Background(), b.cdpURL), browserhost.ErrUnreachable)
	select {
	case <-b.ended:
	case <-time.After(browserExitLimit):
		t.Fatal("the browser did not exit")
	}

	again := startBrowserOn(t, profile)
	assert.NotContains(t, extensionNames(t, again), "Dagu write gate")
}

func extensionNames(t *testing.T, b *browser) []string {
	t.Helper()
	var listed struct {
		Extensions []struct {
			Name string `json:"name"`
		} `json:"extensions"`
	}
	openPage(t, b).call("", "Extensions.getExtensions", nil, &listed)
	names := []string{}
	for _, e := range listed.Extensions {
		names = append(names, e.Name)
	}
	return names
}

// In record mode the gate sends only the writes the operation running may
// send, while it runs, and keeps each with its answer.
func recordSendsWhatTheOperationMay(t *testing.T, g *sharedGate) {
	s, p, tn := g.take(t)
	p.goTo(s.URL + "/")

	assert.Contains(t, p.eval(`post('/w/save')`), "error", "no operation runs, so nothing is sent")
	blocked, ok := find(tn.events(t), "/w/save")
	require.True(t, ok)
	require.NoError(t, writegate.Begin(t.Context(), tn.controls, []string{blocked.Signature}, time.Minute))
	assert.Equal(t, "ok 200", p.eval(`post('/w/save')`))
	assert.Contains(t, p.eval(`post('/w/other')`), "error", "a write the operation may not send is blocked")
	require.NoError(t, writegate.End(t.Context(), tn.controls))
	assert.Contains(t, p.eval(`post('/w/save')`), "error", "the operation ended")
	require.NoError(t, writegate.Begin(t.Context(), tn.controls, []string{blocked.Signature}, time.Second))
	// The lease began before Begin returned, so it has ended a second later.
	time.Sleep(time.Second)
	assert.Contains(t, p.eval(`post('/w/save')`), "error", "the lease ended")

	assert.Equal(t, map[string]int{"/w/save": 1}, s.written())
	var outcomes []string
	var sent writegate.Event
	for _, e := range tn.events(t) {
		outcomes = append(outcomes, strings.TrimPrefix(e.URL, s.URL)+" "+e.Class+" "+e.Outcome)
		if e.Outcome == writegate.OutcomeSent {
			sent = e
		}
	}
	assert.Equal(t, []string{
		"/w/save write blocked", "/w/save approved sent", "/w/other write blocked", "/w/save write blocked", "/w/save write blocked",
	}, outcomes)
	assert.Equal(t, 200, sent.Status)
	assert.Equal(t, `{"ok":true}`, sent.Response)
}

// A write a page's script sends to another site, as an ad or a measuring
// script does, is blocked without counting as the work's. A write to the
// page's own site, a page load that writes, and a write the operation may
// send are decided as on any site.
func countsAnotherSitesWriteAsNoise(t *testing.T, g *sharedGate) {
	s, p, tn := g.take(t)
	p.goTo(s.URL + "/")
	// The site answers on localhost too, which is another site than
	// 127.0.0.1.
	other := strings.Replace(s.URL, "127.0.0.1", "localhost", 1)

	assert.Contains(t, p.eval(`post(`+quote(other+"/w/beacon")+`, {mode: 'no-cors'})`), "error")
	assert.Contains(t, p.eval(`post('/w/save')`), "error")
	p.load(`const f = document.createElement('form'); f.method = 'post'; f.action = ` + quote(other+"/w/form") + `; document.body.appendChild(f); f.submit()`)

	list := tn.events(t)
	beacon, ok := find(list, "/w/beacon")
	require.True(t, ok, "%+v", list)
	assert.Equal(t, writegate.ClassNoise, beacon.Class)
	assert.Equal(t, writegate.OutcomeBlocked, beacon.Outcome)
	save, ok := find(list, "/w/save")
	require.True(t, ok, "%+v", list)
	assert.True(t, save.Consequential(), "a write to the page's own site")
	form, ok := find(list, "/w/form")
	require.True(t, ok, "%+v", list)
	assert.True(t, form.Consequential(), "a page load that writes")
	assert.Empty(t, s.written())

	require.NoError(t, writegate.Begin(t.Context(), tn.controls, []string{beacon.Signature}, time.Minute))
	assert.Equal(t, "ok 0", p.eval(`post(`+quote(other+"/w/beacon")+`, {mode: 'no-cors'})`))
	assert.Equal(t, map[string]int{"/w/beacon": 1}, s.written())
}
