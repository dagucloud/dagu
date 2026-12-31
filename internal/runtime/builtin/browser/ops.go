// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v3/internal/browserhost"
	"github.com/dagucloud/dagu/v3/internal/browserhost/certproxy"
	"github.com/dagucloud/dagu/v3/internal/browserhost/writegate"
	cmnconfig "github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/masking"
	"github.com/dagucloud/dagu/v3/internal/cmn/procutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/builtin/internal/agentstep"
)

const (
	// downloadGrace is how long a step waits, before it ends or pauses, for
	// a download the last operation started to begin.
	downloadGrace = 3 * time.Second
	kindDownload  = "download"
	kindDialog    = "dialog"
	// kindAllowedDomains labels the requests allowed_domains blocked.
	kindAllowedDomains = "allowed_domains"
	// conditionPollInterval spaces the retries of a fixed expect check.
	conditionPollInterval = 250 * time.Millisecond
	sweepBudget           = 5 * time.Second
	// shutdownTimeout bounds closing a browser. A launched browser gets
	// browserExitTimeout to exit on request, and on Windows its processes
	// can take about half a minute more to be torn down on a loaded host.
	shutdownTimeout       = time.Minute
	finalShotLabel        = "final"
	failureShotLabel      = "failure"
	foundNothingShotLabel = "found-nothing"
	openerShotLabel       = "failure-opener"
	rehearsalShotLabel    = "rehearsal"
	commitShotLabel       = "commit"
)

// noActionFoundMessage is how the browser runtime reports an act whose model
// chose no element.
const noActionFoundMessage = "No action found"

// statementSchema is the extract schema used to judge when and expect
// statements.
var statementSchema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["answer","reason"],"properties":{"answer":{"type":"boolean","description":"Whether the statement is true for the current page"},"reason":{"type":"string","description":"One sentence explaining the answer"}}}`)

// run executes one step attempt: a fresh browser session, or a session
// resumed after a person answered an ask operation.
type run struct {
	// operator performs the operations on the step's browser.
	operator
	exec      *browserExecutor
	cfg       config
	dagName   string
	dagRunID  string
	root      ir.DAGRunRef
	stepName  string
	workerID  string
	namespace string
	library   bool
	store     *browserhost.Store
	browser   string
	secrets   map[string]string
	masker    *masking.Masker
	cache     *replayCache
	artifacts *agentstep.ArtifactStore
	timeline  *agentstep.Timeline
	record    browserhost.Record
	// namespaceData is the data directory of the run's namespace.
	namespaceData string
	// stepRecordID is the record a browser the step keeps for an ask's
	// answer waits under.
	stepRecordID string
	profile      *profileLease
	// shared is the browser the step shares with other steps of its run,
	// whose turn it holds from its start to its end; nil when it shares
	// none. sharedOwn is set while the step's browser is that browser, and
	// dropShared once the step failed in a way that leaves it untrustworthy.
	shared     *sharedBrowser
	sharedOwn  bool
	dropShared bool
	// answers holds the values people gave to ask operations.
	answers map[string]string
	outputs map[string]any
	// blocked counts the requests allowed_domains blocked in this attempt,
	// by host.
	blocked map[string]int
	// blockedUncounted is set once blocked requests can no longer be
	// counted.
	blockedUncounted bool
	// certificateFailures holds, by host, the last trouble with a client
	// certificate the proxy reported in this attempt.
	certificateFailures map[string]string
	// refused is the refusal reported last, while the page still shows it.
	refused *refusal
	// downloadWindow is the longest timeout of the acts and gotos run so
	// far, which can start downloads; zero until one runs.
	downloadWindow time.Duration
	// downloads holds the absolute paths of the files saved so far, in the
	// order they finished; the step publishes them as its downloads output.
	downloads []string
	// writeGate is the write gate mode the browser runs in.
	writeGate string
	// writeSeq is the last write gate event reported, and writes are those
	// this attempt saw.
	writeSeq int64
	writes   []writegate.Event
	// unrehearsable is set once a socket opened whose writes the gate
	// cannot see.
	unrehearsable bool
	// commits keeps the step's commit points, and points are those it had
	// when its browser started.
	commits *writegate.CommitStore
	points  []writegate.CommitPoint
	// opIndex is the operation that ran last, -1 before one runs, and
	// opKey, opPage and opActions are its commit point's key, the page it
	// started on and the actions it performed. The writes the gate decides
	// until the next operation starts are its own, and allowing is set
	// while the gate lets it send its approved ones.
	opIndex   int
	opKey     string
	opPage    string
	opActions []recordedAction
	// lastAct is the recording of the act that ran last, nil when it has
	// none or a goto ran since, and lastActDownloads the downloads saved
	// before it.
	lastAct          *keptRecording
	lastActDownloads int
	allowing         bool
	stepKey          string
	// commitDecisions are the answers, by operation, a person gave before
	// a commit operation in ask mode: once, session, or skip.
	commitDecisions map[int]string
	// approvedKeys are the commit operations a person let send their
	// writes in this attempt.
	approvedKeys map[string]bool
	// skipped is set when a person chose not to run a commit operation.
	skipped bool
}

func newRun(ctx context.Context, e *browserExecutor) (*run, error) {
	env := runtime.GetEnv(ctx)
	dataDir := cmnconfig.GetConfig(ctx).Paths.DataDir
	if dataDir == "" {
		return nil, errors.New("browser: the Dagu data directory is not configured")
	}
	if env.RecordingsDir == "" {
		return nil, errors.New("browser: the directory of the DAG's recordings is not set")
	}
	if env.NamespaceDataDir == "" {
		return nil, errors.New("browser: the data directory of the run's namespace is not set")
	}
	var secrets map[string]string
	artifactsDir := ""
	if env.Scope != nil {
		secrets = env.Scope.AllSecrets()
		artifactsDir, _ = env.Scope.Get(runenv.EnvKeyDAGRunArtifactsDir)
	}
	secrets = withCertificatePassphrases(secrets, e.cfg.Browser.ClientCertificates)
	if err := agentstep.CheckSecrets(executorType, e.cfg.operationTexts(), secrets); err != nil {
		return nil, err
	}
	dagName := ""
	if env.DAG != nil {
		dagName = env.DAG.Name
	}
	stepKey := e.step.ID
	if stepKey == "" {
		stepKey = e.step.Name
	}
	masker := agentstep.NewMasker(secrets, nil)
	bridge, err := newModelBridge(ctx, e.step.LLM, masker, e.stderr, e.newProvider)
	if err != nil {
		return nil, err
	}
	browserDir := filepath.Join(dataDir, browserhost.DataDirName)
	variables := maps.Clone(e.cfg.Variables)
	if variables == nil {
		variables = map[string]string{}
	}
	artifacts := browserArtifacts(artifactsDir, stepKey, env.ForeachItem)
	r := &run{
		operator: operator{
			bridge:         bridge,
			variables:      variables,
			allowedDomains: e.cfg.Browser.AllowedDomains,
			choice:         e.cfg.operationChoice,
			shots:          artifacts,
			workDir:        env.WorkingDir,
		},
		exec:      e,
		cfg:       e.cfg,
		dagName:   dagName,
		dagRunID:  env.DAGRunID,
		root:      env.RootDAGRun,
		stepName:  e.step.Name,
		workerID:  env.WorkerID,
		namespace: env.Namespace,
		library:   env.Library,
		store:     browserhost.NewStore(browserDir),
		browser:   browserDir,
		secrets:   secrets,
		masker:    masker,
		artifacts: artifacts,
		answers:   map[string]string{},
		outputs:   map[string]any{},
		blocked:   map[string]int{},
		opIndex:   -1,

		namespaceData:       env.NamespaceDataDir,
		certificateFailures: map[string]string{},
	}
	// A variable holding a declared secret or an ask's answer is secret.
	r.secret = func(name string) bool { return holdsSecret(r.variables[name], r.secrets, r.answers) }
	// The recordings and commit points are those of the DAG in its
	// namespace; the browser's records are the host's.
	recordings := filepath.Join(env.RecordingsDir, browserhost.DataDirName)
	r.cache = openReplayCache(recordings, dagName, stepKey)
	r.recorder = stepRecorder{cache: r.cache}
	r.stepKey = stepKey
	r.commits = writegate.NewCommitStore(recordings)
	r.committed = r.committedActions
	r.commitDecisions = map[int]string{}
	r.approvedKeys = map[string]bool{}
	r.timeline = &agentstep.Timeline{Log: e.stderr, Masker: masker, Total: len(e.cfg.Do), Update: e.updateSession, Provider: providerName}
	r.warn = func(index int, message string) {
		_, _ = fmt.Fprintf(r.timeline.Log, "warning: %s %s\n", r.timeline.Position(index), message)
	}
	r.certificateEvent = func(index int, event certproxy.Event) {
		logCertificateEvent(r.timeline, index, event)
		if certificateTrouble(event) {
			r.certificateFailures[event.Host] = describeCertificateEvent(event)
		}
	}
	return r, nil
}

func (r *run) execute(ctx context.Context) error {
	// An ask without a when certainly runs, so the step fails before starting
	// a browser; a when-guarded ask fails at its operation if it runs.
	if r.hasUnguardedAsk() && !r.exec.askSupported {
		return errors.New("browser: " + r.askUnsupported(askOperations).Error())
	}
	if mode, err := writeGateMode(ctx, r.cfg.Browser.WriteGate); err == nil && mode == writegate.ModeAsk && !r.exec.askSupported {
		return errors.New("browser: " + r.askUnsupported(writeGateAsk).Error())
	}
	sweepCtx, cancel := context.WithTimeout(ctx, sweepBudget)
	_ = browserhost.SweepAll(sweepCtx, r.browser, time.Now(), nil)
	cancel()

	start, err := r.startSession(ctx)
	// What the browser did while the start URL opened, or while an answered
	// ask held it, belongs to the operation before start.
	if done, err := r.afterOperation(ctx, start-1, r.kindAt(start-1), err); done {
		return err
	}
	if err := r.checkPage(ctx, -1); err != nil {
		return r.fail(ctx, -1, "", err)
	}
	r.reportRefusal(ctx, -1)
	// ran is the operation that ran last, which a wait after it settles for;
	// an operation its when skipped is not it.
	ran := start - 1
	for i := start; i < len(r.cfg.Do); i++ {
		op := r.cfg.Do[i]
		if op.When != nil {
			began, before := time.Now(), r.bridge.totals()
			holds, reason, err := r.await(ctx, *op.When, op.When.window(0), op.timeout())
			if err != nil {
				return r.fail(ctx, i, op.kind(), fmt.Errorf("evaluate when: %w", err))
			}
			if !holds {
				r.timeline.Operation(agentstep.Report{
					Index: i, Kind: op.kind(), Subject: op.When.String(), Status: agentstep.StatusSkipped, Via: op.When.via(), Detail: reason,
					Tokens: r.bridge.totals().sub(before).total(), Duration: time.Since(began),
				})
				// The when may have waited while a check passed, so the
				// operations that follow get the page as it is now.
				r.reportRefusal(ctx, i)
				continue
			}
		}
		if op.Ask != nil && !r.exec.askSupported {
			return r.fail(ctx, i, opAsk, r.askUnsupported(askOperations))
		}
		key, page := r.locate(ctx, i, op)
		decision, decided := r.commitDecisions[i]
		commit := r.asksBefore(key)
		waits := op.Ask != nil || commit && !decided
		// A person sees the page once the downloads of the operations before
		// have settled.
		if waits {
			if done, err := r.settle(ctx, ran, true); done {
				return err
			}
		}
		if stopped, err := r.finishWrites(ctx, i-1); stopped {
			return err
		}
		if err := r.endWrites(ctx); err != nil {
			return r.fail(ctx, i, kindWriteGate, err)
		}
		// A write the gate kept back decides the step before the page it
		// left does.
		if err := r.checkRefusal(ctx, i, op); err != nil {
			return r.fail(ctx, i, op.kind(), err)
		}
		if op.Ask != nil {
			return r.waitForInput(ctx, i, *op.Ask)
		}
		r.opIndex, r.opKey, r.opPage, r.opActions = i, key, page, nil
		switch {
		case waits:
			return r.askToCommit(ctx, i, op)
		case commit && !r.sendsCommit(ctx, i, decision):
			return r.skipCommit(ctx, i, op)
		}
		ran = i
		r.beginWrites(ctx, i, op)
		if op.Act != nil || op.Goto != "" {
			r.lastAct, r.lastActDownloads = nil, len(r.downloads)
		}
		result, err := r.runOperation(ctx, i, op)
		r.opActions = result.Actions
		if err == nil {
			r.reportResult(ctx, result)
		}
		if done, err := r.afterOperation(ctx, i, op.kind(), err); done {
			return err
		}
		if err := r.checkPage(ctx, i); err != nil {
			return r.fail(ctx, i, op.kind(), err)
		}
		r.reportRefusal(ctx, i)
		if op.Act != nil {
			r.lastAct = result.Kept
		}
		if op.Act != nil || op.Goto != "" {
			r.downloadWindow = max(r.downloadWindow, op.timeout())
		}
		if done, err := r.settle(ctx, i, false); done {
			return err
		}
	}
	last := len(r.cfg.Do) - 1
	if done, err := r.settle(ctx, ran, true); done {
		return err
	}
	// The allowance left ends as the browser closes with its gate, and a
	// write the gate kept back decides the step before the page does.
	if stopped, err := r.finishWrites(ctx, last); stopped {
		return err
	}
	// A refusal no operation answered for is the step's to report.
	if refused := r.reportRefusal(ctx, last); refused != nil {
		return r.fail(ctx, -1, "", refusedPage{*refused})
	}
	return r.succeed(ctx)
}

// checkRefusal fails the operation at index, before it runs, when the page
// it would work on is one the site refused: an act, an upload, an expect,
// or an extract has nothing to do there. One guarded by a when that held
// runs, since the step chose to go on there, except an extract, which
// never reads a refused page. A goto leaves the page, a wait can outlast a
// rate limit, a screenshot keeps what the page shows, and an ask lets a
// person pass the check, so they run. The refusal is the one reported
// after the operation before, read again after a when, which can wait
// while the check passes; a page that cannot be read keeps the refusal
// seen on it.
func (r *run) checkRefusal(ctx context.Context, index int, op operation) error {
	switch op.kind() {
	case opGoto, opWait, opScreenshot, opAsk:
		return nil
	}
	if op.When != nil && op.Extract == nil {
		return nil
	}
	refused := r.refused
	if op.When != nil {
		refused = r.reportRefusal(ctx, index-1)
	}
	if refused != nil {
		return refusedPage{*refused}
	}
	return nil
}

// afterOperation reports the dialogs the browser answered, the requests
// allowed_domains blocked, and what the write gate decided while the
// operation at index ran, or while the step waited after it, or while the
// start URL opened when index is before the first operation, and ends the
// step when one of them or opErr, the operation's error of kind, decides
// it: done is then true with the step's result. A write the gate kept back
// ends the step there, whatever the operation made of the page that did
// not get its answer: a rehearsal partially succeeds, and in record mode
// the step fails. A confirm the step did not expect fails it even where a
// rehearsal would have stopped and partially succeeded.
func (r *run) afterOperation(ctx context.Context, index int, kind string, opErr error) (done bool, err error) {
	dialogErr := r.reportDialogs(index)
	r.reportBlocked(index)
	stop, gateErr := r.reportWrites(ctx, index)
	switch {
	case gateErr != nil:
		return true, r.fail(ctx, index, kindWriteGate, gateErr)
	case stop != nil:
		r.noteCommit(ctx, *stop)
		switch {
		case writegate.Sends(r.writeGate):
			return true, r.fail(ctx, index, kind, writeBlocked{write: *stop})
		case dialogErr != nil:
			return true, r.fail(ctx, index, kind, dialogErr)
		}
		return true, r.rehearsed(ctx, index, *stop)
	case opErr != nil:
		if errors.As(opErr, new(downloadFailure)) {
			kind = kindDownload
		}
		return true, r.fail(ctx, index, kind, opErr)
	case dialogErr != nil:
		return true, r.fail(ctx, index, kind, dialogErr)
	}
	return false, nil
}

// downloadFailure is a download that did not finish, which fails the
// operation that started it as a download failure.
type downloadFailure struct{ cause error }

func (d downloadFailure) Error() string { return d.cause.Error() }
func (d downloadFailure) Unwrap() error { return d.cause }

// settle waits for the downloads the operation at index started, with a
// moment for one to begin when the step ends or pauses after it, and
// reports what the browser did meanwhile as the operation's, before a
// browser that detaches would lose it. A download that does not finish
// fails the operation, unless a write the gate kept back decided the step
// first: done is then true with the step's result.
func (r *run) settle(ctx context.Context, index int, final bool) (done bool, err error) {
	var failure error
	if err := r.settleDownloads(ctx, index, final); err != nil {
		failure = downloadFailure{err}
	}
	return r.afterOperation(ctx, index, r.kindAt(index), failure)
}

// kindAt is the kind of the operation at index, or empty before the first.
func (r *run) kindAt(index int) string {
	if index < 0 {
		return ""
	}
	return r.cfg.Do[index].kind()
}

// reportDialogs records the dialogs the browser answered while the operation
// at index ran. Its error is the first confirm on_confirm: fail did not
// expect, which fails the operation.
func (r *run) reportDialogs(index int) error {
	if r.eng == nil {
		return nil
	}
	var unexpected error
	for _, d := range r.eng.TakeDialogs() {
		report := agentstep.Report{Index: index, Kind: kindDialog, Subject: d.Message, Status: agentstep.StatusCompleted, Detail: "accepted " + d.Type}
		if d.Dismissed {
			report.Detail = "dismissed " + d.Type
		}
		if d.Dismissed && r.cfg.onConfirm() == onConfirmFail {
			report.Status = agentstep.StatusFailed
			if unexpected == nil {
				unexpected = fmt.Errorf("%s dialog %q was not expected", d.Type, d.Message)
			}
		}
		r.timeline.Operation(report)
	}
	return unexpected
}

// reportBlocked records the requests allowed_domains blocked while the
// operation at index ran.
func (r *run) reportBlocked(index int) {
	if r.eng == nil {
		return
	}
	blocked, err := r.eng.TakeBlockedRequests()
	if err != nil && !r.blockedUncounted {
		r.blockedUncounted = true
		_, _ = fmt.Fprintf(r.timeline.Log, "warning: stopped counting requests blocked by allowed_domains: %s\n",
			r.masker.MaskString(err.Error()))
	}
	if len(blocked) == 0 {
		return
	}
	for host, count := range blocked {
		r.blocked[host] += count
	}
	logBlocked(r.timeline, index, describeBlocked(blocked))
}

// reportWrites records what the write gate decided while the operation at
// index ran, and returns the first write a rehearsal stops at. Its error
// reports a gate that is gone.
func (r *run) reportWrites(ctx context.Context, index int) (*writegate.Event, error) {
	if r.eng == nil || r.eng.Handle().WriteGate == nil {
		return nil, nil
	}
	events, err := r.eng.Writes(ctx, r.writeSeq)
	if err != nil {
		if !r.eng.Handle().WriteGate.Alive() {
			return nil, errWriteGateLost
		}
		// A gate that runs still decides; only what it reports waits.
		_, _ = fmt.Fprintf(r.timeline.Log, "warning: read the write gate: %s\n", r.masker.MaskString(err.Error()))
		return nil, nil
	}
	var stop *writegate.Event
	for _, event := range maskEvents(r.masker, events) {
		r.writeSeq = event.Seq
		r.writes = append(r.writes, event)
		logWrite(r.timeline, index, event)
		if event.Kind == writegate.KindSocket {
			r.unrehearsable = true
		}
		if stop == nil && r.writeGate != writegate.ModeOff && event.Consequential() {
			stop = &event
		}
	}
	return stop, nil
}

// restoreWrites takes back what the gate decided up to the last event the
// step reported before it waited for an answer, without reporting it
// again, so its write gate report covers the whole step.
func (r *run) restoreWrites(ctx context.Context) {
	events, err := r.eng.Writes(ctx, 0)
	if err != nil {
		// The next report reads the gate again.
		return
	}
	for _, event := range maskEvents(r.masker, events) {
		if event.Seq > r.writeSeq {
			break
		}
		r.writes = append(r.writes, event)
		if event.Kind == writegate.KindSocket {
			r.unrehearsable = true
		}
	}
}

// locate returns the commit point key of the operation at index and the
// page it starts on, when a gate decides the browser's writes.
func (r *run) locate(ctx context.Context, index int, op operation) (string, string) {
	if r.eng == nil || r.eng.Handle().WriteGate == nil {
		return "", ""
	}
	page, err := r.eng.CurrentURL(ctx)
	if err != nil {
		return "", ""
	}
	return commitKey(index, op, page), page
}

// asksBefore reports whether, in ask mode, a person decides before the
// operation whose commit point key is key runs.
func (r *run) asksBefore(key string) bool {
	return r.writeGate == writegate.ModeAsk && key != "" && len(pointsAt(r.points, key)) > 0
}

// sendsCommit applies what a person decided before the commit operation
// at index and reports whether it runs. Once lets it send its commit
// points' writes in this attempt, and session approves them for later
// runs too; any other answer runs nothing.
func (r *run) sendsCommit(ctx context.Context, index int, decision string) bool {
	if decision != commitOnce && decision != commitForSession {
		return false
	}
	r.approvedKeys[r.opKey] = true
	if decision == commitForSession {
		key := r.opKey
		if _, err := r.commits.Approve(ctx, r.dagName, r.stepKey, nil, func(p writegate.CommitPoint) bool { return p.Key == key }, time.Now()); err != nil {
			r.warn(index, "approve the commit point: "+r.masker.MaskString(err.Error()))
		}
	}
	return true
}

// beginWrites tells the gate, in record and ask mode, the writes the
// commit points of the operation at index send, once approved.
func (r *run) beginWrites(ctx context.Context, index int, op operation) {
	allowed := writegate.Allowed(r.points, r.opKey)
	if r.approvedKeys[r.opKey] {
		allowed = signatures(pointsAt(r.points, r.opKey))
	}
	if !writegate.Sends(r.writeGate) || r.opKey == "" || len(allowed) == 0 {
		return
	}
	// The allowance lasts until the next operation starts; its lease covers
	// the operation and its downloads settling.
	lease := op.timeout() + max(r.downloadWindow, op.timeout()) + downloadGrace + commitLeaseSlack
	if err := r.eng.BeginWrites(ctx, allowed, lease); err != nil {
		r.warn(index, "tell the write gate what the operation may send: "+r.masker.MaskString(err.Error()))
		return
	}
	r.allowing = true
}

// endWrites tells the gate that the operation sending its approved writes
// ended.
func (r *run) endWrites(ctx context.Context) error {
	if !r.allowing {
		return nil
	}
	r.allowing = false
	return r.eng.EndWrites(ctx)
}

// finishWrites reports what the gate decided since the operation that ran
// last was read as that operation's. A write the gate kept back ends the
// step, with nothing run after the operation at reached, and finishWrites
// then returns true with the step's result.
func (r *run) finishWrites(ctx context.Context, reached int) (bool, error) {
	ran := reached
	if r.opIndex >= 0 {
		ran = r.opIndex
	}
	kind := r.kindAt(ran)
	stop, err := r.reportWrites(ctx, ran)
	switch {
	case err != nil:
		return true, r.fail(ctx, ran, kindWriteGate, err)
	case stop == nil:
		return false, nil
	}
	r.noteCommit(ctx, *stop)
	if writegate.Sends(r.writeGate) {
		return true, r.fail(ctx, ran, kind, writeBlocked{write: *stop})
	}
	return true, r.rehearsed(ctx, reached, *stop)
}

// committedActions returns the recorded actions of the approved commit
// point of the act at key, in record and ask mode.
func (r *run) committedActions(key string) ([]recordedAction, bool) {
	if !writegate.Sends(r.writeGate) || key == "" {
		return nil, false
	}
	for _, point := range pointsAt(r.points, key) {
		var actions []recordedAction
		if (point.Approved || r.approvedKeys[key]) && json.Unmarshal(point.Actions, &actions) == nil && len(actions) > 0 {
			return actions, true
		}
	}
	return nil, false
}

// askToCommit leaves the browser waiting before the commit operation at
// index until a person decides whether it sends its writes, showing the
// page as it is about to be sent.
func (r *run) askToCommit(ctx context.Context, index int, op operation) error {
	points := pointsAt(r.points, r.opKey)
	question := commitQuestion(index, op, points)
	var files []string
	if r.artifacts.Enabled() {
		if rel, err := r.capture(ctx, commitShotLabel); err == nil {
			files = append(files, rel)
		}
		if rel, err := r.keepFormSnapshot(ctx, index); err == nil {
			files = append(files, rel)
		}
	}
	deadline := time.Now().Add(commitAskTimeout)
	generation := r.exec.GetAgentSession().Generation
	interaction := agentstep.PermissionInteraction(index, generation, ir.AgentPermissionBrowserWrite, signatures(points),
		commitQuestionHeader, r.masker.MaskString(question), deadline)
	if err := r.detachForAnswer(ctx, index, index, kindWriteGate, deadline); err != nil {
		return err
	}
	r.timeline.Operation(agentstep.Report{Index: index, Kind: kindWriteGate, Subject: question, Status: agentstep.StatusWaiting, Files: files})
	r.awaitAnswer(interaction)
	return nil
}

// keepFormSnapshot saves what the page shows, its fields filled in, before
// the commit operation at index, and returns its path in the artifacts.
func (r *run) keepFormSnapshot(ctx context.Context, index int) (string, error) {
	snap, err := r.eng.Snapshot(ctx)
	if err != nil {
		return "", err
	}
	name := fmt.Sprintf("commit-%d.txt", index)
	text := r.masker.MaskString(snap.URL + "\n" + snap.Title + "\n\n" + snap.Tree)
	if err := os.MkdirAll(r.artifacts.Dir(), 0o755); err != nil { //nolint:gosec // a directory for the step's output keeps the usual mode
		return "", err
	}
	if err := os.WriteFile(filepath.Join(r.artifacts.Dir(), name), []byte(text), 0o644); err != nil { //nolint:gosec // run artifacts are readable like the rest
		return "", err
	}
	return r.artifacts.RelPath(name), nil
}

// skipCommit ends the step before the commit operation at index, which a
// person chose not to run: nothing after it runs, nothing was sent, and
// the step is skipped, as are the steps that depend on it.
func (r *run) skipCommit(ctx context.Context, index int, op operation) error {
	r.skipped = true
	r.keepWriteGateReport(&index, nil)
	r.exec.setNodeStatus(ir.NodeSkipped)
	return r.finish(ctx, fmt.Sprintf("do[%d] %s was skipped as asked; it sent nothing, and nothing after it ran", index, opWords(op)), nil)
}

// noteCommit keeps the operation that ran last, which tried to send write,
// as a commit point to approve, with the actions it performed.
func (r *run) noteCommit(ctx context.Context, write writegate.Event) {
	if r.opKey == "" {
		return
	}
	index := r.opIndex
	point := writegate.CommitPoint{
		Key: r.opKey, Op: index, Operation: r.masker.MaskString(opWords(r.cfg.Do[index])), Page: r.masker.MaskString(pagePath(r.opPage)),
		Signature: write.Signature, Example: &write, SeenAt: time.Now(),
	}
	if len(r.opActions) > 0 {
		point.Actions, _ = json.Marshal(r.opActions)
	}
	if err := r.commits.Note(ctx, r.dagName, r.stepKey, point); err != nil {
		r.warn(index, "keep the commit point: "+r.masker.MaskString(err.Error()))
	}
}

// loadCommitPoints reads the step's commit points for a gated browser.
func (r *run) loadCommitPoints() {
	if r.writeGate == "" || r.writeGate == writegate.ModeOff {
		return
	}
	points, err := r.commits.Load(r.dagName, r.stepKey)
	if err != nil {
		r.warn(-1, "read the commit points: "+r.masker.MaskString(err.Error()))
	}
	r.points = points
}

// rehearsed ends a rehearsal at the write the gate kept back after the
// operation at index: the step partially succeeds, saying what it would
// have sent and which operations did not run.
func (r *run) rehearsed(ctx context.Context, index int, write writegate.Event) error {
	var files []string
	if r.cfg.screenshotPolicy() != screenshotsNever && r.artifacts.Enabled() && r.eng != nil {
		if rel, err := r.capture(ctx, rehearsalShotLabel); err == nil {
			files = append(files, rel)
		}
	}
	r.keepWriteGateReport(&index, &write)
	message := wouldSend(write, index, len(r.cfg.Do))
	r.exec.setNodeStatus(ir.NodePartiallySucceeded)
	return r.finish(ctx, message, files)
}

// keepWriteGateReport writes what the gate decided into the step's
// artifacts, with where a rehearsal stopped when stoppedAt is set.
func (r *run) keepWriteGateReport(stoppedAt *int, write *writegate.Event) {
	if r.writeGate == writegate.ModeOff || r.writeGate == "" || !r.artifacts.Enabled() {
		return
	}
	report := writeGateReport{Mode: r.writeGate, Rehearsable: !r.unrehearsable, StoppedAt: stoppedAt, WouldSend: write, Skipped: r.skipped, Writes: r.writes}
	if stoppedAt != nil {
		first := *stoppedAt + 1
		if r.skipped {
			first = *stoppedAt
		}
		for i := first; i < len(r.cfg.Do); i++ {
			report.NotRun = append(report.NotRun, i)
		}
	}
	data, err := encodeReport(report)
	if err == nil {
		err = os.MkdirAll(r.artifacts.Dir(), 0o755) //nolint:gosec // a directory for the step's output keeps the usual mode
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(r.artifacts.Dir(), writeGateFile), data, 0o644) //nolint:gosec // run artifacts are readable like the rest
	}
	if err != nil {
		_, _ = fmt.Fprintf(r.timeline.Log, "warning: keep the write gate report: %s\n", r.masker.MaskString(err.Error()))
	}
}

// reportRefusal records the refusal the page shows after the operation at
// index, once while the page keeps showing it, and returns it. A page that
// cannot be read keeps the refusal seen on it: the read says nothing about
// the page.
func (r *run) reportRefusal(ctx context.Context, index int) *refusal {
	if r.eng == nil {
		return nil
	}
	refused, err := r.pageRefusal(ctx)
	if err != nil {
		return r.refused
	}
	if refused != nil && (r.refused == nil || *r.refused != *refused) {
		logRefusal(r.timeline, index, *refused)
	}
	r.refused = refused
	return refused
}

// settleDownloads waits for downloads that are still running and records the
// finished ones. index is the operation that ran last. Downloads get the
// longest timeout of the acts and gotos that could have started them.
// Before the step ends or pauses, it also allows a download that an act or
// goto just triggered a moment to begin, unless a replayed act ran last and
// the step that recorded it saw none begin.
func (r *run) settleDownloads(ctx context.Context, index int, final bool) error {
	if r.downloadWindow == 0 {
		return nil
	}
	grace := time.Duration(0)
	if final && !r.replayStartsNoDownload() {
		grace = downloadGrace
	}
	names, err := r.eng.WaitForDownloads(ctx, grace, r.downloadWindow)
	for _, name := range names {
		rel := downloadPath(r.artifacts, name)
		r.downloads = append(r.downloads, filepath.Join(r.artifacts.Dir(), downloadsSubdir, name))
		r.timeline.Operation(agentstep.Report{
			Index: index, Kind: kindDownload, Subject: name, Status: agentstep.StatusCompleted,
			Detail: rel, Files: []string{rel},
		})
	}
	if final && err == nil {
		r.noteDownloads()
	}
	return err
}

// replayStartsNoDownload reports whether the act that ran last was replayed
// from a recording known to start no download.
func (r *run) replayStartsNoDownload() bool {
	return r.lastAct != nil && r.lastAct.replayed && r.lastAct.rec.NoDownload
}

// noteDownloads keeps, with the recording the act that ran last made, that
// no download began after it. A replayed recording stays as it is, since
// another run may have replaced it meanwhile.
func (r *run) noteDownloads() {
	if r.lastAct == nil || r.lastAct.replayed || len(r.downloads) > r.lastActDownloads {
		return
	}
	r.lastAct.rec.NoDownload = true
	r.recorder.stage(r.lastAct.key, r.lastAct.rec)
}

// publishDownloads adds the files the step saved to its outputs. A step
// that saved nothing publishes an empty list, so a later step can pass the
// output on without checking for it.
func (r *run) publishDownloads() {
	downloads := r.downloads
	if downloads == nil {
		downloads = []string{}
	}
	r.outputs[ir.BrowserOutputDownloads] = downloads
}

// startSession launches a browser, or reattaches to the one an answered ask
// operation left running, and returns the first operation to run.
func (r *run) startSession(ctx context.Context) (int, error) {
	session := r.exec.GetAgentSession()
	recordID := browserhost.RecordID(r.dagRunID, runtime.GetEnv(ctx).ForeachItem, r.stepName)
	r.stepRecordID = recordID
	if err := r.takeShared(ctx); err != nil {
		return 0, err
	}
	answer, answered := agentstep.PendingAnswer(session, providerName)
	if answered {
		start, err := r.resumeSession(ctx, recordID, session, answer)
		if err == nil {
			r.adoptShared()
		}
		return start, err
	}
	if stale, err := r.store.Load(recordID); err == nil {
		// A previous attempt left a browser behind; it cannot be resumed. When
		// it does not close, its record is the only way to find it again.
		if err := browserhost.Release(ctx, r.store, stale); err != nil {
			return 0, fmt.Errorf("close the browser a previous attempt left open: %w", err)
		}
	}

	r.exec.updateSession(func(s *ir.AgentSession) {
		s.Provider = providerName
		if s.Generation < 1 {
			s.Generation = 1
		}
		// Unanswered asks from an abandoned attempt belong to a browser that
		// no longer exists.
		if len(s.Interactions) > 0 {
			s.Generation++
			s.Interactions = nil
		}
		s.State = ir.AgentSessionRunning
		s.RestartPending = false
		s.PromptSent = true
		s.OwnerWorkerID = r.workerID
		s.LastError = ""
		s.Model = r.modelLabel()
	})
	generation := r.exec.GetAgentSession().Generation

	joined, err := r.joinShared(ctx, generation)
	if err != nil {
		return 0, err
	}
	if !joined {
		if err := r.launch(ctx, recordID, generation); err != nil {
			return 0, err
		}
	}
	if r.cfg.URL != "" {
		result, err := r.gotoURL(ctx, -1, r.cfg.URL, defaultOperationTimeout)
		if err != nil {
			return 0, err
		}
		r.report(ctx, result.Report)
	}
	return 0, nil
}

// launch starts the step's browser and records it under recordID, or,
// for a browser the step shares, under the record of the shared browser.
func (r *run) launch(ctx context.Context, recordID string, generation int) error {
	if r.shared != nil {
		recordID = browserhost.SharedRecordID(r.dagRunID, r.shared.name)
		// A run retried in a new process starts its shared browsers over.
		if stale, err := r.store.Load(recordID); err == nil {
			if err := browserhost.Release(ctx, r.store, stale); err != nil {
				return fmt.Errorf("close the shared browser a previous attempt left open: %w", err)
			}
		}
	}
	if err := checkSharedSlots(ctx); err != nil {
		return err
	}
	opts, err := r.launchOptions(ctx, recordID)
	if err != nil {
		return err
	}
	r.timeline.Lifecycle(agentstep.StatusRunning, "Starting browser")
	eng, err := r.exec.launcher.Launch(ctx, opts)
	if err != nil {
		r.releaseProfile(ctx, opts)
		return err
	}
	r.eng = eng
	handle := eng.Handle()
	if opts.WriteGate != nil {
		r.writeGate = opts.WriteGate.Mode
		r.loadCommitPoints()
	}
	r.record = browserhost.Record{
		ID:               recordID,
		DAGName:          r.dagName,
		DAGRunID:         r.dagRunID,
		StepName:         r.stepName,
		RootDAGName:      r.root.Name,
		RootDAGRunID:     r.root.ID,
		Namespace:        r.namespace,
		Library:          r.library,
		Generation:       generation,
		State:            browserhost.StateRunning,
		CDPURL:           handle.CDPURL,
		ExtensionID:      handle.ExtensionID,
		ExtensionDir:     handle.ExtensionDir,
		UserDataDir:      opts.UserDataDir,
		OwnsUserDataDir:  r.profile == nil,
		Profile:          r.cfg.Browser.Profile,
		DownloadsDir:     opts.DownloadsDir,
		BrowserPID:       handle.BrowserPID,
		BrowserStartedAt: handle.BrowserStartedAt,
	}
	recordCertProxy(&r.record, handle.CertProxy)
	recordWriteGate(&r.record, handle.WriteGate)
	r.adoptShared()
	return r.saveRunningRecord()
}

func (r *run) launchOptions(ctx context.Context, recordID string) (launchOptions, error) {
	downloads, err := downloadsDir(r.artifacts)
	if err != nil {
		return launchOptions{}, err
	}
	certificates, warnings, err := loadClientCertificates(ctx, r.cfg.Browser.ClientCertificates, runtime.GetEnv(ctx).WorkingDir)
	if err != nil {
		return launchOptions{}, err
	}
	authorities, err := loadTrustedCAs(ctx)
	if err != nil {
		return launchOptions{}, err
	}
	for _, warning := range warnings {
		r.warn(-1, warning)
	}
	guard := guardsCertificates(ctx, certificates)
	r.certificateProxy = len(certificates) > 0 || len(authorities) > 0 || guard
	gate, err := r.writeGateOptions(ctx)
	if err != nil {
		return launchOptions{}, err
	}
	opts := launchOptions{
		Shared:         r.shared != nil,
		Executable:     r.cfg.Browser.Executable,
		Headless:       r.cfg.headless(),
		Viewport:       r.cfg.Browser.Viewport,
		Proxy:          r.cfg.Browser.Proxy,
		DownloadsDir:   downloads,
		AllowedDomains: r.cfg.Browser.AllowedDomains,
		DismissConfirm: r.cfg.dismissesConfirm(),
		NoSandbox:      cmnconfig.GetConfig(ctx).Browser.NoSandbox,
		Generate:       r.bridge.generate,

		ClientCertificates: certificates,
		TrustedCAs:         authorities,
		Guard:              guard,
		WriteGate:          gate,
		Warn:               func(message string) { r.warn(-1, message) },
		BrowserDir:         r.browser,
		MaxOpen:            cmnconfig.GetConfig(ctx).Browser.MaxOpen,
		SlotsDir:           cmnconfig.GetConfig(ctx).Browser.SlotsDir,
		Waiting:            func() { r.timeline.Lifecycle(agentstep.StatusRunning, "Waiting for another browser to close") },
		// A browser of another step of the run may start meanwhile and be
		// shared, keeping its place until the run ends.
		StopWaiting: func() error { return checkSharedSlots(ctx) },
	}
	if name := r.cfg.Browser.Profile; name != "" {
		lease, err := r.lockProfile(ctx, browserhost.ProfileDir(r.namespaceData, name), recordID)
		if err != nil {
			return launchOptions{}, err
		}
		r.profile = lease
		opts.UserDataDir = lease.dir
		return opts, nil
	}
	dir, err := os.MkdirTemp("", "dagu-browser-")
	if err != nil {
		return launchOptions{}, fmt.Errorf("create browser profile directory: %w", err)
	}
	opts.UserDataDir = dir
	return opts, nil
}

// writeGateOptions returns the write gate the step's browser starts with,
// following the host's write policy, or nil when it runs none.
func (r *run) writeGateOptions(ctx context.Context) (*writeGateOptions, error) {
	mode, err := writeGateMode(ctx, r.cfg.Browser.WriteGate)
	if err != nil || mode == writegate.ModeOff {
		return nil, err
	}
	policy, err := loadWritePolicy(cmnconfig.GetConfig(ctx).Browser.WritePolicy)
	if err != nil {
		return nil, fmt.Errorf("browser.write_policy in the Dagu config: %w", err)
	}
	return writeGateFor(mode, policy, func(name string) (string, bool) {
		if value, ok := r.secrets[name]; ok {
			return value, true
		}
		return os.LookupEnv(name)
	}), nil
}

// releaseProfile undoes launchOptions after a failed launch.
func (r *run) releaseProfile(_ context.Context, opts launchOptions) {
	if r.profile != nil {
		r.profile.release()
		r.profile = nil
		return
	}
	// A browser that failed to start can still hold profile files open for
	// a moment on Windows.
	_ = fileutil.RemoveAll(opts.UserDataDir)
}

func (r *run) saveRunningRecord() error {
	r.record.State = browserhost.StateRunning
	r.record.WriteGateSeq = r.writeSeq
	r.record.Deadline = time.Time{}
	r.record.OwnerPID = os.Getpid()
	r.record.OwnerStartedAt, _ = procutil.StartTime(r.record.OwnerPID)
	return r.store.Save(r.record)
}

// reportResult records what an operation did and publishes the values an
// extract read. A screenshot operation is its own capture.
func (r *run) reportResult(ctx context.Context, result opResult) {
	maps.Copy(r.outputs, result.Values)
	if result.Kind == opScreenshot {
		r.timeline.Operation(result.Report)
		return
	}
	// An extract that found nothing shows the page it read, unless the
	// policy keeps no screenshots or report already captures each one.
	if policy := r.cfg.screenshotPolicy(); result.FoundNothing && policy != screenshotsNever && policy != screenshotsEach && r.artifacts.Enabled() {
		if rel, err := r.capture(ctx, foundNothingShotLabel); err == nil {
			result.Files = append(result.Files, rel)
		}
	}
	r.report(ctx, result.Report)
}

// report records a finished operation, attaching a screenshot when every
// operation is captured.
func (r *run) report(ctx context.Context, report agentstep.Report) {
	if r.cfg.screenshotPolicy() == screenshotsEach && r.artifacts.Enabled() {
		if rel, err := r.capture(ctx, report.Kind); err == nil {
			report.Files = append(report.Files, rel)
		}
	}
	r.timeline.Operation(report)
}

func (r *run) capture(ctx context.Context, label string) (string, error) {
	if r.eng == nil {
		return "", errors.New("browser is not running")
	}
	data, err := r.eng.Screenshot(ctx)
	if err != nil {
		return "", err
	}
	return r.artifacts.WriteScreenshot(label, data)
}

func (r *run) succeed(ctx context.Context) error {
	var files []string
	if r.cfg.capturesFinalScreenshot() && r.artifacts.Enabled() {
		if rel, err := r.capture(ctx, finalShotLabel); err == nil {
			files = append(files, rel)
		}
	}
	r.keepWriteGateReport(nil, nil)
	return r.finish(ctx, fmt.Sprintf("Completed %d operations using %d tokens", len(r.cfg.Do), r.bridge.totals().total()), files)
}

// finish closes the browser of a step whose operations did their work,
// keeps its recordings, and publishes its outputs, reporting summary.
func (r *run) finish(ctx context.Context, summary string, files []string) error {
	// The operations succeeded; leftover browser files are reported, not
	// treated as a step failure.
	if err := r.shutdown(ctx); err != nil {
		_, _ = fmt.Fprintf(r.timeline.Log, "warning: browser cleanup: %s\n", r.masker.MaskString(err.Error()))
	}
	if err := r.cache.Commit(ctx); err != nil {
		_, _ = fmt.Fprintf(r.timeline.Log, "warning: keep replay recordings: %s\n", r.masker.MaskString(err.Error()))
	}
	usage := r.bridge.totals()
	summary = r.masker.MaskString(summary)
	r.timeline.AppendEvent(ir.AgentSessionEvent{Type: agentstep.EventLifecycle, Status: agentstep.StatusCompleted, Content: summary, Files: files})
	_, _ = fmt.Fprintln(r.timeline.Log, summary)
	r.exec.updateSession(func(s *ir.AgentSession) {
		s.State = ir.AgentSessionSucceeded
		s.Usage = ir.AgentUsage{InputTokens: int64(usage.Input), OutputTokens: int64(usage.Output), TotalTokens: int64(usage.total())}
	})
	r.publishDownloads()
	r.exec.setOutputs(r.outputs)
	encoder := json.NewEncoder(r.exec.stdout)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(r.outputs)
}

// fail captures the failure, closes the browser, and returns the masked
// error. index is -1 for failures outside an operation.
func (r *run) fail(ctx context.Context, index int, kind string, cause error) error {
	if ctx.Err() != nil && errors.Is(cause, context.Canceled) {
		cause = ctx.Err()
	}
	// A browser that stopped answering, or whose write gate is gone, is not
	// left open for the next step that shares it.
	r.dropShared = errors.Is(cause, errBrowserUnresponsive) || errors.Is(cause, errWriteGateLost)
	r.reportBlocked(index)
	if !errors.Is(cause, errWriteGateLost) {
		// What the gate decided before a cancellation still belongs in the
		// report.
		_, _ = r.reportWrites(context.WithoutCancel(ctx), index)
	}
	if blocked, ok := errors.AsType[writeBlocked](cause); ok {
		r.keepWriteGateReport(&index, &blocked.write)
	} else {
		r.keepWriteGateReport(nil, nil)
	}
	r.takeCertificateEvents(ctx, index)
	// A page the site refused explains a failure that follows, however long
	// after the refusal, unless the failure is the refusal itself.
	_, isRefusal := errors.AsType[refusedPage](cause)
	refused := isRefusal || r.refused != nil
	note := ""
	if !isRefusal && r.refused != nil {
		note = r.masker.MaskString(r.refused.String())
	}
	var files []string
	shots := r.cfg.screenshotPolicy() != screenshotsNever && r.artifacts.Enabled() && r.eng != nil
	if shots {
		if rel, err := r.capture(context.WithoutCancel(ctx), failureShotLabel); err == nil {
			files = append(files, rel)
		}
	}
	// A window a site leaves open, as a "searching" one whose answer was an
	// error, hides the page behind it, which tells what went wrong.
	behind := ""
	if r.eng != nil && ctx.Err() == nil && !errors.Is(cause, errBrowserUnresponsive) {
		if title, found, err := r.eng.Opener(ctx); err == nil && found {
			behind = fmt.Sprintf("the page read is a window that the page %q opened and that is still open in front of it", title)
			if shots {
				if data, err := r.eng.OpenerScreenshot(ctx); err == nil {
					if rel, err := r.artifacts.WriteScreenshot(openerShotLabel, data); err == nil {
						files = append(files, rel)
						behind += "; " + rel + " shows that page"
					}
				}
			}
		}
	}
	_ = r.shutdown(ctx)
	r.forgetReplays(ctx, index, kind, cause, refused)
	message := r.masker.MaskString(cause.Error())
	if index >= 0 {
		message = fmt.Sprintf("do[%d] %s failed: %s", index, kind, message)
	}
	if note != "" {
		message += "; " + note
	}
	if behind != "" {
		message += "; " + r.masker.MaskString(behind)
	}
	// A blocked request often breaks the page long before an operation
	// fails, so the failure summarizes every request blocked in the attempt.
	if len(r.blocked) > 0 {
		message += "; browser.allowed_domains blocked " + r.masker.MaskString(describeBlocked(r.blocked))
	}
	for _, host := range slices.Sorted(maps.Keys(r.certificateFailures)) {
		if failure := r.masker.MaskString(r.certificateFailures[host]); !strings.Contains(message, failure) {
			message += "; browser TLS: " + failure
		}
	}
	usage := r.bridge.totals()
	r.timeline.AppendEvent(ir.AgentSessionEvent{Type: agentstep.EventLifecycle, Status: agentstep.StatusFailed, Content: message, Files: files})
	r.exec.updateSession(func(s *ir.AgentSession) {
		s.State = ir.AgentSessionFailed
		s.LastError = message
		s.Usage = ir.AgentUsage{InputTokens: int64(usage.Input), OutputTokens: int64(usage.Output), TotalTokens: int64(usage.total())}
	})
	return errors.New("browser: " + message)
}

// forgetReplays settles the replay cache of a failed step. An operation that
// failed on the page may have followed a replay that did the wrong thing, so
// the recordings the step replayed are dropped. A failure of the model, the
// browser, a download, an ask, or the run itself says nothing about them,
// so they stay, as they do when the site refused the page. So does a replay
// that stopped because it no longer fit the page under ai: never: the
// recording is what a run under ai: on_miss repairs. What the step recorded
// is never kept.
func (r *run) forgetReplays(ctx context.Context, index int, kind string, cause error, refused bool) {
	if index < 0 || ctx.Err() != nil || refused || kind == opAsk || kind == kindDownload ||
		errors.Is(cause, errBrowserUnresponsive) || errors.Is(cause, errPageSessionLost) || r.bridge.failedRequest() ||
		errors.As(cause, new(replayMiss)) {
		r.cache.Discard()
		return
	}
	if err := r.cache.Evict(ctx); err != nil {
		_, _ = fmt.Fprintf(r.timeline.Log, "warning: drop replay recordings: %s\n", r.masker.MaskString(err.Error()))
	}
}

// shutdown closes the browser and removes everything it owned. A browser
// the step shares stays open for the next step that shares it.
func (r *run) shutdown(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	if r.shared != nil {
		defer r.leaveShared()
		if r.keepShared(ctx) {
			return nil
		}
	}
	var errs []error
	if r.eng != nil {
		errs = append(errs, r.eng.Close(ctx))
		r.eng = nil
	}
	if r.record.ID != "" {
		errs = append(errs, browserhost.Release(ctx, r.store, r.record))
		r.record = browserhost.Record{}
	}
	r.profile.release()
	r.profile = nil
	return errors.Join(errs...)
}

func (r *run) modelLabel() string {
	models := r.bridge.models
	if len(models) == 0 {
		return ""
	}
	return models[0].Provider + "/" + models[0].Name
}

func describeActions(actions []recordedAction) string {
	parts := make([]string, 0, len(actions))
	for _, action := range actions {
		part := action.Method
		if part == "" {
			part = "act"
		}
		part += " " + action.Selector
		if len(action.Arguments) > 0 {
			part += " " + strings.Join(action.Arguments, " ")
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, "; ")
}

// browserArtifacts isolates every item, including nested items with the
// same innermost index. The full item path is encoded as a single key.
func browserArtifacts(root, stepKey, item string) *agentstep.ArtifactStore {
	step := agentstep.NewArtifactStore(root, artifactsSubdir, stepKey)
	if item == "" {
		return step
	}
	return agentstep.NewArtifactStore(root, step.RelPath("items"), item)
}
