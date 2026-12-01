// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"io"
	"os"
	"strconv"
	"strings"

	"golang.org/x/term"
)

// textStyle is the parameter of an ANSI SGR escape sequence.
type textStyle string

// Styles of the text output of dagu test and dagu validate. Yellow appears
// only in bold labels and counts, since plain yellow text is pale on many
// light terminal themes.
const (
	// stylePlain leaves text in the default style.
	stylePlain      textStyle = ""
	styleBold       textStyle = "1"
	styleDim        textStyle = "2"
	styleRed        textStyle = "31"
	styleCyan       textStyle = "36"
	styleBoldRed    textStyle = "1;31"
	styleBoldGreen  textStyle = "1;32"
	styleBoldYellow textStyle = "1;33"
)

// palette styles the text of one output stream. With color off, text stays
// as it is.
type palette struct {
	on bool
}

// paletteFor returns the palette of text written to w. NO_COLOR turns color
// off over everything else. Otherwise FORCE_COLOR or CLICOLOR_FORCE set to a
// value other than 0 or false turns it on, also under TERM=dumb, and without
// them color is on when w is a terminal other than TERM=dumb. No CI variable
// turns it on, so piped and redirected output, CI logs included, carries no
// escape sequences unless one of those two asks for them.
func paletteFor(w io.Writer) palette {
	if os.Getenv("NO_COLOR") != "" {
		return palette{}
	}
	if colorForced("FORCE_COLOR") || colorForced("CLICOLOR_FORCE") {
		return palette{on: true}
	}
	if os.Getenv("TERM") == "dumb" {
		return palette{}
	}
	file, ok := w.(*os.File)
	return palette{on: ok && term.IsTerminal(int(file.Fd()))}
}

// colorForced reports whether the environment variable name asks for color.
func colorForced(name string) bool {
	switch os.Getenv(name) {
	case "", "0", "false":
		return false
	default:
		return true
	}
}

// paint returns text in style. Each line is styled on its own, so a viewer
// that resets styles at the end of a line shows every line styled.
func (p palette) paint(style textStyle, text string) string {
	if !p.on || style == stylePlain {
		return text
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if line != "" {
			lines[i] = "\033[" + string(style) + "m" + line + "\033[0m"
		}
	}
	return strings.Join(lines, "\n")
}

// count returns n as a count of a summary line: bold, and in style when n
// is not zero, so a zero count draws no attention.
func (p palette) count(n int, style textStyle) string {
	if n == 0 {
		style = styleBold
	}
	return p.paint(style, strconv.Itoa(n))
}
