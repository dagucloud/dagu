// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mailbox

import (
	"io"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

var (
	blankLines = regexp.MustCompile(`\n{3,}`)
	spaceRuns  = regexp.MustCompile(`[ \t\r\f\v]+`)

	// headTags are the start tags HTML keeps inside <head>. Any other start
	// tag, <body> included, implies a missing </head>.
	headTags = map[string]bool{
		"base": true, "basefont": true, "bgsound": true, "head": true,
		"html": true, "link": true, "meta": true, "noframes": true,
		"noscript": true, "script": true, "style": true, "template": true,
		"title": true,
	}
)

// htmlToText renders an HTML email body as plain text: block elements start
// new lines, list items get bullets, and scripts and styles are dropped.
func htmlToText(r io.Reader) string {
	var b strings.Builder
	tokenizer := html.NewTokenizer(r)
	var skipped []string
	for {
		tokenType := tokenizer.Next()
		switch tokenType {
		case html.ErrorToken:
			return finishText(b.String())
		case html.TextToken:
			if len(skipped) == 0 {
				b.WriteString(spaceRuns.ReplaceAllString(strings.ReplaceAll(string(tokenizer.Text()), "\n", " "), " "))
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			name, _ := tokenizer.TagName()
			tag := string(name)
			if !headTags[tag] {
				for len(skipped) > 0 && skipped[len(skipped)-1] == "head" {
					skipped = skipped[:len(skipped)-1]
				}
			}
			switch tag {
			case "script", "style", "head", "title", "template":
				if tokenType == html.SelfClosingTagToken {
					// Without this the tokenizer stays in raw-text mode and
					// returns the rest of the document as literal text. The
					// tag also has no end tag to balance a skip increment.
					tokenizer.NextIsNotRawText()
				} else {
					skipped = append(skipped, tag)
				}
			case "br":
				b.WriteString("\n")
			case "li":
				b.WriteString("\n- ")
			case "p", "div", "tr", "table", "ul", "ol", "h1", "h2", "h3", "h4", "h5", "h6", "blockquote", "hr":
				b.WriteString("\n")
			case "td", "th":
				b.WriteString(" ")
			}
		case html.CommentToken, html.DoctypeToken:
		case html.EndTagToken:
			name, _ := tokenizer.TagName()
			switch tag := string(name); tag {
			case "script", "style", "head", "title", "template":
				// Only a matching open tag may be closed; an unmatched end
				// tag must not expose text hidden by an outer <head>.
				if n := len(skipped); n > 0 && skipped[n-1] == tag {
					skipped = skipped[:n-1]
				}
			case "p", "div", "tr", "table", "ul", "ol", "h1", "h2", "h3", "h4", "h5", "h6", "blockquote":
				b.WriteString("\n")
			}
		}
	}
}

func finishText(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSpace(line)
	}
	return strings.TrimSpace(blankLines.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
}
