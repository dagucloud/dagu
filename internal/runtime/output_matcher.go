// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"bytes"
	"fmt"
	"io"
	"regexp"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
)

// outputMatcher matches the lines an attempt writes to its output streams
// against output patterns, by the rules of continue_on.output: a pattern
// matches a line that contains it, and a pattern with the "re:" prefix a line
// its regular expression matches. An attempt that writes nothing matches a
// pattern that matches an empty line.
//
// It matches the output as it is written, so it needs no log file. A line
// longer than maxLine bytes is not matched.
type outputMatcher struct {
	literals [][]byte
	regexps  []*regexp.Regexp
	maxLine  int

	mu      sync.Mutex
	streams []*matchedStream
	written bool // whether any stream was written to
	tooLong bool // whether a line was too long to match
	matched bool
}

func newOutputMatcher(patterns []string, maxLine int) (*outputMatcher, error) {
	m := &outputMatcher{maxLine: maxLine}
	for _, pattern := range patterns {
		source, isRegex := stringutil.TrimRegexPrefix(pattern)
		if !isRegex {
			m.literals = append(m.literals, []byte(pattern))
			continue
		}
		re, err := regexp.Compile(source)
		if err != nil {
			return nil, fmt.Errorf("pattern %q is invalid: %w", pattern, err)
		}
		m.regexps = append(m.regexps, re)
	}
	return m, nil
}

// stream returns the writer of one output stream, whose lines are its own.
func (m *outputMatcher) stream() io.Writer {
	m.mu.Lock()
	defer m.mu.Unlock()

	s := &matchedStream{matcher: m}
	m.streams = append(m.streams, s)
	return s
}

// result reports whether a line matched, counting a line that has not ended
// as it is. It returns an error when none matched and a line was too long to
// match.
func (m *outputMatcher) result() (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, s := range m.streams {
		if len(s.line) > 0 || s.skip {
			s.endLine(nil)
		}
		s.line = nil
	}
	switch {
	case m.matched:
		return true, nil
	case !m.written:
		return m.match(nil), nil
	case m.tooLong:
		return false, fmt.Errorf("a line of output is longer than max_output_size (%d bytes)", m.maxLine)
	default:
		return false, nil
	}
}

func (m *outputMatcher) match(line []byte) bool {
	for _, literal := range m.literals {
		if bytes.Contains(line, literal) {
			return true
		}
	}
	for _, re := range m.regexps {
		if re.Match(line) {
			return true
		}
	}
	return false
}

// matchedStream is the writer of one output stream of an outputMatcher.
type matchedStream struct {
	matcher *outputMatcher
	line    []byte // the start of the line that has not ended
	skip    bool   // whether that line is too long to match
}

// Write never fails, so it never cuts the step's output short.
func (s *matchedStream) Write(p []byte) (int, error) {
	m := s.matcher
	m.mu.Lock()
	defer m.mu.Unlock()

	m.written = m.written || len(p) > 0
	for rest := p; !m.matched; {
		end := bytes.IndexByte(rest, '\n')
		if end < 0 {
			s.hold(rest)
			break
		}
		s.endLine(rest[:end])
		rest = rest[end+1:]
	}
	return len(p), nil
}

// hold keeps b as part of the line that has not ended, unless the line gets
// too long to match.
func (s *matchedStream) hold(b []byte) {
	if s.skip {
		return
	}
	if len(s.line)+len(b) > s.matcher.maxLine {
		s.line, s.skip = nil, true
		return
	}
	s.line = append(s.line, b...)
}

// endLine matches the line that tail ends. The caller holds the matcher's mu.
func (s *matchedStream) endLine(tail []byte) {
	line := tail
	if len(s.line) > 0 || s.skip {
		s.hold(tail)
		line = s.line
	}
	m := s.matcher
	if s.skip || len(line) > m.maxLine {
		m.tooLong = true
	} else if m.match(bytes.TrimSuffix(line, []byte{'\r'})) {
		m.matched = true
	}
	s.line, s.skip = s.line[:0], false
}
