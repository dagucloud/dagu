// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/masking"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
)

const (
	// maxQuotedOutput is the most of an earlier output, in bytes, that a
	// prompt quotes. Some CLIs take their prompt as an argument, whose size
	// the system limits.
	maxQuotedOutput = 8 << 10
	// quotedOutputWindow is how much of the end of an output file is read.
	// It is larger than the quote, so that a secret at the start of the quote
	// is whole when it is masked.
	quotedOutputWindow = 64 << 10
)

// withFeedback returns prompt with the reason why the step runs again: the
// push-back of a person, a failed repeat check, or both. Unlike the prompt of
// harness.run, it quotes the earlier outputs, since an agent of agent.run can
// have no tool that reads their files. What it adds holds none of secrets, so
// that a check that prints one does not fail the step.
func (a *agentHarness) withFeedback(ctx context.Context, prompt string, secrets []string) string {
	masker := newStepMasker(ctx, secrets)
	var added string
	if a.pushBackIteration > 0 {
		var previous string
		// A conversation that Dagu keeps holds the earlier output.
		if a.pushBackPreviousStdout != "" && !a.step.HoldsConversation() {
			previous = a.quoteOutput(ctx, "Previous output", a.pushBackPreviousStdout, masker)
		}
		feedback := a.feedbackList()
		if feedback != "" {
			feedback = fenced(feedback)
		}
		added = a.pushBackContext(previous, feedback)
	}
	if a.repeatCheck != nil {
		added += a.repeatContext(a.quoteOutput(ctx, "Last output", a.repeatCheck.OutputFile, masker))
	}
	return prompt + masker.MaskString(added)
}

// quoteOutput returns label with the end of the output file at path, masked by
// masker, or with a note when the file holds no text or cannot be read.
func (a *agentHarness) quoteOutput(ctx context.Context, label, path string, masker *masking.Masker) string {
	text, err := readOutputEnd(ctx, path, masker)
	if err != nil {
		_, _ = fmt.Fprintf(a.stderrWriter(), "agent: the prompt goes without an earlier output: %v\n", err)
	}
	if text == "" {
		return label + ": not available"
	}
	if len(text) > maxQuotedOutput {
		label += fmt.Sprintf(" (only the last %d KiB)", maxQuotedOutput>>10)
		// The cut can leave a part of a character at the start.
		text = strings.ToValidUTF8(text[len(text)-maxQuotedOutput:], "")
	}
	return label + ":\n" + fenced(text)
}

// readOutputEnd returns the last quotedOutputWindow bytes of the output file
// at path as text, masked by masker as a step log is.
func readOutputEnd(ctx context.Context, path string, masker *masking.Masker) (string, error) {
	file, err := fileutil.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	tail := executor.NewTailWriterWithEncoding(io.Discard, quotedOutputWindow, runtime.GetEnv(ctx).LogEncodingCharset, masker)
	start := max(0, info.Size()-quotedOutputWindow)
	if _, err := io.Copy(tail, io.NewSectionReader(file, start, quotedOutputWindow)); err != nil {
		return "", err
	}
	// No argument of a program can hold a NUL byte.
	text := strings.ReplaceAll(tail.Tail(), "\x00", "\uFFFD")
	return strings.TrimRight(text, "\r\n"), nil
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
