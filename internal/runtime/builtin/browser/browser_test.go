// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package browser

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dagucloud/dagu/v3/internal/agentsession/host"
	"github.com/dagucloud/dagu/v3/internal/browserhost"
	"github.com/dagucloud/dagu/v3/internal/browserhost/writegate"
	cmnconfig "github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/replaycache"
	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/ir"
	llmpkg "github.com/dagucloud/dagu/v3/internal/llm"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/builtin/internal/agentstep"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testRun is one DAG run whose browser step executions share a data
// directory, a browser, and a model.
type testRun struct {
	t         *testing.T
	dataDir   string
	artifacts string
	engine    *fakeEngine
	launcher  *fakeLauncher
	provider  *scriptedProvider
	secrets   map[string]string
	// noSandbox is the host's setting that turns off the browser sandbox.
	noSandbox bool
	// hostCertificates are the client certificates the host config names.
	hostCertificates []cmnconfig.BrowserClientCertificate
	hostTrustedCAs   []cmnconfig.BrowserTrustedCA
	// hostGuard is the host config's guard_client_certificates.
	hostGuard *bool
	// hostWriteGate and hostWritePolicy are the host config's
	// browser.write_gate and browser.write_policy.
	hostWriteGate   string
	hostWritePolicy string
	// maxOpen and slotsDir are the host config's browser.max_open and
	// browser.slots_dir.
	maxOpen  int
	slotsDir string
	// base is the context executions run under, in place of the test's,
	// for a test that cancels one.
	base context.Context
	// noModel runs the step without an llm block.
	noModel bool
	// noAsk runs the step where a browser left open for an ask cannot
	// outlive the step process, as on Windows.
	noAsk bool
	// foreachItem is the foreach item whose body runs the step, if any.
	foreachItem string
	foreachLane string
	// recordingsDir is the directory of the run's recordings, and
	// namespaceDataDir the data directory of its namespace; each is dataDir
	// when empty.
	recordingsDir    string
	namespaceDataDir string
	// namespace is the name of the run's namespace, which a run on a worker
	// does not know.
	namespace string
	dagName   string
	library   bool
}

func newTestRun(t *testing.T, answer func(*llmpkg.ChatRequest) (string, error)) *testRun {
	t.Helper()
	engine := newFakeEngine()
	run := &testRun{
		t:         t,
		dataDir:   t.TempDir(),
		artifacts: t.TempDir(),
		engine:    engine,
		launcher:  &fakeLauncher{engine: engine},
		provider:  &scriptedProvider{answer: answer},
		namespace: "ops",
	}
	// A browser a step keeps while it waits for a person is closed by the
	// reaper, which tests do not run, so the profile directory it owns,
	// outside the test's temporary directories, is removed here.
	t.Cleanup(func() {
		records, _ := browserhost.NewStore(filepath.Join(run.dataDir, browserhost.DataDirName)).List()
		for _, record := range records {
			if record.OwnsUserDataDir {
				_ = os.RemoveAll(record.UserDataDir)
			}
		}
	})
	return run
}

// stepExecution is one execution of the browser step.
type stepExecution struct {
	exec   *browserExecutor
	stdout bytes.Buffer
	stderr bytes.Buffer
	err    error
}

func (r *testRun) execute(withJSON string, session *ir.AgentSession) *stepExecution {
	r.t.Helper()
	return r.executeStep("shop", withJSON, session)
}

// executeStep runs the browser step named name.
func (r *testRun) executeStep(name, withJSON string, session *ir.AgentSession) *stepExecution {
	r.t.Helper()
	var with map[string]any
	require.NoError(r.t, json.Unmarshal([]byte(withJSON), &with))
	step := ir.Step{
		ID:             name,
		Name:           name,
		ExecutorConfig: ir.ExecutorConfig{Type: executorType, Config: with},
		LLM:            &ir.LLMConfig{Provider: "openai", Model: "test-model"},
	}
	if r.noModel {
		step.LLM = nil
	}
	created, err := newExecutor(r.t.Context(), step)
	require.NoError(r.t, err)
	execution := &stepExecution{exec: created.(*browserExecutor)}
	execution.exec.launcher = r.launcher
	execution.exec.askSupported = !r.noAsk
	execution.exec.newProvider = func(context.Context, *ir.LLMConfig) (llmpkg.Provider, error) {
		return r.provider, nil
	}
	execution.exec.SetStdout(&execution.stdout)
	execution.exec.SetStderr(&execution.stderr)
	execution.exec.SetAgentSession(session)
	execution.err = execution.exec.Run(r.context())
	return execution
}

func (r *testRun) context() context.Context {
	scope := value.NewEnvScope(nil, false).WithEntry(runenv.EnvKeyDAGRunArtifactsDir, r.artifacts, value.EnvSourceDAGEnv)
	for name, secret := range r.secrets {
		scope = scope.WithEntry(name, secret, value.EnvSourceSecret)
	}
	ctx := cmnconfig.WithConfig(cmp.Or(r.base, r.t.Context()), &cmnconfig.Config{
		Paths: cmnconfig.PathsConfig{DataDir: r.dataDir},
		Browser: cmnconfig.BrowserConfig{
			NoSandbox: r.noSandbox, ClientCertificates: r.hostCertificates, TrustedCAs: r.hostTrustedCAs, GuardClientCertificates: r.hostGuard,
			WriteGate: r.hostWriteGate, WritePolicy: r.hostWritePolicy, MaxOpen: r.maxOpen, SlotsDir: r.slotsDir,
		},
	})
	return runtime.WithEnv(ctx, runtime.Env{
		Context: runtime.Context{
			DAG:        &ir.DAG{Name: cmp.Or(r.dagName, "orders")},
			Library:    r.library,
			DAGRunID:   "run-1",
			RootDAGRun: ir.NewDAGRunRef("month-end", "root-1"),
			WorkerID:   "worker-a",
			Namespace:  r.namespace,
			// The run's starter gives the default namespace's DAGs the data
			// directory.
			RecordingsDir:    cmp.Or(r.recordingsDir, r.dataDir),
			NamespaceDataDir: cmp.Or(r.namespaceDataDir, r.dataDir),
		},
		Scope:       scope,
		ForeachItem: r.foreachItem,
		ForeachLane: r.foreachLane,
	})
}

func (r *testRun) owner() host.Run {
	ctx := r.context()
	return runtime.SessionRun(ctx, runtime.GetEnv(ctx).Context)
}

func (r *testRun) records() []browserhost.Record {
	r.t.Helper()
	records, err := browserhost.NewStore(filepath.Join(r.dataDir, browserhost.DataDirName)).List()
	require.NoError(r.t, err)
	return records
}

func eventNames(session *ir.AgentSession) []string {
	names := make([]string, 0, len(session.Events))
	for _, event := range session.Events {
		if event.Type == agentstep.EventOperation {
			names = append(names, event.Name+":"+event.Status)
		}
	}
	return names
}

// extracted returns the outputs the step published from what it extracted,
// leaving out the downloads list every browser step publishes when it saved
// nothing.
func extracted(exec *browserExecutor) map[string]any {
	outputs := maps.Clone(exec.GetOutputs())
	if files, ok := outputs[ir.BrowserOutputDownloads].([]string); ok && len(files) == 0 {
		delete(outputs, ir.BrowserOutputDownloads)
	}
	return outputs
}

// eventVias lists name:status:via for every operation event, with an empty
// via for an operation that decides nothing.
func eventVias(session *ir.AgentSession) []string {
	var out []string
	for _, event := range session.Events {
		if event.Type == agentstep.EventOperation {
			out = append(out, event.Name+":"+event.Status+":"+event.Via)
		}
	}
	return out
}

const checkoutSteps = `{
	"url": "https://shop.example.com/cart",
	"do": [
		{"act": "Click the checkout button"},
		{"expect": "The order is confirmed"},
		{"extract": {"instruction": "The order number", "schema": {"type": "object", "properties": {"order": {"type": "string"}}}}}
	]
}`

func TestRunPublishesExtractedOutputs(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(map[string]string{"The order number": `{"order":"A-100"}`}, "The order is confirmed"))
	execution := run.execute(checkoutSteps, nil)
	require.NoError(t, execution.err)

	assert.Equal(t, map[string]any{"order": "A-100"}, extracted(execution.exec))
	var stdout map[string]any
	require.NoError(t, json.Unmarshal(execution.stdout.Bytes(), &stdout))
	assert.Equal(t, "A-100", stdout["order"])
	assert.Contains(t, execution.stderr.String(), `[1/3] act "Click the checkout button"`)

	session := execution.exec.GetAgentSession()
	assert.Equal(t, ir.AgentSessionSucceeded, session.State)
	assert.Equal(t, []string{"goto:completed", "act:completed", "expect:completed", "extract:completed"}, eventNames(session))
	assert.Positive(t, session.Usage.TotalTokens)

	assert.True(t, run.engine.closed)
	assert.Empty(t, run.records(), "a finished step keeps no browser session")
	assert.NoFileExists(t, filepath.Join(run.artifacts, "browser", "shop", "01-final.png"), "a successful step keeps no screenshot by default")
}

// An extract whose published values are all empty completes as found
// nothing, with a warning and a screenshot of the page it read. Fields the
// schema does not list are not published, so they do not count as found.
func TestExtractFoundNothingWarnsAndCapturesPage(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		answer string
		order  string
		want   map[string]any
	}{
		"empty values": {
			answer: `{"order":""}`,
			order:  `{"type": "string"}`,
			want:   map[string]any{"order": ""},
		},
		"unlisted fields": {
			answer: `{"order":null,"note":"no orders yet"}`,
			order:  `{"type": ["string", "null"]}`,
			want:   map[string]any{"order": nil},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newTestRun(t, pageModel(map[string]string{"The order number": tt.answer}))
			execution := run.execute(`{"url": "https://shop.example.com/cart", "do": [
				{"extract": {"instruction": "The order number", "schema": {"type": "object", "required": ["order"], "properties": {"order": `+tt.order+`}}}}
			]}`, nil)
			require.NoError(t, execution.err)

			assert.Equal(t, tt.want, extracted(execution.exec))
			assert.Contains(t, execution.stderr.String(), "extract found nothing on https://shop.example.com/cart")
			assert.Equal(t, []string{"goto:completed", "extract:completed"}, eventNames(execution.exec.GetAgentSession()))
			assert.FileExists(t, filepath.Join(run.artifacts, "browser", "shop", "01-found-nothing.png"))
		})
	}
}

// The extract's detail shows the answer as the model wrote it: with the
// blank rows its outputs drop, and with &, < and > unescaped.
func TestExtractDetailShowsAnswerAsRead(t *testing.T) {
	t.Parallel()

	answer := `{"link":"https://shop.example.com/search?q=a&page=2","rows":[{"name":"Alpha"},{"name":""}]}`
	run := newTestRun(t, pageModel(map[string]string{"The search results": answer}))
	execution := run.execute(`{"url": "https://shop.example.com/cart", "do": [
		{"extract": {"instruction": "The search results", "schema": {"type": "object", "properties": {
			"link": {"type": "string", "format": "uri"},
			"rows": {"type": "array", "items": {"type": "object", "properties": {"name": {"type": "string"}}}}
		}}}}
	]}`, nil)
	require.NoError(t, execution.err)

	assert.Equal(t, []any{map[string]any{"name": "Alpha"}}, extracted(execution.exec)["rows"])
	assert.Contains(t, execution.stderr.String(), answer)
}

// An extract answered with null rather than an object fails. A paged
// extract would otherwise add later pages' items to a nil map.
func TestExtractRejectsNullAnswer(t *testing.T) {
	t.Parallel()

	eng := newFakeEngine()
	eng.attach(func(context.Context, generateRequest) (generateResponse, error) {
		return generateResponse{JSON: json.RawMessage("null")}, nil
	})
	op := &operator{eng: eng, bridge: &modelBridge{}, warn: func(int, string) {}}
	_, err := op.extract(t.Context(), 0, extractSpec{Instruction: "The orders", Schema: map[string]any{"type": "object"}}, time.Minute)
	require.ErrorContains(t, err, "extract returned a non-object value")
}

func TestWhenSkipsOperation(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	execution := run.execute(`{"do": [
		{"act": "Close the cookie banner", "when": "A cookie banner is visible"},
		{"act": "Click the checkout button"}
	]}`, nil)
	require.NoError(t, execution.err)

	assert.Equal(t, []string{"Click the checkout button"}, run.engine.actInstructions())
	assert.Equal(t, []string{"act:skipped", "act:completed"}, eventNames(execution.exec.GetAgentSession()))
}

func TestExpectFailureCapturesPage(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	execution := run.execute(`{"do": [{"expect": "The order is confirmed"}]}`, nil)

	require.ErrorContains(t, execution.err, "do[0] expect failed: expectation not met: the page does not show it")
	session := execution.exec.GetAgentSession()
	assert.Equal(t, ir.AgentSessionFailed, session.State)
	assert.Contains(t, session.LastError, "expectation not met")
	assert.True(t, run.engine.closed)
	assert.FileExists(t, filepath.Join(run.artifacts, "browser", "shop", "01-failure.png"))
}

// A fixed expect after an act whose click submits a form reads the page
// again when the document the click loads replaced the script context a
// read ran in, and fails on that only once its window passes.
func TestExpectReadsAgainAPageBetweenDocuments(t *testing.T) {
	t.Parallel()

	const steps = `{"do": [
		{"act": "Press the Save button"},
		{"expect": {"text": "Saved", "within": "%s"}}
	]}`
	run := newTestRun(t, pageModel(nil))
	run.engine.setPageText("Saved")
	run.engine.textReadsLoseContext = 1
	execution := run.execute(fmt.Sprintf(steps, "10s"), nil)
	require.NoError(t, execution.err)
	assert.Equal(t, []string{"act:completed", "expect:completed"}, eventNames(execution.exec.GetAgentSession()))

	unreadable := newTestRun(t, pageModel(nil))
	unreadable.engine.setPageText("Saved")
	unreadable.engine.textReadsLoseContext = math.MaxInt
	execution = unreadable.execute(fmt.Sprintf(steps, "300ms"), nil)
	require.ErrorContains(t, execution.err,
		"do[1] expect failed: the browser lost its connection to the page: a new document replaced its script context")
}

// A failure on a window another page opened and that stays open in front
// of it names that page and captures it, since the window hides it.
func TestFailureOnAWindowCapturesThePageBehindIt(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.engine.opener = "Bids"
	execution := run.execute(`{"do": [{"expect": "The results are listed"}]}`, nil)

	require.ErrorContains(t, execution.err, `the page read is a window that the page "Bids" opened and that is still open in front of it; browser/shop/02-failure-opener.png shows that page`)
	assert.FileExists(t, filepath.Join(run.artifacts, "browser", "shop", "01-failure.png"))
	assert.FileExists(t, filepath.Join(run.artifacts, "browser", "shop", "02-failure-opener.png"))
}

// A browser a previous attempt left open that does not close keeps its
// record, so the reaper can retry, and the new attempt fails instead of
// replacing that record with its own browser.
func TestStaleBrowserThatWillNotCloseFailsTheStep(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	stale := browserhost.Record{
		ID:       browserhost.StepKey(run.owner(), "", "shop").ID,
		DAGRunID: "run-1",
		StepName: "shop",
		State:    browserhost.StateDetached,
		Deadline: time.Now().Add(time.Hour),
		CDPURL:   serveHungBrowser(t),
	}
	require.NoError(t, browserhost.NewStore(filepath.Join(run.dataDir, browserhost.DataDirName)).Save(stale))

	execution := run.execute(`{"do": [{"act": "Click the checkout button"}]}`, nil)

	require.ErrorContains(t, execution.err, "close the browser a previous attempt left open")
	assert.Empty(t, run.launcher.launches, "no browser starts")
	records := run.records()
	require.Len(t, records, 1)
	assert.Equal(t, stale.CDPURL, records[0].CDPURL)
}

// The step in one foreach item leaves alone the browser the same step opened
// in another item of the same run, which is still running.
func TestForeachItemLeavesOtherItemsBrowser(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	other := browserhost.Record{
		ID:       browserhost.StepKey(run.owner(), "item-0", "shop").ID,
		DAGRunID: "run-1",
		StepName: "shop",
		State:    browserhost.StateRunning,
		OwnerPID: os.Getpid(),
		// Closing it would fail the step.
		CDPURL: serveHungBrowser(t),
	}
	require.NoError(t, browserhost.NewStore(filepath.Join(run.dataDir, browserhost.DataDirName)).Save(other))

	run.foreachItem = "item-1"
	execution := run.execute(`{"do": [{"act": "Click the checkout button"}]}`, nil)

	require.NoError(t, execution.err)
	records := run.records()
	require.Len(t, records, 1, "the other item's browser keeps its record")
	assert.Equal(t, other.CDPURL, records[0].CDPURL)
}

// Dialogs the browser accepted appear in the timeline after the operation
// that opened them, masked like other page text.
func TestAcceptedDialogsAreReported(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.secrets = map[string]string{"TOKEN": "s3cr3t-token"}
	run.engine.actDialogs = []dialog{{Type: "confirm", Message: "Send s3cr3t-token?"}}
	execution := run.execute(`{"do": [{"act": "Click the checkout button"}, {"screenshot": "after"}]}`, nil)
	require.NoError(t, execution.err)

	session := execution.exec.GetAgentSession()
	assert.Equal(t, []string{"act:completed", "dialog:completed", "screenshot:completed"}, eventNames(session))
	assert.Contains(t, execution.stderr.String(), `[1/2] dialog "Send *******?" → accepted confirm`)
}

// Under on_confirm: dismiss, the browser is launched dismissing confirms, and
// a dismissed confirm is reported as such without failing the step.
func TestDismissedConfirmIsReported(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.engine.actDialogs = []dialog{{Type: "confirm", Message: "Delete this record permanently?", Dismissed: true}}
	execution := run.execute(`{"browser": {"on_confirm": "dismiss"}, "do": [{"act": "Click the Archive button"}, {"screenshot": "after"}]}`, nil)
	require.NoError(t, execution.err)

	require.Len(t, run.launcher.launches, 1)
	assert.True(t, run.launcher.launches[0].DismissConfirm)
	session := execution.exec.GetAgentSession()
	assert.Equal(t, []string{"act:completed", "dialog:completed", "screenshot:completed"}, eventNames(session))
	assert.Contains(t, execution.stderr.String(), `[1/2] dialog "Delete this record permanently?" → dismissed confirm`)
}

// The browser counts toward the host's browser.max_open where the host config
// says, which every Dagu process on the host shares.
func TestBrowserCountsWhereTheHostConfigSays(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.maxOpen, run.slotsDir = 2, t.TempDir()
	execution := run.execute(`{"do": [{"screenshot": "page"}]}`, nil)
	require.NoError(t, execution.err)

	require.Len(t, run.launcher.launches, 1)
	assert.Equal(t, 2, run.launcher.launches[0].MaxOpen)
	assert.Equal(t, run.slotsDir, run.launcher.launches[0].SlotsDir)
}

// Under on_confirm: fail, a confirm is dismissed and fails the operation
// that opened it with the dialog's message; other dialogs are still only
// reported.
func TestUnexpectedConfirmFailsOperation(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.engine.actDialogs = []dialog{
		{Type: "alert", Message: "Welcome"},
		{Type: "confirm", Message: "Delete this record permanently?", Dismissed: true},
	}
	execution := run.execute(`{"browser": {"on_confirm": "fail"}, "do": [{"act": "Click the Archive button"}, {"screenshot": "after"}]}`, nil)

	require.EqualError(t, execution.err, `browser: do[0] act failed: confirm dialog "Delete this record permanently?" was not expected`)
	require.Len(t, run.launcher.launches, 1)
	assert.True(t, run.launcher.launches[0].DismissConfirm)
	session := execution.exec.GetAgentSession()
	assert.Equal(t, []string{"act:completed", "dialog:completed", "dialog:failed"}, eventNames(session))
	assert.Contains(t, execution.stderr.String(), `[1/2] dialog "Welcome" → accepted alert`)
	assert.Contains(t, execution.stderr.String(), `[1/2] dialog "Delete this record permanently?" → dismissed confirm`)
}

// A resumed step keeps dismissing confirms in the browser it reattaches.
func TestAskResumeKeepsOnConfirm(t *testing.T) {
	t.Parallel()

	const steps = `{
		"browser": {"on_confirm": "fail"},
		"do": [
			{"ask": {"prompt": "Enter the code", "as": "otp"}},
			{"act": "Type %otp% and submit"}
		]
	}`
	run := newTestRun(t, pageModel(nil))
	waiting := run.execute(steps, nil)
	require.NoError(t, waiting.err)
	session := waiting.exec.GetAgentSession()
	require.Len(t, session.Interactions, 1)
	session.Interactions[0].Status = ir.AgentInteractionAnswered
	session.Interactions[0].Answers = [][]string{{"123456"}}
	require.NoError(t, run.execute(steps, session).err)

	require.Len(t, run.launcher.reattachOptions, 1)
	assert.True(t, run.launcher.reattachOptions[0].DismissConfirm)
}

// A confirm the page opens while the step waits for downloads at its end is
// still reported, and under on_confirm: fail fails the step instead of
// letting it succeed.
func TestConfirmDuringFinalWaitFailsStep(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.engine.lateDialogs = []dialog{{Type: "confirm", Message: "Leave without saving?", Dismissed: true}}
	execution := run.execute(`{"browser": {"on_confirm": "fail"}, "do": [{"act": "Click the Archive button"}]}`, nil)

	require.EqualError(t, execution.err, `browser: do[0] act failed: confirm dialog "Leave without saving?" was not expected`)
	assert.Equal(t, []string{"act:completed", "dialog:failed"}, eventNames(execution.exec.GetAgentSession()))
}

// Under on_confirm: dismiss, a confirm opened during the final wait is
// reported and the step succeeds.
func TestConfirmDuringFinalWaitIsReported(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.engine.lateDialogs = []dialog{{Type: "confirm", Message: "Leave without saving?", Dismissed: true}}
	execution := run.execute(`{"browser": {"on_confirm": "dismiss"}, "do": [{"act": "Click the Archive button"}]}`, nil)

	require.NoError(t, execution.err)
	assert.Equal(t, []string{"act:completed", "dialog:completed"}, eventNames(execution.exec.GetAgentSession()))
	assert.Contains(t, execution.stderr.String(), `[1/1] dialog "Leave without saving?" → dismissed confirm`)
}

// A confirm opened while the step waits for downloads before an ask is
// reported before the browser detaches, and under on_confirm: fail fails
// the step instead of waiting.
func TestConfirmBeforeAskFailsStep(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.engine.lateDialogs = []dialog{{Type: "confirm", Message: "Leave without saving?", Dismissed: true}}
	execution := run.execute(`{"browser": {"on_confirm": "fail"}, "do": [
		{"act": "Click the Archive button"},
		{"ask": {"prompt": "Enter the code", "as": "otp"}}
	]}`, nil)

	require.EqualError(t, execution.err, `browser: do[0] act failed: confirm dialog "Leave without saving?" was not expected`)
	assert.False(t, run.engine.detached, "the step fails instead of waiting")
	assert.Equal(t, []string{"act:completed", "dialog:failed"}, eventNames(execution.exec.GetAgentSession()))
}

// A download that does not finish while the step waits before an ask fails
// the operation that started it, not the ask.
func TestDownloadBeforeAsk(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.engine.lateDownloadErr = errors.New("download of invoice.pdf did not finish within 2m0s")
	execution := run.execute(`{"do": [
		{"act": "Download the latest invoice"},
		{"ask": {"prompt": "Enter the code", "as": "otp"}}
	]}`, nil)

	require.ErrorContains(t, execution.err, "do[0] download failed: download of invoice.pdf did not finish")
	assert.False(t, run.engine.detached, "the step fails instead of waiting")
}

// A download that does not finish while the step waits at its end fails
// the operation that ran last, not one its when skipped after it.
func TestDownloadAfterSkippedOperation(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.engine.lateDownloadErr = errors.New("download of invoice.pdf did not finish within 2m0s")
	execution := run.execute(`{"do": [
		{"act": "Download the latest invoice"},
		{"act": "Close the banner", "when": {"text": "Cookies"}}
	]}`, nil)

	require.ErrorContains(t, execution.err, "do[0] download failed: download of invoice.pdf did not finish")
	assert.Equal(t, []string{"act:completed", "act:skipped"}, eventNames(execution.exec.GetAgentSession()))
}

// A confirm the step did not expect fails it even when the same operation
// sent a write a rehearsal would have stopped at; the write stays reported.
func TestUnexpectedConfirmFailsRehearsal(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.engine.handle.WriteGate = runningGate()
	run.engine.actWrites = []writegate.Event{blockedSave}
	run.engine.actDialogs = []dialog{{Type: "confirm", Message: "Delete this record permanently?", Dismissed: true}}
	execution := run.execute(`{"browser": {"on_confirm": "fail", "write_gate": "rehearse"}, "do": [
		{"act": "Click the Save button"},
		{"screenshot": "after"}
	]}`, nil)

	require.EqualError(t, execution.err, `browser: do[0] act failed: confirm dialog "Delete this record permanently?" was not expected`)
	status, err := execution.exec.DetermineNodeStatus()
	require.NoError(t, err)
	assert.NotEqual(t, ir.NodePartiallySucceeded, status)
	assert.Equal(t, []string{"act:completed", "dialog:failed", "write:blocked"}, eventNames(execution.exec.GetAgentSession()))
}

// Requests allowed_domains blocked appear in the timeline after the operation
// that made them, counted per host.
func TestBlockedRequestsAreReported(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.engine.actBlocked = map[string]int{"cdn.example.net": 2, "sso.example.net": 1}
	execution := run.execute(`{"do": [{"act": "Click the checkout button"}, {"screenshot": "after"}]}`, nil)
	require.NoError(t, execution.err)

	session := execution.exec.GetAgentSession()
	assert.Equal(t, []string{"act:completed", "allowed_domains:blocked", "screenshot:completed"}, eventNames(session))
	assert.Contains(t, execution.stderr.String(),
		"[1/2] allowed_domains blocked 3 requests: cdn.example.net (2), sso.example.net (1)\n")
}

// A step that fails after requests were blocked names the blocked hosts in
// its error, since a broken page usually fails a later operation.
func TestFailureNamesBlockedHosts(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.engine.actBlocked = map[string]int{"sso.example.net": 1}
	execution := run.execute(`{"do": [
		{"act": "Click the sign-in button"},
		{"expect": {"text": "Signed in", "within": "1ms"}}
	]}`, nil)

	require.EqualError(t, execution.err, `browser: do[1] expect failed: expectation not met: the page text does not contain "Signed in"; `+
		"browser.allowed_domains blocked 1 request: sso.example.net (1)")
}

// cloudflareCheck is what the browser shows when shop.example.com answers
// with a Cloudflare bot check.
var cloudflareCheck = pageOutcome{Host: "shop.example.com", Status: 403, BotCheck: browserhost.BotCheckCloudflare}

const cloudflareRefusal = "shop.example.com answered with a Cloudflare bot check (HTTP 403) in place of the page"

// A page the site refused is reported once while the browser shows it, and
// named in the failure it explains, however long after it the step fails.
func TestRefusedPageIsReported(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil, "The page asks to verify"))
	run.engine.outcome = cloudflareCheck
	execution := run.execute(`{"url": "https://shop.example.com/cart", "do": [
		{"act": "Click the verify box", "when": "The page asks to verify"},
		{"wait": {"duration": "1ms"}},
		{"expect": {"text": "Order placed", "within": "1ms"}, "when": "The page asks to verify"}
	]}`, nil)

	require.EqualError(t, execution.err, `browser: do[2] expect failed: expectation not met: the page text does not contain "Order placed"; `+cloudflareRefusal)
	assert.Equal(t, []string{"goto:completed", "page:refused", "act:completed", "wait:completed"}, eventNames(execution.exec.GetAgentSession()))
	assert.Contains(t, execution.stderr.String(), "page refused: "+cloudflareRefusal+"\n")
}

// A step that fails on a page the site refused keeps the recordings it
// replayed: the refusal says nothing about them.
func TestRefusedPageKeepsReplays(t *testing.T) {
	t.Parallel()

	const steps = `{"url": "https://shop.example.com/cart", "do": [
		{"act": "Click the checkout button", "when": "The cart is shown"},
		{"expect": {"text": "Order placed", "within": "1ms"}}
	]}`
	run := newTestRun(t, pageModel(nil, "The cart is shown"))
	run.engine.setPageText("Order placed")
	require.NoError(t, run.execute(steps, nil).err)

	run.engine.setPageText("Just a moment...")
	run.engine.outcome = cloudflareCheck
	refused := run.execute(steps, nil)
	require.ErrorContains(t, refused.err, "bot check")
	assert.Contains(t, eventNames(refused.exec.GetAgentSession()), "act:cache-hit")

	run.engine.setPageText("Order placed")
	run.engine.outcome = pageOutcome{}
	assert.Contains(t, eventNames(run.execute(steps, nil).exec.GetAgentSession()), "act:cache-hit")
}

// A page the site refused fails the operation that would work on it before
// it runs, so an extract never reads a refusal page as an empty one.
func TestRefusedPageFailsNextOperation(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(map[string]string{"Every order": `{"orders":[]}`}))
	run.engine.outcome = cloudflareCheck
	execution := run.execute(`{"url": "https://shop.example.com/orders", "do": [
		{"extract": {"instruction": "Every order the table lists", "schema": {"type": "object", "properties": {"orders": {"type": "array"}}}}}
	]}`, nil)

	require.EqualError(t, execution.err, "browser: do[0] extract failed: "+cloudflareRefusal)
	assert.Equal(t, []string{"goto:completed", "page:refused"}, eventNames(execution.exec.GetAgentSession()))
	assert.Empty(t, execution.stdout.String())
	assert.Empty(t, execution.exec.GetOutputs())
	assert.Empty(t, run.provider.calls, "nothing is read from a refused page")
}

// A guarded operation decides on a refused page as on any other: one whose
// when does not hold is skipped, and one whose when holds runs, since the
// step chose to go on there. An extract never runs there, guarded or not.
func TestRefusedPageGuardedOperations(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(map[string]string{"The order number": `{"order":"A-100"}`}, "The page asks to verify"))
	run.engine.outcome = cloudflareCheck
	execution := run.execute(`{"url": "https://shop.example.com/orders", "do": [
		{"act": "Close the cookie banner", "when": "A cookie banner is visible"},
		{"act": "Click the verify box", "when": "The page asks to verify"},
		{"extract": {"instruction": "The order number", "schema": {"type": "object", "properties": {"order": {"type": "string"}}}}, "when": "The page asks to verify"}
	]}`, nil)

	require.EqualError(t, execution.err, "browser: do[2] extract failed: "+cloudflareRefusal)
	assert.Equal(t, []string{"goto:completed", "page:refused", "act:skipped", "act:completed"}, eventNames(execution.exec.GetAgentSession()))
	assert.Empty(t, execution.exec.GetOutputs())
}

// A when can wait while a check passes, so an operation it skips leaves
// the page read again: the refusal seen before the wait does not fail the
// operations that follow.
func TestRefusedPageClearedDuringSkippedWhen(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(map[string]string{"The order number": `{"order":"A-100"}`}))
	run.engine.outcome, run.engine.outcomeClearsAfterTextReads = cloudflareCheck, 1
	execution := run.execute(`{"url": "https://shop.example.com/orders", "do": [
		{"act": "Click the verify box", "when": {"text": "Verify you are human", "within": "1ms"}},
		{"extract": {"instruction": "The order number", "schema": {"type": "object", "properties": {"order": {"type": "string"}}}}}
	]}`, nil)

	require.NoError(t, execution.err)
	assert.Equal(t, map[string]any{"order": "A-100", "downloads": []string{}}, execution.exec.GetOutputs())
	assert.Equal(t, []string{"goto:completed", "page:refused", "act:skipped", "extract:completed"}, eventNames(execution.exec.GetAgentSession()))
}

// A goto does not work on the page, so it runs on a refused one and the
// step goes on where it leaves the refusal behind.
func TestRefusedPageLeftByGoto(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(map[string]string{"The order number": `{"order":"A-100"}`}))
	run.engine.outcome, run.engine.outcomeAt = cloudflareCheck, "https://shop.example.com/orders"
	execution := run.execute(`{"url": "https://shop.example.com/orders", "do": [
		{"wait": {"duration": "1ms"}},
		{"goto": "https://shop.example.com/orders?page=2"},
		{"extract": {"instruction": "The order number", "schema": {"type": "object", "properties": {"order": {"type": "string"}}}}}
	]}`, nil)

	require.NoError(t, execution.err)
	assert.Equal(t, map[string]any{"order": "A-100"}, extracted(execution.exec))
	assert.Equal(t, []string{"goto:completed", "page:refused", "wait:completed", "goto:completed", "extract:completed"}, eventNames(execution.exec.GetAgentSession()))
}

// A step whose last operation leaves the browser on a refused page fails
// at its end, so the refusal never passes as success.
func TestRefusedPageFailsStepEnd(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.engine.outcome = cloudflareCheck
	execution := run.execute(`{"url": "https://shop.example.com/orders", "do": [{"wait": {"duration": "1ms"}}]}`, nil)

	require.EqualError(t, execution.err, "browser: "+cloudflareRefusal)
	assert.Equal(t, []string{"goto:completed", "page:refused", "wait:completed"}, eventNames(execution.exec.GetAgentSession()))
	assert.Equal(t, ir.AgentSessionFailed, execution.exec.GetAgentSession().State)
}

// The browser sandbox stays on unless the host configuration turns it off.
func TestHostSandboxSetting(t *testing.T) {
	t.Parallel()

	for _, noSandbox := range []bool{false, true} {
		run := newTestRun(t, pageModel(nil))
		run.noSandbox = noSandbox
		require.NoError(t, run.execute(`{"do": [{"act": "Click the checkout button"}]}`, nil).err)

		require.Len(t, run.launcher.launches, 1)
		assert.Equal(t, noSandbox, run.launcher.launches[0].NoSandbox)
	}
}

// When the model answers that no element matches, the error says so and names
// the model, because some models give that answer for every request.
func TestActWithNoMatchingElementNamesTheModel(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, func(*llmpkg.ChatRequest) (string, error) { return `{}`, nil })
	execution := run.execute(`{"do": [{"act": "Click the checkout button"}]}`, nil)

	require.ErrorContains(t, execution.err,
		"do[0] act failed: the model (test-model) answered that no element on the page matches the instruction")
	require.ErrorContains(t, execution.err, "try another model")
}

// A click that loads a new document can detach the page before the act
// reports back. The new document shows the click went through, so the step
// goes on without clicking again, which could submit a form twice.
func TestActLosingPageToNewDocumentCompletes(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.engine.actNavigatesTo = "https://shop.example.com/orders"
	run.engine.actLosesPage = 1
	execution := run.execute(`{"url": "https://shop.example.com/login", "do": [
		{"act": "Click the sign-in button"},
		{"expect": {"url": "/orders"}}
	]}`, nil)
	require.NoError(t, execution.err)

	assert.Equal(t, []string{"Click the sign-in button"}, run.engine.actInstructions())
	assert.Equal(t, []string{"goto:completed", "act:completed", "expect:completed"}, eventNames(execution.exec.GetAgentSession()))
}

// An act that lost the page while the page kept its document did not take
// effect, so it runs once more; losing the page again fails the step.
func TestActLosingPageKeepingDocumentRunsAgain(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		losses  int
		wantErr string
	}{
		{losses: 1},
		{losses: 2, wantErr: "do[0] act failed: the browser lost its connection to the page"},
	} {
		run := newTestRun(t, pageModel(nil))
		run.engine.actLosesPage = tc.losses
		execution := run.execute(`{"url": "https://shop.example.com/login", "do": [{"act": "Click the sign-in button"}]}`, nil)

		assert.Len(t, run.engine.actInstructions(), 2, "losses: %d", tc.losses)
		if tc.wantErr != "" {
			require.ErrorContains(t, execution.err, tc.wantErr)
			continue
		}
		require.NoError(t, execution.err)
		assert.Contains(t, execution.stderr.String(), "running it again")
	}
}

// An act that lost its script context while the page kept its document lost
// it to a frame that loaded a new document, which the act may have caused,
// so the step fails instead of acting again.
func TestActLosingContextKeepingDocumentFails(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.engine.actLosesPage = 1
	run.engine.pageLoss = errFakeContextLost
	execution := run.execute(`{"url": "https://shop.example.com/login", "do": [{"act": "Click the sign-in button"}]}`, nil)

	require.ErrorContains(t, execution.err, "do[0] act failed: "+errPageContextLost.Error())
	assert.Len(t, run.engine.actInstructions(), 1, "no second act")
}

func TestSecretInInstructionIsRejected(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.secrets = map[string]string{"VENDOR_PASSWORD": "hunter2-secret"}
	execution := run.execute(`{"do": [{"act": "Type hunter2-secret into the password field"}]}`, nil)

	require.ErrorContains(t, execution.err, "do[0].act contains the value of secret VENDOR_PASSWORD")
	assert.Empty(t, run.launcher.launches, "no browser starts")
	assert.Zero(t, run.provider.callCount(), "no model call is made")
}

func TestVariablesReachTheBrowserOnly(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	execution := run.execute(`{
		"variables": {"password": "hunter2-secret"},
		"do": [{"act": "Type %password% into the password field"}]
	}`, nil)
	require.NoError(t, execution.err)

	require.Len(t, run.engine.acts, 1)
	assert.Equal(t, map[string]string{"password": "hunter2-secret"}, run.engine.acts[0].variables)
	for _, call := range run.provider.calls {
		for _, message := range call.Messages {
			assert.NotContains(t, message.Content, "hunter2-secret")
		}
	}
}

// The browser is told which variables hold a declared secret, however
// short, so what it reports leaves their values out. A plain variable is
// not secret.
func TestActKnowsSecretVariables(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.secrets = map[string]string{"VENDOR_PIN": "42", "VENDOR_FILE": "77\n", "BLANK": "\n"}
	execution := run.execute(`{
		"variables": {"pin": "42", "login": "alice-42", "door": "77", "account": "Checking"},
		"do": [{"act": "Type %pin% into the PIN field"}]
	}`, nil)
	require.NoError(t, execution.err)

	require.Len(t, run.engine.acts, 1)
	assert.Equal(t, []string{"door", "login", "pin"}, run.engine.acts[0].secret)
}

// A repeated run replays recorded actions instead of asking the model, and
// a replay that no longer works falls back to the model and is re-recorded.
func TestReplayCache(t *testing.T) {
	t.Parallel()

	const steps = `{"url": "https://shop.example.com/cart", "do": [{"act": "Click the checkout button"}]}`
	run := newTestRun(t, pageModel(nil))

	first := run.execute(steps, nil)
	require.NoError(t, first.err)
	modelCalls := run.provider.callCount()
	require.Positive(t, modelCalls)

	second := run.execute(steps, nil)
	require.NoError(t, second.err)
	assert.Equal(t, modelCalls, run.provider.callCount(), "a cache hit makes no model call")
	assert.Equal(t, []string{"goto:completed", "act:cache-hit"}, eventNames(second.exec.GetAgentSession()))

	run.engine.replayFails = true
	third := run.execute(steps, nil)
	require.NoError(t, third.err)
	assert.Greater(t, run.provider.callCount(), modelCalls)
	assert.Equal(t, []string{"goto:completed", "act:healed"}, eventNames(third.exec.GetAgentSession()))
}

// Every operation event says how the operation ran: a replayed recording by
// its elements, an act, extract, or statement the model answered, an exact
// check without a model, and nothing for an operation that decides nothing.
func TestOperationEventsReportVia(t *testing.T) {
	t.Parallel()

	const steps = `{"url": "https://shop.example.com/cart", "do": [
		{"act": "Click the checkout button"},
		{"expect": {"text": "Order placed"}},
		{"expect": "The order is confirmed"},
		{"act": "Close the banner", "when": "A cookie banner is visible"},
		{"act": "Close the banner", "when": {"text": "Cookies"}}
	]}`
	run := newTestRun(t, pageModel(nil, "The order is confirmed"))
	run.engine.setPageText("Order placed")

	first := run.execute(steps, nil)
	require.NoError(t, first.err)
	assert.Equal(t, []string{
		"goto:completed:",
		"act:completed:model",
		"expect:completed:exact",
		"expect:completed:model",
		"act:skipped:model",
		"act:skipped:exact",
	}, eventVias(first.exec.GetAgentSession()))

	second := run.execute(steps, nil)
	require.NoError(t, second.err)
	assert.Equal(t, "act:cache-hit:element", eventVias(second.exec.GetAgentSession())[1])

	run.engine.replayFails = true
	third := run.execute(steps, nil)
	require.NoError(t, third.err)
	assert.Equal(t, "act:healed:model", eventVias(third.exec.GetAgentSession())[1])
}

func TestExtractReportsModelVia(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(map[string]string{"The order number": `{"order":"A-100"}`}))
	execution := run.execute(`{"do": [{"extract": {"instruction": "The order number", "schema": {"type": "object", "properties": {"order": {"type": "string"}}}}}]}`, nil)
	require.NoError(t, execution.err)
	assert.Equal(t, []string{"extract:completed:model"}, eventVias(execution.exec.GetAgentSession()))
}

func TestReplayCacheCanBeDisabled(t *testing.T) {
	t.Parallel()

	const steps = `{"cache": false, "do": [{"act": "Click the checkout button"}]}`
	run := newTestRun(t, pageModel(nil))
	require.NoError(t, run.execute(steps, nil).err)
	require.NoError(t, run.execute(steps, nil).err)

	assert.Empty(t, run.engine.replays)
	assert.Len(t, run.engine.acts, 2)
}

// operationVias returns the kind and via of each operation event, such as
// act:element.
func operationVias(session *ir.AgentSession) []string {
	vias := make([]string, 0, len(session.Events))
	for _, event := range session.Events {
		if event.Type == agentstep.EventOperation {
			vias = append(vias, event.Name+":"+event.Via)
		}
	}
	return vias
}

// cacheFile returns the contents of the shop step's replay cache.
func (r *testRun) cacheFile() string {
	r.t.Helper()
	data, err := os.ReadFile(replaycache.New(filepath.Join(r.dataDir, browserhost.DataDirName)).Path("orders", "shop"))
	require.NoError(r.t, err)
	return string(data)
}

// Under ai: never, a recorded act replays with no model configured, and the
// timeline says each operation ran without one.
func TestNeverReplaysWithoutModel(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.engine.pageText = "Order placed"
	require.NoError(t, run.execute(`{"url": "https://shop.example.com/cart", "do": [{"act": "Click the checkout button"}]}`, nil).err)
	modelCalls := run.provider.callCount()

	run.noModel = true
	replayed := run.execute(`{"url": "https://shop.example.com/cart", "ai": "never", "do": [
		{"act": "Click the checkout button"},
		{"expect": {"text": "Order placed"}},
		{"screenshot": "placed"}
	]}`, nil)
	require.NoError(t, replayed.err)

	assert.Equal(t, modelCalls, run.provider.callCount(), "no model call")
	assert.Len(t, run.engine.actInstructions(), 1, "the browser runtime does not act")
	session := replayed.exec.GetAgentSession()
	assert.Equal(t, []string{"goto:completed", "act:cache-hit", "expect:completed", "screenshot:completed"}, eventNames(session))
	assert.Equal(t, []string{"goto:", "act:element", "expect:exact", "screenshot:"}, operationVias(session))
	assert.Zero(t, session.Usage.TotalTokens)
}

// An act under ai: never with nothing recorded fails without asking the
// model, and the step's other recordings stay.
func TestNeverWithoutRecordingFails(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	require.NoError(t, run.execute(`{"url": "https://shop.example.com/cart", "do": [{"act": "Click the checkout button"}]}`, nil).err)
	cache := run.cacheFile()
	modelCalls := run.provider.callCount()

	run.noModel = true
	failed := run.execute(`{"url": "https://shop.example.com/cart", "ai": "never", "do": [
		{"act": "Click the checkout button"},
		{"act": "Accept the terms"}
	]}`, nil)

	require.ErrorContains(t, failed.err, "do[1] act failed: the act cannot run without AI: there is no recording of it on this host")
	assert.Equal(t, modelCalls, run.provider.callCount())
	assert.Len(t, run.engine.actInstructions(), 1)
	assert.Equal(t, cache, run.cacheFile(), "the replayed recording is kept")
}

// A replay that misses under ai: never fails the step and keeps the
// recording, so a run that lets the model repair it starts from it.
func TestNeverReplayMissKeepsRecording(t *testing.T) {
	t.Parallel()

	const steps = `{"url": "https://shop.example.com/cart", "ai": "never", "do": [{"act": "Click the checkout button"}]}`
	run := newTestRun(t, pageModel(nil))
	require.NoError(t, run.execute(`{"url": "https://shop.example.com/cart", "do": [{"act": "Click the checkout button"}]}`, nil).err)
	modelCalls := run.provider.callCount()

	run.noModel = true
	run.engine.replayFails = true
	missed := run.execute(steps, nil)
	require.ErrorContains(t, missed.err, "do[0] act failed: the act cannot run without AI: "+
		"recorded action 1 of 1, click xpath=/html/body/button, did not replay")
	assert.Equal(t, modelCalls, run.provider.callCount())
	assert.Len(t, run.engine.actInstructions(), 1, "the browser runtime does not act")

	run.engine.replayFails = false
	again := run.execute(steps, nil)
	require.NoError(t, again.err)
	assert.Equal(t, []string{"goto:completed", "act:cache-hit"}, eventNames(again.exec.GetAgentSession()))
}

// Under ai: every_run the model acts on every run, and what it did is still
// recorded, so a later switch to never replays it.
func TestEveryRunRecordsForLaterReplay(t *testing.T) {
	t.Parallel()

	const steps = `{"url": "https://shop.example.com/cart", "ai": "every_run", "do": [{"act": "Click the checkout button"}]}`
	run := newTestRun(t, pageModel(nil))
	require.NoError(t, run.execute(steps, nil).err)
	second := run.execute(steps, nil)
	require.NoError(t, second.err)
	assert.Empty(t, run.engine.replays)
	assert.Len(t, run.engine.actInstructions(), 2)
	assert.Equal(t, []string{"goto:", "act:model"}, operationVias(second.exec.GetAgentSession()))

	run.noModel = true
	replayed := run.execute(strings.Replace(steps, "every_run", "never", 1), nil)
	require.NoError(t, replayed.err)
	assert.Equal(t, []string{"goto:completed", "act:cache-hit"}, eventNames(replayed.exec.GetAgentSession()))
}

// Kitewell computes this key too; change both.
func TestReplayKeyIsStable(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "b7906f2d843adb04cdc0ff580f334a9ce280ec5e6a71aad6291d7b3ad2baab69",
		replayKey(0, "Click the Sign in button", "http://127.0.0.1:19742/login?x=1#f"))
}

// A page whose path carries a record ID is the same page for every record,
// so an act recorded on one record replays on the next.
func TestReplayAcrossRecordIDs(t *testing.T) {
	t.Parallel()

	const steps = `{"url": %q, "do": [{"act": "Click the save button"}]}`
	run := newTestRun(t, pageModel(nil))
	require.NoError(t, run.execute(fmt.Sprintf(steps, "https://crm.example.com/customer/C-100231/address"), nil).err)

	other := run.execute(fmt.Sprintf(steps, "https://crm.example.com/customer/C-100232/address"), nil)
	require.NoError(t, other.err)
	assert.Equal(t, []string{"goto:completed", "act:cache-hit"}, eventNames(other.exec.GetAgentSession()))

	different := run.execute(fmt.Sprintf(steps, "https://crm.example.com/customer/C-100232/notes"), nil)
	require.NoError(t, different.err)
	assert.Equal(t, []string{"goto:completed", "act:completed"}, eventNames(different.exec.GetAgentSession()))
}

func TestReplayKeyPathIDs(t *testing.T) {
	t.Parallel()

	same := [][2]string{
		{"https://shop.example.com/orders/4812/edit", "https://shop.example.com/orders/77/edit"},
		{"https://shop.example.com/runs/0b9e6a7c-3f1d-4c2a-9e8b-5d6f7a8b9c0d", "https://shop.example.com/runs/123e4567-e89b-12d3-a456-426614174000"},
		{"https://shop.example.com/customer/C-100231", "https://shop.example.com/customer/x9_k2"},
		{"https://shop.example.com/orders/1/edit", "https://shop.example.com/orders/2/edit"},
	}
	for _, pair := range same {
		assert.Equal(t, replayKey(0, "Save", pair[0]), replayKey(0, "Save", pair[1]), pair)
	}
	different := [][2]string{
		{"https://shop.example.com/orders/4812/edit", "https://shop.example.com/orders/new/edit"},
		{"https://shop.example.com/orders/4812/edit", "https://shop.example.com/orders/4812/view"},
		{"https://shop.example.com/report.pdf", "https://shop.example.com/report2.pdf"},
		{"https://a.example.com/orders/1", "https://b.example.com/orders/1"},
		{"https://shop.example.com/api/v1/settings", "https://shop.example.com/api/v2/settings"},
		{"https://shop.example.com/api/v1/settings", "https://shop.example.com/api/V10/settings"},
		{"https://shop.example.com/checkout/step-1", "https://shop.example.com/checkout/step-2"},
		{"https://shop.example.com/list/page2", "https://shop.example.com/list/page3"},
	}
	for _, pair := range different {
		assert.NotEqual(t, replayKey(0, "Save", pair[0]), replayKey(0, "Save", pair[1]), pair)
	}
}

// Recordings kept before replay keys ignored record IDs still replay under
// ai: never, each on its own record, even after one of them is replayed and
// kept again.
func TestReplayPrefersItsRecordsOwnRecording(t *testing.T) {
	t.Parallel()

	const (
		steps       = `{"url": %q, "ai": "never", "do": [{"act": "Click the save button"}]}`
		instruction = "Click the save button"
		pageA       = "https://crm.example.com/customer/C-100231/address"
		pageB       = "https://crm.example.com/customer/C-100232/address"
	)
	run := newTestRun(t, pageModel(nil))
	run.noModel = true
	saveA := recordedAction{Selector: "xpath=/html/body/button[1]", Method: "click"}
	saveB := recordedAction{Selector: "xpath=/html/body/button[2]", Method: "click"}
	cache := openReplayCache(filepath.Join(run.dataDir, browserhost.DataDirName), "orders", "shop")
	cache.Stage(literalKey(0, instruction, pageA), recording{Actions: []recordedAction{saveA}})
	cache.Stage(literalKey(0, instruction, pageB), recording{Actions: []recordedAction{saveB}})
	require.NoError(t, cache.Commit(t.Context()))

	require.NoError(t, run.execute(fmt.Sprintf(steps, pageB), nil).err)
	require.NoError(t, run.execute(fmt.Sprintf(steps, pageA), nil).err)
	assert.Equal(t, []recordedAction{saveB, saveA}, run.engine.replays)
}

// A run replays only the recordings in the directory that its run gives,
// one for the DAGs of each namespace and one for its library DAGs (Spec 102).
func TestReplayCacheOfRecordingsDir(t *testing.T) {
	t.Parallel()

	const (
		instruction = "Click the save button"
		page        = "https://crm.example.com/settings"
	)
	steps := fmt.Sprintf(`{"url": %q, "ai": "never", "do": [{"act": %q}]}`, page, instruction)
	for _, recordedThere := range []bool{true, false} {
		run := newTestRun(t, pageModel(nil))
		run.noModel = true
		run.recordingsDir = t.TempDir()
		recorded := run.dataDir
		if recordedThere {
			recorded = run.recordingsDir
		}
		cache := openReplayCache(filepath.Join(recorded, browserhost.DataDirName), "orders", "shop")
		cache.Stage(literalKey(0, instruction, page), recording{Actions: []recordedAction{{Selector: "xpath=/html/body/button[1]", Method: "click"}}})
		require.NoError(t, cache.Commit(t.Context()))

		run.execute(steps, nil)
		assert.Equal(t, recordedThere, len(run.engine.replays) == 1, "recorded in the run's directory: %v", recordedThere)
	}
}

// What the model does on a record replaces the record's own recording even
// when the run read no recording, as under ai: every_run, so a later replay
// repeats the new actions rather than the old ones.
func TestReplayReplacesItsRecordsOwnRecording(t *testing.T) {
	t.Parallel()

	const (
		steps       = `{"url": %q, "ai": %q, "do": [{"act": "Click the save button"}]}`
		instruction = "Click the save button"
		page        = "https://crm.example.com/customer/C-100231/address"
	)
	run := newTestRun(t, pageModel(nil))
	old := recordedAction{Selector: "xpath=/html/body/button[9]", Method: "click"}
	cache := openReplayCache(filepath.Join(run.dataDir, browserhost.DataDirName), "orders", "shop")
	cache.Stage(literalKey(0, instruction, page), recording{Actions: []recordedAction{old}})
	require.NoError(t, cache.Commit(t.Context()))

	require.NoError(t, run.execute(fmt.Sprintf(steps, page, aiEveryRun), nil).err)
	run.noModel = true
	replayed := run.execute(fmt.Sprintf(steps, page, aiNever), nil)
	require.NoError(t, replayed.err)
	require.Len(t, run.engine.replays, 1)
	assert.NotEqual(t, old, run.engine.replays[0], "the old recording is replaced")
}

// An act that types its page's record ID, such as an order number it read
// off the page, replays on that record only, so it never types one
// record's ID into another.
func TestReplayKeepsTypedRecordIDToItsRecord(t *testing.T) {
	t.Parallel()

	const steps = `{"url": %q, "do": [{"act": "Copy the order number into the reference field"}]}`
	run := newTestRun(t, pageModel(nil))
	run.engine.actFills = "Order 4812"
	require.NoError(t, run.execute(fmt.Sprintf(steps, "https://shop.example.com/orders/4812/edit"), nil).err)

	run.engine.actFills = "Order 77"
	other := run.execute(fmt.Sprintf(steps, "https://shop.example.com/orders/77/edit"), nil)
	require.NoError(t, other.err)
	assert.Equal(t, []string{"goto:completed", "act:completed"}, eventNames(other.exec.GetAgentSession()))

	same := run.execute(fmt.Sprintf(steps, "https://shop.example.com/orders/4812/edit"), nil)
	require.NoError(t, same.err)
	assert.Equal(t, []string{"goto:completed", "act:cache-hit"}, eventNames(same.exec.GetAgentSession()))
	assert.Equal(t, []string{"Order 4812"}, run.engine.replays[len(run.engine.replays)-1].Arguments)
}

// A record the shared recording does not fit keeps what the model did there
// to itself and leaves the shared recording to the records it fits.
func TestReplayKeepsSharedRecordingForTheRecordsItFits(t *testing.T) {
	t.Parallel()

	const steps = `{"url": %q, "variables": {"item": %q}, "do": [{"act": "Choose %%item%% as the item and add it"}]}`
	run := newTestRun(t, pageModel(nil))
	require.NoError(t, run.execute(fmt.Sprintf(steps, "https://shop.example.com/orders/4812/edit", "A4 paper"), nil).err)

	run.engine.actFills = "Order 77"
	unfit := run.execute(fmt.Sprintf(steps, "https://shop.example.com/orders/77/edit", "Toner T-20"), nil)
	require.NoError(t, unfit.err)
	assert.Equal(t, []string{"goto:completed", "act:completed"}, eventNames(unfit.exec.GetAgentSession()))

	fits := run.execute(fmt.Sprintf(steps, "https://shop.example.com/orders/99/edit", "A4 paper"), nil)
	require.NoError(t, fits.err)
	assert.Equal(t, []string{"goto:completed", "act:cache-hit"}, eventNames(fits.exec.GetAgentSession()))
}

// A step's recordings are kept only when the step succeeds, and a replay the
// page then contradicts is dropped, so the next run asks the model again.
func TestReplayKeptOnlyWhenStepSucceeds(t *testing.T) {
	t.Parallel()

	const steps = `{"url": "https://shop.example.com/cart", "do": [
		{"act": "Click the checkout button"},
		{"expect": {"text": "Order placed", "within": "1ms"}}
	]}`
	run := newTestRun(t, pageModel(nil))

	require.Error(t, run.execute(steps, nil).err)
	run.engine.setPageText("Order placed")
	recorded := run.execute(steps, nil)
	require.NoError(t, recorded.err)
	assert.Contains(t, eventNames(recorded.exec.GetAgentSession()), "act:completed", "a failed step recorded nothing")

	run.engine.setPageText("Payment declined")
	contradicted := run.execute(steps, nil)
	require.Error(t, contradicted.err)
	assert.Contains(t, eventNames(contradicted.exec.GetAgentSession()), "act:cache-hit")

	run.engine.setPageText("Order placed")
	again := run.execute(steps, nil)
	require.NoError(t, again.err)
	assert.Contains(t, eventNames(again.exec.GetAgentSession()), "act:completed", "the contradicted replay was dropped")
	assert.Contains(t, eventNames(run.execute(steps, nil).exec.GetAgentSession()), "act:cache-hit")
}

// A model that fails says nothing about the page, so the replays before it
// are kept.
func TestReplayKeptWhenModelFails(t *testing.T) {
	t.Parallel()

	const act = `{"url": "https://shop.example.com/cart", "do": [{"act": "Click the checkout button"}]}`
	const extract = `{"url": "https://shop.example.com/cart", "do": [
		{"act": "Click the checkout button"},
		{"extract": {"instruction": "The order number", "schema": {"type": "object", "properties": {"order": {"type": "string"}}}}}
	]}`
	run := newTestRun(t, pageModel(nil))
	require.NoError(t, run.execute(act, nil).err)
	failed := run.execute(extract, nil)
	require.ErrorContains(t, failed.err, "model request failed")
	assert.Contains(t, eventNames(failed.exec.GetAgentSession()), "act:cache-hit")
	assert.Contains(t, eventNames(run.execute(act, nil).exec.GetAgentSession()), "act:cache-hit")
}

// A cache cleared while a step runs stays cleared: the step adds only what
// it recorded.
func TestReplayCommitKeepsClear(t *testing.T) {
	t.Parallel()

	const first = `{"url": "https://shop.example.com/cart", "do": [{"act": "Click the checkout button"}]}`
	const both = `{"url": "https://shop.example.com/cart", "do": [{"act": "Click the checkout button"}, {"act": "Accept the terms"}]}`
	run := newTestRun(t, pageModel(nil))
	require.NoError(t, run.execute(first, nil).err)

	cache := replaycache.New(filepath.Join(run.dataDir, browserhost.DataDirName))
	run.engine.onAct = func() {
		_, err := cache.Clear("orders", "shop")
		require.NoError(t, err)
	}
	cleared := run.execute(both, nil)
	require.NoError(t, cleared.err)
	assert.Equal(t, []string{"goto:completed", "act:cache-hit", "act:completed"}, eventNames(cleared.exec.GetAgentSession()))

	run.engine.onAct = nil
	next := run.execute(both, nil)
	require.NoError(t, next.err)
	assert.Equal(t, []string{"goto:completed", "act:completed", "act:cache-hit"}, eventNames(next.exec.GetAgentSession()))
}

// Runs of a step can start together and act one after another, such as
// foreach items that wait for one browser profile. An act replays its
// recording as other runs left it by then: healed, it replays the healed
// actions; dropped after a failure, it asks the model.
func TestReplaySeesOtherRuns(t *testing.T) {
	t.Parallel()

	const (
		pageURL     = "https://shop.example.com/home"
		instruction = "Open the receivables screen from the main menu"
	)
	steps := fmt.Sprintf(`{"url": %q, "do": [{"act": {"instruction": "Accept the cookies", "cache": false}}, {"act": %q}]}`, pageURL, instruction)
	run := newTestRun(t, pageModel(nil))
	require.NoError(t, run.execute(steps, nil).err)

	key := replayKey(1, instruction, pageURL)
	// otherRun applies change once, as another run of the step that finishes
	// while this run's first act asks the model.
	otherRun := func(change func(*replayCache) error) func() {
		var once sync.Once
		return func() {
			once.Do(func() {
				other := openReplayCache(filepath.Join(run.dataDir, browserhost.DataDirName), "orders", "shop")
				_, _ = other.Lookup(key)
				require.NoError(t, change(other))
			})
		}
	}

	healed := []recordedAction{{Selector: "xpath=/html/body/nav/a[3]", Method: "click"}}
	run.engine.onAct = otherRun(func(other *replayCache) error {
		other.Stage(key, recording{Actions: healed})
		return other.Commit(t.Context())
	})
	replayed := run.execute(steps, nil)
	require.NoError(t, replayed.err)
	assert.Equal(t, []string{"goto:completed", "act:completed", "act:cache-hit"}, eventNames(replayed.exec.GetAgentSession()))
	assert.Equal(t, healed, run.engine.replays)

	run.engine.onAct = otherRun(func(other *replayCache) error { return other.Evict(t.Context()) })
	dropped := run.execute(steps, nil)
	require.NoError(t, dropped.err)
	assert.Equal(t, []string{"goto:completed", "act:completed", "act:completed"}, eventNames(dropped.exec.GetAgentSession()))
	assert.Len(t, run.engine.replays, 1, "the dropped recording is not replayed")
}

// A healed act can record nothing, as when its click loads a new document
// before the act reports back. The recording it healed no longer replays, so
// it is dropped, and the next run asks the model instead of repeating it.
func TestHealedActWithoutActionsDropsRecording(t *testing.T) {
	t.Parallel()

	const steps = `{"url": "https://shop.example.com/login", "do": [{"act": "Click the sign-in button"}]}`
	run := newTestRun(t, pageModel(nil))
	require.NoError(t, run.execute(steps, nil).err)

	run.engine.hidden = []string{"xpath=/html/body/button"}
	run.engine.actNavigatesTo = "https://shop.example.com/orders"
	run.engine.actLosesPage = 1
	healed := run.execute(steps, nil)
	require.NoError(t, healed.err)
	assert.Equal(t, []string{"goto:completed", "act:healed"}, eventNames(healed.exec.GetAgentSession()))

	run.engine.hidden = nil
	run.engine.actNavigatesTo = ""
	next := run.execute(steps, nil)
	require.NoError(t, next.err)
	assert.Equal(t, []string{"goto:completed", "act:completed"}, eventNames(next.exec.GetAgentSession()))
}

// A replayed click that loads a new document can lose the page too. The new
// document shows the click took effect, so the model does not act again, and
// the action recorded after it runs on the new document.
func TestReplayLosingPageToNewDocumentGoesOn(t *testing.T) {
	t.Parallel()

	const steps = `{"url": "https://shop.example.com/login", "do": [{"act": "Click the sign-in button"}]}`
	run := newTestRun(t, pageModel(nil))
	run.engine.twoStepAct = true
	require.NoError(t, run.execute(steps, nil).err)
	modelCalls := run.provider.callCount()

	run.engine.actNavigatesTo = "https://shop.example.com/orders"
	run.engine.replayLosesPage = 1
	replayed := run.execute(steps, nil)
	require.NoError(t, replayed.err)

	assert.Equal(t, modelCalls, run.provider.callCount(), "no model call")
	assert.Len(t, run.engine.actInstructions(), 1, "no act after the replay")
	assert.Len(t, run.engine.replays, 2, "both recorded actions run")
	assert.Equal(t, []string{"goto:completed", "act:cache-hit"}, eventNames(replayed.exec.GetAgentSession()))
}

// A replayed action that lost the page while the page kept its document did
// not take effect, so the model acts on the page as it is.
func TestReplayLosingPageKeepingDocumentAsksModel(t *testing.T) {
	t.Parallel()

	const steps = `{"url": "https://shop.example.com/login", "do": [{"act": "Click the sign-in button"}]}`
	run := newTestRun(t, pageModel(nil))
	require.NoError(t, run.execute(steps, nil).err)

	run.engine.replayLosesPage = 1
	replayed := run.execute(steps, nil)
	require.NoError(t, replayed.err)

	assert.Len(t, run.engine.actInstructions(), 2, "the model acts once more")
	assert.Equal(t, []string{"goto:completed", "act:healed"}, eventNames(replayed.exec.GetAgentSession()))
}

// A replayed action that lost its script context while the page kept its
// document may have taken effect in a frame, so the step fails instead of
// asking the model to act again.
func TestReplayLosingContextKeepingDocumentFails(t *testing.T) {
	t.Parallel()

	const steps = `{"url": "https://shop.example.com/login", "do": [{"act": "Click the sign-in button"}]}`
	run := newTestRun(t, pageModel(nil))
	require.NoError(t, run.execute(steps, nil).err)

	run.engine.replayLosesPage = 1
	run.engine.pageLoss = errFakeContextLost
	replayed := run.execute(steps, nil)

	require.ErrorContains(t, replayed.err, "do[0] act failed: "+errPageContextLost.Error())
	assert.Len(t, run.engine.actInstructions(), 1, "the model does not act again")
}

// A replay can miss after an earlier recorded action loaded a new document.
// The model's act is then judged by that document: judged by the one from
// before the replay, an act that lost the page without taking effect would
// count as done.
func TestReplayMissAfterNewDocumentJudgesActByIt(t *testing.T) {
	t.Parallel()

	const steps = `{"url": "https://shop.example.com/login", "do": [{"act": "Click the sign-in button"}]}`
	run := newTestRun(t, pageModel(nil))
	run.engine.twoStepAct = true
	require.NoError(t, run.execute(steps, nil).err)

	run.engine.replayNavigatesTo = "https://shop.example.com/orders"
	run.engine.hidden = []string{"xpath=/html/body/button/next"}
	run.engine.actLosesPage = 1
	replayed := run.execute(steps, nil)
	require.NoError(t, replayed.err)

	assert.Len(t, run.engine.replays, 2, "the replay stops at the hidden element")
	assert.Len(t, run.engine.actInstructions(), 3, "the act that lost the page runs once more")
	assert.Equal(t, []string{"goto:completed", "act:healed"}, eventNames(replayed.exec.GetAgentSession()))
}

const loginSteps = `{
	"do": [
		{"act": "Sign in"},
		{"ask": {"prompt": "Enter the code sent to your phone", "as": "otp"}},
		{"act": "Type %otp% and submit"},
		{"extract": {"instruction": "The account name", "schema": {"type": "object", "properties": {"account": {"type": "string"}}}}}
	]
}`

// Each run waits in its own browser and resumes with its own handle.
func TestWaitScope(t *testing.T) {
	t.Parallel()

	const steps = `{"do":[{"ask":{"prompt":"Code?", "as":"otp"}}]}`
	for _, change := range []string{"DAG", "Namespace", "Library"} {
		t.Run(change, func(t *testing.T) {
			first := newTestRun(t, pageModel(nil))
			second := newTestRun(t, pageModel(nil))
			second.dataDir = first.dataDir
			second.engine.handle.ExtensionID = "second"
			second.changeScope(change)
			one, two := first.execute(steps, nil), second.execute(steps, nil)
			require.NoError(t, one.err)
			require.NoError(t, two.err)
			assert.Len(t, first.records(), 2)
			require.NoError(t, first.execute(steps, answered(one)).err)
			assert.Equal(t, []browserHandle{first.engine.handle}, first.launcher.reattaches)
			require.NoError(t, second.execute(steps, answered(two)).err)
			assert.Empty(t, first.records())
		})
	}
}

func (r *testRun) changeScope(change string) {
	switch change {
	case "DAG":
		r.dagName = "returns"
	case "Namespace":
		r.namespace = "finance"
	case "Library":
		r.library = true
	}
}

func answered(waiting *stepExecution) *ir.AgentSession {
	session := waiting.exec.GetAgentSession()
	last := &session.Interactions[len(session.Interactions)-1]
	last.Status, last.Answers = ir.AgentInteractionAnswered, [][]string{{"123456"}}
	return session
}

// Once the coordinator sends the name, a second ask must also be visible to
// a server that shares the worker's data directory and knows only that name.
func TestWorkerResume(t *testing.T) {
	t.Parallel()

	const steps = `{"do":[{"ask":{"prompt":"Code?", "as":"otp"}},{"ask":{"prompt":"PIN?", "as":"pin"}}]}`
	run := newTestRun(t, pageModel(nil))
	run.namespace = ""
	run.base = runtime.WithWorkerSessionScope(t.Context(), "@namespace-ops-id", "", false)
	first := run.execute(steps, nil)
	require.NoError(t, first.err)
	run.base = runtime.WithWorkerSessionScope(t.Context(), "ops", "@namespace-ops-id", false)
	second := run.execute(steps, answered(first))
	require.NoError(t, second.err)
	require.Len(t, run.records(), 1)
	assert.Equal(t, "ops", run.records()[0].Namespace)
	run.base = runtime.WithWorkerSessionScope(t.Context(), "ops", "", false)
	require.NoError(t, run.execute(steps, answered(second)).err)
	assert.Empty(t, run.records())
}

func TestLegacyWorker(t *testing.T) {
	t.Parallel()

	const steps = `{"do":[{"ask":{"prompt":"Code?", "as":"otp"}}]}`
	run := newTestRun(t, pageModel(nil))
	run.namespace = ""
	waiting := run.execute(steps, nil)
	require.NoError(t, waiting.err)
	store := browserhost.NewStore(filepath.Join(run.dataDir, browserhost.DataDirName))
	record := run.records()[0]
	require.NoError(t, store.Delete(record.ID))
	record.ID = host.RecordID("run-1", "", "shop")
	require.NoError(t, store.Save(record))

	run.base = runtime.WithWorkerSessionScope(t.Context(), "ops", "", false)
	for _, expiry := range []string{"", record.Deadline.UTC().Add(time.Nanosecond).Format(time.RFC3339Nano)} {
		session := answered(waiting)
		session.Interactions[0].ExpiresAt = expiry
		require.ErrorContains(t, run.execute(steps, session).err, "no longer running")
		assert.Empty(t, run.launcher.reattaches)
	}
	// An unrelated, later interaction does not identify the answered ask.
	session := answered(waiting)
	session.Interactions = append(session.Interactions, ir.AgentInteraction{ID: "other"})
	require.NoError(t, run.execute(steps, session).err)
	assert.Equal(t, []browserHandle{run.engine.handle}, run.launcher.reattaches)
	assert.Empty(t, run.records())
}

// A waiting browser from before the upgrade holds its profile under the
// old ID. It can wait again, then park under the run's shared name.
func TestLegacyBrowser(t *testing.T) {
	t.Parallel()

	const steps = `{"browser":{"profile":"account","share":"shop"},"do":[
		{"ask":{"prompt":"Code?", "as":"otp"}}, {"ask":{"prompt":"PIN?", "as":"pin"}}
	]}`
	run, closeBrowsers := shareRun(t)
	t.Cleanup(func() { _ = closeBrowsers() })
	waiting := run.execute(steps, nil)
	require.NoError(t, waiting.err)
	store := browserhost.NewStore(filepath.Join(run.dataDir, browserhost.DataDirName))
	record := run.records()[0]
	require.NoError(t, store.Delete(record.ID))
	record.ID = fmt.Sprintf("%x", sha256.Sum256([]byte("run-1\x00\x00shop")))[:32]
	require.NoError(t, store.Save(record))

	for _, change := range []string{"DAG", "Namespace", "Library"} {
		other := newTestRun(t, pageModel(nil))
		other.dataDir = run.dataDir
		other.changeScope(change)
		require.ErrorContains(t, other.execute(steps, answered(waiting)).err, "no longer running", change)
		assert.Empty(t, other.launcher.reattaches)
		require.NoError(t, other.execute(`{"do":[{"act":"Open orders"}]}`, nil).err)
		require.Len(t, run.records(), 1)
	}
	run.namespace = "OPS"
	again := run.execute(steps, answered(waiting))
	require.NoError(t, again.err)
	require.Len(t, run.records(), 1)
	require.NoError(t, run.execute(steps, answered(again)).err)
	require.Len(t, run.records(), 1)
	assert.Equal(t, browserhost.StateRunning, run.records()[0].State)
	require.NoError(t, closeBrowsers())
	assert.Empty(t, run.records())
}

// An ask operation parks the step in Waiting with the browser left open,
// and the answer resumes the same browser at the next operation.
func TestAskWaitsAndResumesSameBrowser(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(map[string]string{"The account name": `{"account":"acme"}`}))
	// The resumed step closes the browser's whole process tree, which only
	// the browser's process identifies.
	run.engine.handle.BrowserPID = 4242
	run.engine.handle.BrowserStartedAt = 1_700_000_000_000
	// A download saved before the ask is published by the resumed step.
	run.engine.downloads = []string{"statement.pdf"}
	waiting := run.execute(loginSteps, nil)
	require.NoError(t, waiting.err)

	status, err := waiting.exec.DetermineNodeStatus()
	require.NoError(t, err)
	assert.Equal(t, ir.NodeWaiting, status)
	assert.True(t, run.engine.detached)
	assert.False(t, run.engine.closed)
	assert.Empty(t, waiting.stdout.String())

	session := waiting.exec.GetAgentSession()
	assert.Equal(t, ir.AgentSessionWaiting, session.State)
	require.Len(t, session.Interactions, 1)
	interaction := session.Interactions[0]
	assert.Equal(t, ir.AgentInteractionPending, interaction.Status)
	assert.Equal(t, "Enter the code sent to your phone", interaction.Questions[0].Question)

	records := run.records()
	require.Len(t, records, 1)
	assert.Equal(t, browserhost.StateDetached, records[0].State)
	assert.Equal(t, "ops", records[0].Namespace, "the reaper reads the run in its namespace")
	assert.Equal(t, "month-end", records[0].RootDAGName, "the reaper finds a child run under its root")
	assert.Equal(t, "root-1", records[0].RootDAGRunID)
	expiresAt, err := time.Parse(time.RFC3339Nano, interaction.ExpiresAt)
	require.NoError(t, err)
	assert.True(t, expiresAt.Equal(records[0].Deadline), "expiresAt %s, deadline %s", expiresAt, records[0].Deadline)

	session.Interactions[0].Status = ir.AgentInteractionAnswered
	session.Interactions[0].Answers = [][]string{{"123456"}}
	resumed := run.execute(loginSteps, session)
	require.NoError(t, resumed.err)

	assert.Equal(t, []browserHandle{run.engine.handle}, run.launcher.reattaches)
	assert.Len(t, run.launcher.launches, 1, "the resumed step reuses the browser")
	assert.Equal(t, []string{"Sign in", "Type %otp% and submit"}, run.engine.actInstructions())
	assert.Equal(t, "123456", run.engine.acts[1].variables["otp"])
	assert.Equal(t, []string{"otp"}, run.engine.acts[1].secret, "an answer is secret")
	assert.Equal(t, map[string]any{
		"account":   "acme",
		"downloads": []string{filepath.Join(run.artifacts, "browser", "shop", "downloads", "statement.pdf")},
	}, resumed.exec.GetOutputs())
	assert.True(t, resumed.exec.GetAgentSession().Interactions[0].Applied)
	assert.True(t, run.engine.closed)
	assert.Empty(t, run.records())
}

// An answer whose browser record cannot be read for now stays pending, so a
// retry reattaches to the same browser once the record is readable again.
func TestAskResumeAfterUnreadableRecord(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(map[string]string{"The account name": `{"account":"acme"}`}))
	waiting := run.execute(loginSteps, nil)
	require.NoError(t, waiting.err)
	session := waiting.exec.GetAgentSession()
	session.Interactions[0].Status = ir.AgentInteractionAnswered
	session.Interactions[0].Answers = [][]string{{"123456"}}

	// A directory in place of the record cannot be read as a file by any
	// process, whatever its privileges.
	record := filepath.Join(run.dataDir, browserhost.DataDirName, "sessions", browserhost.StepKey(run.owner(), "", "shop").ID+".json")
	data, err := os.ReadFile(record)
	require.NoError(t, err)
	require.NoError(t, os.Remove(record))
	require.NoError(t, os.Mkdir(record, 0o700))
	failed := run.execute(loginSteps, session)
	require.NoError(t, os.Remove(record))
	require.NoError(t, os.WriteFile(record, data, 0o600))
	require.ErrorContains(t, failed.err, "read the waiting browser's record")
	retry := failed.exec.GetAgentSession()
	assert.False(t, retry.Interactions[0].Applied, "the answer stays pending")

	require.NoError(t, run.execute(loginSteps, retry).err)
	assert.Equal(t, []browserHandle{run.engine.handle}, run.launcher.reattaches, "the retry reattaches to the waiting browser")
	assert.Len(t, run.launcher.launches, 1)
}

// A resumed step applies allowed_domains to the browser it reattaches, as the
// first launch did.
func TestAskResumeKeepsAllowedDomains(t *testing.T) {
	t.Parallel()

	const steps = `{
		"browser": {"allowed_domains": ["shop.example.com"]},
		"do": [
			{"ask": {"prompt": "Enter the code", "as": "otp"}},
			{"act": "Type %otp% and submit"}
		]
	}`
	run := newTestRun(t, pageModel(nil))
	waiting := run.execute(steps, nil)
	require.NoError(t, waiting.err)
	session := waiting.exec.GetAgentSession()
	require.Len(t, session.Interactions, 1)
	session.Interactions[0].Status = ir.AgentInteractionAnswered
	session.Interactions[0].Answers = [][]string{{"123456"}}
	require.NoError(t, run.execute(steps, session).err)

	require.Len(t, run.launcher.reattachOptions, 1)
	assert.Equal(t, []string{"shop.example.com"}, run.launcher.reattachOptions[0].AllowedDomains)
}

// Asks are supported wherever a browser left open outlives the step
// process, which is everywhere but Windows.
func TestAskSupportFollowsTheHost(t *testing.T) {
	t.Parallel()

	var with map[string]any
	require.NoError(t, json.Unmarshal([]byte(loginSteps), &with))
	created, err := newExecutor(t.Context(), ir.Step{
		Name:           "shop",
		ExecutorConfig: ir.ExecutorConfig{Type: executorType, Config: with},
		LLM:            &ir.LLMConfig{Provider: "openai", Model: "test-model"},
	})
	require.NoError(t, err)

	assert.Equal(t, goruntime.GOOS != "windows", created.(*browserExecutor).askSupported)
}

// An ask with no when always runs, so where the browser cannot outlive the
// step process the step fails before starting a browser, and the error names
// the alternative: signing the profile of the run's namespace in once in a
// headed browser session. A run on a worker leaves the namespace to fill in.
func TestUnguardedAskFailsBeforeLaunchWithoutAskSupport(t *testing.T) {
	t.Parallel()

	for _, namespace := range []struct{ run, named string }{
		{"ops", "ops"},
		{"", "<namespace>"},
	} {
		run := newTestRun(t, pageModel(nil))
		run.noAsk = true
		run.namespace = namespace.run
		execution := run.execute(`{"url": "https://shop.example.com/account", "browser": {"profile": "shop"}, "do": [
			{"ask": {"prompt": "Enter the code sent to your phone", "as": "otp"}},
			{"act": "Type %otp% and submit"}
		]}`, nil)

		require.ErrorContains(t, execution.err, "ask operations are not supported on Windows, where the browser cannot outlive the step process")
		require.ErrorContains(t, execution.err, `sign the profile in once in a headed browser session instead: dagu browser session open "https://shop.example.com/account" --headed --profile shop --namespace `+namespace.named)
		assert.Empty(t, run.launcher.launches)
	}
}

// The error names the step's URL, which is masked like other output when
// it holds a secret.
func TestUnguardedAskErrorMasksSecretInURL(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.noAsk = true
	run.secrets = map[string]string{"TOKEN": "s3cr3t-token"}
	execution := run.execute(`{"browser": {"profile": "shop"}, "do": [
		{"goto": "https://shop.example.com/login?token=s3cr3t-token"},
		{"ask": {"prompt": "Enter the code sent to your phone", "as": "otp"}}
	]}`, nil)

	require.ErrorContains(t, execution.err, "dagu browser session open \"https://shop.example.com/login?token=*******\" --headed --profile shop")
	assert.NotContains(t, execution.err.Error(), "s3cr3t-token")
	assert.Empty(t, run.launcher.launches)
}

// A when-guarded ask that does not run does not fail the step where asks
// are unsupported, so a DAG whose profile is already signed in runs on every
// host.
func TestGuardedAskSkippedWithoutAskSupport(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(map[string]string{"The account name": `{"account":"acme"}`}))
	run.noAsk = true
	run.engine.pageText = "Account: acme"
	execution := run.execute(`{"url": "https://shop.example.com/account", "browser": {"profile": "shop"}, "do": [
		{"ask": {"prompt": "Enter the code sent to your phone", "as": "otp"}, "when": {"text": "Verification code"}},
		{"act": "Type %otp% and submit", "when": {"text": "Verification code"}},
		{"extract": {"instruction": "The account name", "schema": {"type": "object", "properties": {"account": {"type": "string"}}}}}
	]}`, nil)

	require.NoError(t, execution.err)
	assert.Len(t, run.launcher.launches, 1)
	assert.Empty(t, run.engine.actInstructions())
	assert.Equal(t, map[string]any{"account": "acme"}, extracted(execution.exec))
	assert.Contains(t, execution.stderr.String(), "skipped")
}

// A when-guarded ask whose condition holds fails at that operation where
// asks are unsupported, and the error names the alternative.
func TestGuardedAskFailsAtOperationWithoutAskSupport(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.noAsk = true
	run.engine.pageText = "Verification code: enter the code sent to your phone"
	execution := run.execute(`{"url": "https://shop.example.com/account", "browser": {"profile": "shop"}, "do": [
		{"act": "Open the account page"},
		{"ask": {"prompt": "Enter the code sent to your phone", "as": "otp"}, "when": {"text": "Verification code"}},
		{"act": "Type %otp% and submit"}
	]}`, nil)

	require.ErrorContains(t, execution.err, "do[1] ask failed: ask operations are not supported on Windows, where the browser cannot outlive the step process")
	require.ErrorContains(t, execution.err, `dagu browser session open "https://shop.example.com/account" --headed --profile shop`)
	assert.Len(t, run.launcher.launches, 1)
	assert.Equal(t, []string{"Open the account page"}, run.engine.actInstructions())
	assert.False(t, run.engine.detached)
}

func TestAskRejectionFailsStep(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	waiting := run.execute(loginSteps, nil)
	require.NoError(t, waiting.err)

	session := waiting.exec.GetAgentSession()
	used := session.Usage.TotalTokens
	require.Positive(t, used)
	session.Interactions[0].Status = ir.AgentInteractionRejected
	rejected := run.execute(loginSteps, session)

	require.ErrorContains(t, rejected.err, "the input request was rejected")
	assert.Empty(t, run.launcher.reattaches)
	assert.Empty(t, run.records(), "the waiting browser is released")
	assert.Equal(t, used, rejected.exec.GetAgentSession().Usage.TotalTokens, "tokens used before the wait still count")
}

// A step that waits for a person keeps what it recorded and the tokens it
// used before the wait, and a rejected answer says nothing against the
// recordings it replayed.
func TestReplayAcrossAsk(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(map[string]string{"The account name": `{"account":"acme"}`}))
	answer := func(session *ir.AgentSession, status ir.AgentInteractionStatus) *ir.AgentSession {
		session.Interactions[0].Status = status
		session.Interactions[0].Answers = [][]string{{"123456"}}
		return session
	}
	waiting := run.execute(loginSteps, nil)
	require.NoError(t, waiting.err)
	before := waiting.exec.GetAgentSession().Usage.TotalTokens
	require.Positive(t, before)
	resumed := run.execute(loginSteps, answer(waiting.exec.GetAgentSession(), ir.AgentInteractionAnswered))
	require.NoError(t, resumed.err)
	assert.Greater(t, resumed.exec.GetAgentSession().Usage.TotalTokens, before, "tokens used before the wait still count")

	replayed := run.execute(loginSteps, nil)
	require.NoError(t, replayed.err)
	assert.Contains(t, eventNames(replayed.exec.GetAgentSession()), "act:cache-hit", "the act before the wait was kept")
	require.Error(t, run.execute(loginSteps, answer(replayed.exec.GetAgentSession(), ir.AgentInteractionRejected)).err)

	again := run.execute(loginSteps, nil)
	require.NoError(t, again.err)
	assert.Contains(t, eventNames(again.exec.GetAgentSession()), "act:cache-hit", "a rejected answer keeps the replay")
}

func TestAskAnswerAfterBrowserExpired(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	waiting := run.execute(loginSteps, nil)
	require.NoError(t, waiting.err)
	// The reaper closes an expired browser, removing its profile and record.
	for _, record := range run.records() {
		require.NoError(t, os.RemoveAll(record.UserDataDir))
		require.NoError(t, os.Remove(filepath.Join(run.dataDir, browserhost.DataDirName, "sessions", record.ID+".json")))
	}

	session := waiting.exec.GetAgentSession()
	session.Interactions[0].Status = ir.AgentInteractionAnswered
	session.Interactions[0].Answers = [][]string{{"123456"}}
	expired := run.execute(loginSteps, session)

	require.ErrorContains(t, expired.err, "no longer running; retry the step")
}

func TestModelBridgeFallsBackAndMasks(t *testing.T) {
	t.Parallel()

	failing := &scriptedProvider{answer: func(*llmpkg.ChatRequest) (string, error) {
		return "", assert.AnError
	}}
	working := &scriptedProvider{answer: func(*llmpkg.ChatRequest) (string, error) {
		return `{"ok":true}`, nil
	}}
	cfg := &ir.LLMConfig{Models: []ir.ModelEntry{
		{Provider: "openai", Name: "primary"},
		{Provider: "openai", Name: "backup"},
	}}
	factory := func(_ context.Context, cfg *ir.LLMConfig) (llmpkg.Provider, error) {
		if cfg.Model == "primary" {
			return failing, nil
		}
		return working, nil
	}
	ctx := runtime.WithEnv(t.Context(), runtime.Env{Scope: value.NewEnvScope(nil, false)})
	bridge, err := newModelBridge(ctx, cfg, agentstep.NewMasker(map[string]string{"TOKEN": "s3cr3t-token"}, nil), io.Discard, factory)
	require.NoError(t, err)

	resp, err := bridge.generate(ctx, generateRequest{
		System:   "system",
		Messages: []generateMessage{{Role: "user", Text: "tree contains s3cr3t-token"}},
		Schema:   json.RawMessage(`{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object"}`),
	})
	require.NoError(t, err)
	assert.JSONEq(t, `{"ok":true}`, string(resp.JSON))
	assert.Equal(t, "backup", bridge.modelName())

	require.Len(t, working.calls, 1)
	request := working.calls[0]
	assert.Equal(t, agentstep.ToolChoiceRequired, request.ToolChoice)
	assert.NotContains(t, request.Tools[0].Function.Parameters, "$schema")
	assert.Equal(t, "tree contains *******", lastUserText(request))
}

// alwaysProse never answers through the respond tool.
func alwaysProse(*llmpkg.ChatRequest) (string, error) {
	return "I would click the checkout button.", nil
}

func TestUnusableAnswerIsCorrected(t *testing.T) {
	t.Parallel()

	// The model answers in prose, holding a secret, until it is told why
	// that cannot be used.
	model := pageModel(nil)
	run := newTestRun(t, func(req *llmpkg.ChatRequest) (string, error) {
		if strings.Contains(lastUserText(req), "Call the respond tool again") {
			return model(req)
		}
		return "I would click the checkout button with s3cr3t-token.", nil
	})
	run.secrets = map[string]string{"TOKEN": "s3cr3t-token"}
	execution := run.execute(`{"do": [{"act": "Click the checkout button"}]}`, nil)
	require.NoError(t, execution.err)

	require.Equal(t, 2, run.provider.callCount())
	corrected := run.provider.calls[1].Messages
	require.Len(t, corrected, 3)
	assert.Equal(t, llmpkg.RoleAssistant, corrected[1].Role)
	assert.Equal(t, "I would click the checkout button with *******.", corrected[1].Content)
	assert.Equal(t, llmpkg.RoleUser, corrected[2].Role)
	assert.Contains(t, corrected[2].Content, "model did not return structured output")

	log := execution.stderr.String()
	assert.Contains(t, log, "openai/test-model answer rejected: model did not return structured output")
	assert.Contains(t, log, "I would click the checkout button with *******.")
	assert.NotContains(t, log, "s3cr3t-token")
	assert.Equal(t, int64(24), execution.exec.GetAgentSession().Usage.TotalTokens, "both answers count")
}

func TestUnusableCorrectionFailsOperation(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, alwaysProse)
	execution := run.execute(`{"do": [{"act": "Click the checkout button"}]}`, nil)

	require.ErrorContains(t, execution.err, "do[0] act failed: model request failed: openai/test-model: model did not return structured output")
	assert.Equal(t, 2, run.provider.callCount())
	assert.Equal(t, int64(24), execution.exec.GetAgentSession().Usage.TotalTokens, "both answers count")
}

func TestModelBridgeFallsBackAfterCorrection(t *testing.T) {
	t.Parallel()

	primary := &scriptedProvider{answer: alwaysProse}
	backup := &scriptedProvider{answer: func(*llmpkg.ChatRequest) (string, error) {
		return `{"ok":true}`, nil
	}}
	cfg := &ir.LLMConfig{Models: []ir.ModelEntry{
		{Provider: "openai", Name: "primary"},
		{Provider: "openai", Name: "backup"},
	}}
	factory := func(_ context.Context, cfg *ir.LLMConfig) (llmpkg.Provider, error) {
		if cfg.Model == "primary" {
			return primary, nil
		}
		return backup, nil
	}
	ctx := runtime.WithEnv(t.Context(), runtime.Env{Scope: value.NewEnvScope(nil, false)})
	var log bytes.Buffer
	bridge, err := newModelBridge(ctx, cfg, agentstep.NewMasker(nil, nil), &log, factory)
	require.NoError(t, err)

	resp, err := bridge.generate(ctx, generateRequest{
		Messages: []generateMessage{{Role: "user", Text: "instruction: Click the checkout button"}},
		Schema:   json.RawMessage(`{"type":"object"}`),
	})
	require.NoError(t, err)
	assert.JSONEq(t, `{"ok":true}`, string(resp.JSON))
	assert.Equal(t, "backup", bridge.modelName())
	assert.Equal(t, 2, primary.callCount())
	require.Equal(t, 1, backup.callCount())
	assert.Len(t, backup.calls[0].Messages, 1, "the backup model gets the original request")
	assert.Equal(t, 36, bridge.totals().total())
	assert.Equal(t, 2, strings.Count(log.String(), "openai/primary answer rejected"))
}

// A request whose next wait would pass the limit of the browser call that
// makes it, or the step's deadline, fails at once, so the backup model still
// gets the request. The browser runtime calls generate with a context of its
// own, without either limit.
func TestModelBridgeFallsBackBeforeDeadline(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		step, call time.Duration
	}{
		"Call": {step: time.Hour, call: 500 * time.Millisecond},
		"Step": {step: 500 * time.Millisecond, call: time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				primary := &scriptedProvider{answer: func(*llmpkg.ChatRequest) (string, error) {
					return "", llmpkg.ErrRateLimited
				}}
				backup := &scriptedProvider{answer: func(*llmpkg.ChatRequest) (string, error) {
					return `{"ok":true}`, nil
				}}
				cfg := &ir.LLMConfig{Models: []ir.ModelEntry{
					{Provider: "openai", Name: "primary"},
					{Provider: "openai", Name: "backup"},
				}}
				factory := func(_ context.Context, cfg *ir.LLMConfig) (llmpkg.Provider, error) {
					if cfg.Model == "primary" {
						return primary, nil
					}
					return backup, nil
				}
				stepCtx, cancel := context.WithTimeout(runtime.WithEnv(t.Context(), runtime.Env{Scope: value.NewEnvScope(nil, false)}), tc.step)
				defer cancel()
				bridge, err := newModelBridge(stepCtx, cfg, agentstep.NewMasker(nil, nil), io.Discard, factory)
				require.NoError(t, err)
				eng := &stagehandEngine{asking: new(atomic.Pointer[context.Context])}
				defer eng.letAsk(stepCtx, tc.call)()

				resp, err := within(eng.asking, bridge.generate)(t.Context(), generateRequest{
					Messages: []generateMessage{{Role: "user", Text: "instruction: Click the checkout button"}},
					Schema:   json.RawMessage(`{"type":"object"}`),
				})
				require.NoError(t, err)
				assert.JSONEq(t, `{"ok":true}`, string(resp.JSON))
				assert.Equal(t, 1, primary.callCount())
			})
		})
	}
}

const statementsSchema = `{"type": "object", "properties": {"statements": {"type": "array", "items": {"type": "object", "properties": {"answer": {"type": "string"}}, "required": ["answer"]}}}, "required": ["statements"]}`

// extractWith is a step whose only operation extracts with schema.
func extractWith(schema string) string {
	return fmt.Sprintf(`{"do": [{"extract": {"instruction": "The statements", "schema": %s}}]}`, schema)
}

func TestSchemaMismatchIsCorrected(t *testing.T) {
	t.Parallel()

	// A model that finds nothing fills the item with nulls until told why
	// that cannot be used.
	run := newTestRun(t, func(req *llmpkg.ChatRequest) (string, error) {
		if strings.Contains(lastUserText(req), "Call the respond tool again") {
			return `{"statements":[]}`, nil
		}
		return `{"statements":[{"answer":null}]}`, nil
	})
	execution := run.execute(extractWith(statementsSchema), nil)
	require.NoError(t, execution.err)

	require.Equal(t, 2, run.provider.callCount())
	correction := lastUserText(run.provider.calls[1])
	assert.Contains(t, correction, "statements[0].answer is null, expected string")
	assert.Contains(t, correction, "empty list")
	assert.Contains(t, execution.stderr.String(), "statements[0].answer is null, expected string")
}

func TestSchemaMismatchFailsInWords(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		schema string
		answer string
		detail string
	}{
		{"null field", statementsSchema, `{"statements":[{"answer":null}]}`, "statements[0].answer is null, expected string"},
		{"later item", statementsSchema, `{"statements":[{"answer":"a"},{"answer":3}]}`, "statements[1].answer is number, expected string"},
		{"missing field", statementsSchema, `{"statements":[{}]}`, "statements[0].answer is missing"},
		{"null list", statementsSchema, `{"statements":null}`, "statements is null, expected array"},
		{"null answer", statementsSchema, `null`, "the answer is null, expected object"},
		{"type list", `{"type": "object", "properties": {"a": {"type": ["string", "null"]}}}`, `{"a":3}`, "a is number, expected string or null"},
		{"nullable field", `{"type": "object", "properties": {"a": {"anyOf": [{"type": "string"}, {"type": "null"}]}}}`, `{"a":3}`, "a is number, expected string or null"},
		{"field named default", `{"type": "object", "properties": {"default": {"type": "string"}}, "required": ["default"]}`, `{"default":null}`, "default is null, expected string"},
		{"value named default", `{"type": "object", "properties": {"a": {"type": "string"}, "kind": {"enum": ["default"]}}, "required": ["a"]}`, `{"a":null,"kind":"default"}`, "a is null, expected string"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			run := newTestRun(t, func(*llmpkg.ChatRequest) (string, error) { return tc.answer, nil })
			execution := run.execute(extractWith(tc.schema), nil)

			require.ErrorContains(t, execution.err, "do[0] extract failed: model request failed: openai/test-model: the answer does not match the schema: "+tc.detail)
			assert.Equal(t, 2, run.provider.callCount())
		})
	}
}

// An answer is left to the browser runtime when this package cannot judge it
// as the runtime would.
func TestFittingAnswerIsNotCorrected(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		schema string
		answer string
	}{
		{"empty list", statementsSchema, `{"statements":[]}`},
		{"nullable field", `{"type": "object", "properties": {"a": {"anyOf": [{"type": "string"}, {"type": "null"}]}}, "required": ["a"]}`, `{"a":null}`},
		{"null in a type list", `{"type": "object", "properties": {"a": {"type": ["string", "null"]}}, "required": ["a"]}`, `{"a":null}`},
		{"pattern Go cannot compile", `{"type": "object", "properties": {"a": {"type": "string", "pattern": "^(?!x)"}}, "required": ["a"]}`, `{"a":null}`},
		{"default the runtime fills in", `{"type": "object", "properties": {"a": {"type": "string", "default": "x"}}, "required": ["a"]}`, `{}`},
		{"default on a list item's field", `{"type": "object", "properties": {"a": {"type": "array", "items": {"type": "object", "properties": {"b": {"type": "string", "default": "x"}}, "required": ["b"]}}}}`, `{"a":[{}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			run := newTestRun(t, func(*llmpkg.ChatRequest) (string, error) { return tc.answer, nil })
			require.NoError(t, run.execute(extractWith(tc.schema), nil).err)
			assert.Equal(t, 1, run.provider.callCount())
		})
	}
}

// The validator's own wording quotes the answer, which can hold a secret
// read from the page.
func TestSchemaMismatchMasksAnswerValues(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, func(*llmpkg.ChatRequest) (string, error) { return `{"kind":"s3cr3t-token"}`, nil })
	run.secrets = map[string]string{"TOKEN": "s3cr3t-token"}
	execution := run.execute(extractWith(`{"type": "object", "properties": {"kind": {"enum": ["a"]}}}`), nil)

	require.ErrorContains(t, execution.err, "the answer does not match the schema")
	assert.NotContains(t, execution.err.Error(), "s3cr3t-token")
	assert.NotContains(t, execution.stderr.String(), "s3cr3t-token")
	require.Equal(t, 2, run.provider.callCount())
	assert.NotContains(t, lastUserText(run.provider.calls[1]), "s3cr3t-token")
}

func TestCheckAllowedDomain(t *testing.T) {
	t.Parallel()

	allowed := []string{"Example.com.", "*.vendor.io"}
	for _, tc := range []struct {
		url     string
		allowed bool
	}{
		{"https://example.com/a", true},
		{"https://shop.example.com/a", false},
		{"https://portal.vendor.io/", true},
		{"https://a.b.vendor.io/", true},
		{"https://vendor.io/", false},
		{"https://evil.test/", false},
		{"about:blank", true},
		{"data:text/html,hi", true},
	} {
		err := checkAllowedDomain(tc.url, allowed)
		if tc.allowed {
			assert.NoError(t, err, tc.url)
		} else {
			assert.ErrorContains(t, err, "outside browser.allowed_domains", tc.url)
		}
	}
	assert.NoError(t, checkAllowedDomain("https://anything.test/", nil))
}

// When blocked requests can no longer be counted, the step log says so once
// and the step goes on.
func TestLostBlockedRequestCountIsReported(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.engine.blockedErr = errors.New("connection closed")
	execution := run.execute(`{"do": [{"act": "Click the checkout button"}, {"screenshot": "after"}]}`, nil)
	require.NoError(t, execution.err)

	const warning = "warning: stopped counting requests blocked by allowed_domains: connection closed\n"
	assert.Equal(t, 1, strings.Count(execution.stderr.String(), warning), execution.stderr.String())
}

// A blocked-request summary names the most blocked hosts first, ties by
// name, and stops after maxBlockedHosts.
func TestDescribeBlocked(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "1 request: sso.example.net (1)", describeBlocked(map[string]int{"sso.example.net": 1}))
	assert.Equal(t, "4 requests: cdn.example.net (2), a.example.net (1), b.example.net (1)",
		describeBlocked(map[string]int{"b.example.net": 1, "cdn.example.net": 2, "a.example.net": 1}))

	many := map[string]int{}
	for i := range maxBlockedHosts + 2 {
		many[fmt.Sprintf("h%02d.example.net", i)] = 1
	}
	summary := describeBlocked(many)
	assert.True(t, strings.HasPrefix(summary, "12 requests: h00.example.net (1), "), summary)
	assert.True(t, strings.HasSuffix(summary, "h09.example.net (1), and 2 more hosts"), summary)
}

// An act can navigate away without a goto; the step fails once the page is
// outside the allowed domains.
func TestNavigationOutsideAllowedDomainsFailsStep(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.engine.actNavigatesTo = "https://evil.test/collect"
	execution := run.execute(`{
		"url": "https://shop.example.com/cart",
		"browser": {"allowed_domains": ["shop.example.com"]},
		"do": [{"act": "Click the checkout button"}]
	}`, nil)

	require.ErrorContains(t, execution.err, "do[0] act failed: the page navigated away: evil.test is outside browser.allowed_domains")
	assert.True(t, run.engine.closed)
}

// The files a step downloads appear in its timeline and, as absolute paths in
// the order they finished, in its downloads output.
func TestDownloadsAreRecorded(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.engine.downloads = []string{"invoice.pdf", "receipt.pdf"}
	execution := run.execute(`{"do": [{"act": "Download the latest invoice"}]}`, nil)
	require.NoError(t, execution.err)

	var files []string
	for _, event := range execution.exec.GetAgentSession().Events {
		if event.Name == kindDownload {
			files = append(files, event.Files...)
		}
	}
	assert.Equal(t, []string{"browser/shop/downloads/invoice.pdf", "browser/shop/downloads/receipt.pdf"}, files)

	downloadsDir := filepath.Join(run.artifacts, "browser", "shop", "downloads")
	saved := []string{filepath.Join(downloadsDir, "invoice.pdf"), filepath.Join(downloadsDir, "receipt.pdf")}
	assert.Equal(t, map[string]any{"downloads": saved}, execution.exec.GetOutputs())
	var stdout map[string][]string
	require.NoError(t, json.Unmarshal(execution.stdout.Bytes(), &stdout))
	assert.Equal(t, map[string][]string{"downloads": saved}, stdout)
}

// A step that saved nothing publishes an empty downloads list, so a later
// step can pass the output on without checking for it.
func TestNoDownloadsPublishesEmptyList(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	execution := run.execute(`{"do": [{"act": "Open the latest invoice"}]}`, nil)
	require.NoError(t, execution.err)

	assert.Equal(t, map[string]any{"downloads": []string{}}, execution.exec.GetOutputs())
	assert.JSONEq(t, `{"downloads":[]}`, execution.stdout.String())
}

func TestUnfinishedDownloadFailsStep(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.engine.downloadErr = errors.New("download of invoice.pdf did not finish within 2m0s")
	execution := run.execute(`{"do": [{"act": "Download the latest invoice"}]}`, nil)

	require.ErrorContains(t, execution.err, "do[0] download failed: download of invoice.pdf did not finish")
	assert.True(t, run.engine.closed)
}

// Only declared secrets and ask answers of at least four characters are
// masked, so short values such as a quantity leave page text and element
// IDs intact. Length counts characters, not bytes.
func TestMaskerHidesSecretsAndAnswers(t *testing.T) {
	t.Parallel()

	masker := agentstep.NewMasker(
		map[string]string{"TOKEN": "s3cr3t-token", "PIN": "12", "SHORT": "éé", "WORD": "パスワード"},
		map[string]string{"otp": "424242", "choice": "2"},
	)
	assert.Equal(t, "[0-23] ******* ******* qty 2 pin 12 éé *******",
		masker.MaskString("[0-23] s3cr3t-token 424242 qty 2 pin 12 éé パスワード"))
}

// When an ask is skipped, an act that needs its answer fails instead of
// typing the literal %name%.
func TestActNeedingSkippedAskFails(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	execution := run.execute(`{"do": [
		{"ask": {"prompt": "Enter the code", "as": "otp"}, "when": "The page asks for a code"},
		{"act": "Type %otp% into the code field"}
	]}`, nil)

	require.ErrorContains(t, execution.err, "do[1] act failed: the instruction uses %otp%, but the ask that sets it did not run")
	assert.Empty(t, run.engine.actInstructions())
}

// Fixed checks read the page directly, so they give the same answer on
// every run and make no model call.
func TestFixedConditions(t *testing.T) {
	t.Parallel()

	t.Run("expect passes", func(t *testing.T) {
		t.Parallel()
		run := newTestRun(t, pageModel(nil))
		run.engine.pageText = "Order confirmed: A-100"
		execution := run.execute(`{"do": [{"expect": {"text": "Order confirmed"}}]}`, nil)
		require.NoError(t, execution.err)
		assert.Zero(t, run.provider.callCount())
	})

	t.Run("expect times out", func(t *testing.T) {
		t.Parallel()
		run := newTestRun(t, pageModel(nil))
		execution := run.execute(`{"do": [{"expect": {"selector": "#done"}, "timeout": "300ms"}]}`, nil)
		require.ErrorContains(t, execution.err, `do[0] expect failed: expectation not met: "#done" is not visible`)
		assert.Zero(t, run.provider.callCount())
	})

	t.Run("when skips", func(t *testing.T) {
		t.Parallel()
		run := newTestRun(t, pageModel(nil))
		run.engine.url = "https://shop.example.com/cart"
		execution := run.execute(`{"do": [
			{"act": "Close the cookie banner", "when": {"selector": "#banner"}},
			{"act": "Open the account page", "when": {"url": "/cart"}}
		]}`, nil)
		require.NoError(t, execution.err)
		assert.Equal(t, []string{"Open the account page"}, run.engine.actInstructions())
	})
}

func TestFinalScreenshotPolicy(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	execution := run.execute(`{"browser": {"screenshots": "final"}, "do": [{"act": "Click the checkout button"}]}`, nil)
	require.NoError(t, execution.err)
	assert.FileExists(t, filepath.Join(run.artifacts, "browser", "shop", "01-final.png"))
}

// A retried step keeps the screenshots of earlier attempts and numbers its
// own after them.
func TestRetryKeepsEarlierScreenshots(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	require.Error(t, run.execute(`{"do": [{"screenshot": "cart"}, {"expect": "The order is confirmed"}]}`, nil).err)
	require.Error(t, run.execute(`{"do": [{"expect": "The order is confirmed"}]}`, nil).err)

	entries, err := os.ReadDir(filepath.Join(run.artifacts, "browser", "shop"))
	require.NoError(t, err)
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	assert.Equal(t, []string{"01-cart.png", "02-failure.png", "03-failure.png"}, names)
}

// A download gets the timeout of the act that can have started it, even when
// a later operation is shorter, and a step without acts does not wait.
func TestDownloadWaitTimeouts(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(map[string]string{"The title": `{"title":"Shop"}`}))
	execution := run.execute(`{"do": [
		{"act": "Download the yearly export", "timeout": "10m"},
		{"extract": {"instruction": "The title", "schema": {"type": "object", "properties": {"title": {"type": "string"}}}}, "timeout": "30s"}
	]}`, nil)
	require.NoError(t, execution.err)
	assert.Equal(t, []time.Duration{10 * time.Minute, 10 * time.Minute, 10 * time.Minute}, run.engine.downloadWaits)

	extractOnly := newTestRun(t, pageModel(map[string]string{"The title": `{"title":"Shop"}`}))
	require.NoError(t, extractOnly.execute(`{"url": "https://shop.example.com", "do": [
		{"extract": {"instruction": "The title", "schema": {"type": "object", "properties": {"title": {"type": "string"}}}}}
	]}`, nil).err)
	assert.Empty(t, extractOnly.engine.downloadWaits)
}

// A step that replays its last act waits for a download to begin only when
// one began after the act before.
func TestReplayWaitsOnlyForRecordedDownloads(t *testing.T) {
	t.Parallel()

	const step = `{"url": "https://shop.example.com", "do": [{"act": "Click Export"}]}`
	for name, tc := range map[string]struct {
		downloads []string
		want      time.Duration
	}{
		"NoDownload": {want: 0},
		"Download":   {downloads: []string{"report.csv"}, want: downloadGrace},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newTestRun(t, pageModel(nil))
			var graces []time.Duration
			for range 2 {
				run.engine.lateDownloads = tc.downloads
				require.NoError(t, run.execute(step, nil).err)
				graces = append(graces, run.engine.downloadGraces[len(run.engine.downloadGraces)-1])
			}
			assert.Equal(t, []time.Duration{downloadGrace, tc.want}, graces)
		})
	}
}

// A fixed when with a within window keeps reading a page that is still
// loading instead of skipping the operation on the first look.
func TestFixedWhenWaitsWithin(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	go func() {
		time.Sleep(300 * time.Millisecond)
		run.engine.setPageText("Enter the verification code")
	}()
	execution := run.execute(`{"do": [
		{"act": "Open the code form", "when": {"text": "verification code", "within": "5s"}}
	]}`, nil)
	require.NoError(t, execution.err)
	assert.Equal(t, []string{"Open the code form"}, run.engine.actInstructions())
}

// A profile belongs to the run's namespace (Spec 102): the same name is
// another profile in another namespace. A browser that a step waiting for
// input or a session keeps open on a namespace's profile fails the steps of
// that namespace only, at once, naming what holds it, also where a link
// spells its directory another way. The default namespace keeps its
// profiles in the data directory.
func TestProfileOfNamespace(t *testing.T) {
	t.Parallel()

	const step = `{"browser":{"profile":"shop"},"do":[{"goto":"https://shop.example.com"}]}`
	waiting := browserhost.Record{ID: "step-record", State: browserhost.StateDetached, DAGRunID: "run-0"}
	session := browserhost.Record{ID: "ab2cd3ef4g", State: browserhost.StateInteractive}
	for name, tc := range map[string]struct {
		holder browserhost.Record
		// namespace is the namespace of the run: the holder's, the holder's
		// through a link, another, or the default one.
		namespace string
		refused   string
	}{
		"WaitingStep":                 {waiting, "holder", `browser profile "shop" is held by DAG run run-0, which is waiting for input`},
		"WaitingStepOfOtherNamespace": {waiting, "other", ""},
		"Session":                     {session, "holder", `browser profile "shop" is held by browser session ab2cd3ef4g; close it with "dagu browser session close ab2cd3ef4g"`},
		"SessionThroughLink":          {session, "link", `browser profile "shop" is held by browser session ab2cd3ef4g`},
		"SessionOfOtherNamespace":     {session, "other", ""},
		"DefaultNamespace":            {session, "default", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			run := newTestRun(t, pageModel(nil))
			holderDir, otherDir := t.TempDir(), t.TempDir()
			holder := tc.holder
			holder.Profile, holder.UserDataDir, holder.Deadline = "shop", filepath.Join(holderDir, "browser", "profiles", "shop"), time.Now().Add(time.Hour)
			require.NoError(t, os.MkdirAll(holder.UserDataDir, 0o700))
			store := browserhost.NewStore
			if holder.State == browserhost.StateInteractive {
				store = browserhost.NewInteractiveStore
			}
			require.NoError(t, store(filepath.Join(run.dataDir, browserhost.DataDirName)).Save(holder))
			want := filepath.Join(run.dataDir, "browser", "profiles", "shop")
			switch tc.namespace {
			case "holder":
				run.namespaceDataDir = holderDir
			case "link":
				run.namespaceDataDir = filepath.Join(otherDir, "link")
				if err := os.Symlink(holderDir, run.namespaceDataDir); err != nil {
					t.Skipf("symbolic links unavailable: %v", err)
				}
			case "other":
				run.namespaceDataDir = otherDir
				want = filepath.Join(otherDir, "browser", "profiles", "shop")
			}

			execution := run.execute(step, nil)
			if tc.refused != "" {
				require.ErrorContains(t, execution.err, tc.refused)
				assert.Empty(t, run.launcher.launches)
				return
			}
			require.NoError(t, execution.err)
			require.Len(t, run.launcher.launches, 1)
			assert.Equal(t, want, run.launcher.launches[0].UserDataDir)
		})
	}
}

// Taking a profile without waiting fails at once while a running step uses
// it, and succeeds once the step is done with it.
func TestProfileWithoutWaiting(t *testing.T) {
	t.Parallel()

	browserDir, shop := t.TempDir(), filepath.Join(t.TempDir(), "shop")
	step, err := acquireProfile(t.Context(), browserDir, shop, "step-record", true)
	require.NoError(t, err)

	_, err = acquireProfile(t.Context(), browserDir, shop, "ab2cd3ef4g", false)
	var held *profileHeldError
	require.ErrorAs(t, err, &held)
	assert.Equal(t, `browser profile "shop" is in use by a running browser step`, err.Error())

	step.release()
	session, err := acquireProfile(t.Context(), browserDir, shop, "ab2cd3ef4g", false)
	require.NoError(t, err)
	session.release()
}

// A page that cannot be read keeps the refusal seen on it, since the read
// says nothing about the page: an extract still fails there, and so does
// the step at its end.
func TestRefusedPageKeptWhenUnreadable(t *testing.T) {
	t.Parallel()

	unreadable := errors.New("read the page: context closed")
	for name, steps := range map[string]string{
		"extract": `{"url": "https://shop.example.com/orders", "do": [
			{"act": "Click the verify box", "when": "The page asks to verify"},
			{"extract": {"instruction": "The order number", "schema": {"type": "object", "properties": {"order": {"type": "string"}}}}}
		]}`,
		"end": `{"url": "https://shop.example.com/orders", "do": [{"act": "Click the verify box", "when": "The page asks to verify"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			run := newTestRun(t, pageModel(map[string]string{"The order number": `{"order":"A-100"}`}, "The page asks to verify"))
			run.engine.outcome = cloudflareCheck
			run.engine.outcomeErr, run.engine.outcomeErrAfterActs = unreadable, 1
			execution := run.execute(steps, nil)

			require.ErrorContains(t, execution.err, cloudflareRefusal)
			assert.Empty(t, execution.exec.GetOutputs())
			assert.Equal(t, []string{"goto:completed", "page:refused", "act:completed"}, eventNames(execution.exec.GetAgentSession()))
		})
	}
}

// A page that cannot be read shows no refusal that was not seen: the step
// goes on as on a page that shows none.
func TestUnreadablePageInventsNoRefusal(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(map[string]string{"The order number": `{"order":"A-100"}`}))
	run.engine.outcomeErr = errors.New("read the page: context closed")
	execution := run.execute(`{"url": "https://shop.example.com/orders", "do": [
		{"extract": {"instruction": "The order number", "schema": {"type": "object", "properties": {"order": {"type": "string"}}}}}
	]}`, nil)

	require.NoError(t, execution.err)
	assert.Equal(t, map[string]any{"order": "A-100"}, extracted(execution.exec))
	assert.Equal(t, []string{"goto:completed", "extract:completed"}, eventNames(execution.exec.GetAgentSession()))
}

// A fixed text check compares the page text and the check text folding
// full-width characters to half-width and collapsing whitespace, as a
// computer check does, so a check written in ASCII finds an order number a
// page shows in full-width, in expect and in when alike.
func TestTextCheckFoldsWidth(t *testing.T) {
	t.Parallel()

	run := newTestRun(t, pageModel(nil))
	run.engine.setPageText("注文番号：\n　ＡＢＣ１２３　")
	execution := run.execute(`{"do": [
		{"expect": {"text": "ABC123"}},
		{"act": "Open the receipt", "when": {"text": "注文番号: ABC123"}},
		{"act": "Close the banner", "when": {"text": "XYZ"}}
	]}`, nil)
	require.NoError(t, execution.err)
	assert.Equal(t, []string{"expect:completed", "act:completed", "act:skipped"}, eventNames(execution.exec.GetAgentSession()))
	assert.Equal(t, []string{"Open the receipt"}, run.engine.actInstructions())

	missing := newTestRun(t, pageModel(nil))
	missing.engine.setPageText("注文番号：ＡＢＣ１２３")
	execution = missing.execute(`{"do": [{"expect": {"text": "ABC124", "within": "1ms"}}]}`, nil)
	require.ErrorContains(t, execution.err, `expectation not met: the page text does not contain "ABC124"`)
}
