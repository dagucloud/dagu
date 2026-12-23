// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"io"
	"os"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
)

// defaultStderrTailLimit is the fallback maximum number of bytes
// to retain from recent stderr output if no override is provided.
const defaultStderrTailLimit = 1024

// TailWriter forwards to an underlying writer and keeps a rolling
// tail of recent output up to `max` bytes. Safe for concurrent use.
type TailWriter struct {
	mu         sync.Mutex
	underlying io.Writer // may be nil; defaults to os.Stderr
	// masked fills buf. The text is masked before max cuts it, since part of
	// a secret is not recognized as one.
	masked   *masking.MaskingWriter
	masks    bool // whether masked has something to mask
	buf      rollingBuffer
	encoding string // character encoding for decoding (e.g., "utf-8", "shift_jis", "euc-jp")
}

// rollingBuffer keeps the last max bytes written to it.
type rollingBuffer struct {
	max  int
	data []byte
}

func (b *rollingBuffer) Write(p []byte) (int, error) {
	b.data = append(b.data, p...)
	if len(b.data) > b.max {
		b.data = b.data[len(b.data)-b.max:]
	}
	return len(p), nil
}

// NewTailWriter creates a tailWriter that keeps a rolling buffer
// of recent output with a maximum size of `max` bytes. If max <= 0,
// it falls back to defaultStderrTailLimit.
// If out is nil, it defaults to os.Stderr to preserve exec's behavior.
func NewTailWriter(out io.Writer, max int) *TailWriter {
	if out == nil {
		out = os.Stderr
	}
	if max <= 0 {
		max = defaultStderrTailLimit
	}
	t := &TailWriter{underlying: out, buf: rollingBuffer{max: max}}
	t.masked = masking.NewLogMaskingWriter(&t.buf, nil)
	return t
}

// NewTailWriterWithEncoding creates a TailWriter with character encoding support.
// The encoding parameter specifies the character encoding of output that is
// not valid UTF-8 (e.g., "shift_jis", "euc-jp"). If empty, the console code
// page of child processes is used where the platform has one. The tail, but not
// what out gets, is masked with masker as a step log is, unless that is nil.
func NewTailWriterWithEncoding(out io.Writer, max int, encoding string, masker *masking.Masker) *TailWriter {
	tw := NewTailWriter(out, max)
	tw.encoding = encoding
	tw.masked = masking.NewLogMaskingWriter(&tw.buf, masker)
	tw.masks = masker != nil
	return tw
}

// WriteEnd writes the end of the size bytes of r, as much as the tail holds.
// It writes all of r when the tail is masked, since only a whole secret is
// recognized.
func (t *TailWriter) WriteEnd(r io.ReaderAt, size int64) error {
	var start int64
	if !t.masks {
		start = max(0, size-int64(t.buf.max))
	}
	_, err := io.Copy(t, io.NewSectionReader(r, start, size-start))
	return err
}

func (t *TailWriter) Write(p []byte) (int, error) {
	// Forward to underlying first
	var n int
	var err error
	if t.underlying != nil {
		n, err = t.underlying.Write(p)
	} else {
		n = len(p)
	}

	// A write to the rolling buffer does not fail.
	t.mu.Lock()
	_, _ = t.masked.Write(p)
	t.mu.Unlock()

	return n, err
}

// Tail returns the rolling tail buffer (up to max bytes) as a valid UTF-8
// string. Output that is already UTF-8 is returned as is; other output is
// decoded from the writer's encoding, and bytes that still cannot be decoded
// are replaced with U+FFFD.
func (t *TailWriter) Tail() string {
	t.mu.Lock()
	defer t.mu.Unlock()

	_ = t.masked.Flush()
	if text := t.trimPartialRune(); utf8.Valid(text) {
		return string(text)
	}
	return strings.ToValidUTF8(t.decode(), "\uFFFD")
}

// trimPartialRune drops the continuation bytes of a UTF-8 rune that the
// rolling limit cut at the start of the buffer.
func (t *TailWriter) trimPartialRune() []byte {
	buf := t.buf.data
	if len(buf) < t.buf.max {
		return buf
	}
	for i := 0; i < utf8.UTFMax && i < len(buf); i++ {
		if utf8.RuneStart(buf[i]) {
			return buf[i:]
		}
	}
	return buf
}

// decode converts the buffer from the writer's encoding or, when none is set,
// from the console code page of child processes.
func (t *TailWriter) decode() string {
	if t.encoding != "" {
		return fileutil.DecodeString(t.encoding, t.buf.data)
	}
	if enc := consoleEncoding(); enc != nil {
		if decoded, err := enc.NewDecoder().Bytes(t.buf.data); err == nil {
			return string(decoded)
		}
	}
	return string(t.buf.data)
}
