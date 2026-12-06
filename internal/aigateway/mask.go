// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"unicode/utf8"
)

// maxEscapes is the longest run of backslashes before a character of a
// masked form. It covers a value escaped in a JSON string, and in a JSON
// string inside another one: one or three backslashes before an escaped
// character, and one or two before a \u escape.
const maxEscapes = 3

// masker finds the copies of its secrets in a text: each secret as sent, and
// in every JSON-escaped form of it, up to two levels of JSON strings. Each
// byte of a copy becomes '*', so a text keeps its length.
type masker struct {
	secrets [][]atom
}

// atom is one character of a secret: its UTF-8 bytes, and the UTF-16 code
// units of its \u escape. low is empty for a character of one code unit.
type atom struct {
	raw, unit, low []byte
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
			a := atom{raw: utf8.AppendRune(nil, r)}
			if r >= 0x10000 {
				r -= 0x10000
				a.unit, a.low = unitHex(0xd800+(r>>10)), unitHex(0xdc00+(r&0x3ff))
			} else {
				a.unit = unitHex(r)
			}
			atoms = append(atoms, a)
		}
		m.secrets = append(m.secrets, atoms)
	}
	return m
}

func unitHex(r rune) []byte { return fmt.Appendf(nil, "u%04x", r) }

// empty reports whether the masker has no secret.
func (m *masker) empty() bool { return len(m.secrets) == 0 }

// mask replaces each copy in buf with '*'. It returns how many bytes of buf
// are final: those before the first copy that the bytes after buf could
// still complete. With more false, every byte is final.
func (m *masker) mask(buf []byte, more bool) int {
	final := len(buf)
	for i := 0; i < len(buf); {
		end := -1
		for _, secret := range m.secrets {
			n, partial := matchAtoms(buf, i, secret)
			if n >= 0 {
				end = n
				break
			}
			if partial && more && final == len(buf) {
				final = i
			}
		}
		if end < 0 {
			i++
			continue
		}
		for j := i; j < end; j++ {
			buf[j] = '*'
		}
		i = end
	}
	return final
}

// matchAtoms returns the end of a form of atoms that starts at p in buf, or
// -1. partial reports that buf ends inside a form that more bytes could
// complete.
func matchAtoms(buf []byte, p int, atoms []atom) (int, bool) {
	if len(atoms) == 0 {
		return p, false
	}
	partial := false
	for _, end := range atomForms(buf, p, atoms[0], &partial) {
		n, part := matchAtoms(buf, end, atoms[1:])
		if n >= 0 {
			return n, false
		}
		partial = partial || part
	}
	return -1, partial
}

// atomForms returns the ends of the forms of a that start at p in buf: the
// character as sent or as a \u escape, after a run of backslashes.
func atomForms(buf []byte, p int, a atom, partial *bool) []int {
	var ends []int
	for k := 0; k <= maxEscapes; k++ {
		q := p + k
		if k > 0 {
			if q > len(buf) {
				*partial = true
				break
			}
			if buf[q-1] != '\\' {
				break
			}
		}
		if end := matchText(buf, q, a.raw, false, partial); end >= 0 {
			ends = append(ends, end)
		}
		if k == 0 {
			continue
		}
		end := matchText(buf, q, a.unit, true, partial)
		if end >= 0 && len(a.low) > 0 {
			end = matchLow(buf, end, a.low, partial)
		}
		if end >= 0 {
			ends = append(ends, end)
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
// digits of a \u escape in any case. It sets partial when buf ends inside
// text.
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

// maskHeader masks the values of header in place.
func (m *masker) maskHeader(header http.Header) {
	for _, values := range header {
		for i, value := range values {
			buf := []byte(value)
			m.mask(buf, false)
			values[i] = string(buf)
		}
	}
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
		r.ready = r.m.mask(r.pending, err == nil || broken)
		if broken {
			// The held-back bytes could start a copy that the broken stream
			// never completes, so they are dropped, not sent in clear.
			r.pending = r.pending[:r.ready]
		}
	}
}
