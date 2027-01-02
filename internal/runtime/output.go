// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/cmn/masking"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runctx"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/dagucloud/dagu/v3/internal/sandbox"
)

type OutputCoordinator struct {
	mu     sync.Mutex
	closed bool // Set when resources are closed

	stdoutFileName string
	stdoutFile     *os.File
	stdoutWriter   io.Writer

	stderrFileName string
	stderrFile     *os.File
	stderrWriter   io.Writer

	// agentStreamWriter streams the stream file of an agent.run step when
	// the logs of the run go to another host. It ends with the step's logs.
	agentStreamWriter io.WriteCloser

	stdoutRedirectFile   *os.File
	stdoutRedirectWriter io.Writer
	StderrRedirectFile   *os.File
	stderrRedirectWriter io.Writer

	// Output capture with size limits to prevent OOM
	outputWriter         *os.File
	outputReader         *os.File
	outputData           string
	outputCaptured       bool
	stderrOutputWriter   *os.File
	stderrOutputReader   *os.File
	stderrOutputData     string
	stderrOutputCaptured bool
	maxOutputSize        int64          // Max output size in bytes
	outputCapture        *outputCapture // Concurrent output capture handler
	stderrCapture        *outputCapture // Concurrent stderr capture handler

	// failOnOutput matches the output of the attempt against the step's
	// fail_on.output.
	failOnOutput *outputMatcher

	// tokenMasker masks the connection and identity tokens the step uses in
	// the output it captures, which becomes its outputs and run status. The
	// run masks its own secrets there, but it never sees these tokens.
	tokenMasker *masking.Masker

	// identityTokens feeds the tokens of the step's identities to
	// tokenMasker and masker.
	identityTokens identityTokenMask

	// Masker for environment variable masking
	masker *masking.Masker
	// stopSecretWatch ends the feed of registry secret values that other
	// steps of the run fetch into masker.
	stopSecretWatch func()
}

func (oc *OutputCoordinator) StdoutFile() string {
	oc.mu.Lock()
	defer oc.mu.Unlock()

	return oc.stdoutFileName
}

func (oc *OutputCoordinator) lock() {
	oc.mu.Lock()
}

func (oc *OutputCoordinator) unlock() {
	oc.mu.Unlock()
}

// setupMasker creates a masker for environment variable masking.
func (oc *OutputCoordinator) setupMasker(ctx context.Context, data NodeData) error {
	oc.mu.Lock()
	defer oc.mu.Unlock()

	// Get secrets from DAGContext via EnvScope
	rCtx := GetDAGContext(ctx)

	// Use EnvScope.AllSecrets() for unified source tracking
	secrets := rCtx.EnvScope.AllSecrets()

	// Convert secret envs map to []string format for masker
	var secretEnvs []string
	for k, v := range secrets {
		secretEnvs = append(secretEnvs, k+"="+v)
	}

	// Create masker if there are secrets to mask. A step that uses a
	// connection gets one in any case, so that it can mask tokens minted
	// while it runs and Google token formats in its logs, and so does a step
	// whose CLI uses a model connection, for its relay secret, and an
	// agent.run step, for the secrets of what Dagu serves its agent, and a
	// step with mcp_servers, for the secret of its MCP gateway, and a step with
	// an identity, for its tokens. So does a step of a run in which a step can
	// fetch a registry secret while this one runs (Spec 103), and a step that
	// holds a conversation with an ACP agent, for the ID of its session
	// (Spec 114).
	hasIdentity := len(rCtx.DAG.IdentitiesOf(data.Step)) > 0
	hasACPSession := data.Step.HoldsConversation() && rCtx.DAG.ACPProvider(data.Step) != ""
	if len(secretEnvs) > 0 || stepConnection(ctx, data.Step) != "" || usesModelConnection(ctx, data.Step) ||
		data.Step.AgentRun != nil || data.Step.MCPServers() != nil || hasIdentity || rCtx.RunSecrets != nil || hasACPSession {
		oc.masker = masking.NewMasker(masking.SourcedEnvVars{
			Secrets: secretEnvs,
		})
	} else {
		oc.masker = nil
	}
	if hasIdentity {
		oc.identityTokens.feed(oc.masker, oc.tokenMaskerLocked())
	}
	oc.stopSecretWatchLocked()
	if rCtx.RunSecrets != nil {
		oc.stopSecretWatch = rCtx.RunSecrets.Watch(oc.masker.Add)
	}
	// A retry keeps masking the tokens of earlier attempts.
	if token := secrets[connectionTokenLabel]; token != "" {
		oc.tokenMaskerLocked().Add(token)
	}

	return nil
}

// stopSecretWatchLocked ends the feed of fetched registry secret values into
// the masker. The caller holds oc.mu.
func (oc *OutputCoordinator) stopSecretWatchLocked() {
	if oc.stopSecretWatch != nil {
		oc.stopSecretWatch()
		oc.stopSecretWatch = nil
	}
}

// tokenMaskerLocked returns the masker of the step's connection tokens,
// creating it on first use. The caller holds oc.mu.
func (oc *OutputCoordinator) tokenMaskerLocked() *masking.Masker {
	if oc.tokenMasker == nil {
		oc.tokenMasker = masking.NewValueMasker(nil)
	}
	return oc.tokenMasker
}

// addSecrets makes the step's logs and captured output mask values from now
// on. A step without secrets or a connection has no masker, and its logs
// mask nothing.
func (oc *OutputCoordinator) addSecrets(values ...string) {
	oc.mu.Lock()
	masker, tokenMasker := oc.masker, oc.tokenMaskerLocked()
	oc.mu.Unlock()
	if masker != nil {
		masker.Add(values...)
	}
	tokenMasker.Add(values...)
}

// maskCaptured masks the step's connection tokens in text that becomes its
// outputs or run status, such as a file an output reads.
func (oc *OutputCoordinator) maskCaptured(text string) string {
	oc.mu.Lock()
	defer oc.mu.Unlock()
	return oc.maskTokens(text)
}

// maskCapturedJSON is maskCaptured for a JSON document, which stays JSON.
func (oc *OutputCoordinator) maskCapturedJSON(document string) string {
	oc.mu.Lock()
	defer oc.mu.Unlock()
	if oc.tokenMasker == nil {
		return document
	}
	return oc.tokenMasker.MaskJSON(document)
}

// captureMasker returns the masker of the step's connection and identity
// tokens.
func (oc *OutputCoordinator) captureMasker() *masking.Masker {
	oc.mu.Lock()
	defer oc.mu.Unlock()
	return oc.tokenMaskerLocked()
}

// logMasker returns the masker of the step's logs, or nil when they hold
// nothing to mask.
func (oc *OutputCoordinator) logMasker() *masking.Masker {
	oc.mu.Lock()
	defer oc.mu.Unlock()
	return oc.masker
}

// maskError returns err with the step's connection and identity tokens masked
// in its text, which the run status records. The result unwraps to err.
func (oc *OutputCoordinator) maskError(err error) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	if masked := oc.maskCaptured(text); masked != text {
		return &maskedError{err: err, text: masked}
	}
	return err
}

// maskedError is an error whose text hides the step's connection tokens.
type maskedError struct {
	err  error
	text string
}

func (e *maskedError) Error() string { return e.text }
func (e *maskedError) Unwrap() error { return e.err }

// maskTokens masks the step's connection and identity tokens in captured text.
// The caller holds oc.mu.
func (oc *OutputCoordinator) maskTokens(text string) string {
	if oc.tokenMasker == nil {
		return text
	}
	return oc.tokenMasker.MaskString(text)
}

// writeStderr appends text to the step's standard error log.
func (oc *OutputCoordinator) writeStderr(text string) error {
	oc.mu.Lock()
	defer oc.mu.Unlock()
	if oc.closed || oc.stderrWriter == nil {
		return nil
	}
	_, err := io.WriteString(oc.stderrWriter, text)
	return err
}

// stderrLog writes to the standard error log of a step.
type stderrLog struct{ outputs *OutputCoordinator }

func (l stderrLog) Write(p []byte) (int, error) {
	if err := l.outputs.writeStderr(string(p)); err != nil {
		return 0, err
	}
	return len(p), nil
}

// maskers returns the maskers of the step's secrets and connection tokens.
func (oc *OutputCoordinator) maskers() []*masking.Masker {
	oc.mu.Lock()
	defer oc.mu.Unlock()
	return slices.DeleteFunc([]*masking.Masker{oc.masker, oc.tokenMasker},
		func(m *masking.Masker) bool { return m == nil })
}

// masksArguments reports whether maskChatMessages changes the tool-call
// arguments args.
func (oc *OutputCoordinator) masksArguments(args string) bool {
	return maskArguments(args, oc.maskers()) != args
}

// maskChatMessages returns a copy of msgs with the step's secrets and
// connection tokens masked in each message text and tool-call argument.
func (oc *OutputCoordinator) maskChatMessages(msgs []ir.LLMMessage) []ir.LLMMessage {
	maskers := oc.maskers()
	if len(msgs) == 0 || len(maskers) == 0 {
		return msgs
	}
	masked := make([]ir.LLMMessage, len(msgs))
	for i, msg := range msgs {
		msg.Content = maskText(msg.Content, maskers)
		msg.ToolCalls = slices.Clone(msg.ToolCalls)
		for j := range msg.ToolCalls {
			args := &msg.ToolCalls[j].Function.Arguments
			*args = maskArguments(*args, maskers)
		}
		masked[i] = msg
	}
	return masked
}

// maskArguments masks tool-call arguments. JSON arguments stay JSON, as a
// later request sends them back to a model: each key, string, and number is
// masked as decoded, so an escaped spelling cannot hide a secret, and a
// document in which a secret still spans values becomes {}. Other arguments
// are masked as text.
func maskArguments(args string, maskers []*masking.Masker) string {
	dec := json.NewDecoder(strings.NewReader(args))
	dec.UseNumber()
	var doc any
	if !json.Valid([]byte(args)) || dec.Decode(&doc) != nil {
		return maskText(args, maskers)
	}
	doc, changed := maskJSONValue(doc, maskers)
	if !changed && !matchesAny(args, maskers) {
		return args
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		return "{}"
	}
	masked := strings.TrimSuffix(buf.String(), "\n")
	if matchesAny(masked, maskers) {
		return "{}"
	}
	return masked
}

// maskJSONValue masks the keys, strings, and numbers of a decoded JSON value
// and reports whether any of them changed. A masked number becomes a string.
func maskJSONValue(v any, maskers []*masking.Masker) (any, bool) {
	switch v := v.(type) {
	case string:
		masked := maskText(v, maskers)
		return masked, masked != v
	case json.Number:
		if masked := maskText(string(v), maskers); masked != string(v) {
			return masked, true
		}
		return v, false
	case []any:
		changed := false
		for i, elem := range v {
			var c bool
			v[i], c = maskJSONValue(elem, maskers)
			changed = changed || c
		}
		return v, changed
	case map[string]any:
		masked := make(map[string]any, len(v))
		changed := false
		var renamed []string
		for key, elem := range v {
			var c bool
			v[key], c = maskJSONValue(elem, maskers)
			changed = changed || c
			if maskText(key, maskers) == key {
				masked[key] = v[key]
			} else {
				renamed = append(renamed, key)
			}
		}
		// A masked key that collides with another key gets a numbered name,
		// so no value is lost and the result does not depend on map order.
		slices.Sort(renamed)
		for _, key := range renamed {
			base := maskText(key, maskers)
			name := base
			for n := 2; ; n++ {
				if _, taken := masked[name]; !taken {
					break
				}
				name = fmt.Sprintf("%s#%d", base, n)
			}
			masked[name] = v[key]
		}
		return masked, changed || len(renamed) > 0
	default:
		return v, false
	}
}

func maskText(text string, maskers []*masking.Masker) string {
	for _, m := range maskers {
		text = m.MaskString(text)
	}
	return text
}

func matchesAny(text string, maskers []*masking.Masker) bool {
	return slices.ContainsFunc(maskers, func(m *masking.Masker) bool { return m.Matches(text) })
}

func (oc *OutputCoordinator) setup(ctx context.Context, data NodeData) (err error) {
	// This attempt gets its own writers, so the closed latch from the previous
	// one must not survive: it guards every flush path, and a set latch would
	// drop this attempt's buffered output on teardown.
	oc.mu.Lock()
	oc.closed = false
	oc.mu.Unlock()

	// A node that fails to prepare is never torn down, so release what was
	// opened here.
	defer func() {
		if err != nil {
			_ = oc.closeResources()
		}
	}()

	if err := oc.setupMasker(ctx, data); err != nil {
		return fmt.Errorf("failed to setup masker: %w", err)
	}
	if err := oc.setupWriters(ctx, data); err != nil {
		return err
	}
	if err := oc.setupStdoutRedirect(ctx, data); err != nil {
		return err
	}
	if err := oc.setupStderrRedirect(ctx, data); err != nil {
		return err
	}
	return oc.checkArtifactRedirects(data)
}

func (oc *OutputCoordinator) setupExecutorIO(ctx context.Context, cmd executor.Executor, data NodeData) error {
	oc.mu.Lock()
	defer oc.mu.Unlock()

	if err := oc.resetArtifactRedirects(data); err != nil {
		return err
	}

	var stdout io.Writer = os.Stdout
	if oc.stdoutWriter != nil {
		stdout = oc.stdoutWriter
	}

	// Output to both log and stdout
	if oc.stdoutRedirectWriter != nil {
		stdout = newFlushableMultiWriter(oc.stdoutWriter, oc.stdoutRedirectWriter)
	}

	needStdoutCapture := data.Step.Output != "" ||
		data.Step.HasOutputSchema() ||
		data.Step.UsesStructuredOutputSource("stdout") ||
		data.Step.HasStdoutOutputs()
	if needStdoutCapture {
		// An attempt can fail before it reads stdout. Discard its capture,
		// including any size error, before wiring up the next attempt.
		if oc.outputReader != nil {
			_, _ = oc.finishStdoutCaptureLocked(ctx)
		}
		var err error
		if oc.outputReader, oc.outputWriter, err = os.Pipe(); err != nil {
			return fmt.Errorf("failed to create pipe: %w", err)
		}
		logger.Debug(ctx, "Created new output pipes",
			tag.Step(data.Step.Name),
			tag.OutputVar(data.Step.Output),
		)
		oc.outputCaptured = false
		oc.outputData = ""
		oc.maxOutputSize = maxOutputSize(ctx)

		// Start concurrent reading to prevent deadlock
		oc.outputCapture = newOutputCapture(oc.maxOutputSize)
		oc.outputCapture.start(ctx, oc.outputReader)
	}

	if oc.outputWriter != nil {
		stdout = newFlushableMultiWriter(stdout, oc.outputWriter)
	}

	oc.failOnOutput = nil
	// A step with nodes leaves fail_on to the child run of each node.
	if patterns := data.Step.FailOn.Output; len(patterns) > 0 && !runsOnEachNode(data.Step) {
		matcher, err := newOutputMatcher(patterns, int(maxOutputSize(ctx)))
		if err != nil {
			return fmt.Errorf("failed to set up fail_on.output: %w", err)
		}
		oc.failOnOutput = matcher
		stdout = newFlushableMultiWriter(stdout, matcher.stream())
	}

	cmd.SetStdout(stdout)

	// If stdoutRedirectWriter is set, we write to it as well
	var stderr io.Writer = os.Stderr
	if oc.stderrWriter != nil {
		stderr = oc.stderrWriter
	}
	if oc.stderrRedirectWriter != nil {
		stderr = newFlushableMultiWriter(oc.stderrWriter, oc.stderrRedirectWriter)
	}
	needStderrCapture := data.Step.UsesStructuredOutputSource("stderr")
	if needStderrCapture {
		if oc.stderrOutputReader != nil {
			_, _ = oc.finishStderrCaptureLocked(ctx)
		}
		var err error
		if oc.stderrOutputReader, oc.stderrOutputWriter, err = os.Pipe(); err != nil {
			return fmt.Errorf("failed to create stderr pipe: %w", err)
		}
		oc.stderrOutputCaptured = false
		oc.stderrOutputData = ""
		if oc.maxOutputSize == 0 {
			oc.maxOutputSize = maxOutputSize(ctx)
		}
		oc.stderrCapture = newOutputCapture(oc.maxOutputSize)
		oc.stderrCapture.start(ctx, oc.stderrOutputReader)
	}
	if oc.stderrOutputWriter != nil {
		stderr = newFlushableMultiWriter(stderr, oc.stderrOutputWriter)
	}
	if oc.failOnOutput != nil {
		stderr = newFlushableMultiWriter(stderr, oc.failOnOutput.stream())
	}
	cmd.SetStderr(stderr)

	return nil
}

// failOnOutputMatched reports whether the output of the attempt matched the
// step's fail_on.output.
func (oc *OutputCoordinator) failOnOutputMatched() (bool, error) {
	oc.mu.Lock()
	matcher := oc.failOnOutput
	oc.mu.Unlock()

	if matcher == nil {
		return false, nil
	}
	return matcher.result()
}

func (oc *OutputCoordinator) flushWriters() error {
	return oc.flushWritersWithMode(false)
}

// logSizes writes out what earlier executions left buffered and returns
// the sizes of the local stdout and stderr logs. A merged log gives its size
// for both, and a log streamed to a remote writer gives 0.
func (oc *OutputCoordinator) logSizes() (stdout, stderr int64) {
	_ = oc.flushWriters()
	oc.mu.Lock()
	defer oc.mu.Unlock()
	stdout = openFileSize(oc.stdoutFile)
	if oc.stderrFile == nil && oc.stderrFileName == oc.stdoutFileName {
		return stdout, stdout
	}
	return stdout, openFileSize(oc.stderrFile)
}

func openFileSize(file *os.File) int64 {
	if file == nil {
		return 0
	}
	info, err := file.Stat()
	if err != nil {
		return 0
	}
	return info.Size()
}

func (oc *OutputCoordinator) flushWritersIfDue() error {
	return oc.flushWritersWithMode(true)
}

func (oc *OutputCoordinator) flushWritersWithMode(ifDue bool) error {
	oc.mu.Lock()
	defer oc.mu.Unlock()

	if oc.closed {
		return nil
	}

	var lastErr error
	for _, w := range []io.Writer{oc.stdoutWriter, oc.stderrWriter, oc.stdoutRedirectWriter, oc.stderrRedirectWriter} {
		if w == nil {
			continue
		}
		if ifDue {
			if v, ok := w.(interface{ FlushIfDue() error }); ok {
				if err := v.FlushIfDue(); err != nil {
					lastErr = err
				}
				continue
			}
		}
		switch v := w.(type) {
		case interface{ Flush() error }:
			if err := v.Flush(); err != nil {
				lastErr = err
			}
		case *os.File:
			if err := fileutil.Sync(v); err != nil {
				lastErr = err
			}
		case interface{ Sync() error }:
			if err := v.Sync(); err != nil {
				lastErr = err
			}
		}
	}
	return lastErr
}

func (oc *OutputCoordinator) closeResources() error {
	_ = oc.flushWriters()

	oc.mu.Lock()
	defer oc.mu.Unlock()

	if oc.closed {
		return nil
	}
	oc.closed = true
	oc.stopSecretWatchLocked()

	var lastErr error

	// Close stdout/stderr writers if they implement io.Closer.
	// This is needed for remote log streaming where the writers need
	// to flush their buffers and send final markers.
	// NOTE: Close errors are logged by the writer but not propagated here.
	// Log streaming failures are non-fatal - they shouldn't fail an otherwise
	// successful step execution. Lost logs are unfortunate but acceptable.
	closedWriters := make(map[io.Writer]bool)
	for _, w := range []io.Writer{oc.stdoutWriter, oc.stderrWriter, oc.stdoutRedirectWriter, oc.stderrRedirectWriter, oc.agentStreamWriter} {
		if w == nil || closedWriters[w] {
			continue
		}
		closedWriters[w] = true
		if closer, ok := w.(io.Closer); ok {
			_ = closer.Close()
		}
	}

	// Close the output writer first to signal EOF to any readers
	if oc.outputWriter != nil {
		_ = oc.outputWriter.Close()
		oc.outputWriter = nil
	}
	if oc.stderrOutputWriter != nil {
		_ = oc.stderrOutputWriter.Close()
		oc.stderrOutputWriter = nil
	}

	// Wait for concurrent capture to finish if it's running
	if oc.outputCapture != nil && !oc.outputCaptured {
		if _, err := oc.outputCapture.wait(); err != nil {
			lastErr = err
		}
	}
	if oc.stderrCapture != nil && !oc.stderrOutputCaptured {
		if _, err := oc.stderrCapture.wait(); err != nil {
			lastErr = err
		}
	}

	for _, f := range []*os.File{
		oc.stdoutFile,
		oc.stderrFile,
		oc.stdoutRedirectFile,
		oc.StderrRedirectFile,
	} {
		if f != nil {
			if err := fileutil.Sync(f); err != nil {
				lastErr = err
			}
			_ = f.Close()
		}
	}
	// Capture readers are pipes; syncing them fails and hides capture errors.
	// They are released, so a node that runs again does not take a closed
	// reader for the unread capture of an earlier attempt.
	if oc.outputReader != nil {
		_ = oc.outputReader.Close()
		oc.outputReader = nil
	}
	if oc.stderrOutputReader != nil {
		_ = oc.stderrOutputReader.Close()
		oc.stderrOutputReader = nil
	}
	return lastErr
}

func (oc *OutputCoordinator) setupStdoutRedirect(ctx context.Context, data NodeData) error {
	oc.mu.Lock()
	defer oc.mu.Unlock()

	if data.Step.Stdout == "" {
		return nil
	}

	file, err := oc.setupFile(ctx, data.Step, data.Step.Stdout, data.Step.StdoutArtifact != "")
	if err != nil {
		return fmt.Errorf("failed to setup stdout file: %w", err)
	}

	oc.stdoutRedirectFile = file
	oc.stdoutRedirectWriter = oc.newRedirectWriter(file)

	return nil
}

func (oc *OutputCoordinator) setupStderrRedirect(ctx context.Context, data NodeData) error {
	oc.mu.Lock()
	defer oc.mu.Unlock()

	if data.Step.Stderr == "" {
		return nil
	}

	file, err := oc.setupFile(ctx, data.Step, data.Step.Stderr, data.Step.StderrArtifact != "")
	if err != nil {
		return fmt.Errorf("failed to setup stderr file: %w", err)
	}

	oc.StderrRedirectFile = file
	oc.stderrRedirectWriter = oc.newRedirectWriter(file)

	return nil
}

// newRedirectWriter returns a buffered writer for a redirect file, masking
// secrets when a masker is available.
func (oc *OutputCoordinator) newRedirectWriter(file *os.File) io.Writer {
	var writer io.Writer = file
	if oc.masker != nil {
		writer = masking.NewMaskingWriter(file, oc.masker)
	}
	return newSafeBufferedWriter(writer)
}

// resetArtifactRedirects empties artifact redirects so that an artifact holds
// only the output of the latest attempt. Plain redirects keep appending.
func (oc *OutputCoordinator) resetArtifactRedirects(data NodeData) error {
	if data.Step.StdoutArtifact != "" && oc.stdoutRedirectFile != nil {
		if err := truncateFile(oc.stdoutRedirectFile); err != nil {
			return fmt.Errorf("failed to reset stdout artifact: %w", err)
		}
		// A fresh writer drops any partial line the previous attempt left buffered.
		oc.stdoutRedirectWriter = oc.newRedirectWriter(oc.stdoutRedirectFile)
	}
	if data.Step.StderrArtifact != "" && oc.StderrRedirectFile != nil {
		if err := truncateFile(oc.StderrRedirectFile); err != nil {
			return fmt.Errorf("failed to reset stderr artifact: %w", err)
		}
		oc.stderrRedirectWriter = oc.newRedirectWriter(oc.StderrRedirectFile)
	}
	return nil
}

func truncateFile(file *os.File) error {
	if err := file.Truncate(0); err != nil {
		return err
	}
	_, err := file.Seek(0, io.SeekStart)
	return err
}

// checkArtifactRedirects rejects an artifact redirect that shares its file
// with the other stream's redirect. Artifacts are rewritten from the start on
// each attempt, so the two streams would overwrite each other.
func (oc *OutputCoordinator) checkArtifactRedirects(data NodeData) error {
	oc.mu.Lock()
	defer oc.mu.Unlock()

	if data.Step.StdoutArtifact == "" && data.Step.StderrArtifact == "" {
		return nil
	}
	if oc.stdoutRedirectFile == nil || oc.StderrRedirectFile == nil {
		return nil
	}
	stdoutInfo, err := oc.stdoutRedirectFile.Stat()
	if err != nil {
		return fmt.Errorf("failed to stat stdout file: %w", err)
	}
	stderrInfo, err := oc.StderrRedirectFile.Stat()
	if err != nil {
		return fmt.Errorf("failed to stat stderr file: %w", err)
	}
	if os.SameFile(stdoutInfo, stderrInfo) {
		return fmt.Errorf("stdout and stderr cannot write to the same artifact file %q; use 'log_output: merged' instead", data.Step.Stdout)
	}
	return nil
}

func (oc *OutputCoordinator) setupWriters(ctx context.Context, data NodeData) error {
	oc.mu.Lock()
	defer oc.mu.Unlock()

	// Check if remote log streaming is available
	rCtx := GetDAGContext(ctx)
	if rCtx.LogWriterFactory != nil {
		return oc.setupRemoteWriters(ctx, data, rCtx.LogWriterFactory)
	}

	// Local file-based writers (default)
	return oc.setupLocalWriters(ctx, data)
}

// setupRemoteWriters creates writers that stream to coordinator
func (oc *OutputCoordinator) setupRemoteWriters(ctx context.Context, data NodeData, factory LogWriterFactory) error {
	stepName := data.Step.Name

	// Create streaming writers for stdout and stderr
	oc.stdoutWriter = oc.newStreamWriter(factory.NewStepWriter(ctx, stepName, runctx.StreamTypeStdout))
	oc.stdoutFileName = data.State.Stdout // Keep path for status reporting

	// Check if stdout and stderr should be merged
	if data.State.Stdout == data.State.Stderr {
		oc.stderrWriter = oc.stdoutWriter
	} else {
		oc.stderrWriter = oc.newStreamWriter(factory.NewStepWriter(ctx, stepName, runctx.StreamTypeStderr))
	}
	oc.stderrFileName = data.State.Stderr

	// The executor of the step writes the stream, already masked, through
	// the AgentStreamSaver of the factory.
	oc.agentStreamWriter = nil
	if data.Step.AgentRun != nil {
		oc.agentStreamWriter = factory.NewStepWriter(ctx, stepName, runctx.StreamTypeAgentStream)
	}
	return nil
}

// newStreamWriter returns a writer for a remote log stream, masking secrets
// when a masker is available.
func (oc *OutputCoordinator) newStreamWriter(stream io.WriteCloser) io.Writer {
	if oc.masker == nil {
		return stream
	}
	return newMaskingStreamWriter(stream, oc.masker)
}

// setupLocalWriters creates file-based writers (original behavior)
func (oc *OutputCoordinator) setupLocalWriters(_ context.Context, data NodeData) error {
	// Check if stdout and stderr should be merged (same file path)
	isMerged := data.State.Stdout == data.State.Stderr

	// stdout
	var err error
	oc.stdoutFile, err = fileutil.OpenOrCreateFile(data.State.Stdout)
	if err != nil {
		return fmt.Errorf("failed to open log file: %w", err)
	}
	// Wrap with MaskingWriter if masker is available
	var stdoutWriter io.Writer = oc.stdoutFile
	if oc.masker != nil {
		stdoutWriter = masking.NewLogMaskingWriter(oc.stdoutFile, oc.masker)
	}
	oc.stdoutWriter = newSafeBufferedWriter(stdoutWriter)
	oc.stdoutFileName = data.State.Stdout

	// stderr - if merged, reuse the same file and writer
	if isMerged {
		// Merged mode: reuse stdout file and writer for stderr
		oc.stderrFile = nil // Don't open a separate file
		oc.stderrWriter = oc.stdoutWriter
		oc.stderrFileName = data.State.Stderr
	} else {
		// Separate mode: open a separate file for stderr
		oc.stderrFile, err = fileutil.OpenOrCreateFile(data.State.Stderr)
		if err != nil {
			return fmt.Errorf("failed to open stderr file: %w", err)
		}
		// Wrap with MaskingWriter if masker is available
		var stderrWriter io.Writer = oc.stderrFile
		if oc.masker != nil {
			stderrWriter = masking.NewLogMaskingWriter(oc.stderrFile, oc.masker)
		}
		oc.stderrWriter = newSafeBufferedWriter(stderrWriter)
		oc.stderrFileName = data.State.Stderr
	}

	return nil
}

func (oc *OutputCoordinator) setupFile(ctx context.Context, step ir.Step, filePath string, artifact bool) (*os.File, error) {
	absFilePath := filePath
	if !filepath.IsAbs(absFilePath) {
		dir := GetEnv(ctx).WorkingDir
		absFilePath = filepath.Join(dir, absFilePath)
		absFilePath = filepath.Clean(absFilePath)
	}
	if rCtx, ok := LookupDAGContext(ctx); ok && !artifact {
		moved, err := moveRedirect(rCtx.RedirectRoot, step.Name, absFilePath)
		if err != nil {
			return nil, err
		}
		absFilePath = moved
	}

	var folders *sandbox.Folders
	if step.Sandboxed() {
		shared := SandboxFolders(ctx)
		folders = &shared
	}
	file, err := openRedirect(absFilePath, artifact, folders)
	// Artifact parents are created and validated when the path is resolved.
	if !artifact && errors.Is(err, os.ErrNotExist) {
		if err := createRedirectParent(filePath, absFilePath, folders); err != nil {
			return nil, err
		}
		file, err = openRedirect(absFilePath, artifact, folders)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to open file %q: %w", absFilePath, err)
	}

	return file, nil
}

// redirectFileMode is the mode of a redirect file that a step creates, as
// fileutil gives it.
const redirectFileMode = 0o600

// SandboxFolders returns the folders of this host that Dagu shared with a
// sandbox, whose rule each path that Dagu opens for a sandboxed step
// follows (Spec 117, "Files").
func SandboxFolders(ctx context.Context) sandbox.Folders {
	return sandbox.NewFolders(sandbox.HostDir(config.GetConfig(ctx).Paths.HostDataDir()))
}

// openRedirect opens the file at path for a redirect. The path of a
// sandboxed step, for which folders is set, follows the rule of folders.
func openRedirect(path string, artifact bool, folders *sandbox.Folders) (*os.File, error) {
	switch {
	case folders != nil && artifact:
		return folders.OpenFile(path, os.O_CREATE|os.O_WRONLY, redirectFileMode)
	case folders != nil:
		return folders.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND|fileutil.SyncWritesFlag(), redirectFileMode)
	case artifact:
		// Keep existing content until an attempt starts, and avoid append mode:
		// Windows does not allow truncating an append-mode file.
		return fileutil.OpenOrCreateFileForRandomWrite(path)
	default:
		return fileutil.OpenOrCreateFile(path)
	}
}

// moveRedirect returns where the redirect of the named step to path, an
// absolute path, is written under root. A parent directory that exists at the
// configured path is created below the root, so only a missing parent takes
// the checks of createRedirectParent, as at the configured path.
func moveRedirect(root runctx.RedirectRoot, stepName, path string) (string, error) {
	if root.Dir == "" || slices.Contains(root.Keep, stepName) {
		return path, nil
	}
	// A .. left in the path would climb out of the root once joined to it.
	path = filepath.Clean(path)
	volume := filepath.VolumeName(path)
	// A volume such as C: or \\host\share becomes one directory name.
	volumeDir := strings.Map(func(r rune) rune {
		if r == ':' || r == '\\' || r == '/' {
			return -1
		}
		return r
	}, volume)
	moved := filepath.Join(root.Dir, volumeDir, path[len(volume):])
	if info, err := fileutil.Stat(filepath.Dir(path)); err == nil && info.IsDir() {
		if err := fileutil.MkdirAll(filepath.Dir(moved), 0o750); err != nil {
			return "", fmt.Errorf("failed to create parent directories for %q: %w", moved, err)
		}
	}
	return moved, nil
}

// createRedirectParent creates the missing parent directories of a plain
// redirect path. A path that is unlikely to name a deliberate location fails
// instead, so that a mistake cannot become a stray directory and a passing step.
// The path of a sandboxed step, for which folders is set, follows the rule
// of folders.
func createRedirectParent(raw, absPath string, folders *sandbox.Folders) error {
	normalized := strings.ReplaceAll(raw, `\`, "/")
	segments := strings.Split(normalized, "/")
	last := segments[len(segments)-1]

	var reason string
	switch {
	case cmnvalue.HasAnyReference(normalized):
		reason = "the path has an unresolved reference"
	case segments[0] == "~":
		reason = "~ is not expanded in redirect paths"
	case slices.Contains(segments, ".."):
		reason = "the path has a .. segment"
	case last == "" || last == ".":
		reason = "the path does not name a file"
	}
	if reason != "" {
		return fmt.Errorf("cannot create parent directories for %q: %s", raw, reason)
	}

	mkdirAll := fileutil.MkdirAll
	if folders != nil {
		mkdirAll = folders.MkdirAll
	}
	if err := mkdirAll(filepath.Dir(absPath), 0o750); err != nil {
		return fmt.Errorf("failed to create parent directories for %q: %w", absPath, err)
	}
	return nil
}

// finishStdoutCaptureLocked ends the stdout capture and returns what it read.
// The caller holds oc.mu.
func (oc *OutputCoordinator) finishStdoutCaptureLocked(ctx context.Context) (string, error) {
	output, err := finishCapture(ctx, oc.outputReader, oc.outputWriter, oc.outputCapture)
	oc.outputReader, oc.outputWriter = nil, nil
	return output, err
}

// finishStderrCaptureLocked ends the stderr capture and returns what it read.
// The caller holds oc.mu.
func (oc *OutputCoordinator) finishStderrCaptureLocked(ctx context.Context) (string, error) {
	output, err := finishCapture(ctx, oc.stderrOutputReader, oc.stderrOutputWriter, oc.stderrCapture)
	oc.stderrOutputReader, oc.stderrOutputWriter = nil, nil
	return output, err
}

// finishCapture signals EOF and waits for the reader before closing it.
func finishCapture(ctx context.Context, reader, writer *os.File, capture *outputCapture) (string, error) {
	if writer != nil {
		if err := writer.Close(); err != nil {
			logger.Error(ctx, "Failed to close pipe writer", tag.Error(err))
		}
	}

	var output string
	var err error
	if capture != nil {
		output, err = capture.wait()
	}
	if reader != nil {
		if closeErr := reader.Close(); closeErr != nil {
			logger.Error(ctx, "Failed to close pipe reader", tag.Error(closeErr))
		}
	}
	return output, err
}

func (oc *OutputCoordinator) capturedOutput(ctx context.Context) (string, error) {
	oc.mu.Lock()
	defer oc.mu.Unlock()

	// The output itself is not logged, since it may hold a secret.
	ctx = logger.WithValues(ctx, tag.Length(len(oc.outputData)))

	// Return cached result if already captured
	if oc.outputCaptured {
		logger.Debug(ctx, "Captured output: returning cached")
		return oc.outputData, nil
	}

	// If using concurrent capture, wait for it to complete
	if oc.outputCapture != nil {
		output, err := oc.finishStdoutCaptureLocked(ctx)
		if err != nil {
			return "", err
		}
		oc.outputData = oc.maskTokens(strings.TrimSpace(output))

		logger.Debug(ctx, "Captured output",
			tag.Length(len(oc.outputData)),
		)

		// Mark as captured for caching
		oc.outputCaptured = true

		return oc.outputData, nil
	}

	// Fallback to old behavior if concurrent capture not used (shouldn't happen)
	if oc.outputReader == nil {
		logger.Debug(ctx, "Captured output: no output reader")
		return "", nil
	}

	// Close the writer only if it hasn't been closed already
	if oc.outputWriter != nil {
		logger.Debug(ctx, "Captured output: closing output writer")
		if err := oc.outputWriter.Close(); err != nil {
			logger.Error(ctx, "Failed to close pipe writer", tag.Error(err))
		}
		oc.outputWriter = nil // Mark as closed
	}

	// Use limited reader to prevent OOM
	limitedReader := io.LimitReader(oc.outputReader, oc.maxOutputSize)
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, limitedReader); err != nil {
		return "", fmt.Errorf("io: failed to read output: %w", err)
	}

	output := oc.maskTokens(strings.TrimSpace(buf.String()))

	// Check if output was truncated
	if buf.Len() == int(oc.maxOutputSize) {
		logger.Warn(ctx, "Output truncated due to size limit",
			slog.Int64("max-size", oc.maxOutputSize),
		)
		output += "\n[OUTPUT TRUNCATED]"
	}

	oc.outputData = output

	logger.Debug(ctx, "Captured output",
		tag.Length(len(oc.outputData)),
	)

	// Close the reader after reading
	if err := oc.outputReader.Close(); err != nil {
		logger.Error(ctx, "Failed to close pipe reader", tag.Error(err))
	}
	oc.outputReader = nil // Mark as closed

	// Mark as captured for caching
	oc.outputCaptured = true

	return oc.outputData, nil
}

func (oc *OutputCoordinator) capturedStderr(ctx context.Context) (string, error) {
	oc.mu.Lock()
	defer oc.mu.Unlock()

	// The output itself is not logged, since it may hold a secret.
	ctx = logger.WithValues(ctx, tag.Length(len(oc.stderrOutputData)))

	if oc.stderrOutputCaptured {
		return oc.stderrOutputData, nil
	}

	if oc.stderrCapture != nil {
		output, err := oc.finishStderrCaptureLocked(ctx)
		if err != nil {
			return "", err
		}
		oc.stderrOutputData = oc.maskTokens(strings.TrimSpace(output))
		oc.stderrOutputCaptured = true
		return oc.stderrOutputData, nil
	}

	if oc.stderrOutputReader == nil {
		return "", nil
	}
	if oc.stderrOutputWriter != nil {
		if err := oc.stderrOutputWriter.Close(); err != nil {
			logger.Error(ctx, "Failed to close stderr pipe writer", tag.Error(err))
		}
		oc.stderrOutputWriter = nil
	}

	limitedReader := io.LimitReader(oc.stderrOutputReader, oc.maxOutputSize)
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, limitedReader); err != nil {
		return "", fmt.Errorf("io: failed to read stderr output: %w", err)
	}

	output := oc.maskTokens(strings.TrimSpace(buf.String()))
	if buf.Len() == int(oc.maxOutputSize) {
		logger.Warn(ctx, "Stderr output truncated due to size limit",
			slog.Int64("max-size", oc.maxOutputSize),
		)
		output += "\n[OUTPUT TRUNCATED]"
	}

	oc.stderrOutputData = output

	if err := oc.stderrOutputReader.Close(); err != nil {
		logger.Error(ctx, "Failed to close stderr pipe reader", tag.Error(err))
	}
	oc.stderrOutputReader = nil
	oc.stderrOutputCaptured = true

	return oc.stderrOutputData, nil
}

// outputCapture handles concurrent reading from a pipe to avoid deadlocks
// when output exceeds the pipe buffer size (typically 64KB)
type outputCapture struct {
	mu            sync.Mutex
	buffer        bytes.Buffer
	done          chan struct{}
	err           error
	maxSize       int64
	bytesRead     int64
	exceededLimit bool
}

// newOutputCapture creates a new output capture handler
func newOutputCapture(maxSize int64) *outputCapture {
	return &outputCapture{
		done:    make(chan struct{}),
		maxSize: maxSize,
	}
}

// start begins reading from the reader concurrently
func (oc *outputCapture) start(ctx context.Context, reader io.Reader) {
	go func() {
		defer close(oc.done)

		// Enrich context with error tag for all logging in this goroutine
		// Note: error will be set later when needed
		// Read in chunks to detect when we exceed the limit
		buf := make([]byte, 8192) // 8KB chunks
		for {
			n, err := reader.Read(buf)
			if n > 0 {
				oc.mu.Lock()
				if oc.bytesRead+int64(n) > oc.maxSize {
					// Only write up to the limit
					remaining := oc.maxSize - oc.bytesRead
					if remaining > 0 {
						oc.buffer.Write(buf[:remaining])
						oc.bytesRead += remaining
					}
					oc.exceededLimit = true
					oc.mu.Unlock()

					// Continue reading to prevent pipe deadlock but discard the data
					_, _ = io.Copy(io.Discard, reader)
					break
				}
				oc.buffer.Write(buf[:n])
				oc.bytesRead += int64(n)
				oc.mu.Unlock()
			}

			if err != nil {
				if err != io.EOF {
					oc.mu.Lock()
					oc.err = fmt.Errorf("failed to read output: %w", err)
					oc.mu.Unlock()
					logger.Error(ctx, "Failed to capture output", tag.Error(err))
				}
				break
			}
		}
	}()
}

// wait waits for the reading to complete and returns the captured output
func (oc *outputCapture) wait() (string, error) {
	<-oc.done

	oc.mu.Lock()
	defer oc.mu.Unlock()

	if oc.err != nil {
		return "", oc.err
	}

	if oc.exceededLimit {
		return oc.buffer.String(), fmt.Errorf("output exceeded maximum size limit of %d bytes", oc.maxSize)
	}

	return oc.buffer.String(), nil
}
