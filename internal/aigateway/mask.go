// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"unicode"
	"unicode/utf8"
)

// maxEscapes is the longest run of backslashes before a character of a
// masked form. It covers a value escaped in a JSON string, and in a JSON
// string inside another one: one or three backslashes before an escaped
// character, and one or two before a \u escape.
const maxEscapes = 3

// masker finds the copies of its secrets in a text: each secret in any
// letter case, with any of its characters percent-encoded once, and in every
// JSON-escaped form of it, up to two levels of JSON strings. Each byte of a
// copy becomes '*', so a text keeps its length.
type masker struct {
	secrets [][]atom
}

// atom is one character of a secret: a spelling for each of its letter
// cases.
type atom []spelling

// spelling is one letter case of a character and its encoded forms.
type spelling struct {
	// raw is the character's UTF-8 bytes.
	raw []byte
	// percent is raw percent-encoded, with lower-case hex digits.
	percent []byte
	// escapes are the forms that follow a run of backslashes: the \u escape
	// of the first UTF-16 code unit, and the short escape of a character that
	// JSON has one for.
	escapes [][]byte
	// low is the \u escape of the second code unit of a surrogate pair. It
	// follows the \u escape of the first, after its own run of backslashes.
	low []byte
}

// shortEscapes are the characters that JSON escapes with one letter.
var shortEscapes = map[rune]byte{
	'"': '"', '\\': '\\', '/': '/', '\b': 'b', '\f': 'f', '\n': 'n', '\r': 'r', '\t': 't',
}

// newMasker returns a masker of the non-empty secrets.
func newMasker(secrets []string) *masker {
	m := &masker{}
	for _, s := range secrets {
		if s == "" {
			continue
		}
		var atoms []atom
		for _, r := range s {
			a := atom{newSpelling(r)}
			for c := unicode.SimpleFold(r); c != r; c = unicode.SimpleFold(c) {
				a = append(a, newSpelling(c))
			}
			atoms = append(atoms, a)
		}
		m.secrets = append(m.secrets, atoms)
	}
	return m
}

// newSpelling returns the forms of the character r.
func newSpelling(r rune) spelling {
	s := spelling{raw: utf8.AppendRune(nil, r)}
	for _, b := range s.raw {
		s.percent = fmt.Appendf(s.percent, "%%%02x", b)
	}
	if r >= 0x10000 {
		u := r - 0x10000
		s.escapes, s.low = [][]byte{unitHex(0xd800 + (u >> 10))}, unitHex(0xdc00+(u&0x3ff))
	} else {
		s.escapes = [][]byte{unitHex(r)}
	}
	if short, ok := shortEscapes[r]; ok {
		s.escapes = append(s.escapes, []byte{short})
	}
	return s
}

func unitHex(r rune) []byte { return fmt.Appendf(nil, "u%04x", r) }

// empty reports whether the masker has no secret.
func (m *masker) empty() bool { return len(m.secrets) == 0 }

// mask replaces each copy in buf with '*'. At each position it takes the
// longest copy of any secret, so a secret inside a longer one never hides the
// rest of the longer one. carry is how many leading bytes of buf an earlier
// call found inside a copy. With more true, mask stops at the first position
// where more bytes could still complete a copy, or a longer one. It returns
// final, how many bytes of buf are decided, and the carry of the bytes from
// final on, which keep their original value.
func (m *masker) mask(buf []byte, carry int, more bool) (final, nextCarry int) {
	covered := carry
	memos := make([]map[matchState]matchResult, len(m.secrets))
	for i := range buf {
		end, partial := -1, false
		for s, secret := range m.secrets {
			if memos[s] == nil {
				memos[s] = map[matchState]matchResult{}
			}
			n, part := matchAtoms(buf, i, secret, 0, memos[s])
			end, partial = max(end, n), partial || part
		}
		if partial && more {
			return i, max(0, covered-i)
		}
		covered = max(covered, end)
		if i < covered {
			buf[i] = '*'
		}
	}
	return len(buf), max(0, covered-len(buf))
}

// matchState is a point of a match of a secret: the offset in the text and
// the index of the next atom.
type matchState struct{ offset, atom int }

// matchResult is what matchAtoms returns for a matchState.
type matchResult struct {
	end     int
	partial bool
}

// matchAtoms returns the end of the longest form of atoms[k:] that starts at
// p in buf, or -1. partial reports that buf ends inside a form that more bytes
// could complete. memo keeps the result of each state of atoms in buf, so an
// atom whose forms have several lengths, such as a backslash, costs one pass
// per state rather than one per path to it.
func matchAtoms(buf []byte, p int, atoms []atom, k int, memo map[matchState]matchResult) (int, bool) {
	if k == len(atoms) {
		return p, false
	}
	// The first atom starts each match once, so only later states are kept.
	state := matchState{offset: p, atom: k}
	if k > 0 {
		if r, ok := memo[state]; ok {
			return r.end, r.partial
		}
	}
	end, partial := -1, false
	for _, e := range atomForms(buf, p, atoms[k], &partial) {
		n, part := matchAtoms(buf, e, atoms, k+1, memo)
		end, partial = max(end, n), partial || part
	}
	if k > 0 {
		memo[state] = matchResult{end: end, partial: partial}
	}
	return end, partial
}

// atomForms returns the ends of the forms of a that start at p in buf: the
// character in a letter case as sent or percent-encoded, or one of its
// escapes after a run of backslashes.
func atomForms(buf []byte, p int, a atom, partial *bool) []int {
	var ends []int
	for _, s := range a {
		if end := matchText(buf, p, s.raw, false, partial); end >= 0 {
			ends = append(ends, end)
		}
		if end := matchText(buf, p, s.percent, true, partial); end >= 0 {
			ends = append(ends, end)
		}
		for k := 1; k <= maxEscapes; k++ {
			q := p + k
			if q > len(buf) {
				*partial = true
				break
			}
			if buf[q-1] != '\\' {
				break
			}
			for i, escape := range s.escapes {
				end := matchText(buf, q, escape, i == 0, partial)
				if end >= 0 && i == 0 && len(s.low) > 0 {
					end = matchLow(buf, end, s.low, partial)
				}
				if end >= 0 {
					ends = append(ends, end)
				}
			}
		}
	}
	return ends
}

// matchLow returns the end of the escaped low half of a surrogate pair at p,
// after its own run of backslashes, or -1.
func matchLow(buf []byte, p int, low []byte, partial *bool) int {
	for k := 1; k <= maxEscapes; k++ {
		q := p + k
		if q > len(buf) {
			*partial = true
			return -1
		}
		if buf[q-1] != '\\' {
			return -1
		}
		if end := matchText(buf, q, low, true, partial); end >= 0 {
			return end
		}
	}
	return -1
}

// matchText returns the end of text at p in buf, or -1. hex compares the hex
// digits of a \u escape or a percent-encoding in any case. It sets partial
// when buf ends inside text.
func matchText(buf []byte, p int, text []byte, hex bool, partial *bool) int {
	for i, want := range text {
		if p+i >= len(buf) {
			*partial = true
			return -1
		}
		got := buf[p+i]
		if hex && i > 0 && got >= 'A' && got <= 'F' {
			got += 'a' - 'A'
		}
		if got != want {
			return -1
		}
	}
	return p + len(text)
}

// maskHeader returns header with its names and values masked. Names that
// mask to the same name keep all their values.
func (m *masker) maskHeader(header http.Header) http.Header {
	out := make(http.Header, len(header))
	for name, values := range header {
		name = m.maskText(name)
		for _, value := range values {
			out[name] = append(out[name], m.maskText(value))
		}
	}
	return out
}

// maskText returns s masked.
func (m *masker) maskText(s string) string {
	buf := []byte(s)
	m.mask(buf, 0, false)
	return string(buf)
}

// maskReader reads a body and masks its secrets. It holds back only the bytes
// that could start a copy that the next bytes complete, so a stream that holds
// no secret passes as it arrives.
type maskReader struct {
	src     io.Reader
	m       *masker
	chunk   []byte
	pending []byte
	// ready is how many bytes of pending are final.
	ready int
	// carry is how many leading bytes of the held-back pending lie inside a
	// copy that an earlier scan found.
	carry int
	// err is the error of src, returned once pending is empty.
	err error
}

// maskBody returns a reader of src that masks the secrets of m.
func maskBody(src io.Reader, m *masker) io.Reader {
	if m.empty() {
		return src
	}
	return &maskReader{src: src, m: m, chunk: make([]byte, chunkBytes)}
}

func (r *maskReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if r.ready > 0 {
			n := copy(p, r.pending[:r.ready])
			r.pending = r.pending[n:]
			r.ready -= n
			return n, nil
		}
		if r.err != nil {
			return 0, r.err
		}
		n, err := r.src.Read(r.chunk)
		r.pending = append(r.pending, r.chunk[:n]...)
		r.err = err
		broken := err != nil && !errors.Is(err, io.EOF)
		r.ready, r.carry = r.m.mask(r.pending, r.carry, err == nil || broken)
		if broken {
			// The held-back bytes could start a copy that the broken stream
			// never completes, so they are dropped, not sent in clear.
			r.pending = r.pending[:r.ready]
		}
	}
}
