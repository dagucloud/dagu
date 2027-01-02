// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
)

// maxQuotedOutput is the most of an earlier output, in bytes, that a prompt
// quotes. Some CLIs take their prompt as an argument, whose size the system
// limits.
const maxQuotedOutput = 8 << 10

// withFeedback returns prompt with the reason why the step runs again: the
// push-back of a person, a failed repeat check, or both. Unlike the prompt of
// harness.run, it quotes the earlier outputs, since an agent of agent.run can
// have no tool that reads their files. It masks secrets in what it adds, since
// one in the prompt fails the step.
func (a *agentHarness) withFeedback(ctx context.Context, prompt string, secrets []string) string {
	var added string
	if a.pushBackIteration > 0 {
		var previous string
		// A conversation that Dagu keeps holds the earlier output.
		if a.pushBackPreviousStdout != "" && !a.step.HoldsConversation() {
			previous = a.quoteOutput(ctx, "Previous output", a.pushBackPreviousStdout)
		}
		feedback := a.feedbackList()
		if feedback != "" {
			feedback = fenced(feedback)
		}
		added = a.pushBackContext(previous, feedback)
	}
	if a.repeatCheck != nil {
		added += a.repeatContext(a.quoteOutput(ctx, "Last output", a.repeatCheck.OutputFile))
	}
	added = newStepMasker(ctx, secrets).MaskString(added)
	// No argument of a program can hold a NUL byte.
	return prompt + strings.ReplaceAll(added, "\x00", "\uFFFD")
}

// quoteOutput returns label with the end of the output file at path, or with a
// note when the file holds no text or cannot be read.
func (a *agentHarness) quoteOutput(ctx context.Context, label, path string) string {
	text, cut, err := readOutputEnd(ctx, path)
	if err != nil {
		_, _ = fmt.Fprintf(a.stderrWriter(), "agent: the prompt goes without an earlier output: %v\n", err)
	}
	if text == "" {
		return label + ": not available"
	}
	if cut {
		label += fmt.Sprintf(" (only the last %d KiB)", maxQuotedOutput>>10)
	}
	return label + ":\n" + fenced(text)
}

// readOutputEnd returns the last maxQuotedOutput bytes of the output file at
// path as text, and whether the file holds more. The cut leaves no part of a
// secret, since Dagu masks an output before it writes the file.
func readOutputEnd(ctx context.Context, path string) (text string, cut bool, err error) {
	file, err := fileutil.Open(path)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return "", false, err
	}
	tail := executor.NewTailWriterWithEncoding(io.Discard, maxQuotedOutput, runtime.GetEnv(ctx).LogEncodingCharset, nil)
	if err := tail.WriteEnd(file, info.Size()); err != nil {
		return "", false, err
	}
	return strings.TrimRight(tail.Tail(), "\r\n"), info.Size() > maxQuotedOutput, nil
}

// fenced returns text in a code fence that is longer than any in text, so that
// text cannot close it.
func fenced(text string) string {
	fence := "```"
	for strings.Contains(text, fence) {
		fence += "`"
	}
	return fence + "\n" + strings.TrimRight(text, "\n") + "\n" + fence
}
