// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"io"
	"os"
	"strings"

	"golang.org/x/term"
)

// textStyle is the parameter of an ANSI SGR escape sequence.
type textStyle string

// Styles of the text output of dagu test and dagu validate.
const (
	styleBold       textStyle = "1"
	styleDim        textStyle = "2"
	styleRed        textStyle = "31"
	styleYellow     textStyle = "33"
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

// paletteFor returns the palette of text written to w. Color is on when w
// is a terminal, or when FORCE_COLOR or CLICOLOR_FORCE is set to a value
// other than 0. NO_COLOR and TERM=dumb turn it off over both. No CI
// variable turns it on, so piped and redirected output, CI logs included,
// carries no escape sequences unless one of those two asks for them.
func paletteFor(w io.Writer) palette {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return palette{}
	}
	if colorForced("FORCE_COLOR") || colorForced("CLICOLOR_FORCE") {
		return palette{on: true}
	}
	file, ok := w.(*os.File)
	return palette{on: ok && term.IsTerminal(int(file.Fd()))}
}

// colorForced reports whether the environment variable name asks for color.
func colorForced(name string) bool {
	value := os.Getenv(name)
	return value != "" && value != "0"
}

// paint returns text in style. Each line is styled on its own, so a viewer
// that resets styles at the end of a line shows every line styled.
func (p palette) paint(style textStyle, text string) string {
	if !p.on {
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
