// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package browser

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	stagehand "github.com/browserbase/stagehand/packages/sdk-go/v4"
	"github.com/dagucloud/dagu/v3/internal/browserhost"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/procutil"
	"github.com/dagucloud/dagu/v3/internal/test/chrometest"
	"github.com/dagucloud/dagu/v3/internal/test/nettest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests drive a real Chrome through the Stagehand SDK with a scripted
// model. They pin the SDK behavior the executor depends on: extraction with
// a schema chosen at run time, replay of recorded actions without a model
// call, and reattaching to a browser left running by an exited process.

const detachHelperEnv = "DAGU_BROWSER_DETACH_HELPER"

// detachHelperBrowserDirEnv names the browser state the detach helper's
// launch reads, so a user agent the test process learned spares its probe.
const detachHelperBrowserDirEnv = "DAGU_BROWSER_DETACH_HELPER_BROWSER_DIR"

// sleeperHelperEnv selects the role of TestSleeperHelper in a child process.
const sleeperHelperEnv = "DAGU_BROWSER_SLEEPER_HELPER"

const shopPage = `<!doctype html><html><head><title>Shop</title></head><body>
<h1>Widget Shop</h1>
<ul><li>Alpha - $3.50</li><li>Beta - $7.25</li></ul>
<p id="status">open</p>
<button onclick="document.getElementById('status').textContent='clicked'">Submit</button>
</body></html>`

var (
	browserDirOnce sync.Once
	browserDir     string
	browserDirErr  error
)

// testBrowserDir returns where test browsers keep what they learn about the
// executable, so only the first headless launch of a test process learns its
// user agent. It is made on first use, so a helper process that launches no
// browser leaves none behind when a test kills it.
func testBrowserDir(t *testing.T) string {
	t.Helper()
	browserDirOnce.Do(func() {
		browserDir, browserDirErr = os.MkdirTemp("", "dagu-browser-state-")
	})
	require.NoError(t, browserDirErr)
	return browserDir
}

func TestMain(m *testing.M) {
	code := m.Run()
	testBrowsers.endAll()
	if inlinePages != nil {
		inlinePages.Close()
	}
	if browserDir != "" {
		_ = os.RemoveAll(browserDir)
	}
	os.Exit(code)
}

// elementIDPattern finds a node ID in the accessibility tree the runtime
// sends to the model, such as "[0-23] button: Submit".
var elementIDPattern = regexp.MustCompile(`\[(\d+-\d+)\] button: Submit`)

func serveShop(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, shopPage)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// shopModel answers the runtime's model requests for the shop page.
type shopModel struct {
	mu       sync.Mutex
	requests []generateRequest
}

func (m *shopModel) requestCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.requests)
}

func (m *shopModel) generate(_ context.Context, req generateRequest) (generateResponse, error) {
	m.mu.Lock()
	m.requests = append(m.requests, req)
	m.mu.Unlock()
	text := ""
	for _, message := range req.Messages {
		text += message.Text
	}
	schema := string(req.Schema)
	var answer string
	switch {
	case strings.Contains(schema, "elementId"):
		match := elementIDPattern.FindStringSubmatch(text)
		if match == nil {
			return generateResponse{}, fmt.Errorf("submit button not found in prompt:\n%s", text)
		}
		answer = fmt.Sprintf(`{"action":{"elementId":%q,"description":"Submit button","method":"click","arguments":[]},"twoStep":false}`, match[1])
	case strings.Contains(schema, "completed"):
		answer = `{"completed":true,"progress":"done"}`
	default:
		answer = `{"title":"Widget Shop","items":[{"name":"Alpha","price":3.5},{"name":"Beta","price":7.25}],"status":"open"}`
	}
	return generateResponse{JSON: json.RawMessage(answer), Usage: tokenUsage{Input: 10, Output: 2}}, nil
}

// openShop opens the shop page in a borrowed browser.
func openShop(t *testing.T, model *shopModel) engine {
	t.Helper()
	eng := borrowBrowser(t, borrowOptions{Generate: model.generate})
	require.NoError(t, eng.Goto(t.Context(), serveShop(t), time.Minute))
	return eng
}

// launchBrowser starts a headless test browser with opts, closed when the
// test ends.
func launchBrowser(t *testing.T, opts launchOptions) engine {
	t.Helper()
	chrometest.Require(t)
	if opts.UserDataDir == "" {
		opts.UserDataDir = chrometest.ProfileDir(t)
	}
	eng, err := startTestBrowser(t, opts)
	require.NoError(t, err)
	t.Cleanup(func() { _ = eng.Close(context.WithoutCancel(t.Context())) })
	return eng
}

// startTestBrowser launches a headless test browser with opts. Browsers in
// these tests run without the sandbox, which cannot start on every CI host.
func startTestBrowser(t *testing.T, opts launchOptions) (engine, error) {
	t.Helper()
	opts.Executable = cmp.Or(opts.Executable, chrometest.Path())
	opts.Headless = true
	opts.NoSandbox = true
	opts.BrowserDir = cmp.Or(opts.BrowserDir, testBrowserDir(t))
	var eng engine
	err := withStartupSlot(func() (err error) {
		eng, err = stagehandLauncher{}.Launch(t.Context(), opts)
		return err
	})
	return eng, err
}

// borrowBrowser returns an engine on a test browser that tests take turns to
// drive, as the commands of a browser session do: the engine reattaches to a
// browser no other test drives, and once the test ends the browser is left
// as a launch leaves it, with one blank page and no cookies, for the next. A
// test that needs a launch option, or that ends or breaks the browser,
// launches one of its own.
func borrowBrowser(t *testing.T, opts borrowOptions) engine {
	t.Helper()
	return leaseBrowser(t).attach(t, opts)
}

// browserLease is a test browser one test drives through one engine at a
// time, as the steps of a run reattach to a kept browser.
type browserLease struct {
	pooled pooledBrowser
	// driver is the engine attached to the browser; nil while none is.
	driver *stagehandEngine
}

// leaseBrowser takes a test browser for the test, with no engine attached.
// Once the test ends, the browser goes back through the engine then
// attached; one left without an engine is closed, as it cannot be reset.
func leaseBrowser(t *testing.T) *browserLease {
	t.Helper()
	chrometest.Require(t)
	lease := &browserLease{pooled: testBrowsers.take(t)}
	t.Cleanup(func() { testBrowsers.giveBack(t, lease.driver, lease.pooled) })
	return lease
}

// attach returns a new engine on the leased browser, which drives it until
// it detaches.
func (l *browserLease) attach(t *testing.T, opts borrowOptions) engine {
	t.Helper()
	// The reattach starts no browser, so it does not wait for a startup slot.
	eng, err := stagehandLauncher{}.Reattach(t.Context(), l.pooled.launched.Handle(), launchOptions{
		Generate:       opts.Generate,
		DownloadsDir:   opts.DownloadsDir,
		DismissConfirm: opts.DismissConfirm,
	})
	require.NoError(t, err)
	l.driver = eng.(*stagehandEngine)
	return eng
}

// detach detaches the engine driving the leased browser.
func (l *browserLease) detach(ctx context.Context) error {
	driver := l.driver
	l.driver = nil
	return driver.Detach(ctx)
}

// borrowOptions are the launch options a borrowed browser takes: those a
// reattach sets afresh. Allowed domains are not among them, as the browser
// keeps them after the engine detaches.
type borrowOptions struct {
	Generate       generateFunc
	DownloadsDir   string
	DismissConfirm bool
}

// maxTestBrowsers bounds the test browsers tests take turns to drive. Past
// it a test waits for a browser to come back rather than launch another: a
// launch waits for a startup slot, and a browser in use comes back within
// seconds.
const maxTestBrowsers = 4

// testBrowsers holds the test browsers tests take turns to drive.
var testBrowsers = browserPool{
	idle: make(chan pooledBrowser, maxTestBrowsers),
	open: make(chan struct{}, maxTestBrowsers),
}

// browserPool holds test browsers kept running between the tests that take
// turns to drive them. A test that drives one never waits for another,
// itself or through its subtests, so the tests waiting for one hold none.
type browserPool struct {
	// idle holds the browsers no test drives.
	idle chan pooledBrowser
	// open holds one token for each browser running.
	open chan struct{}
}

// pooledBrowser is a test browser tests take turns to drive: the engine that
// launched it, detached, and the profile it runs on.
type pooledBrowser struct {
	launched engine
	profile  string
}

// take returns a browser no test drives, launching one while there are
// fewer than maxTestBrowsers. The browser outlives the test that launched
// it.
func (p *browserPool) take(t *testing.T) pooledBrowser {
	t.Helper()
	select {
	case pooled := <-p.idle:
		return pooled
	default:
	}
	select {
	case pooled := <-p.idle:
		return pooled
	case p.open <- struct{}{}:
	}

	profile, err := os.MkdirTemp("", "dagu-browser-test-")
	if err != nil {
		<-p.open
		require.NoError(t, err)
	}
	launched, err := startTestBrowser(t, launchOptions{UserDataDir: profile})
	if err != nil {
		_ = fileutil.RemoveAll(profile)
		<-p.open
		require.NoError(t, err)
	}
	pooled := pooledBrowser{launched: launched, profile: profile}
	if err := launched.Detach(t.Context()); err != nil {
		p.end(context.WithoutCancel(t.Context()), pooled)
		require.NoError(t, err)
	}
	return pooled
}

// giveBack resets the browser eng drives for the next test and detaches eng.
// A browser the test failed with, or one that cannot be reset, is closed
// instead, as it may be what failed; so is one no engine drives.
func (p *browserPool) giveBack(t *testing.T, eng *stagehandEngine, pooled pooledBrowser) {
	ctx := context.WithoutCancel(t.Context())
	if eng == nil {
		p.end(ctx, pooled)
		return
	}
	reusable := !t.Failed()
	if reusable {
		if err := resetBrowser(ctx, eng); err != nil {
			t.Logf("close the test browser, which could not be reset: %v", err)
			reusable = false
		}
	}
	if err := eng.Detach(ctx); err != nil || !reusable {
		p.end(ctx, pooled)
		return
	}
	p.idle <- pooled
}

// end closes a browser no other engine drives and removes its profile.
func (p *browserPool) end(ctx context.Context, pooled pooledBrowser) {
	_ = pooled.launched.Close(ctx)
	_ = fileutil.RemoveAll(pooled.profile)
	<-p.open
}

// endAll closes the browsers once no test needs them.
func (p *browserPool) endAll() {
	var closing sync.WaitGroup
	defer closing.Wait()
	for {
		select {
		case pooled := <-p.idle:
			closing.Go(func() { p.end(context.Background(), pooled) })
		default:
			return
		}
	}
}

// resetBrowser leaves the browser eng drives as a launch leaves it: one blank
// page and no cookies.
func resetBrowser(ctx context.Context, eng *stagehandEngine) error {
	ctx, cancel := context.WithTimeout(ctx, pageCallTimeout)
	defer cancel()
	browserContext, err := eng.browser.Context()
	if err != nil {
		return err
	}
	pages, err := browserContext.Pages(ctx)
	if err != nil {
		return err
	}
	blank, err := browserContext.NewPage(ctx, "about:blank")
	if err != nil {
		return err
	}
	for _, page := range pages {
		// A window can close itself meanwhile, as one a search answer closes.
		_ = page.Close(ctx)
	}
	left, err := browserContext.Pages(ctx)
	if err != nil {
		return err
	}
	if len(left) != 1 || left[0].PageID() != blank.PageID() {
		return fmt.Errorf("%d pages are left open", len(left))
	}
	return browserContext.ClearCookies(ctx, nil)
}

// startupSlot lets one test browser start at a time. The runtime gives its
// extension a fixed minute to start, which parallel Chrome startups on a
// loaded CI host can exceed together.
var startupSlot = make(chan struct{}, 1)

// withStartupSlot runs start, which launches or wakes a browser runtime,
// while holding startupSlot.
func withStartupSlot(start func() error) error {
	startupSlot <- struct{}{}
	defer func() { <-startupSlot }()
	return start()
}

// TestSleeperHelper runs in a child process and waits to be ended. As
// "tree" it first starts a "sleeper" child and prints its process ID, so a
// test gets a process tree whose child outlives its parent.
func TestSleeperHelper(t *testing.T) {
	role := os.Getenv(sleeperHelperEnv)
	if role == "" {
		t.Skip("helper process")
	}
	if role == "tree" {
		// The child is started as a Chrome helper is, with its --type.
		child := exec.Command(os.Args[0], "-test.run=^TestSleeperHelper$", "--", "--type=sleeper")
		child.Env = append(os.Environ(), sleeperHelperEnv+"=sleeper")
		require.NoError(t, child.Start())
		fmt.Printf("SLEEPER %d\n", child.Process.Pid)
	}
	time.Sleep(time.Minute)
}

// startSleeper starts a process that stands in for a running browser and
// ends it when the test ends.
func startSleeper(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestSleeperHelper$")
	cmd.Env = append(os.Environ(), sleeperHelperEnv+"=sleeper")
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd
}

func TestStagehandExtractWithRuntimeSchema(t *testing.T) {
	t.Parallel()

	eng := openShop(t, &shopModel{})
	schema := json.RawMessage(`{"type":"object","additionalProperties":false,"required":["title","items","status"],"properties":{"title":{"type":"string"},"items":{"type":"array","items":{"type":"object","required":["name","price"],"properties":{"name":{"type":"string"},"price":{"type":"number"}}}},"status":{"type":"string","enum":["open","closed"]}}}`)

	data, err := eng.Extract(t.Context(), "The shop title, items, and status", schema, time.Minute)
	require.NoError(t, err)
	assert.JSONEq(t, `{"title":"Widget Shop","items":[{"name":"Alpha","price":3.5},{"name":"Beta","price":7.25}],"status":"open"}`, string(data))
}

func TestStagehandActRecordsReplayableActions(t *testing.T) {
	t.Parallel()

	model := &shopModel{}
	eng := openShop(t, model)

	outcome, err := eng.Act(t.Context(), "Click the Submit button", nil, nil, time.Minute)
	require.NoError(t, err)
	require.True(t, outcome.Success, outcome.Message)
	require.NotEmpty(t, outcome.Actions)

	requests := model.requestCount()
	for _, action := range outcome.Actions {
		replayed, err := eng.Replay(t.Context(), action, nil, time.Minute)
		require.NoError(t, err)
		assert.True(t, replayed)
	}
	assert.Equal(t, requests, model.requestCount(), "replay makes no model call")
}

// A recorded element still on the page but hidden, such as a field in a
// closed dialog, fails the replay. The runtime would otherwise type into it
// and report success.
func TestStagehandReplayHiddenElement(t *testing.T) {
	t.Parallel()

	eng := skipSettling(borrowBrowser(t, borrowOptions{Generate: (&shopModel{}).generate}))
	require.NoError(t, eng.Goto(t.Context(), inlinePage(`<dialog><input></dialog><input>`), time.Minute))
	typeInto := func(selector string) recordedAction {
		return recordedAction{Selector: selector, Method: "type", Arguments: []string{"10"}}
	}

	replayed, err := eng.Replay(t.Context(), typeInto("xpath=/html/body/dialog[1]/input[1]"), nil, time.Minute)
	require.NoError(t, err)
	assert.False(t, replayed, "the field in the closed dialog is hidden")

	replayed, err = eng.Replay(t.Context(), typeInto("xpath=/html/body/input[1]"), nil, time.Minute)
	require.NoError(t, err)
	assert.True(t, replayed, "the field outside the dialog is visible")
}

// treeModel answers act requests with method and arguments on the element
// find finds in the tree the runtime sends.
func treeModel(find func(roots []*outlineNode) *outlineNode, method string, arguments ...string) generateFunc {
	return func(_ context.Context, req generateRequest) (generateResponse, error) {
		if !strings.Contains(string(req.Schema), "elementId") {
			return generateResponse{JSON: json.RawMessage(`{"completed":true,"progress":"done"}`)}, nil
		}
		text := ""
		for _, message := range req.Messages {
			text += message.Text + "\n"
		}
		node := find(parseSnapshotTree(text))
		if node == nil {
			return generateResponse{}, fmt.Errorf("no element to act on in:\n%s", text)
		}
		action, err := json.Marshal(map[string]any{
			"elementId": node.id, "description": node.role, "method": method, "arguments": append([]string{}, arguments...),
		})
		if err != nil {
			return generateResponse{}, err
		}
		return generateResponse{JSON: json.RawMessage(`{"action":` + string(action) + `,"twoStep":false}`)}, nil
	}
}

// where finds the first node pick accepts.
func where(pick func(*outlineNode) bool) func([]*outlineNode) *outlineNode {
	return func(roots []*outlineNode) *outlineNode { return nodeWhere(roots, pick) }
}

func nodeWhere(nodes []*outlineNode, pick func(*outlineNode) bool) *outlineNode {
	for _, n := range nodes {
		if pick(n) {
			return n
		}
		if found := nodeWhere(n.children, pick); found != nil {
			return found
		}
	}
	return nil
}

func buttonNamed(name string) func(*outlineNode) bool {
	return func(n *outlineNode) bool { return n.role == "button" && n.name == name }
}

func selectOffering(option string) func(*outlineNode) bool {
	return func(n *outlineNode) bool {
		return slices.Contains(choiceRoles, n.role) && slices.ContainsFunc(optionsOf(n), func(o *outlineNode) bool { return o.name == option })
	}
}

// statusPage is a page whose elements report what was done to them in its
// status line, which starts as "idle".
func statusPage(body string) string {
	return inlinePage(`<p id="status">idle</p>` + body +
		`<script>function report(s) { document.getElementById("status").textContent = s; }</script>`)
}

var (
	inlinePagesOnce sync.Once
	inlinePages     *httptest.Server
)

// inlinePage returns the address of a page whose document is html. The page
// is served rather than given as a data: address: the browser runtime finds
// no script world of its own in a data: page, and waits a second for one
// before its first element lookup on each such document.
func inlinePage(html string) string {
	inlinePagesOnce.Do(func() {
		inlinePages = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, r.URL.Query().Get("html"))
		}))
	})
	return inlinePages.URL + "/?html=" + url.QueryEscape(html)
}

// skipSettling stops eng waiting for a page to settle after a load or an
// action, for a test on inline pages that change only in the handler of
// the element acted on: such a page is whole once its load returns, and an
// action has taken effect once it returns.
func skipSettling(eng engine) engine {
	eng.(*stagehandEngine).settleWait = 0
	return eng
}

func requireStatus(t *testing.T, eng engine, want string) {
	t.Helper()
	text, err := eng.PageText(t.Context())
	require.NoError(t, err)
	require.Equal(t, want, strings.SplitN(text, "\n", 2)[0])
}

// savePage has a Save button. A banner puts a Dismiss button before it, at
// the location Save had.
func savePage(banner bool) string {
	dismiss := ""
	if banner {
		dismiss = `<button onclick="report('dismissed')">Dismiss</button>`
	}
	return statusPage(`<div>` + dismiss + `<button onclick="report('saved')">Save</button></div>`)
}

// A replay acts only on the element it recorded. When the layout moves
// another element to the recorded location, the replay misses instead of
// acting on it.
func TestStagehandReplayMissesShiftedElement(t *testing.T) {
	t.Parallel()

	eng := skipSettling(borrowBrowser(t, borrowOptions{Generate: treeModel(where(buttonNamed("Save")), "click")}))
	require.NoError(t, eng.Goto(t.Context(), savePage(false), time.Minute))
	outcome, err := eng.Act(t.Context(), "Click Save", nil, nil, time.Minute)
	require.NoError(t, err)
	require.True(t, outcome.Success, outcome.Message)
	require.Len(t, outcome.Actions, 1)
	save := outcome.Actions[0]

	require.NoError(t, eng.Goto(t.Context(), savePage(true), time.Minute))
	replayed, err := eng.Replay(t.Context(), save, nil, time.Minute)
	require.NoError(t, err)
	assert.False(t, replayed, "Dismiss is where Save was")
	requireStatus(t, eng, "idle")

	require.NoError(t, eng.Goto(t.Context(), savePage(false), time.Minute))
	replayed, err = eng.Replay(t.Context(), save, nil, time.Minute)
	require.NoError(t, err)
	assert.True(t, replayed)
	requireStatus(t, eng, "saved")
}

// priceForm has unlabeled lower and upper price selects. A banner puts a
// sort select before them, so the upper price's location holds the lower.
func priceForm(banner bool) string {
	sort := ""
	if banner {
		sort = `<select onchange="report(this.value)"><option>新着順</option><option>価格順</option></select>`
	}
	return statusPage(`<div>` + sort +
		`<select onchange="report(this.value)"><option>下限なし</option><option>7000万円以上</option></select>` +
		`<select onchange="report(this.value)"><option>上限なし</option><option>7000万円未満</option></select></div>`)
}

// A replayed select acts only on a select offering the recorded option. The
// runtime would otherwise reset another select at the recorded location to
// its first option and report success.
func TestStagehandReplayMissesShiftedSelect(t *testing.T) {
	t.Parallel()

	eng := skipSettling(borrowBrowser(t, borrowOptions{Generate: treeModel(where(selectOffering("7000万円未満")), "selectOptionFromDropdown", "7000万円未満")}))
	require.NoError(t, eng.Goto(t.Context(), priceForm(false), time.Minute))
	outcome, err := eng.Act(t.Context(), "Choose 7000万円未満 as the upper price", nil, nil, time.Minute)
	require.NoError(t, err)
	require.True(t, outcome.Success, outcome.Message)
	require.Len(t, outcome.Actions, 1)
	upper := outcome.Actions[0]

	require.NoError(t, eng.Goto(t.Context(), priceForm(true), time.Minute))
	replayed, err := eng.Replay(t.Context(), upper, nil, time.Minute)
	require.NoError(t, err)
	assert.False(t, replayed, "the lower price select is where the upper was")
	requireStatus(t, eng, "idle")

	require.NoError(t, eng.Goto(t.Context(), statusPage(`<div><select><option>下限なし</option></select><select onchange="report(this.value)"></select></div>`), time.Minute))
	replayed, err = eng.Replay(t.Context(), upper, nil, time.Minute)
	require.NoError(t, err)
	assert.False(t, replayed, "the upper price select has no options yet")

	require.NoError(t, eng.Goto(t.Context(), priceForm(false), time.Minute))
	replayed, err = eng.Replay(t.Context(), upper, nil, time.Minute)
	require.NoError(t, err)
	assert.True(t, replayed)
	requireStatus(t, eng, "7000万円未満")
}

// deleteList has a Delete button in each row.
func deleteList(rows ...string) string {
	body := "<ul>"
	for _, row := range rows {
		body += fmt.Sprintf(`<li>%[1]s <button onclick="report('deleted %[1]s')">Delete</button></li>`, row)
	}
	return statusPage(body + "</ul>")
}

// A replayed action on one of several lookalike elements, such as the Delete
// button of a row, acts only on the one in the row it recorded.
func TestStagehandReplayMissesShiftedRow(t *testing.T) {
	t.Parallel()

	betaDelete := func(roots []*outlineNode) *outlineNode {
		row := nodeWhere(roots, func(n *outlineNode) bool { return n.role == "listitem" && strings.Contains(textOf(n), "Beta") })
		if row == nil {
			return nil
		}
		return nodeWhere(row.children, buttonNamed("Delete"))
	}
	eng := skipSettling(borrowBrowser(t, borrowOptions{Generate: treeModel(betaDelete, "click")}))
	require.NoError(t, eng.Goto(t.Context(), deleteList("Alpha", "Beta"), time.Minute))
	outcome, err := eng.Act(t.Context(), "Delete Beta", nil, nil, time.Minute)
	require.NoError(t, err)
	require.True(t, outcome.Success, outcome.Message)
	require.Len(t, outcome.Actions, 1)
	deleteBeta := outcome.Actions[0]

	require.NoError(t, eng.Goto(t.Context(), deleteList("Gamma", "Alpha", "Beta"), time.Minute))
	replayed, err := eng.Replay(t.Context(), deleteBeta, nil, time.Minute)
	require.NoError(t, err)
	assert.False(t, replayed, "Alpha's Delete is where Beta's was")
	requireStatus(t, eng, "idle")

	require.NoError(t, eng.Goto(t.Context(), deleteList("Alpha", "Beta"), time.Minute))
	replayed, err = eng.Replay(t.Context(), deleteBeta, nil, time.Minute)
	require.NoError(t, err)
	assert.True(t, replayed)
	requireStatus(t, eng, "deleted Beta")

	// A Delete alone in its list when recorded has no row to be told apart
	// by, so a row added before it makes the replay miss.
	require.NoError(t, eng.Goto(t.Context(), deleteList("Beta"), time.Minute))
	outcome, err = eng.Act(t.Context(), "Delete Beta", nil, nil, time.Minute)
	require.NoError(t, err)
	require.True(t, outcome.Success, outcome.Message)
	require.NoError(t, eng.Goto(t.Context(), deleteList("Alpha", "Beta"), time.Minute))
	replayed, err = eng.Replay(t.Context(), outcome.Actions[0], nil, time.Minute)
	require.NoError(t, err)
	assert.False(t, replayed, "Alpha's Delete is where the lone one was")
	requireStatus(t, eng, "idle")
}

// An act whose model picks an option the select does not offer does not
// complete, though the runtime reports success for it. Its message names
// the value the option's variable was given, unless that value is secret.
func TestStagehandActMissingOption(t *testing.T) {
	t.Parallel()

	eng := skipSettling(borrowBrowser(t, borrowOptions{Generate: treeModel(where(selectOffering("7000万円未満")), "selectOptionFromDropdown", "%upper%")}))
	require.NoError(t, eng.Goto(t.Context(), priceForm(false), time.Minute))
	upper := map[string]string{"upper": "8000万円未満"}
	outcome, err := eng.Act(t.Context(), "Choose %upper% as the upper price", upper, func(string) bool { return false }, time.Minute)
	require.NoError(t, err)
	assert.False(t, outcome.Success)
	assert.Equal(t, `the select offers no option "8000万円未満", the value of "%upper%"; it offers "上限なし", "7000万円未満"`, outcome.Message)

	outcome, err = eng.Act(t.Context(), "Choose %upper% as the upper price", upper, func(string) bool { return true }, time.Minute)
	require.NoError(t, err)
	assert.False(t, outcome.Success)
	assert.NotContains(t, outcome.Message, "8000万円未満")
}

// servePerPage serves a list whose results-per-page select reloads the page
// when an option is chosen. The reloaded list shows its results a moment
// after its first bytes. The change handler holds the page's script for a
// moment after starting the reload, so the new document replaces the select
// before the runtime is done with it, as on a page that answers fast.
func servePerPage(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<select onchange="location.search = '?per_page=' + this.value;
const end = Date.now() + 300; while (Date.now() < end) {}">
<option value="20">20</option><option value="100">100</option></select>`)
		if perPage := r.URL.Query().Get("per_page"); perPage != "" {
			w.(http.Flusher).Flush()
			time.Sleep(time.Second)
			_, _ = fmt.Fprintf(w, "<p>Showing %s results</p>", perPage)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// An act that chooses an option which reloads the page completes, and the
// next operation reads the reloaded page.
func TestStagehandActSelectThatReloads(t *testing.T) {
	t.Parallel()

	eng := borrowBrowser(t, borrowOptions{Generate: treeModel(where(selectOffering("100")), selectOptionMethod, "100")})
	require.NoError(t, eng.Goto(t.Context(), servePerPage(t), time.Minute))
	document, err := eng.DocumentID(t.Context())
	require.NoError(t, err)

	op := &operator{eng: eng, warn: func(_ int, message string) { t.Log(message) }}
	outcome, err := op.performAct(t.Context(), 0, "Show 100 results per page", document, time.Minute)
	require.NoError(t, err)
	require.True(t, outcome.Success, outcome.Message)
	text, err := eng.PageText(t.Context())
	require.NoError(t, err)
	assert.Contains(t, text, "Showing 100 results")
}

// servePager serves a page that draws its list from a request it makes on
// load and again for each press of Next, as pages paged by buttons do. Each
// answer sends its headers at once and its body a moment later.
func servePager(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rows" {
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			time.Sleep(800 * time.Millisecond)
			_, _ = fmt.Fprintf(w, "Row of page %s", r.URL.Query().Get("page"))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<p id="rows">Loading</p><button id="next">Next</button><script>
let page = 1;
function load() { fetch('/rows?page=' + page).then(r => r.text()).then(t => { document.getElementById('rows').textContent = t; }); }
document.getElementById('next').onclick = () => { page++; load(); };
load();
</script>`)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// A page that draws what it fetches shows it once going there or pressing a
// button returns, so the next operation reads it rather than what came
// before, even when the press is replayed without a model call.
func TestStagehandWaitsForWhatThePageFetches(t *testing.T) {
	t.Parallel()

	eng := borrowBrowser(t, borrowOptions{Generate: (&shopModel{}).generate})
	require.NoError(t, eng.Goto(t.Context(), servePager(t), time.Minute))
	text, err := eng.PageText(t.Context())
	require.NoError(t, err)
	assert.Contains(t, text, "Row of page 1", "the list the page fetched on load")

	replayed, err := eng.Replay(t.Context(), recordedAction{Selector: "xpath=/html/body/button[1]", Method: "click"}, nil, time.Minute)
	require.NoError(t, err)
	require.True(t, replayed)
	text, err = eng.PageText(t.Context())
	require.NoError(t, err)
	assert.Contains(t, text, "Row of page 2", "the list the press fetched")
}

// serveSignIn serves a page whose Sign in button sends a request and then
// moves to a home page, as signing in does. The home page draws its greeting
// from a request it makes after loading.
func serveSignIn(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/session":
			time.Sleep(300 * time.Millisecond)
		case "/greeting":
			time.Sleep(800 * time.Millisecond)
			_, _ = io.WriteString(w, "Welcome back")
		case "/home":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<p id="greeting">Loading</p><script>
fetch('/greeting').then(r => r.text()).then(t => { document.getElementById('greeting').textContent = t; });
</script>`)
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<button id="sign-in">Sign in</button><script>
document.getElementById('sign-in').onclick = () => fetch('/session', {method: 'POST'}).then(() => location.assign('/home'));
</script>`)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// A press that leaves for another page only once its own request answers
// waits for that page as going there does, so the next operation reads what
// the new page fetches.
func TestStagehandWaitsForThePageAPressOpens(t *testing.T) {
	t.Parallel()

	eng := borrowBrowser(t, borrowOptions{Generate: (&shopModel{}).generate})
	require.NoError(t, eng.Goto(t.Context(), serveSignIn(t), time.Minute))

	replayed, err := eng.Replay(t.Context(), recordedAction{Selector: "xpath=/html/body/button[1]", Method: "click"}, nil, time.Minute)
	require.NoError(t, err)
	require.True(t, replayed)
	text, err := eng.PageText(t.Context())
	require.NoError(t, err)
	assert.Contains(t, text, "Welcome back", "the greeting the home page fetched")
}

// serveFramedSearch serves a page built of frames, as older sites are,
// whose menu frame posts a search into the content frame: Search at once,
// Search later a moment after it is pressed, Search with notice while a
// window it opens says to wait, which the results close, and Search when
// free a moment after it is pressed too, though the page is busy for a
// second first. The results are answered a moment after the search is
// posted.
func serveFramedSearch(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/":
			_, _ = io.WriteString(w, `<frameset cols="200,*"><frame src="/menu"><frame name="main" src="/home"></frameset>`)
		case "/menu":
			_, _ = io.WriteString(w, `<form id="search" method="post" action="/results" target="main"></form>
<button onclick="document.getElementById('search').submit()">Search</button>
<button onclick="setTimeout(() => document.getElementById('search').submit(), 200)">Search later</button>
<button onclick="top.notice = window.open('/wait', 'notice', 'width=300,height=100'); document.getElementById('search').submit()">Search with notice</button>
<button onclick="setTimeout(() => document.getElementById('search').submit(), 200); setTimeout(() => { for (const end = Date.now() + 1000; Date.now() < end;); }, 100)">Search when free</button>`)
		case "/home":
			_, _ = io.WriteString(w, "<p>Home</p>")
		case "/wait":
			_, _ = io.WriteString(w, "<p>Searching</p>")
		case "/results":
			time.Sleep(1500 * time.Millisecond)
			_, _ = io.WriteString(w, `<p>Road repair</p><script>if (top.notice) top.notice.close()</script>`)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// A press that posts a form into another frame waits for the frame to load
// the answer, so the next operation reads the results rather than the
// frame as it was: a press replayed, one an act performs after its model
// took a while to answer, which posts a moment after the act returns, one
// that opens a window, which the browser then shows in front, and one whose
// post waits out a page busy for longer than the page is watched.
func TestStagehandWaitsForTheFrameAPressLoads(t *testing.T) {
	t.Parallel()

	replayPress := func(selector string) func(context.Context, engine) error {
		return func(ctx context.Context, eng engine) error {
			replayed, err := eng.Replay(ctx, recordedAction{Selector: selector, Method: "click"}, nil, time.Minute)
			if err == nil && !replayed {
				err = errors.New("the press was not replayed")
			}
			return err
		}
	}
	// The model answers after the page has long been quiet.
	slowModel := func(generate generateFunc) generateFunc {
		return func(ctx context.Context, req generateRequest) (generateResponse, error) {
			select {
			case <-ctx.Done():
				return generateResponse{}, ctx.Err()
			case <-time.After(time.Second):
			}
			return generate(ctx, req)
		}
	}
	for name, tc := range map[string]struct {
		generate generateFunc
		press    func(context.Context, engine) error
	}{
		"replay": {
			generate: (&shopModel{}).generate,
			press:    replayPress("xpath=/html[1]/frameset[1]/frame[1]/html[1]/body[1]/button[1]"),
		},
		"window": {
			generate: (&shopModel{}).generate,
			press:    replayPress("xpath=/html[1]/frameset[1]/frame[1]/html[1]/body[1]/button[3]"),
		},
		"busy": {
			generate: (&shopModel{}).generate,
			press:    replayPress("xpath=/html[1]/frameset[1]/frame[1]/html[1]/body[1]/button[4]"),
		},
		"act": {
			generate: slowModel(treeModel(where(buttonNamed("Search later")), "click")),
			press: func(ctx context.Context, eng engine) error {
				outcome, err := eng.Act(ctx, "Click Search later", nil, nil, time.Minute)
				if err == nil && !outcome.Success {
					err = errors.New(outcome.Message)
				}
				return err
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eng := borrowBrowser(t, borrowOptions{Generate: tc.generate})
			require.NoError(t, eng.Goto(t.Context(), serveFramedSearch(t), time.Minute))
			// A press returns once the page has settled, long before the wait
			// for it would give up.
			eng.(*stagehandEngine).settleWait = time.Minute

			began := time.Now()
			require.NoError(t, tc.press(t.Context(), eng))
			assert.Less(t, time.Since(began), 20*time.Second, "the press waited out the settle limit")
			snap, err := eng.Snapshot(t.Context())
			require.NoError(t, err)
			assert.Contains(t, snap.Tree, "Road repair", "the results the search loaded")
		})
	}
}

// serveWindowedSearch serves a site built of frames that opens windows as
// older sites do. Search writes a "searching" window in place and posts
// into the content frame, whose answer comes once answer returns, or the
// server stops, and closes the window as it loads; Search for details opens a details window that
// stays while it posts the same search. Choose region opens a window to tick
// regions in, which stays until Register gives them to the menu and closes
// it. Mark marks the menu. Search shortly writes the "searching" window and
// posts a moment later, as a site that draws the window first does.
func serveWindowedSearch(t *testing.T, answer func(stopped context.Context)) string {
	t.Helper()
	stopped, stop := context.WithCancel(context.Background())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/":
			_, _ = io.WriteString(w, `<script>
function openSearching() {
	top.searching = window.open("/blank", "searching", "width=320,height=120");
	top.searching.document.write("<title>Searching</title><p>Searching, please wait</p><input name='indicator'>");
	top.searching.document.close();
}
function closeSearching() { if (top.searching) top.searching.close(); }
</script><frameset cols="200,*"><frame src="/menu"><frame name="main" src="/home"></frameset>`)
		case "/menu":
			_, _ = io.WriteString(w, `<form id="search" method="post" action="/results" target="main"></form>
<p id="region">No region</p>
<button onclick="top.openSearching(); document.getElementById('search').submit()">Search</button>
<button onclick="window.open('/regions', 'regions', 'width=800,height=600')">Choose region</button>
<button onclick="window.open('/details', 'details', 'width=800,height=600'); document.getElementById('search').submit()">Search for details</button>
<button onclick="document.getElementById('region').textContent = 'Marked'">Mark</button>
<button onclick="top.openSearching(); setTimeout(() => document.getElementById('search').submit(), 200)">Search shortly</button>
<script>function setRegion(name) { document.getElementById('region').textContent = name; }</script>`)
		case "/regions":
			_, _ = io.WriteString(w, `<title>Regions</title><label><input type="checkbox" value="Chiba">Chiba</label>
<label><input type="checkbox" value="Funabashi">Funabashi</label>
<button onclick="opener.setRegion([...document.querySelectorAll('input:checked')].map(box => box.value).join(', ')); window.close()">Register</button>`)
		case "/details":
			_, _ = io.WriteString(w, "<title>Details</title><p>Details of the bid</p>")
		case "/home":
			_, _ = io.WriteString(w, "<p>Home</p>")
		case "/results":
			answer(stopped)
			_, _ = io.WriteString(w, `<body onload="top.closeSearching()"><p>Road repair</p><button onclick="this.textContent = 'Opened'">Open</button></body>`)
		}
	}))
	t.Cleanup(server.Close)
	// The server closes once its handlers return, so they stop waiting first.
	t.Cleanup(stop)
	return server.URL
}

// answerAfter returns an answer of serveWindowedSearch that comes after
// delay.
func answerAfter(delay time.Duration) func(context.Context) {
	return func(stopped context.Context) {
		select {
		case <-time.After(delay):
		case <-stopped.Done():
		}
	}
}

// gatedAnswer returns an answer of serveWindowedSearch that comes once
// release is called.
func gatedAnswer() (answer func(context.Context), release func()) {
	gate := make(chan struct{})
	answer = func(stopped context.Context) {
		select {
		case <-gate:
		case <-stopped.Done():
		}
	}
	return answer, sync.OnceFunc(func() { close(gate) })
}

// heldPressTimeout is the timeout of a press that ends while the window it
// opened is still held. The press waits out the window until then, so the
// timeout is short, but a loaded host can take over a second to press.
const heldPressTimeout = 5 * time.Second

// windowedSearchPress replays a press on a button of serveWindowedSearch's
// menu frame, given by its position.
func windowedSearchPress(ctx context.Context, eng engine, button int, timeout time.Duration) error {
	selector := fmt.Sprintf("xpath=/html[1]/frameset[1]/frame[1]/html[1]/body[1]/button[%d]", button)
	replayed, err := eng.Replay(ctx, recordedAction{Selector: selector, Method: "click"}, nil, timeout)
	if err == nil && !replayed {
		err = errors.New("the press was not replayed")
	}
	return err
}

// A "searching" window a search opens, which its answer closes, is not the
// page the operations after the search work on, even when the answer takes
// longer than a page takes to settle: the search waits for the answer, and
// the snapshot, page text, extract, and act that follow read the results.
func TestStagehandWorksBehindASearchingWindow(t *testing.T) {
	t.Parallel()

	act := treeModel(where(buttonNamed("Open")), "click")
	model := func(ctx context.Context, req generateRequest) (generateResponse, error) {
		if !strings.Contains(string(req.Schema), `"found"`) {
			return act(ctx, req)
		}
		text := ""
		for _, message := range req.Messages {
			text += message.Text
		}
		return generateResponse{JSON: json.RawMessage(fmt.Sprintf(`{"found":%t}`, strings.Contains(text, "Road repair")))}, nil
	}
	eng := borrowBrowser(t, borrowOptions{Generate: model})
	require.NoError(t, eng.Goto(t.Context(), serveWindowedSearch(t, answerAfter(1500*time.Millisecond)), time.Minute))
	eng.(*stagehandEngine).settleWait = 200 * time.Millisecond

	began := time.Now()
	require.NoError(t, windowedSearchPress(t.Context(), eng, 1, time.Minute))
	assert.Less(t, time.Since(began), 20*time.Second, "the search waited out its timeout")
	snap, err := eng.Snapshot(t.Context())
	require.NoError(t, err)
	assert.Contains(t, snap.Tree, "Road repair", "the outline of the results")
	assert.NotContains(t, snap.Tree, "Searching")
	text, err := eng.PageText(t.Context())
	require.NoError(t, err)
	assert.Contains(t, text, "Road repair", "the text an expect reads")
	found, err := eng.Extract(t.Context(), "Whether the page lists Road repair", json.RawMessage(`{"type":"object","properties":{"found":{"type":"boolean"}}}`), time.Minute)
	require.NoError(t, err)
	assert.JSONEq(t, `{"found":true}`, string(found), "what an extract reads")
	outcome, err := eng.Act(t.Context(), "Click Open", nil, nil, time.Minute)
	require.NoError(t, err)
	require.True(t, outcome.Success, outcome.Message)
	text, err = eng.PageText(t.Context())
	require.NoError(t, err)
	assert.Contains(t, text, "Opened", "the press the act made on the results")
}

// A search that posts a moment after its "searching" window opens waits for
// the answer too, though the window is in front before the post begins.
func TestStagehandWaitsForAPostAfterItsWindow(t *testing.T) {
	t.Parallel()

	eng := borrowBrowser(t, borrowOptions{Generate: (&shopModel{}).generate})
	require.NoError(t, eng.Goto(t.Context(), serveWindowedSearch(t, answerAfter(1500*time.Millisecond)), time.Minute))

	require.NoError(t, windowedSearchPress(t.Context(), eng, 5, time.Minute))
	text, err := eng.PageText(t.Context())
	require.NoError(t, err)
	assert.Contains(t, text, "Road repair", "the results the post loaded")
}

// A search whose answer outlasts its timeout returns when the timeout ends,
// and the operations that follow, a later press too, work on the page that
// searched while the "searching" window is still up, until the answer
// closes it.
func TestStagehandSearchingWindowWaitEndsWithTimeout(t *testing.T) {
	t.Parallel()

	eng := borrowBrowser(t, borrowOptions{Generate: (&shopModel{}).generate})
	answer, release := gatedAnswer()
	require.NoError(t, eng.Goto(t.Context(), serveWindowedSearch(t, answer), time.Minute))
	eng.(*stagehandEngine).settleWait = 200 * time.Millisecond

	timeout := time.Second
	searchCtx, cancelSearch := context.WithCancel(t.Context())
	defer cancelSearch()
	searched := make(chan error, 1)
	go func() { searched <- windowedSearchPress(searchCtx, eng, 1, heldPressTimeout) }()
	// The answer is held until release below, so a search that returns before
	// then stopped waiting for it at its timeout. The minute only keeps a
	// search that waits for the answer from hanging the test.
	select {
	case err := <-searched:
		require.NoError(t, err)
	case <-time.After(time.Minute):
		cancelSearch()
		<-searched
		require.FailNow(t, "the search waited for the answer past its timeout")
	}
	// The wait for the window the search still holds ends at the time it is
	// given. It reads no page while the window is held, so the browser's own
	// pace does not count toward it, unlike the replay's checks around it.
	stagehand := eng.(*stagehandEngine)
	waited := time.Now()
	stagehand.settleDocument(t.Context(), waited.Add(stagehand.settleWait), waited.Add(timeout))
	assert.GreaterOrEqual(t, time.Since(waited), timeout, "the wait held for the window")
	assert.Less(t, time.Since(waited), timeout+time.Second, "the wait ended at its time")
	snap, err := eng.Snapshot(t.Context())
	require.NoError(t, err)
	assert.Contains(t, snap.Tree, "Choose region", "the page that searched")
	assert.NotContains(t, snap.Tree, "Searching")
	require.NoError(t, windowedSearchPress(t.Context(), eng, 4, heldPressTimeout), "a press on the page that searched")
	text, err := eng.PageText(t.Context())
	require.NoError(t, err)
	assert.Contains(t, text, "Marked")
	release()
	require.Eventually(t, func() bool {
		text, err := eng.PageText(t.Context())
		return err == nil && strings.Contains(text, "Road repair")
	}, 20*time.Second, 100*time.Millisecond, "the results, once they came")
}

// A window that stays open is a page to work on: one a press opens without
// loading anything else, such as a list of regions to tick and register,
// and one a press opens while its page loads, once that load has ended.
func TestStagehandWorksInAWindowThatStays(t *testing.T) {
	t.Parallel()

	t.Run("dialog", func(t *testing.T) {
		t.Parallel()
		eng := borrowBrowser(t, borrowOptions{Generate: (&shopModel{}).generate})
		require.NoError(t, eng.Goto(t.Context(), serveWindowedSearch(t, answerAfter(0)), time.Minute))

		require.NoError(t, windowedSearchPress(t.Context(), eng, 2, time.Minute))
		snap, err := eng.Snapshot(t.Context())
		require.NoError(t, err)
		assert.Contains(t, snap.Tree, "Register", "the window of regions")
		document, err := eng.DocumentID(t.Context())
		require.NoError(t, err)
		// Register closes the window, which can end its click before the
		// click reports back; the operator judges that by the document.
		op := &operator{eng: eng}
		replayed, err := op.replay(t.Context(), []recordedAction{
			{Selector: "xpath=/html[1]/body[1]/label[2]/input[1]", Method: "click"},
			{Selector: "xpath=/html[1]/body[1]/button[1]", Method: "click"},
		}, document, time.Minute)
		require.NoError(t, err)
		require.Equal(t, 2, replayed)
		text, err := eng.PageText(t.Context())
		require.NoError(t, err)
		assert.Contains(t, text, "Funabashi", "the region the window registered")
	})
	t.Run("details", func(t *testing.T) {
		t.Parallel()
		eng := borrowBrowser(t, borrowOptions{Generate: (&shopModel{}).generate})
		require.NoError(t, eng.Goto(t.Context(), serveWindowedSearch(t, answerAfter(1500*time.Millisecond)), time.Minute))
		eng.(*stagehandEngine).settleWait = 200 * time.Millisecond

		require.NoError(t, windowedSearchPress(t.Context(), eng, 3, time.Minute))
		text, err := eng.PageText(t.Context())
		require.NoError(t, err)
		assert.Contains(t, text, "Details of the bid", "the window the search left open")
	})
}

// serveClosingWindow serves a page whose Choose region button opens a
// window of regions. The window's Register button gives a region to the
// page and returns only once closeWindow, which the server calls when
// Register asks, has closed the window. The browser then reports the
// window closed before it answers the press, as it can for a window whose
// button closes it.
func serveClosingWindow(t *testing.T, closeWindow func() error) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/":
			_, _ = io.WriteString(w, `<p id="region">No region</p>
<button onclick="window.open('/regions', 'regions', 'width=800,height=600')">Choose region</button>
<script>function setRegion(name) { document.getElementById('region').textContent = name; }</script>`)
		case "/regions":
			// A synchronous request holds the press until the window closed.
			_, _ = io.WriteString(w, `<title>Regions</title>
<button onclick="opener.setRegion('Chiba'); const close = new XMLHttpRequest(); close.open('GET', '/close', false); close.send()">Register</button>`)
		case "/close":
			if err := closeWindow(); err != nil {
				t.Errorf("close the window of regions: %v", err)
			}
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// A press that closes its window completes, even when the browser reports
// the window closed before it answers the press, and the operations after
// it work on the page that opened the window: a press replayed, and one an
// act performs.
func TestStagehandPressClosesItsWindow(t *testing.T) {
	t.Parallel()

	// Choose region on the page and Register in the window are each the
	// first button.
	replayFirstButton := func(ctx context.Context, eng engine) (bool, error) {
		return eng.Replay(ctx, recordedAction{Selector: "xpath=/html[1]/body[1]/button[1]", Method: "click"}, nil, time.Minute)
	}
	for name, register := range map[string]func(context.Context, engine) (bool, error){
		"replay": replayFirstButton,
		"act": func(ctx context.Context, eng engine) (bool, error) {
			outcome, err := eng.Act(ctx, "Click Register", nil, nil, time.Minute)
			return outcome.Success, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eng := borrowBrowser(t, borrowOptions{Generate: treeModel(where(buttonNamed("Register")), "click")})
			closeRegions := func() error {
				browserContext, err := eng.(*stagehandEngine).browser.Context()
				if err != nil {
					return err
				}
				pages, err := browserContext.Pages(t.Context())
				if err != nil {
					return err
				}
				for _, page := range pages {
					if ref := page.Ref(); ref.URL != nil && strings.HasSuffix(*ref.URL, "/regions") {
						return page.Close(t.Context())
					}
				}
				return errors.New("no window of regions is open")
			}
			require.NoError(t, eng.Goto(t.Context(), serveClosingWindow(t, closeRegions), time.Minute))
			opened, err := replayFirstButton(t.Context(), eng)
			require.NoError(t, err)
			require.True(t, opened, "the press on Choose region")

			registered, err := register(t.Context(), eng)
			require.NoError(t, err)
			require.True(t, registered, "the press on Register")
			text, err := eng.PageText(t.Context())
			require.NoError(t, err)
			assert.Contains(t, text, "Chiba", "the region the window registered")
		})
	}
}

// serveRefreshedDetails serves a page built of frames whose Search for
// details button opens a details window that stays and posts into the
// content frame. The answer comes as serveWindowedSearch's does, and two
// seconds after it loads the frame moves to a page that is not answered
// while the server runs, as one that refreshes itself does; refreshing is
// closed once that page is asked for.
func serveRefreshedDetails(t *testing.T, answer func(context.Context)) (string, <-chan struct{}) {
	t.Helper()
	refreshing := make(chan struct{})
	asked := sync.OnceFunc(func() { close(refreshing) })
	stopped, stop := context.WithCancel(context.Background())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/":
			_, _ = io.WriteString(w, `<frameset cols="200,*"><frame src="/menu"><frame name="main" src="/home"></frameset>`)
		case "/menu":
			_, _ = io.WriteString(w, `<form id="search" method="post" action="/results" target="main"></form>
<button onclick="window.open('/details', 'details', 'width=800,height=600'); document.getElementById('search').submit()">Search for details</button>`)
		case "/details":
			_, _ = io.WriteString(w, "<title>Details</title><p>Details of the bid</p>")
		case "/home":
			_, _ = io.WriteString(w, "<p>Home</p>")
		case "/results":
			answer(stopped)
			_, _ = io.WriteString(w, `<p>Road repair</p><script>onload = () => setTimeout(() => location.assign("/refresh"), 2000)</script>`)
		case "/refresh":
			asked()
			<-stopped.Done()
		}
	}))
	t.Cleanup(server.Close)
	// The server closes once its handlers return, so they stop waiting first.
	t.Cleanup(stop)
	return server.URL, refreshing
}

// A window held while its opener loads what the press began is let go
// once that load has ended and the quiet period passed, even when no
// operation looked at it then: a load its opener begins later of its own
// accord does not hold it again.
func TestStagehandHeldWindowLetGoAfterItsLoad(t *testing.T) {
	t.Parallel()

	eng := borrowBrowser(t, borrowOptions{Generate: (&shopModel{}).generate})
	answer, release := gatedAnswer()
	site, refreshing := serveRefreshedDetails(t, answer)
	require.NoError(t, eng.Goto(t.Context(), site, time.Minute))
	eng.(*stagehandEngine).settleWait = 200 * time.Millisecond

	// The press ends with its timeout while the window is still held.
	require.NoError(t, windowedSearchPress(t.Context(), eng, 1, heldPressTimeout))
	release()
	select {
	case <-refreshing:
	case <-t.Context().Done():
		t.Fatal("the content frame never refreshed")
	}
	// Reading the page does not hold the window again.
	for range 2 {
		text, err := eng.PageText(t.Context())
		require.NoError(t, err)
		assert.Contains(t, text, "Details of the bid", "the window that stayed")
	}
}

// menuPage adds an Approve button once its menu is opened.
const menuPage = `<p id="status">pending</p>
<button onclick="openMenu()">Open menu</button>
<script>
function openMenu() {
	const approve = document.createElement("button");
	approve.textContent = "Approve";
	approve.onclick = () => { document.getElementById("status").textContent = "approved"; };
	document.body.append(approve);
}
</script>`

var menuButtonPattern = regexp.MustCompile(`\[(\d+-\d+)\] button: (Open menu|Approve)`)

// An act performs one action even when the model asks to follow it with
// another, which the runtime would otherwise ask for and perform as well.
func TestStagehandActPerformsOneAction(t *testing.T) {
	t.Parallel()

	var requests atomic.Int32
	// The model clicks Approve once the page shows it, and Open menu before,
	// and always asks for a second action.
	model := func(_ context.Context, req generateRequest) (generateResponse, error) {
		requests.Add(1)
		text := ""
		for _, message := range req.Messages {
			text += message.Text
		}
		buttons := map[string]string{}
		for _, match := range menuButtonPattern.FindAllStringSubmatch(text, -1) {
			buttons[match[2]] = match[1]
		}
		id, ok := buttons["Approve"]
		if !ok {
			id = buttons["Open menu"]
		}
		answer := fmt.Sprintf(`{"action":{"elementId":%q,"description":"menu button","method":"click","arguments":[]},"twoStep":true}`, id)
		return generateResponse{JSON: json.RawMessage(answer)}, nil
	}
	eng := borrowBrowser(t, borrowOptions{Generate: model})
	require.NoError(t, eng.Goto(t.Context(), inlinePage(menuPage), 30*time.Second))

	outcome, err := eng.Act(t.Context(), "Open the menu", nil, nil, time.Minute)
	require.NoError(t, err)
	require.True(t, outcome.Success, outcome.Message)
	assert.Len(t, outcome.Actions, 1)
	assert.EqualValues(t, 1, requests.Load(), "no model request for a second action")
	text, err := eng.PageText(t.Context())
	require.NoError(t, err)
	assert.Contains(t, text, "pending", "Approve is not clicked")
}

// The runtime reports a lost page, a detached session or a script context a
// new document replaced, in a failed act result when the action failed, and
// as an RPC error when the work around it did. Other failures, including the
// SDK's own connection errors, are not a lost page.
func TestSessionLost(t *testing.T) {
	t.Parallel()

	failed := func(message string) stagehand.ActResult {
		return stagehand.ActResult{Data: stagehand.ActResultData{Message: message}}
	}
	for name, tc := range map[string]struct {
		result  stagehand.ActResult
		err     error
		lost    bool
		context bool
	}{
		"failed action": {result: failed("Failed to perform act: -32001 Session with given id not found."), lost: true},
		"replaced context": {
			result: failed("Failed to perform act: -32000 Cannot find context with specified id"),
			lost:   true, context: true,
		},
		"rpc error": {
			err:  fmt.Errorf("act: %w", &stagehand.RPCError{Code: -32603, Message: "No Page found for target closed before CDP response (sessionId=s1, targetId=t1)"}),
			lost: true,
		},
		"no element":      {result: failed("Failed to perform act: No action found")},
		"other rpc error": {err: &stagehand.RPCError{Code: -32603, Message: "Element not visible (no box model)"}},
		"sdk error":       {err: errors.New("-32001 Session with given id not found.")},
	} {
		lost := sessionLost(tc.result, tc.err)
		assert.Equal(t, tc.lost, errors.Is(lost, errPageSessionLost), name)
		assert.Equal(t, tc.context, errors.Is(lost, errPageContextLost), name)
	}
}

// A read whose script context a new document replaced runs once more after
// that document settles, and reports errPageContextLost only when the second
// run loses its context too. Other failures return at once, as they are.
func TestRereadOnNewDocument(t *testing.T) {
	t.Parallel()

	lost := fmt.Errorf("evaluate: %w", &stagehand.RPCError{Code: -32000, Message: "-32000 Cannot find context with specified id"})
	detached := &stagehand.RPCError{Code: -32001, Message: "-32001 Session with given id not found."}
	for name, tc := range map[string]struct {
		// reads are what each run of the read returns; nil reads the page.
		reads   []error
		settled bool
		err     error
	}{
		"lost once":            {reads: []error{lost, nil}, settled: true},
		"lost twice":           {reads: []error{lost, lost}, settled: true, err: errPageContextLost},
		"lost, then detached":  {reads: []error{lost, detached}, settled: true, err: detached},
		"detached":             {reads: []error{detached}, err: detached},
		"read at the first go": {reads: []error{nil}},
	} {
		runs, settled := 0, false
		raw, err := rereadOnNewDocument(func() (json.RawMessage, error) {
			runs++
			if read := tc.reads[runs-1]; read != nil {
				return nil, read
			}
			return json.RawMessage(`"Saved"`), nil
		}, func() { settled = true })
		assert.Equal(t, len(tc.reads), runs, name)
		assert.Equal(t, tc.settled, settled, name)
		if tc.err != nil {
			assert.ErrorIs(t, err, tc.err, name)
			continue
		}
		assert.NoError(t, err, name)
		assert.JSONEq(t, `"Saved"`, string(raw), name)
	}
}

// TestStagehandDetachHelper runs in a child process: it opens a page, leaves
// the browser running, prints the handle, and exits.
func TestStagehandDetachHelper(t *testing.T) {
	if os.Getenv(detachHelperEnv) == "" {
		t.Skip("helper process")
	}
	eng, err := stagehandLauncher{}.Launch(t.Context(), launchOptions{
		Executable:  chrometest.Path(),
		Headless:    true,
		UserDataDir: os.Getenv(detachHelperEnv),
		NoSandbox:   true,
		BrowserDir:  os.Getenv(detachHelperBrowserDirEnv),
		Generate:    (&shopModel{}).generate,
	})
	require.NoError(t, err)
	require.NoError(t, eng.Goto(t.Context(), "data:text/html,"+strings.ReplaceAll(shopPage, "#", "%23"), time.Minute))
	require.NoError(t, eng.Detach(t.Context()))
	handle, err := json.Marshal(eng.Handle())
	require.NoError(t, err)
	fmt.Printf("HANDLE %s\n", handle)
}

// A browser left running by an exited step process can be reattached after
// its extension's service worker has gone idle, keeps its page, and closes.
func TestStagehandReattachAfterProcessExit(t *testing.T) {
	t.Parallel()
	chrometest.Require(t)

	userDataDir := chrometest.ProfileDir(t)
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestStagehandDetachHelper$", "-test.v")
	// A race-enabled helper otherwise sleeps a second before it exits.
	cmd.Env = append(os.Environ(), detachHelperEnv+"="+userDataDir, detachHelperBrowserDirEnv+"="+testBrowserDir(t),
		"GORACE="+strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0"))
	var output []byte
	err := withStartupSlot(func() (err error) {
		output, err = cmd.CombinedOutput()
		return err
	})
	require.NoError(t, err, string(output))
	match := regexp.MustCompile(`HANDLE (\{.*\})`).FindSubmatch(output)
	require.NotNil(t, match, string(output))
	var handle browserHandle
	require.NoError(t, json.Unmarshal(match[1], &handle))
	t.Cleanup(func() {
		_ = browserhost.CloseBrowser(context.Background(), handle.CDPURL)
		_ = os.RemoveAll(handle.ExtensionDir)
	})

	require.NoError(t, browserhost.Probe(t.Context(), handle.CDPURL), "the browser outlives the process")
	// The browser stops the extension's service worker after about 30
	// seconds idle; reattaching must wake it.
	stopRuntimeWorker(t, handle)

	model := &shopModel{}
	var eng engine
	err = withStartupSlot(func() (err error) {
		eng, err = stagehandLauncher{}.Reattach(t.Context(), handle, launchOptions{Generate: model.generate})
		return err
	})
	require.NoError(t, err)
	assert.Equal(t, handle.BrowserPID, eng.Handle().BrowserPID, "the reattached browser keeps its process")
	assert.Equal(t, handle.BrowserStartedAt, eng.Handle().BrowserStartedAt)
	pageURL, err := eng.CurrentURL(t.Context())
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(pageURL, "data:text/html"), pageURL)

	outcome, err := eng.Act(t.Context(), "Click the Submit button", nil, nil, time.Minute)
	require.NoError(t, err)
	assert.True(t, outcome.Success, outcome.Message)

	require.NoError(t, eng.Close(t.Context()))
	require.Eventually(t, func() bool {
		return browserhost.Probe(context.Background(), handle.CDPURL) != nil
	}, 10*time.Second, 200*time.Millisecond, "closing terminates the browser")
}

// The steps that share a browser use one connection to it, however many
// they are, and the last one still closes it.
func TestStagehandSharedStepsUseOneConnection(t *testing.T) {
	t.Parallel()
	chrometest.Require(t)

	model := &shopModel{}
	opts := launchOptions{Generate: model.generate, Shared: true}
	eng := launchBrowser(t, opts)
	handle, connection := eng.Handle(), eng.(*stagehandEngine).browser
	for range 3 {
		require.NoError(t, eng.Detach(t.Context()))
		var err error
		eng, err = stagehandLauncher{}.Reattach(t.Context(), handle, opts)
		require.NoError(t, err)
		assert.Same(t, connection, eng.(*stagehandEngine).browser)

		require.NoError(t, eng.Goto(t.Context(), serveShop(t), time.Minute))
		outcome, err := eng.Act(t.Context(), "Click the Submit button", nil, nil, time.Minute)
		require.NoError(t, err)
		assert.True(t, outcome.Success, outcome.Message)
	}
	require.NoError(t, eng.Close(t.Context()))
	assert.Error(t, browserhost.Probe(t.Context(), handle.CDPURL))
}

// The runtime tries once to open its socket to the browser, and a host can
// refuse that try, so one refusal must not fail the step. A browser that
// keeps refusing fails the start, within a bound. Both run on one browser,
// which the failed start closes, so that one runs last.
func TestStagehandRuntimeSocketRefusals(t *testing.T) {
	t.Parallel()

	launched := launchBrowser(t, launchOptions{Generate: (&shopModel{}).generate})
	handle := launched.Handle()
	require.NoError(t, launched.Detach(t.Context()))

	t.Run("starts after one refusal", func(t *testing.T) {
		model := &shopModel{}
		var eng engine
		proxied, sockets := refusingRuntimeSockets(t, handle, 1)
		err := withStartupSlot(func() (err error) {
			eng, err = stagehandLauncher{}.Reattach(t.Context(), proxied, launchOptions{Generate: model.generate})
			return err
		})
		require.NoError(t, err)
		t.Cleanup(func() { _ = eng.Detach(context.WithoutCancel(t.Context())) })
		assert.Greater(t, sockets.Load(), int32(1), "the runtime opened a socket after the refusal")

		require.NoError(t, eng.Goto(t.Context(), serveShop(t), time.Minute))
		outcome, err := eng.Act(t.Context(), "Click the Submit button", nil, nil, time.Minute)
		require.NoError(t, err)
		assert.True(t, outcome.Success, outcome.Message)
	})
	t.Run("gives up on a refusing browser", func(t *testing.T) {
		proxied, sockets := refusingRuntimeSockets(t, handle, runtimeStartAttempts+1)
		err := withStartupSlot(func() error {
			_, err := stagehandLauncher{}.Reattach(t.Context(), proxied, launchOptions{Generate: (&shopModel{}).generate})
			return err
		})
		require.ErrorContains(t, err, runtimeSocketFailure)
		assert.Equal(t, int32(runtimeStartAttempts), sockets.Load())
	})
}

// refusingRuntimeSockets returns a handle to the detached browser of handle
// through a proxy that refuses the runtime's first sockets. The returned
// count covers every socket the runtime tried to open.
func refusingRuntimeSockets(t *testing.T, handle browserHandle, refused int32) (browserHandle, *atomic.Int32) {
	t.Helper()
	// A running worker keeps the socket it has. A new one opens its own.
	stopRuntimeWorker(t, handle)

	browserURL, err := url.Parse(handle.CDPURL)
	require.NoError(t, err)
	forward := httputil.NewSingleHostReverseProxy(browserURL)
	sockets := new(atomic.Int32)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Of the browser's clients, only the runtime connects from the extension.
		if strings.HasPrefix(r.Header.Get("Origin"), "chrome-extension://") && sockets.Add(1) <= refused {
			http.Error(w, "refused", http.StatusServiceUnavailable)
			return
		}
		forward.ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.Close)
	handle.CDPURL = proxy.URL
	return handle, sockets
}

// stopRuntimeWorker ends the runtime's service worker, as the browser does to
// a worker left idle. The runtime's heartbeat page reconnects to a stopped
// worker within a moment, which starts it again, so the page is closed first.
func stopRuntimeWorker(t *testing.T, handle browserHandle) {
	t.Helper()
	extensionURL := "chrome-extension://" + handle.ExtensionID + "/"
	isWorker := func(target devToolsTarget) bool {
		return target.Type == "service_worker" && strings.HasPrefix(target.URL, extensionURL)
	}
	isHeartbeat := func(target devToolsTarget) bool {
		return target.URL == extensionURL+"offscreen/service-worker-heartbeat.html"
	}
	// The worker opens the heartbeat page after it starts, without waiting.
	var targets []devToolsTarget
	require.Eventually(t, func() bool {
		var err error
		targets, err = listTargets(t.Context(), handle.CDPURL)
		return err == nil && slices.ContainsFunc(targets, isHeartbeat)
	}, 10*time.Second, 50*time.Millisecond, "the runtime opens its heartbeat page")
	closeTargets := func(match func(devToolsTarget) bool) int {
		closed := 0
		for _, target := range targets {
			if match(target) {
				_, err := getDevTools(t.Context(), handle.CDPURL, "/json/close/"+target.ID)
				require.NoError(t, err)
				closed++
			}
		}
		return closed
	}
	closeTargets(isHeartbeat)
	require.Positive(t, closeTargets(isWorker), "the browser lists the runtime's worker")
	// A closed worker can stay listed for a moment, while one that stopped
	// idle is gone, so the wait ends once the browser no longer lists it.
	require.Eventually(t, func() bool {
		targets, err := listTargets(t.Context(), handle.CDPURL)
		return err == nil && !slices.ContainsFunc(targets, isWorker)
	}, 10*time.Second, 50*time.Millisecond, "the runtime's worker stops")
}

// wakesRuntime reports whether the browser at cdpURL shows the page the
// runtime opens to wake its extension's service worker, which it does while
// it waits for the worker to start.
func wakesRuntime(ctx context.Context, cdpURL string) bool {
	targets, err := listTargets(ctx, cdpURL)
	return err == nil && slices.ContainsFunc(targets, func(target devToolsTarget) bool {
		return strings.HasPrefix(target.URL, "chrome-extension://") && strings.HasSuffix(target.URL, "/wake-service-worker.html")
	})
}

// devToolsTarget is a target the browser lists on its DevTools endpoint.
type devToolsTarget struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	URL  string `json:"url"`
}

// listTargets lists the targets of the browser at cdpURL.
func listTargets(ctx context.Context, cdpURL string) ([]devToolsTarget, error) {
	body, err := getDevTools(ctx, cdpURL, "/json/list")
	if err != nil {
		return nil, err
	}
	var targets []devToolsTarget
	return targets, json.Unmarshal(body, &targets)
}

// getDevTools requests path from the DevTools endpoint of the browser at
// cdpURL.
func getDevTools(ctx context.Context, cdpURL, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cdpURL+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s: %s", path, resp.Status, body)
	}
	return body, nil
}

const reportBody = "id,total\n1,10\n2,20\n"

// serveReport serves a page linking to a CSV that arrives in slow chunks, so
// the download is still running when the click returns.
func serveReport(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<!doctype html><html><body><a href="/report.csv">Download report</a></body></html>`)
	})
	mux.HandleFunc("/report.csv", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/csv")
		w.Header().Set("Content-Disposition", `attachment; filename="report.csv"`)
		for _, line := range strings.SplitAfter(reportBody, "\n") {
			_, _ = io.WriteString(w, line)
			w.(http.Flusher).Flush()
			time.Sleep(300 * time.Millisecond)
		}
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server.URL
}

var reportLinkPattern = regexp.MustCompile(`\[(\d+-\d+)\] link: Download report`)

// reportModel clicks the report link and answers nothing else.
func reportModel(_ context.Context, req generateRequest) (generateResponse, error) {
	text := ""
	for _, message := range req.Messages {
		text += message.Text
	}
	match := reportLinkPattern.FindStringSubmatch(text)
	if match == nil {
		return generateResponse{}, fmt.Errorf("report link not found in prompt:\n%s", text)
	}
	answer := fmt.Sprintf(`{"action":{"elementId":%q,"description":"report link","method":"click","arguments":[]},"twoStep":false}`, match[1])
	return generateResponse{JSON: json.RawMessage(answer)}, nil
}

// A download started by an act is saved whole under its suggested name
// before the watcher reports it.
func TestStagehandWaitsForDownloads(t *testing.T) {
	t.Parallel()
	chrometest.Require(t)

	downloads := t.TempDir()
	eng := borrowBrowser(t, borrowOptions{DownloadsDir: downloads, Generate: reportModel})
	require.NoError(t, eng.Goto(t.Context(), serveReport(t), time.Minute))

	outcome, err := eng.Act(t.Context(), "Click the Download report link", nil, nil, time.Minute)
	require.NoError(t, err)
	require.True(t, outcome.Success, outcome.Message)

	names, err := eng.WaitForDownloads(t.Context(), 3*time.Second, time.Minute)
	require.NoError(t, err)
	require.Equal(t, []string{"report.csv"}, names)
	data, err := os.ReadFile(filepath.Join(downloads, "report.csv"))
	require.NoError(t, err)
	assert.Equal(t, reportBody, string(data))
}

// An act after which the page does nothing is recorded as one, and its
// replay goes on at once. A page that sends a request or changes later is
// waited for, on the act and on its replay.
func TestStagehandReplaysStillActsAtOnce(t *testing.T) {
	t.Parallel()
	chrometest.Require(t)

	for name, tc := range map[string]struct {
		script string
		still  bool
	}{
		"Nothing":     {script: "", still: true},
		"Change":      {script: "this.textContent = 'Done'", still: true},
		"LaterChange": {script: "setTimeout(() => document.body.append('Done'), 200)"},
		"Request":     {script: "fetch('/slow')"},
		"Frame":       {script: "document.body.append(document.createElement('iframe'))"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mux := http.NewServeMux()
			mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				_, _ = fmt.Fprintf(w, `<!doctype html><html><body><button aria-label="Download report" onclick="%s">Go</button></body></html>`, tc.script)
			})
			mux.HandleFunc("/slow", func(http.ResponseWriter, *http.Request) { time.Sleep(100 * time.Millisecond) })
			server := httptest.NewServer(mux)
			t.Cleanup(server.Close)

			eng := borrowBrowser(t, borrowOptions{Generate: func(_ context.Context, req generateRequest) (generateResponse, error) {
				text := ""
				for _, message := range req.Messages {
					text += message.Text
				}
				match := regexp.MustCompile(`\[(\d+-\d+)\] button`).FindStringSubmatch(text)
				if match == nil {
					return generateResponse{}, fmt.Errorf("button not found in prompt:\n%s", text)
				}
				return generateResponse{JSON: json.RawMessage(fmt.Sprintf(`{"action":{"elementId":%q,"description":"button","method":"click","arguments":[]},"twoStep":false}`, match[1]))}, nil
			}})
			require.NoError(t, eng.Goto(t.Context(), server.URL, time.Minute))
			outcome, err := eng.Act(t.Context(), "Click the button", nil, nil, time.Minute)
			require.NoError(t, err)
			require.Len(t, outcome.Actions, 1)
			assert.Equal(t, tc.still, outcome.Actions[0].Still)

			began := time.Now()
			replayed, err := eng.Replay(t.Context(), outcome.Actions[0], nil, time.Minute)
			require.NoError(t, err)
			assert.True(t, replayed)
			if !tc.still {
				assert.GreaterOrEqual(t, time.Since(began), settleQuiet)
			}
		})
	}

	// A page that does more than when the act was recorded is waited for.
	t.Run("NoLongerStill", func(t *testing.T) {
		t.Parallel()
		mux := http.NewServeMux()
		mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<!doctype html><html><body><button onclick="fetch('/slow')">Go</button></body></html>`)
		})
		mux.HandleFunc("/slow", func(http.ResponseWriter, *http.Request) { time.Sleep(100 * time.Millisecond) })
		server := httptest.NewServer(mux)
		t.Cleanup(server.Close)

		eng := borrowBrowser(t, borrowOptions{})
		require.NoError(t, eng.Goto(t.Context(), server.URL, time.Minute))
		began := time.Now()
		replayed, err := eng.Replay(t.Context(), recordedAction{Selector: "xpath=/html/body/button[1]", Method: "click", Still: true}, nil, time.Minute)
		require.NoError(t, err)
		assert.True(t, replayed)
		assert.GreaterOrEqual(t, time.Since(began), settleQuiet)
	})
}

// A file behind a download link that the site is slow to answer is saved:
// the browser tells of such a request only once the answer begins. A click
// the page handles itself asks for no file, so the wait still ends early.
func TestStagehandWaitsForSlowDownloadLinks(t *testing.T) {
	t.Parallel()
	chrometest.Require(t)

	const answerDelay = 1500 * time.Millisecond
	for name, tc := range map[string]struct {
		body string
		want []string
	}{
		"Link": {
			body: `<a href="/report.csv" download>Download report</a>`,
			want: []string{"report.csv"},
		},
		"ShadowLink": {
			body: `<div id="host"></div><script>
				document.getElementById('host').attachShadow({mode: 'open'}).innerHTML = '<a href="/report.csv" download><b>Download report</b></a>';
			</script>`,
			want: []string{"report.csv"},
		},
		"ScriptedLink": {
			body: `<a href="#" onclick="const a = document.createElement('a'); a.href = '/report.csv'; a.download = ''; a.click(); return false">Download report</a>`,
			want: []string{"report.csv"},
		},
		"HandledLink": {
			body: `<a href="/report.csv" download onclick="return false">Download report</a>`,
			want: []string{},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mux := http.NewServeMux()
			mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				_, _ = io.WriteString(w, "<!doctype html><html><body>"+tc.body+"</body></html>")
			})
			mux.HandleFunc("/report.csv", func(w http.ResponseWriter, _ *http.Request) {
				time.Sleep(answerDelay)
				w.Header().Set("Content-Type", "text/csv")
				w.Header().Set("Content-Disposition", `attachment; filename="report.csv"`)
				_, _ = io.WriteString(w, reportBody)
			})
			server := httptest.NewServer(mux)
			t.Cleanup(server.Close)

			eng := borrowBrowser(t, borrowOptions{DownloadsDir: t.TempDir(), Generate: reportModel})
			require.NoError(t, eng.Goto(t.Context(), server.URL, time.Minute))
			outcome, err := eng.Act(t.Context(), "Click the Download report link", nil, nil, time.Minute)
			require.NoError(t, err)
			require.True(t, outcome.Success, outcome.Message)

			// The final wait of a step, as settleDownloads makes it.
			began := time.Now()
			names, err := eng.WaitForDownloads(t.Context(), downloadGrace, time.Minute)
			t.Logf("waited %s", time.Since(began))
			require.NoError(t, err)
			assert.Equal(t, tc.want, names)
			if len(tc.want) == 0 {
				assert.Less(t, time.Since(began), downloadGrace)
			}
		})
	}
}

// A download one engine saw begin does not hold the wait of the next engine
// on the same page, as the commands of a browser session take turns.
func TestStagehandDownloadWaitAfterReattach(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<!doctype html><html><body><a href="/report.csv" download>Download report</a></body></html>`)
	})
	mux.HandleFunc("/report.csv", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, reportBody)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	lease := leaseBrowser(t)
	opts := borrowOptions{DownloadsDir: t.TempDir(), Generate: reportModel}
	eng := lease.attach(t, opts)
	require.NoError(t, eng.Goto(t.Context(), server.URL, time.Minute))
	outcome, err := eng.Act(t.Context(), "Click the Download report link", nil, nil, time.Minute)
	require.NoError(t, err)
	require.True(t, outcome.Success, outcome.Message)
	names, err := eng.WaitForDownloads(t.Context(), downloadGrace, time.Minute)
	require.NoError(t, err)
	require.Equal(t, []string{"report.csv"}, names)
	require.NoError(t, lease.detach(t.Context()))

	for _, tc := range []struct {
		name string
		run  func(eng engine)
	}{
		{"Fragment", func(eng engine) {
			require.NoError(t, eng.Goto(t.Context(), server.URL+"/#totals", time.Minute))
		}},
		// An action that starts nothing on the page.
		{"Action", func(eng engine) { eng.(*stagehandEngine).watch(t.Context()) }},
	} {
		eng = lease.attach(t, opts)
		tc.run(eng)
		began := time.Now()
		names, err = eng.WaitForDownloads(t.Context(), downloadGrace, time.Minute)
		require.NoError(t, err, tc.name)
		assert.Empty(t, names, tc.name)
		assert.Less(t, time.Since(began), downloadGrace, tc.name)
		require.NoError(t, lease.detach(t.Context()), tc.name)
	}
}

// A download wait's quiet check asked as the wait ends leaves the browser
// answering. A page read whose context ends as it is sent closes the
// browser runtime's connection.
func TestStagehandQuietCheckAtWaitEnd(t *testing.T) {
	t.Parallel()

	eng := borrowBrowser(t, borrowOptions{DownloadsDir: t.TempDir(), Generate: reportModel})
	require.NoError(t, eng.Goto(t.Context(), serveReport(t), time.Minute))
	// A read sent on an ended context closes the connection about half the
	// time, so the check is asked repeatedly.
	for range 10 {
		eng.(*stagehandEngine).downloadPageQuiet(t.Context(), time.Now())
	}
	_, err := eng.CurrentURL(t.Context())
	require.NoError(t, err)
}

// serveLoads serves a page that names its path, the report as a download,
// an answer with no content, and an answer that closes the connection
// unanswered, for which the browser shows its error page.
func serveLoads(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<!doctype html><title>Loads</title><p>page "+r.URL.Path+"</p>")
	})
	mux.HandleFunc("/report.csv", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/csv")
		w.Header().Set("Content-Disposition", `attachment; filename="report.csv"`)
		_, _ = io.WriteString(w, reportBody)
	})
	mux.HandleFunc("/empty", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/unanswered", func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server.URL
}

// A goto ends when its load does. One that brings no document, a download
// or an answer with no content, returns as soon as the browser reports it
// and leaves the page where it was; the download is saved. One that brings
// a document returns once it is parsed, the browser's error page for an
// address that cannot be reached included.
func TestStagehandGotoEndsWithItsLoad(t *testing.T) {
	t.Parallel()

	downloads := t.TempDir()
	eng := borrowBrowser(t, borrowOptions{DownloadsDir: downloads, Generate: reportModel})
	site := serveLoads(t)
	// A load that never reports would wait out this timeout and fail.
	const timeout = 30 * time.Second
	require.NoError(t, eng.Goto(t.Context(), site+"/start", timeout))

	for path, want := range map[string][]string{"/report.csv": {"report.csv"}, "/empty": {}} {
		began := time.Now()
		require.NoError(t, eng.Goto(t.Context(), site+path, timeout), path)
		assert.Less(t, time.Since(began), timeout/2, path)
		current, err := eng.CurrentURL(t.Context())
		require.NoError(t, err)
		assert.Equal(t, site+"/start", current, "%s leaves the page where it was", path)
		// Without a grace, only a download already seen to begin is waited
		// for, as a session waits after a goto.
		names, err := eng.WaitForDownloads(t.Context(), 0, time.Minute)
		require.NoError(t, err)
		assert.Equal(t, want, names, path)
	}

	// The code an error page names varies by platform, as where Chrome
	// probes DNS, so only that the error page shows is checked; each load
	// starts from a page, which names none.
	for _, target := range []string{"http://dagu-test.invalid/", site + "/unanswered"} {
		require.NoError(t, eng.Goto(t.Context(), site+"/start", timeout))
		require.NoError(t, eng.Goto(t.Context(), target, timeout), target)
		page, err := eng.PageOutcome(t.Context())
		require.NoError(t, err)
		assert.NotEmpty(t, page.Code, "%s shows the browser's error page: %+v", target, page)
	}

	require.NoError(t, eng.Goto(t.Context(), site+"/next", timeout))
	text, err := eng.PageText(t.Context())
	require.NoError(t, err)
	assert.Contains(t, text, "page /next")
	// A move to a fragment keeps the document.
	require.NoError(t, eng.Goto(t.Context(), site+"/next#part", timeout))
	current, err := eng.CurrentURL(t.Context())
	require.NoError(t, err)
	assert.Equal(t, site+"/next#part", current)
}

// A goto whose load another load replaces before the site answers fails,
// and the page shows the load that replaced it.
func TestStagehandGotoFailsWhenItsLoadIsCancelled(t *testing.T) {
	t.Parallel()

	requested := make(chan struct{}, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/slow", func(_ http.ResponseWriter, r *http.Request) {
		requested <- struct{}{}
		// No answer comes; the browser drops the request once the load is
		// replaced.
		<-r.Context().Done()
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<!doctype html><title>Loads</title><p>page "+r.URL.Path+"</p>")
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	eng := borrowBrowser(t, borrowOptions{Generate: reportModel})
	const timeout = 30 * time.Second
	require.NoError(t, eng.Goto(t.Context(), server.URL+"/start", timeout))

	cancelled := make(chan error, 1)
	go func() { cancelled <- eng.Goto(t.Context(), server.URL+"/slow", timeout) }()
	<-requested
	require.NoError(t, eng.Goto(t.Context(), server.URL+"/next", timeout))
	assert.ErrorContains(t, <-cancelled, "cancelled the load")
	current, err := eng.CurrentURL(t.Context())
	require.NoError(t, err)
	assert.Equal(t, server.URL+"/next", current)
}

func TestStagehandPageChecks(t *testing.T) {
	t.Parallel()

	eng := openShop(t, &shopModel{})
	text, err := eng.PageText(t.Context())
	require.NoError(t, err)
	assert.Contains(t, text, "Widget Shop")

	visible, err := eng.SelectorVisible(t.Context(), "#status")
	require.NoError(t, err)
	assert.True(t, visible)
	visible, err = eng.SelectorVisible(t.Context(), `#missing, [data-x="1"]`)
	require.NoError(t, err)
	assert.False(t, visible)

	// The first match is hidden; a later one is visible.
	require.NoError(t, eng.Goto(t.Context(), `data:text/html,<p class="row" style="display:none">a</p><p class="row">b</p>`, time.Minute))
	visible, err = eng.SelectorVisible(t.Context(), ".row")
	require.NoError(t, err)
	assert.True(t, visible)

	// An element inside an open shadow root is matched, by a check and by
	// a wait.
	shadow := `<div id="host"></div><script>document.getElementById("host").attachShadow({mode: "open"}).innerHTML = "<p id=inner>Inside</p>"</script>`
	require.NoError(t, eng.Goto(t.Context(), "data:text/html,"+url.PathEscape(shadow), time.Minute))
	visible, err = eng.SelectorVisible(t.Context(), "#inner")
	require.NoError(t, err)
	assert.True(t, visible)
	require.NoError(t, eng.WaitForSelector(t.Context(), "#inner", 10*time.Second))
}

// serveFrames serves a page built of frames, as older sites are: a
// frameset whose content frame is a frameset of its own, one of whose
// frames hides its body and one adds an element a moment after it loads,
// and a menu that holds a frame hidden by display and one hidden by
// visibility.
func serveFrames(t *testing.T) string {
	t.Helper()
	pages := map[string]string{
		"/":          `<frameset cols="150,*"><frame src="/menu"><frame src="/main"></frameset>`,
		"/menu":      `<p>Bid schedule</p><iframe src="/draft" style="display:none"></iframe><iframe src="/withdrawn" style="visibility:hidden"></iframe>`,
		"/main":      `<frameset rows="40%,40%,20%"><frame src="/search"><frame src="/results"><frame src="/notice"></frameset>`,
		"/search":    `<p>Search</p><script>setTimeout(() => document.body.insertAdjacentHTML("beforeend", "<p id=later>Ready</p>"), 2000)</script>`,
		"/results":   `<table><tr><td>Road repair</td><td><a id="show" href="#">Show</a></td></tr></table>`,
		"/notice":    `<body style="display:none"><p>Maintenance notice</p></body>`,
		"/draft":     `<p id="draft">Unpublished case</p>`,
		"/withdrawn": `<p id="withdrawn">Withdrawn case</p>`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, page)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// A page's text and elements include those of the frames it shows, nested
// ones too, and leave out the frames it hides and a body hidden in a frame.
func TestStagehandPageChecksReadFrames(t *testing.T) {
	t.Parallel()

	eng := borrowBrowser(t, borrowOptions{Generate: (&shopModel{}).generate})
	require.NoError(t, eng.Goto(t.Context(), serveFrames(t), time.Minute))

	text, err := eng.PageText(t.Context())
	require.NoError(t, err)
	assert.Contains(t, text, "Bid schedule")
	assert.Contains(t, text, "Road repair")
	for _, hidden := range []string{"Unpublished case", "Withdrawn case", "Maintenance notice"} {
		assert.NotContains(t, text, hidden)
	}

	visible, err := eng.SelectorVisible(t.Context(), "#show")
	require.NoError(t, err)
	assert.True(t, visible)
	for _, hidden := range []string{"#draft", "#withdrawn"} {
		visible, err = eng.SelectorVisible(t.Context(), hidden)
		require.NoError(t, err)
		assert.False(t, visible, hidden)
	}
}

// A wait for a CSS selector finds it in the frames the page shows too, also
// once it appears there, and a selector that hops into frames or an XPath
// through them is found as written. An element of a hidden frame never
// appears.
func TestStagehandWaitsForSelectorInFrames(t *testing.T) {
	t.Parallel()

	eng := borrowBrowser(t, borrowOptions{Generate: (&shopModel{}).generate})
	require.NoError(t, eng.Goto(t.Context(), serveFrames(t), time.Minute))

	for _, selector := range []string{
		"#later",
		"#show",
		`frame[src="/main"] >> frame[src="/results"] >> #show`,
		"xpath=/html[1]/frameset[1]/frame[2]/html[1]/frameset[1]/frame[2]/html[1]/body[1]/table[1]/tbody[1]/tr[1]/td[2]/a[1]",
	} {
		require.NoError(t, eng.WaitForSelector(t.Context(), selector, 10*time.Second), selector)
	}
	err := eng.WaitForSelector(t.Context(), "#draft", time.Second)
	assert.ErrorContains(t, err, `selector "#draft" did not appear within 1s`)
}

// A document keeps its ID while it stays loaded, and loading the same URL
// again gives a new ID, as a form that posts back to its own page does.
func TestStagehandDocumentID(t *testing.T) {
	t.Parallel()

	eng := openShop(t, &shopModel{})
	first, err := eng.DocumentID(t.Context())
	require.NoError(t, err)
	again, err := eng.DocumentID(t.Context())
	require.NoError(t, err)
	assert.Equal(t, first, again)

	pageURL, err := eng.CurrentURL(t.Context())
	require.NoError(t, err)
	require.NoError(t, eng.Goto(t.Context(), pageURL, time.Minute))
	reloaded, err := eng.DocumentID(t.Context())
	require.NoError(t, err)
	assert.NotEqual(t, first, reloaded)
}

// Two browsers launched one after another on one profile, the second with a
// viewport larger than a common desktop's screen, which the checks below
// share.
func TestStagehandLaunchedBrowsers(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/login" {
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "member", Path: "/", MaxAge: 3600, HttpOnly: true})
			_, _ = io.WriteString(w, "<p>Signed in</p>")
			return
		}
		if cookie, err := r.Cookie("sid"); err == nil && cookie.Value == "member" {
			_, _ = io.WriteString(w, "<p>Welcome back</p>")
			return
		}
		_, _ = io.WriteString(w, "<p>Please sign in</p>")
	}))
	t.Cleanup(server.Close)
	ctx := t.Context()
	profile := chrometest.ProfileDir(t)

	// A sign-in a browser makes stays in its profile when the browser
	// closes, so the next browser on the profile is still signed in.
	first := launchBrowser(t, launchOptions{UserDataDir: profile})
	require.NoError(t, first.Goto(ctx, server.URL+"/login", time.Minute))
	require.NoError(t, first.Close(context.WithoutCancel(ctx)))

	second := launchBrowser(t, launchOptions{UserDataDir: profile, Viewport: &viewport{Width: 2400, Height: 1300}})
	require.NoError(t, second.Goto(ctx, server.URL+"/", time.Minute))
	text, err := second.PageText(ctx)
	require.NoError(t, err)
	assert.Contains(t, text, "Welcome back", "the profile keeps the session cookie the first browser received")

	// A window larger than a common desktop's screen gets a screen that
	// holds it, as TestStagehandScreenHoldsWindow tells.
	requireScreenHoldsWindow(t, second)

	// The process ID a launched browser reports is the browser itself:
	// ending it closes the browser. Ending any other process would leave the
	// browser answering. A browser that was ended refuses connections, or,
	// on Windows while the process is still being torn down, accepts them
	// without answering, so a refusal or a timeout counts; any reply does
	// not.
	handle := second.Handle()
	require.Positive(t, handle.BrowserPID)
	process, err := os.FindProcess(handle.BrowserPID)
	require.NoError(t, err)
	require.NoError(t, process.Kill())
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		err := browserhost.Probe(context.Background(), handle.CDPURL)
		var netErr net.Error
		stopped := errors.Is(err, browserhost.ErrUnreachable) || (errors.As(err, &netErr) && netErr.Timeout())
		assert.True(c, stopped, "the browser stops answering; last probe: %v", err)
	}, 10*time.Second, 200*time.Millisecond)
}

// A browser that stops answering DevTools does not hold up its close: the
// request to exit gives up, so the runtime can end the browser.
func TestAskToExitGivesUpOnASilentBrowser(t *testing.T) {
	t.Parallel()

	started := time.Now()
	err := askToExit(context.Background(), serveSilentBrowser(t))
	require.ErrorIs(t, err, errBrowserUnresponsive)
	require.Less(t, time.Since(started), exitRequestTimeout+10*time.Second)
}

// A browser asked to exit stops answering DevTools before it has finished
// writing its profile. Exiting a launched browser returns only once its
// process has gone, so the runtime does not end it partway through.
func TestExitLaunchedBrowserWaitsForProcess(t *testing.T) {
	t.Parallel()

	browser := startSleeper(t)
	reaped := make(chan struct{})
	go func() {
		_ = browser.Wait()
		close(reaped)
	}()
	var finished atomic.Bool
	cdpURL := serveExitingBrowser(t, func() {
		// The browser takes a while to write its profile before it exits.
		time.Sleep(500 * time.Millisecond)
		finished.Store(true)
		_ = browser.Process.Kill()
	})
	startedAt, _ := procutil.StartTime(browser.Process.Pid)

	exitLaunchedBrowser(t.Context(), browserHandle{
		CDPURL:           cdpURL,
		BrowserPID:       browser.Process.Pid,
		BrowserStartedAt: startedAt,
	})
	assert.True(t, finished.Load(), "returned while the browser was still exiting")
	<-reaped
}

// dialogPage opens an alert, a confirm, and a prompt while it loads, and
// shows how the confirm and the prompt were answered.
const dialogPage = `<p id="result"></p><script>
alert("Welcome");
const result = document.getElementById("result");
result.textContent = (confirm("Continue?") ? "confirmed" : "cancelled") + "/" + prompt("Name?", "guest");
</script>`

// A page that opens dialogs keeps loading: every dialog is accepted, a
// prompt with its default text, and reported.
func TestStagehandAcceptsDialogs(t *testing.T) {
	t.Parallel()

	eng := openShop(t, &shopModel{})
	require.NoError(t, eng.Goto(t.Context(), "data:text/html,"+url.PathEscape(dialogPage), 30*time.Second))

	text, err := eng.PageText(t.Context())
	require.NoError(t, err)
	assert.Contains(t, text, "confirmed/guest")
	assert.Equal(t, []dialog{
		{Type: "alert", Message: "Welcome"},
		{Type: "confirm", Message: "Continue?"},
		{Type: "prompt", Message: "Name?"},
	}, eng.TakeDialogs())
}

// A browser launched dismissing confirms answers a confirm with cancel and
// still accepts the alert and the prompt.
func TestStagehandDismissesConfirm(t *testing.T) {
	t.Parallel()

	eng := borrowBrowser(t, borrowOptions{Generate: (&shopModel{}).generate, DismissConfirm: true})
	require.NoError(t, eng.Goto(t.Context(), "data:text/html,"+url.PathEscape(dialogPage), 30*time.Second))

	text, err := eng.PageText(t.Context())
	require.NoError(t, err)
	assert.Contains(t, text, "cancelled/guest")
	assert.Equal(t, []dialog{
		{Type: "alert", Message: "Welcome"},
		{Type: "confirm", Message: "Continue?", Dismissed: true},
		{Type: "prompt", Message: "Name?"},
	}, eng.TakeDialogs())
}

// A page whose script never yields fails a screenshot after the page call
// timeout instead of hanging the step.
func TestStagehandBoundsUnresponsivePage(t *testing.T) {
	t.Parallel()

	eng := borrowBrowser(t, borrowOptions{Generate: (&shopModel{}).generate})
	require.NoError(t, eng.Goto(t.Context(), "data:text/html,"+url.PathEscape("<p>busy</p>"), 30*time.Second))
	// The page starts spinning only once the navigation has returned, so a
	// slow host cannot make the navigation itself wait on the busy page.
	busy := eng.(*stagehandEngine)
	_, err := busy.evaluate(t.Context(), "setTimeout(() => { for (;;) {} }, 0)")
	require.NoError(t, err)

	busy.pageCallTimeout = 2 * time.Second
	began := time.Now()
	_, err = eng.Screenshot(t.Context())
	require.ErrorContains(t, err, "the browser did not respond within 2s")
	assert.Less(t, time.Since(began), 10*time.Second)
}

// A wait for a selector on a page that stops answering ends near its own
// timeout, not at the longer bound of a single page read.
func TestStagehandSelectorWaitKeepsItsTimeout(t *testing.T) {
	t.Parallel()

	eng := borrowBrowser(t, borrowOptions{Generate: (&shopModel{}).generate})
	require.NoError(t, eng.Goto(t.Context(), "data:text/html,"+url.PathEscape("<p>busy</p>"), 30*time.Second))
	_, err := eng.(*stagehandEngine).evaluate(t.Context(), "setTimeout(() => { for (;;) {} }, 0)")
	require.NoError(t, err)

	began := time.Now()
	err = eng.WaitForSelector(t.Context(), "#missing", time.Second)
	require.ErrorContains(t, err, `selector "#missing" did not appear within 1s`)
	assert.Less(t, time.Since(began), 10*time.Second)
}

// A runtime close that fails while the browser is still running is
// reported. The browser's start time is unknown here, so closing relies on
// the runtime alone.
func TestCloseBrowserReportsRuntimeError(t *testing.T) {
	t.Parallel()

	browser := startSleeper(t)
	closeErr := errors.New("close failed")
	err := closeBrowser(t.Context(), browser.Process.Pid, 0, func(context.Context) error { return closeErr })
	require.ErrorIs(t, err, closeErr)
}

// The exit status of a command that ended the browser, such as taskkill on
// Windows, is dropped from a close error; whatever else the error reports is
// kept.
func TestWithoutExitStatus(t *testing.T) {
	t.Parallel()

	// The test binary exits with a status on a flag it does not know.
	exitStatus := exec.Command(os.Args[0], "-test.run=^TestSleeperHelper$", "-test.unknown").Run()
	require.ErrorAs(t, exitStatus, new(*exec.ExitError))
	other := errors.New("remove profile: access is denied")

	assert.NoError(t, withoutExitStatus(nil))
	assert.NoError(t, withoutExitStatus(exitStatus))
	assert.NoError(t, withoutExitStatus(fmt.Errorf("end browser: %w", exitStatus)))
	assert.Equal(t, other, withoutExitStatus(other))

	err := withoutExitStatus(errors.Join(exitStatus, other))
	require.ErrorIs(t, err, other)
	assert.False(t, errors.As(err, new(*exec.ExitError)), "the exit status is dropped: %v", err)
	assert.Equal(t, other.Error(), err.Error())
}

// On Linux a browser that exits at launch is often one that cannot use its
// sandbox, so the error names the seccomp profile that lets it start and the
// host setting that turns it off.
func TestLaunchFailureSuggestsBrowserFlags(t *testing.T) {
	if runtime.GOOS != "linux" || os.Geteuid() == 0 {
		t.Skip("the hint applies to non-root Linux users")
	}
	// With CI set the launch is refused before the browser starts.
	t.Setenv("CI", "")

	_, err := stagehandLauncher{}.Launch(t.Context(), launchOptions{
		Executable:  "/bin/false",
		Headless:    true,
		UserDataDir: t.TempDir(),
	})
	require.ErrorContains(t, err, "seccomp-chromium.json")
	require.ErrorContains(t, err, "DAGU_BROWSER_SANDBOX=false")
}

// With the sandbox on, a launch is refused where the browser runtime would
// turn the sandbox off anyway, so a browser never runs without it silently.
func TestLaunchRefusesSilentSandboxOff(t *testing.T) {
	t.Setenv("CI", "true")

	_, err := stagehandLauncher{}.Launch(t.Context(), launchOptions{
		Executable:  chrometest.Path(),
		Headless:    true,
		UserDataDir: t.TempDir(),
	})
	require.ErrorContains(t, err, "because CI is set")
	require.ErrorContains(t, err, "DAGU_BROWSER_SANDBOX=false")
}

// A browser another Dagu instance opened holds a launch back while
// browser.max_open browsers are open, whatever data directory each instance
// keeps, when both count in the same slots directory. An instance that names
// none counts under its own browser data directory.
func TestLaunchWaitsForBrowsersCountedInItsSlotsDir(t *testing.T) {
	t.Parallel()
	browserDir := t.TempDir()
	shared := filepath.Join(t.TempDir(), "slots")
	for name, tc := range map[string]struct{ slotsDir, counted string }{
		"shared slots directory": {slotsDir: shared, counted: shared},
		"own browser directory":  {slotsDir: "", counted: filepath.Join(browserDir, browserhost.OpenDirName)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			other, err := browserhost.TakeSlot(t.Context(), tc.counted, 1, nil, nil)
			require.NoError(t, err)
			t.Cleanup(other.Release)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			waited := false
			_, err = stagehandLauncher{}.Launch(ctx, launchOptions{
				NoSandbox:  true,
				BrowserDir: browserDir,
				MaxOpen:    1,
				SlotsDir:   tc.slotsDir,
				Waiting:    func() { waited = true; cancel() },
			})
			require.ErrorContains(t, err, "wait for another browser to close")
			require.True(t, waited, "the launch waited for the other instance's browser")
		})
	}
}

// A browser that starts but whose runtime cannot start in it is ended by the
// failed launch, so it does not keep running with its profile open. On
// Windows, removing a profile that a running browser holds stalls cleanup.
func TestStagehandFailedLaunchEndsBrowser(t *testing.T) {
	t.Parallel()
	chrometest.Require(t)
	if runtime.GOOS == "windows" {
		t.Skip("the browser wrapper is a shell script")
	}
	// The wrapper records the browser's arguments and disables extensions,
	// so the runtime extension never starts.
	wrapper := filepath.Join(t.TempDir(), "chrome")
	chrome := "'" + strings.ReplaceAll(chrometest.Path(), "'", `'\''`) + "'"
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" > \"$0.args\"\nexec %s \"$@\" --disable-extensions\n", chrome)
	require.NoError(t, os.WriteFile(wrapper, []byte(script), 0o700))
	// A line of the recorded arguments counts once it is written whole.
	argsPort := regexp.MustCompile(`--remote-debugging-port=(\d+)\n`)

	// The runtime gives its extension a fixed minute to start. The launch
	// ends sooner, as that minute would end it, once the runtime is seen
	// waiting for the extension.
	ctx, giveUp := context.WithCancel(t.Context())
	defer giveUp()
	go func() {
		defer giveUp()
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			args, _ := os.ReadFile(wrapper + ".args")
			if port := argsPort.FindSubmatch(args); port != nil && wakesRuntime(ctx, "http://127.0.0.1:"+string(port[1])) {
				return
			}
		}
	}()

	// A kept user agent spares the probe, which would wait for the extension
	// first.
	browserDir := t.TempDir()
	require.NoError(t, keepUserAgent(browserDir, headedUserAgent{Executable: wrapper, Product: "Chrome/1.0.0.0", UserAgent: "Mozilla/5.0 Chrome/1.0.0.0"}))
	err := withStartupSlot(func() error {
		_, err := stagehandLauncher{}.Launch(ctx, launchOptions{
			Executable:  wrapper,
			Headless:    true,
			UserDataDir: chrometest.ProfileDir(t),
			NoSandbox:   true,
			BrowserDir:  browserDir,
			Generate:    (&shopModel{}).generate,
		})
		return err
	})
	require.Error(t, err)

	args, err := os.ReadFile(wrapper + ".args")
	require.NoError(t, err, "the browser started")
	port := argsPort.FindSubmatch(args)
	require.NotNil(t, port, string(args))
	require.Eventually(t, func() bool {
		return errors.Is(browserhost.Probe(context.Background(), "http://127.0.0.1:"+string(port[1])), browserhost.ErrUnreachable)
	}, 10*time.Second, 200*time.Millisecond, "the failed launch ends the browser")
}

// serveUserAgent serves a page showing the user agent its request came
// with.
func serveUserAgent(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, r.UserAgent())
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// pageUserAgent reads the user agent a page's request came with, and the
// one its scripts see, with the brands it reports.
func pageUserAgent(t *testing.T, eng engine, pageURL string) (header, script string, brands []string) {
	t.Helper()
	require.NoError(t, eng.Goto(t.Context(), pageURL, time.Minute))
	header, err := eng.PageText(t.Context())
	require.NoError(t, err)
	raw, err := eng.(*stagehandEngine).evaluate(t.Context(), `({agent: navigator.userAgent, brands: navigator.userAgentData.brands.map((b) => b.brand)})`)
	require.NoError(t, err)
	var seen struct {
		Agent  string   `json:"agent"`
		Brands []string `json:"brands"`
	}
	require.NoError(t, json.Unmarshal(raw, &seen))
	return strings.TrimSpace(header), seen.Agent, seen.Brands
}

// A browser without a window sends the user agent it sends with one, so a
// site treats a step as it treats a person.
func TestStagehandLooksHeaded(t *testing.T) {
	t.Parallel()

	eng := borrowBrowser(t, borrowOptions{Generate: (&shopModel{}).generate})
	header, script, brands := pageUserAgent(t, eng, serveUserAgent(t))
	assert.Equal(t, header, script, "the request and the page's scripts see the same user agent")
	assert.Contains(t, header, headedProduct)
	assert.NotContains(t, header, "Headless")
	assert.NotContains(t, brands, "HeadlessChrome")
}

// A browser without a window reports a desktop's screen, one that holds its
// window, so a page that sizes itself by the screen lays out as it does for
// a person. Browsers to borrow are launched at the default size;
// TestStagehandLaunchedBrowsers checks one launched with a larger viewport.
func TestStagehandScreenHoldsWindow(t *testing.T) {
	t.Parallel()

	requireScreenHoldsWindow(t, borrowBrowser(t, borrowOptions{Generate: (&shopModel{}).generate}))
}

// requireScreenHoldsWindow requires the screen eng's browser reports to hold
// its window and to be no smaller than a common desktop's.
func requireScreenHoldsWindow(t *testing.T, eng engine) {
	t.Helper()
	require.NoError(t, eng.Goto(t.Context(), "data:text/html,<p>screen</p>", time.Minute))
	raw, err := eng.(*stagehandEngine).evaluate(t.Context(), `[screen.width, screen.height, outerWidth, outerHeight]`)
	require.NoError(t, err)
	var sizes [4]int
	require.NoError(t, json.Unmarshal(raw, &sizes))
	screenWidth, screenHeight, windowWidth, windowHeight := sizes[0], sizes[1], sizes[2], sizes[3]
	t.Logf("screen %dx%d, window %dx%d", screenWidth, screenHeight, windowWidth, windowHeight)
	assert.GreaterOrEqual(t, screenWidth, max(windowWidth, headlessScreenWidth))
	assert.GreaterOrEqual(t, screenHeight, max(windowHeight, headlessScreenHeight))
}

// loggingWrapper returns an executable that runs Chrome and logs each start
// to its .log file: the user agent the start was given, or none. With
// failProbe, a start on a probe's profile exits at once and logs probe.
func loggingWrapper(t *testing.T, failProbe bool) string {
	t.Helper()
	chrometest.Require(t)
	if runtime.GOOS == "windows" {
		t.Skip("the browser wrapper is a shell script")
	}
	probe := ""
	if failProbe {
		probe = `--user-data-dir=*dagu-browser-probe-*) echo probe >> "$0.log"; exit 1;; `
	}
	wrapper := filepath.Join(t.TempDir(), "chrome")
	chrome := "'" + strings.ReplaceAll(chrometest.Path(), "'", `'\''`) + "'"
	script := fmt.Sprintf("#!/bin/sh\nagent=none\nfor arg in \"$@\"; do case \"$arg\" in %s--user-agent=*) agent=\"${arg#--user-agent=}\";; esac; done\n"+
		"printf '%%s\\n' \"$agent\" >> \"$0.log\"\nexec %s \"$@\"\n", probe, chrome)
	require.NoError(t, os.WriteFile(wrapper, []byte(script), 0o700))
	return wrapper
}

// loggedStarts returns the starts wrapper logged after the first skip.
func loggedStarts(t *testing.T, wrapper string, skip int) []string {
	t.Helper()
	data, err := os.ReadFile(wrapper + ".log")
	require.NoError(t, err)
	return strings.Split(strings.TrimSpace(string(data)), "\n")[skip:]
}

// The user agent an executable sends with a window is learned once, by a
// browser started for it alone, and kept, so the next launch starts the
// browser once. TestCheckUserAgent and TestRestartsWith hold the rules for
// an executable updated since.
func TestStagehandLearnsUserAgentOnce(t *testing.T) {
	t.Parallel()

	wrapper := loggingWrapper(t, false)
	browserDir := t.TempDir()
	pageURL := serveUserAgent(t)
	logged := 0
	// launch starts and closes a browser, and returns the user agents its
	// starts were given and the one its page's request came with.
	launch := func() ([]string, string) {
		t.Helper()
		eng := launchBrowser(t, launchOptions{Executable: wrapper, BrowserDir: browserDir, Generate: (&shopModel{}).generate})
		header, _, _ := pageUserAgent(t, eng, pageURL)
		require.NoError(t, eng.Close(t.Context()))
		starts := loggedStarts(t, wrapper, logged)
		logged += len(starts)
		return starts, header
	}

	starts, header := launch()
	require.Len(t, starts, 2, "a probe, then the browser")
	assert.Equal(t, "none", starts[0], "the probe sends its own user agent")
	assert.Equal(t, header, starts[1])
	assert.NotContains(t, header, "Headless")

	starts, _ = launch()
	assert.Equal(t, []string{header}, starts, "the kept user agent needs no probe")
}

// A probe that cannot start the browser only warns: the browser starts, its
// own user agent tells the one it sends with a window, and it starts again
// sending that.
func TestStagehandLaunchesWhenTheProbeFails(t *testing.T) {
	t.Parallel()

	wrapper := loggingWrapper(t, true)
	var warnings []string
	eng := launchBrowser(t, launchOptions{
		Executable: wrapper, BrowserDir: t.TempDir(), Generate: (&shopModel{}).generate,
		Warn: func(message string) { warnings = append(warnings, message) },
	})
	header, _, _ := pageUserAgent(t, eng, serveUserAgent(t))
	assert.NotContains(t, header, "Headless")
	assert.Equal(t, []string{"probe", "none", header}, loggedStarts(t, wrapper, 0))
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "learn the user agent the browser sends with a window: start the browser")
}

// serveRefusals serves pages behind bot checks, answered as Cloudflare and
// AWS WAF answer, pages that show a check in a frame, pages whose check
// frames are not shown, and a forbidden page without a body.
func serveRefusals(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/checked":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Cf-Mitigated", "challenge")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "<title>Just a moment...</title><p>Checking your browser</p>")
		case "/captcha":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("X-Amzn-Waf-Action", "captcha")
			w.WriteHeader(http.StatusMethodNotAllowed)
			_, _ = io.WriteString(w, "<title>Human verification</title><p>Solve the puzzle</p>")
		case "/challenged":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("X-Amzn-Waf-Action", "challenge")
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, "<title>Verifying</title><p>Checking your browser</p>")
		case "/recaptcha":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<title>Sign in</title><form><iframe title="reCAPTCHA" width="304" height="78"
 src="https://www.google.com/recaptcha/api2/anchor?ar=1&k=site-key&co=aHR0cHM&hl=en&size=normal"></iframe></form>`)
		case "/hcaptcha":
			// A same-origin frame holds the check's frame.
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<title>Sign in</title><iframe src="/hcaptcha-form" width="400" height="200"></iframe>`)
		case "/hcaptcha-form":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<form><iframe width="303" height="78"
 src="https://newassets.hcaptcha.com/captcha/v1/abc/static/hcaptcha.html#frame=checkbox&id=0&host=example.com&sitekey=key&size=normal"></iframe></form>`)
		case "/turnstile":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<title>Sign in</title><iframe width="300" height="65"
 src="https://challenges.cloudflare.com/cdn-cgi/challenge-platform/h/b/turnstile/if/ov2/av0/rcv/abc/0x4AAA/auto/fbE/new/normal/auto/"></iframe>`)
		case "/badge":
			// An invisible reCAPTCHA shows a badge, not a check, until it must.
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<title>Sign in</title><p>Welcome</p><div style="position: fixed; bottom: 14px; right: -186px; width: 256px; height: 60px"><iframe width="256" height="60"
 src="https://www.google.com/recaptcha/api2/anchor?ar=1&k=site-key&co=aHR0cHM&hl=en&size=invisible"></iframe></div>`)
		case "/hidden":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<title>Sign in</title><p>Welcome</p><div style="visibility: hidden"><iframe width="303" height="78"
 src="https://newassets.hcaptcha.com/captcha/v1/abc/static/hcaptcha.html#frame=challenge&id=0"></iframe></div>`)
		case "/forbidden":
			w.WriteHeader(http.StatusForbidden)
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<p>Welcome</p>")
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// blockedPage loads images and a script from hosts outside the allowed
// domains. As a data: page it has no host of its own to block.
const blockedPage = `<img src="http://cdn.blocked.test/logo.png">
<img src="http://cdn.blocked.test/banner.png">
<script src="http://sso.blocked.test/login.js"></script>`

// A browser that allowed_domains limits runs these parts in turn, as it
// keeps its allowed domains for each engine that drives it.
func TestStagehandAllowedDomains(t *testing.T) {
	t.Parallel()

	// The check frames' sites are not reached.
	eng := launchBrowser(t, launchOptions{AllowedDomains: []string{"127.0.0.1"}, Generate: (&shopModel{}).generate})
	t.Run("reports blocked requests", func(t *testing.T) { testReportsBlockedRequests(t, eng) })
	t.Run("tells refused pages", func(t *testing.T) { testTellsRefusedPages(t, eng) })
}

// Requests allowed_domains blocks are counted by host.
func testReportsBlockedRequests(t *testing.T, eng engine) {
	require.NoError(t, eng.Goto(t.Context(), "data:text/html,"+url.PathEscape(blockedPage), 30*time.Second))

	// The preload scanner can request a resource again, so counts are only
	// bounded below.
	blocked := map[string]int{}
	require.Eventually(t, func() bool {
		taken, err := eng.TakeBlockedRequests()
		assert.NoError(t, err)
		for host, count := range taken {
			blocked[host] += count
		}
		return blocked["cdn.blocked.test"] >= 2 && blocked["sso.blocked.test"] >= 1
	}, 10*time.Second, 100*time.Millisecond, "blocked so far: %v", blocked)
	assert.Len(t, blocked, 2, "only blocked hosts are counted")
}

// A page a site refused tells how: a bot check the site answered with or
// the page shows in a frame, or a refusal the browser shows its own error
// page for. A check frame that is not shown, as an invisible reCAPTCHA's
// badge, is not a check.
func testTellsRefusedPages(t *testing.T, eng engine) {
	site := serveRefusals(t)
	host := urlHost(site)
	// A check that needs a person never passes on its own, so a goto onto
	// it does not wait for it.
	eng.(*stagehandEngine).botCheckWait = time.Minute
	for _, path := range []string{"/captcha", "/recaptcha", "/hcaptcha"} {
		began := time.Now()
		_ = eng.Goto(t.Context(), site+path, time.Minute)
		assert.Less(t, time.Since(began), 30*time.Second, "%s: waited for a check only a person passes", path)
	}
	// The other checks here never pass either, so each goto waits for them
	// only briefly.
	eng.(*stagehandEngine).botCheckWait = 200 * time.Millisecond
	for path, want := range map[string]refusal{
		"/checked":    {Host: host, Status: http.StatusForbidden, BotCheck: browserhost.BotCheckCloudflare},
		"/captcha":    {Host: host, Status: http.StatusMethodNotAllowed, BotCheck: browserhost.BotCheckAWSWAFCaptcha},
		"/challenged": {Host: host, Status: http.StatusAccepted, BotCheck: browserhost.BotCheckAWSWAFChallenge},
		"/recaptcha":  {Host: host, Status: http.StatusOK, BotCheck: browserhost.BotCheckRecaptcha},
		"/hcaptcha":   {Host: host, Status: http.StatusOK, BotCheck: browserhost.BotCheckHCaptcha},
		"/turnstile":  {Host: host, Status: http.StatusOK, BotCheck: browserhost.BotCheckTurnstile},
		"/forbidden":  {Host: host, Status: http.StatusForbidden},
	} {
		// A browser that shows its own error page for the answer reports
		// the navigation as failed.
		_ = eng.Goto(t.Context(), site+path, time.Minute)
		page, err := eng.PageOutcome(t.Context())
		require.NoError(t, err, path)
		refused, ok := refusalOf(page)
		require.True(t, ok, "%s: %+v", path, page)
		assert.Equal(t, want, refused, path)
	}
	for _, path := range []string{"/", "/badge", "/hidden"} {
		require.NoError(t, eng.Goto(t.Context(), site+path, time.Minute))
		page, err := eng.PageOutcome(t.Context())
		require.NoError(t, err, path)
		_, refused := refusalOf(page)
		assert.False(t, refused, "%s: %+v", path, page)
	}
}

// A wait that ends while it reads the page leaves the browser answering: a
// read whose context had ended as it wrote to the browser runtime would
// close the runtime's connection to the browser.
func TestStagehandWaitEndingMidReadKeepsBrowser(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/checked" {
			w.Header().Set("Cf-Mitigated", "challenge")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "<title>Just a moment...</title><p>Checking your browser</p>")
			return
		}
		// A page that changes all the time never settles, and one that keeps
		// its main thread busy reads slowly, as on a loaded host.
		_, _ = io.WriteString(w, `<p id="clock"></p><script>setInterval(() => {
  const end = Date.now() + 30; while (Date.now() < end) {}
  clock.textContent = Date.now();
}, 40);</script>`)
	}))
	t.Cleanup(server.Close)
	for name, tc := range map[string]struct {
		path string
		// limit sets the wait's limit, and wait waits.
		limit func(*stagehandEngine, time.Duration)
		wait  func(*stagehandEngine, context.Context)
	}{
		"bot check": {
			path:  "/checked",
			limit: func(e *stagehandEngine, d time.Duration) { e.botCheckWait = d },
			wait:  (*stagehandEngine).awaitBotCheck,
		},
		"settle": {
			path:  "/changing",
			limit: func(e *stagehandEngine, d time.Duration) { e.settleWait = d },
			wait: func(e *stagehandEngine, ctx context.Context) {
				e.settleDocument(ctx, time.Now().Add(e.settleWait), time.Time{})
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eng := borrowBrowser(t, borrowOptions{Generate: (&shopModel{}).generate})
			e := eng.(*stagehandEngine)
			tc.limit(e, 0)
			require.NoError(t, eng.Goto(t.Context(), server.URL+tc.path, time.Minute))
			require.Equal(t, tc.path == "/checked", e.showsBotCheckToWaitFor(t.Context()))
			// Waits a few milliseconds apart end at every moment of a read.
			for i := range 80 {
				limit := time.Duration(i) * 1500 * time.Microsecond
				tc.limit(e, limit)
				tc.wait(e, t.Context())
				_, err := e.DocumentID(t.Context())
				require.NoError(t, err, "after a wait of %s", limit)
			}
		})
	}
}

// serveCheckThatPasses serves a page behind a bot check that passes on its
// own a moment after it loads, as one that needs no person does: it marks
// the browser and loads the page again.
func serveCheckThatPasses(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if _, err := r.Cookie("passed"); err == nil {
			_, _ = io.WriteString(w, "<p>Welcome</p>")
			return
		}
		w.Header().Set("Cf-Mitigated", "challenge")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `<title>Just a moment...</title><p>Checking your browser</p>
<script>setTimeout(() => { document.cookie = "passed=1; path=/"; location.reload(); }, 1000);</script>`)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// Going to a page behind a bot check that passes on its own returns once it
// passed, so the next operation reads the page and not the check.
func TestStagehandWaitsForBotCheckToPass(t *testing.T) {
	t.Parallel()

	eng := borrowBrowser(t, borrowOptions{Generate: (&shopModel{}).generate})
	require.NoError(t, eng.Goto(t.Context(), serveCheckThatPasses(t), time.Minute))
	text, err := eng.PageText(t.Context())
	require.NoError(t, err)
	assert.Contains(t, text, "Welcome")
	page, err := eng.PageOutcome(t.Context())
	require.NoError(t, err)
	_, refused := refusalOf(page)
	assert.False(t, refused, "%+v", page)
}

// A real page's snapshot renders as the outline the renderer is built for,
// so a change in the tree the browser runtime reports shows up here.
func TestStagehandSnapshotOutlinesThePage(t *testing.T) {
	t.Parallel()
	chrometest.Require(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, `<html><head><title>Sign in</title></head><body>
<h1>Portal</h1>
<form><label>Login ID <input name="id" value="typed-id"></label>
<label>Status <select><option>All</option><option selected>Open</option></select></label>
<button type="submit">Sign in</button></form>
<a href="/help">Help</a></body></html>`)
	}))
	t.Cleanup(server.Close)
	eng := borrowBrowser(t, borrowOptions{Generate: (&shopModel{}).generate})
	require.NoError(t, eng.Goto(t.Context(), server.URL+"/login", time.Minute))

	snap, err := eng.Snapshot(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "Sign in", snap.Title)
	assert.Equal(t, server.URL+"/login", snap.URL)
	text, _, _ := renderOutline(snap, outlineOptions{})
	assert.Equal(t, `heading: Portal
form
  [] textbox "Login ID"
  [] select "Status" = Open; options: All, Open
  [] button "Sign in"
[] link "Help" -> /help`, regexp.MustCompile(`\[[^\]]+\]`).ReplaceAllString(text, "[]"))

	// The ID before an element finds it again: an element operation acts on
	// it by its XPath, as a replayed action does.
	selected, help, err := elementAct(snap, elementOperation{kind: opSelect, element: elementRef(t, text, `select "Status"`), text: "All"}, nil)
	require.NoError(t, err)
	assert.Equal(t, `Select "All" in the "Status" dropdown`, selected)
	done, err := eng.Replay(t.Context(), help, nil, time.Minute)
	require.NoError(t, err)
	assert.True(t, done, "the select takes the option")
	_, click, err := elementAct(snap, elementOperation{kind: opClick, element: elementRef(t, text, `link "Help"`)}, nil)
	require.NoError(t, err)
	done, err = eng.Replay(t.Context(), click, nil, time.Minute)
	require.NoError(t, err)
	assert.True(t, done)
	assert.Eventually(t, func() bool {
		current, err := eng.CurrentURL(t.Context())
		return err == nil && current == server.URL+"/help"
	}, 10*time.Second, 100*time.Millisecond, "clicking the link by its ID follows it")
}

// elementRef is the ID the outline shows before the line holding what.
func elementRef(t *testing.T, outline, what string) string {
	t.Helper()
	for line := range strings.SplitSeq(outline, "\n") {
		if strings.Contains(line, what) {
			id, _, _ := strings.Cut(strings.TrimSpace(line), "] ")
			return strings.TrimPrefix(id, "[")
		}
	}
	t.Fatalf("no line holds %s in:\n%s", what, outline)
	return ""
}

// A model call still running when the engine detaches ends with it, so the
// kept browser's runtime closes and the next engine reattaches at once.
func TestStagehandDetachEndsAModelCallItWaitsOn(t *testing.T) {
	t.Parallel()
	called := make(chan struct{})
	calledOnce := sync.OnceFunc(func() { close(called) })
	hanging := func(ctx context.Context, _ generateRequest) (generateResponse, error) {
		calledOnce()
		<-ctx.Done()
		return generateResponse{}, ctx.Err()
	}
	lease := leaseBrowser(t)
	eng := lease.attach(t, borrowOptions{Generate: hanging})
	require.NoError(t, eng.Goto(t.Context(), "data:text/html,"+strings.ReplaceAll(shopPage, "#", "%23"), time.Minute))
	// The act is abandoned once the model is called, which leaves the call
	// running, as an act that timed out does.
	actCtx, abandon := context.WithCancel(t.Context())
	acted := make(chan error, 1)
	go func() {
		_, err := eng.Act(actCtx, "Click Add to cart", nil, nil, time.Minute)
		acted <- err
	}()
	select {
	case <-called:
	case err := <-acted:
		t.Fatalf("the act returned before calling the model: %v", err)
	}
	abandon()
	require.Error(t, <-acted, "the act waits on a model that never answers")
	require.NoError(t, lease.detach(t.Context()), "the runtime closes once its model call ends")

	reattached := lease.attach(t, borrowOptions{Generate: (&shopModel{}).generate})
	require.NoError(t, reattached.Goto(t.Context(), "data:text/html,"+strings.ReplaceAll(shopPage, "#", "%23"), time.Minute))
}

// serveRowForm serves a page built of frames whose form, in a frame, is laid
// out in a table: each control is named only by the label cell of its row,
// as forms of older sites are, two fields of a date range share one, and
// one field follows a button. Outside the table, a field and a field in
// the shadow root of its host are named by nothing but their name
// attributes.
func serveRowForm(t *testing.T) string {
	t.Helper()
	pages := map[string]string{
		"/":     `<frameset cols="30%,70%"><frame src="/menu"><frame name="main" src="/form"></frameset>`,
		"/menu": `<p>Menu</p>`,
		"/form": `<form><table border="1">
<tr><th>工種又は業種</th><td><select name="KoujiSyubetu"><option></option><option>土木一式工事</option></select></td></tr>
<tr><th>案件名</th><td><input type="text" name="AnkenName"></td></tr>
<tr><td>添付あり</td><td><input type="checkbox" name="Tenpu"></td></tr>
<tr><th>入札予定日範囲</th><td><input type="text" name="DateFrom"> ～ <input type="text" name="DateTo"></td></tr>
<tr><th>文字列検索</th><td><input type="text" name="Mojiretu"> <select name="AndOr"><option>AND</option><option>OR</option></select></td></tr>
<tr><th>担当課</th><td><button type="button">選択</button></td><td><input type="text" name="Tantoka"></td></tr>
<tr><td><input type="text" name="FreeWord"></td></tr>
</table><x-field id="host"><input type="text" name="Slotted"></x-field></form>
<script>document.getElementById("host").attachShadow({mode: "open"}).innerHTML = '<input type="text" name="Inner"><slot></slot>'</script>`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, pages[r.URL.Path])
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// A control a form names only by its table row, or by its name attribute,
// in a frame, is outlined by that name and taken by an element operation by
// its ID: a select picks its option, a field takes text, and a checkbox is
// checked. Fields that share a row's label are told apart by their order,
// and a field in a shadow root takes its own name attribute.
func TestStagehandNamesControlsByTheirRow(t *testing.T) {
	t.Parallel()

	eng := borrowBrowser(t, borrowOptions{Generate: (&shopModel{}).generate})
	require.NoError(t, eng.Goto(t.Context(), serveRowForm(t), time.Minute))
	snap, err := eng.Snapshot(t.Context())
	require.NoError(t, err)
	outline, _, _ := renderOutline(snap, outlineOptions{})
	idOf := func(line string) string {
		t.Helper()
		match := regexp.MustCompile(`\[(\d+-\d+)\] ` + regexp.QuoteMeta(line)).FindStringSubmatch(outline)
		require.NotNil(t, match, "%s in\n%s", line, outline)
		return match[1]
	}

	for _, op := range []elementOperation{
		{kind: opSelect, element: idOf(`select "工種又は業種"`), text: "土木一式工事"},
		{kind: opType, element: idOf(`textbox "案件名"`), text: "道路"},
		{kind: opClick, element: idOf(`checkbox "添付あり"`)},
		{kind: opType, element: idOf(`textbox "入札予定日範囲 2"`), text: "2026/04/30"},
		{kind: opType, element: idOf(`textbox "FreeWord"`), text: "舗装"},
	} {
		_, action, err := elementAct(snap, op, nil)
		require.NoError(t, err, op.element)
		replayed, err := eng.Replay(t.Context(), action, nil, time.Minute)
		require.NoError(t, err, op.element)
		require.True(t, replayed, op.element)
	}

	snap, err = eng.Snapshot(t.Context())
	require.NoError(t, err)
	outline, _, _ = renderOutline(snap, outlineOptions{})
	assert.Contains(t, outline, `select "工種又は業種" = 土木一式工事`)
	assert.Contains(t, outline, `checkbox "添付あり" [checked]`)
	assert.Contains(t, outline, `textbox "入札予定日範囲 1"`)
	assert.Contains(t, outline, `textbox "文字列検索"`)
	assert.Contains(t, outline, `select "文字列検索" = AND`)
	assert.Contains(t, outline, `textbox "担当課"`)
	assert.Contains(t, outline, `textbox "Inner"`)
	assert.Contains(t, outline, `textbox "Slotted"`)
	typed, err := eng.(*stagehandEngine).evaluate(t.Context(), `Object.fromEntries([...frames[1].document.querySelectorAll("input[type=text]")].map((input) => [input.name, input.value]))`)
	require.NoError(t, err)
	assert.JSONEq(t, `{"AnkenName":"道路","DateFrom":"","DateTo":"2026/04/30","Mojiretu":"","Tantoka":"","FreeWord":"舗装","Slotted":""}`, string(typed))
}

// A launch that lost its port to another process, whether the launch found
// it in use or the browser could not bind it, tries another port. Other
// failures end the launch at once.
func TestOnFreePort(t *testing.T) {
	t.Parallel()

	inUse := fmt.Errorf("launch browser: %w", syscall.EADDRINUSE)
	taken := errors.Join(errPortTaken, errors.New("launch browser: wait for Chrome debugging port"))
	tests := []struct {
		name         string
		errs         []error
		wantErr      bool
		wantAttempts int
	}{
		{name: "port in use once", errs: []error{inUse, nil}, wantAttempts: 2},
		{name: "port taken once", errs: []error{taken, nil}, wantAttempts: 2},
		{name: "port taken every time", errs: []error{taken, inUse, taken}, wantErr: true, wantAttempts: portAttempts},
		{name: "other failure", errs: []error{errors.New("executable not found")}, wantErr: true, wantAttempts: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			attempts := 0
			port, err := onFreePort(func(port int) (int, error) {
				attempts++
				return port, tt.errs[attempts-1]
			})
			assert.Equal(t, tt.wantAttempts, attempts)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.NotZero(t, port)
		})
	}
}

// A launch that failed while another process holds its port lost the port,
// so it is tried again.
func TestMarkPortTaken(t *testing.T) {
	t.Parallel()

	held, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = held.Close() })
	port := held.Addr().(*net.TCPAddr).Port
	failed := errors.New("launch browser: wait for Chrome debugging port: context deadline exceeded")

	marked := markPortTaken(failed, port)
	assert.ErrorIs(t, marked, errPortTaken)
	assert.ErrorIs(t, marked, failed)

	inUse := fmt.Errorf("launch browser: %w", syscall.EADDRINUSE)
	assert.Same(t, inUse, markPortTaken(inUse, port), "already retried as in use")
	assert.NoError(t, markPortTaken(nil, port))
}

// The browser that took a launch's debugging port, while the launch's own
// browser serves the port at ::1, can exit while the launch still waits on
// it, as another run's browser does when its run ends. The launch then gives
// up the port at once, instead of waiting out the start timeout on a closed
// connection.
func TestWatchFallbackPortSeesTakerExit(t *testing.T) {
	t.Parallel()
	own, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skip("the host has no IPv6 loopback for the browser to move to")
	}
	port := strconv.Itoa(own.Addr().(*net.TCPAddr).Port)
	held, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", port))
	if err != nil {
		_ = own.Close()
		t.Skip("another process holds the port at 127.0.0.1")
	}
	profile := t.TempDir()
	serveProfileBrowser(t, own, profile)
	taker, takerProbes := serveProfileBrowser(t, held, t.TempDir())

	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		watchFallbackPort(ctx, cancel, taker.URL, "http://"+net.JoinHostPort("::1", port), profile)
	}()

	// While the taker answers, the launch may still finish on it, and
	// confirmLaunched then tells it is not the launch's own. The watch asks
	// the taker only once it has seen the launch's browser at ::1.
	require.Eventually(t, func() bool { return takerProbes.Load() > 0 }, 30*time.Second, 10*time.Millisecond)
	require.NoError(t, context.Cause(ctx))
	taker.Close()
	select {
	case <-watched:
	case <-time.After(30 * time.Second):
		t.Fatal("the watch never saw the taker exit")
	}
	assert.ErrorIs(t, context.Cause(ctx), errPortTaken)
}

type fakeBrowserCloser struct {
	closed int
}

func (f *fakeBrowserCloser) Close(context.Context) error {
	f.closed++
	return nil
}

// When nothing answers at cdpURL anymore (e.g., the browser that took the
// port exited between launchLocal and confirmLaunched), confirmLaunched closes
// its own launched browser and marks the error with errPortTaken so onFreePort
// retries on another port.
func TestConfirmLaunchedRetriesWhenBrowserExited(t *testing.T) {
	t.Parallel()

	profile := t.TempDir()

	closedURL := "http://" + nettest.RefusedAddr

	t.Run("unreachable browser marks errPortTaken and retries via onFreePort", func(t *testing.T) {
		t.Parallel()

		ownListener, err := net.Listen("tcp4", "127.0.0.1:0")
		require.NoError(t, err)
		ownServer, _ := serveProfileBrowser(t, ownListener, profile)

		var firstCloser, secondCloser fakeBrowserCloser
		attempts := 0
		got, err := onFreePort(func(port int) (int, error) {
			attempts++
			if attempts == 1 {
				err := confirmLaunched(t.Context(), &firstCloser, closedURL, profile)
				require.ErrorIs(t, err, errPortTaken)
				require.ErrorIs(t, err, browserhost.ErrUnreachable)
				return 0, err
			}
			if err := confirmLaunched(t.Context(), &secondCloser, ownServer.URL, profile); err != nil {
				return 0, err
			}
			return port, nil
		})
		require.NoError(t, err)
		assert.NotZero(t, got)
		assert.Equal(t, 2, attempts)
		assert.Equal(t, 1, firstCloser.closed)
		assert.Equal(t, 0, secondCloser.closed)
	})

	t.Run("non-unreachable error does not mark errPortTaken", func(t *testing.T) {
		t.Parallel()

		broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		t.Cleanup(broken.Close)

		var closer fakeBrowserCloser
		err := confirmLaunched(t.Context(), &closer, broken.URL, profile)
		require.Error(t, err)
		assert.NotErrorIs(t, err, errPortTaken)
		assert.Equal(t, 1, closer.closed)
	})

	t.Run("cancelled context does not mark errPortTaken", func(t *testing.T) {
		t.Parallel()

		// A dial that the context ends reads as unreachable too. That race
		// cannot be staged through confirmLaunched, which checks the context
		// before it dials, so its marking is checked directly.
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		err := markPortVacated(ctx, fmt.Errorf("identify the launched browser: %w", browserhost.ErrUnreachable))
		require.ErrorIs(t, err, browserhost.ErrUnreachable)
		assert.NotErrorIs(t, err, errPortTaken)
	})
}

// A browser another process starts on the launch's debugging port after the
// launch checked it, as one another run starts at the same moment, answers
// the launch in place of its own. That browser is left running, and the
// launch starts its own on another port.
func TestStagehandLaunchLeavesABrowserThatTookItsPort(t *testing.T) {
	t.Parallel()
	path := chrometest.Require(t)
	if runtime.GOOS == "windows" {
		t.Skip("the browser wrapper is a shell script")
	}

	// The test starts another browser on the port before the launch's own.
	profile := chrometest.ProfileDir(t)
	wrapper := racingWrapper(t, path, profile)

	type other struct {
		cdpURL string
		err    error
	}
	started := make(chan other, 1)
	otherProfile := t.TempDir()
	go func() {
		// The wrapper waits for the go file even when the race cannot be set
		// up, so the launch ends and the test reports why.
		defer func() { _ = os.WriteFile(wrapper+".go", nil, 0o600) }()
		cdpURL, err := startBrowserOnRacedPort(t.Context(), path, wrapper+".port", otherProfile)
		started <- other{cdpURL: cdpURL, err: err}
	}()

	eng := launchBrowser(t, launchOptions{Executable: wrapper, UserDataDir: profile, Generate: (&shopModel{}).generate})
	raced := <-started
	require.NoError(t, raced.err)

	cdpURL := eng.Handle().CDPURL
	assert.NotEqual(t, raced.cdpURL, cdpURL)
	owned, err := browserhost.UsesProfile(t.Context(), cdpURL, profile)
	require.NoError(t, err)
	assert.True(t, owned, "the launch drives its own browser")
	_, err = browserhost.BrowserVersion(t.Context(), raced.cdpURL)
	assert.NoError(t, err, "the browser that took the port still runs")
}

// A launch whose debugging port another process holds as the browser starts,
// as a server that bound it a moment after the launch chose it, finds the
// browser serving the port at ::1 instead and starts it again on another
// port, though the other process lets the port go before the browser's start
// would time out.
func TestStagehandLaunchMovesOffAHeldPort(t *testing.T) {
	t.Parallel()
	path := chrometest.Require(t)
	if runtime.GOOS == "windows" {
		t.Skip("the browser wrapper is a shell script")
	}
	loopback6, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skip("the host has no IPv6 loopback for the browser to move to")
	}
	_ = loopback6.Close()

	profile := chrometest.ProfileDir(t)
	wrapper := racingWrapper(t, path, profile)
	type hold struct {
		port string
		err  error
	}
	held := make(chan hold, 1)
	go func() {
		defer func() { _ = os.WriteFile(wrapper+".go", nil, 0o600) }()
		port, err := waitForRacedPort(t.Context(), wrapper+".port")
		if err != nil {
			held <- hold{err: err}
			return
		}
		server, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", port))
		held <- hold{port: port, err: err}
		if err != nil {
			return
		}
		defer func() { _ = server.Close() }()
		_ = os.WriteFile(wrapper+".go", nil, 0o600)
		// The server lets the port go once the browser serves it at ::1, so
		// the port is free again by the time the launch would give up on it.
		moved := "http://" + net.JoinHostPort("::1", port)
		tick := time.NewTicker(racedPollInterval)
		defer tick.Stop()
		for {
			if _, err := browserhost.BrowserVersion(t.Context(), moved); err == nil {
				return
			}
			select {
			case <-t.Context().Done():
				return
			case <-tick.C:
			}
		}
	}()

	eng := launchBrowser(t, launchOptions{Executable: wrapper, UserDataDir: profile, Generate: (&shopModel{}).generate})
	taken := <-held
	require.NoError(t, taken.err)

	cdpURL := eng.Handle().CDPURL
	assert.NotEqual(t, "http://127.0.0.1:"+taken.port, cdpURL)
	owned, err := browserhost.UsesProfile(t.Context(), cdpURL, profile)
	require.NoError(t, err)
	assert.True(t, owned, "the launch drives its own browser")
}

// racingWrapper returns a wrapper of the test browser at path whose first
// start on profile writes its debugging port to the wrapper's path plus
// ".port" and waits for the wrapper's path plus ".go" before it starts the
// browser, so the test can take the port first. Starts that learn the user
// agent run unraced.
func racingWrapper(t *testing.T, path, profile string) string {
	t.Helper()
	wrapper := filepath.Join(t.TempDir(), "chrome")
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	script := "#!/bin/sh\n" +
		"main=\nport=\n" +
		"for arg in \"$@\"; do case \"$arg\" in --user-data-dir=" + quote(profile) + ") main=1;; --remote-debugging-port=*) port=\"${arg#--remote-debugging-port=}\";; esac; done\n" +
		"if [ -n \"$main\" ] && [ ! -e \"$0.raced\" ]; then\n" +
		"  : > \"$0.raced\"\n" +
		"  printf '%s\\n' \"$port\" > \"$0.port.tmp\"; mv \"$0.port.tmp\" \"$0.port\"\n" +
		"  while [ ! -e \"$0.go\" ]; do sleep 0.1; done\n" +
		"fi\n" +
		"exec " + quote(path) + " \"$@\"\n"
	require.NoError(t, os.WriteFile(wrapper, []byte(script), 0o700)) //nolint:gosec // test browser wrapper must be executable
	keepLearnedUserAgent(t, wrapper)
	return wrapper
}

// keepLearnedUserAgent keeps for executable, a wrapper of the test browser,
// the user agent the test browsers learned, once they have, so a launch of
// executable starts no browser to learn it.
func keepLearnedUserAgent(t *testing.T, executable string) {
	t.Helper()
	agent, ok := loadUserAgent(testBrowserDir(t), userAgentKey(chrometest.Path()))
	if !ok {
		return
	}
	agent.Executable = executable
	require.NoError(t, keepUserAgent(testBrowserDir(t), agent))
}

// racedBrowserStartLimit only guards against a browser that hangs. A loaded
// CI host can take long to start one.
const racedBrowserStartLimit = 2 * time.Minute

// racedPollInterval spaces a raced test's looks at the launch it races.
const racedPollInterval = 50 * time.Millisecond

// waitForRacedPort returns the debugging port a racingWrapper wrote to
// portFile. The wait lasts as long as ctx, as the launch can first wait for
// other tests' browsers to start.
func waitForRacedPort(ctx context.Context, portFile string) (string, error) {
	tick := time.NewTicker(racedPollInterval)
	defer tick.Stop()
	for {
		if data, err := os.ReadFile(portFile); err == nil { //nolint:gosec // test-owned file
			return strings.TrimSpace(string(data)), nil
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("the launch never reported its port: %w", ctx.Err())
		case <-tick.C:
		}
	}
}

// startBrowserOnRacedPort waits for portFile, starts a browser on profile at
// the port it names, and returns that browser's CDP URL once it answers. The
// browser ends with ctx.
func startBrowserOnRacedPort(ctx context.Context, path, portFile, profile string) (string, error) {
	port, err := waitForRacedPort(ctx, portFile)
	if err != nil {
		return "", err
	}
	tick := time.NewTicker(racedPollInterval)
	defer tick.Stop()
	cmd := exec.CommandContext(ctx, path, "--headless", "--no-sandbox", "--no-first-run", "--no-default-browser-check", //nolint:gosec // test Chrome
		"--remote-allow-origins=*", "--password-store=basic", "--use-mock-keychain",
		"--remote-debugging-port="+port, "--user-data-dir="+profile, "about:blank")
	if err := cmd.Start(); err != nil {
		return "", err
	}
	go func() { _ = cmd.Wait() }()
	cdpURL := "http://127.0.0.1:" + port
	limit := time.After(racedBrowserStartLimit)
	for {
		if _, err := browserhost.BrowserVersion(ctx, cdpURL); err == nil {
			return cdpURL, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-limit:
			return "", errors.New("the browser on the raced port never answered")
		case <-tick.C:
		}
	}
}

// An extract whose answer holds only empty values ends as found nothing,
// blank rows are dropped, and nulls the runtime rejects fail in words that
// name the fields and the page. The fake model answers without the bridge's
// correction, so the nulls reach the runtime.
func TestStagehandExtractBlankAnswers(t *testing.T) {
	t.Parallel()
	statements := map[string]any{"type": "object", "required": []any{"statements"}, "properties": map[string]any{
		"statements": map[string]any{"type": "array", "items": map[string]any{
			"type": "object", "required": []any{"speaker", "answer"},
			"properties": map[string]any{"speaker": map[string]any{"type": "string"}, "answer": map[string]any{"type": "string"}},
		}},
	}}
	tests := map[string]struct {
		answer       string
		values       map[string]any
		foundNothing bool
		err          string
	}{
		"nulls the runtime rejects are told in words": {
			answer: `{"statements":[{"speaker":null,"answer":null}]}`,
			err:    "the model's answer does not fit the extract schema: statements[0].answer is not a string; statements[0].speaker is not a string, on http://",
		},
		"an empty list": {
			answer:       `{"statements":[]}`,
			values:       map[string]any{"statements": []any{}},
			foundNothing: true,
		},
		"empty strings": {
			answer:       `{"statements":[{"speaker":"","answer":" "}]}`,
			values:       map[string]any{"statements": []any{}},
			foundNothing: true,
		},
		"blank items are dropped": {
			answer: `{"statements":[{"speaker":"Ann","answer":"Yes"},{"speaker":"","answer":""}]}`,
			values: map[string]any{"statements": []any{map[string]any{"speaker": "Ann", "answer": "Yes"}}},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answer := func(_ context.Context, req generateRequest) (generateResponse, error) {
				if strings.Contains(string(req.Schema), "completed") {
					return generateResponse{JSON: json.RawMessage(`{"completed":true,"progress":"done"}`)}, nil
				}
				return generateResponse{JSON: json.RawMessage(tt.answer)}, nil
			}
			eng := borrowBrowser(t, borrowOptions{Generate: answer})
			require.NoError(t, eng.Goto(t.Context(), serveShop(t), time.Minute))
			var warnings []string
			op := &operator{eng: eng, bridge: &modelBridge{}, warn: func(_ int, message string) { warnings = append(warnings, message) }}
			result, err := op.extract(t.Context(), 0, extractSpec{Instruction: "The statements", Schema: statements}, time.Minute)
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.values, result.Values)
			assert.Equal(t, tt.foundNothing, result.FoundNothing)
			if tt.foundNothing {
				require.Len(t, warnings, 1)
				assert.Contains(t, warnings[0], "extract found nothing on http://")
			} else {
				assert.Empty(t, warnings)
			}
		})
	}
}
