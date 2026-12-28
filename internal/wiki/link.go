// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package wiki

import (
	"regexp"
	"strings"
)

// WikiLink is a single [[target]] reference found in page content.
// Target is returned raw and may carry a colon-delimited scheme (for
// example "dag:name") instead of a page ID.
type WikiLink struct {
	Target string
	Anchor string
	Label  string
}

// wikiLinkRegexp matches [[target]], [[target#anchor]], [[target|label]],
// and [[target#anchor|label]], with an optional leading ! marking an embed.
var wikiLinkRegexp = regexp.MustCompile(`(!?)\[\[([^\[\]|#]+)(#[^\[\]|]*)?(\|[^\[\]]*)?\]\]`)

type codeFence struct {
	char   byte
	length int
}

// parseCodeFenceOpen reports whether line opens a fenced code block (3+ leading
// backticks or tildes after optional indentation; backtick fence info strings
// may not contain backticks per CommonMark section 4.5).
func parseCodeFenceOpen(line string) (codeFence, bool) {
	trimmed := strings.TrimLeft(strings.TrimSuffix(line, "\r"), " \t")
	if len(trimmed) < 3 || (trimmed[0] != '`' && trimmed[0] != '~') {
		return codeFence{}, false
	}
	ch := trimmed[0]
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return codeFence{}, false
	}
	if ch == '`' && strings.IndexByte(trimmed[n:], '`') >= 0 {
		return codeFence{}, false
	}
	return codeFence{char: ch, length: n}, true
}

// isCodeFenceClose reports whether line closes an open fenced code block:
// optional indentation, at least fence.length copies of fence.char, and only
// optional trailing spaces or tabs.
func isCodeFenceClose(line string, fence codeFence) bool {
	trimmed := strings.TrimLeft(strings.TrimSuffix(line, "\r"), " \t")
	n := 0
	for n < len(trimmed) && trimmed[n] == fence.char {
		n++
	}
	if n < fence.length {
		return false
	}
	return strings.Trim(trimmed[n:], " \t") == ""
}

// ExtractWikiLinks returns the wiki links in content, in page order.
// Links inside fenced code blocks and inline code spans are ignored, as are
// ![[name]] embeds, which reference attachments rather than pages.
// Targets are returned raw, including scheme-prefixed targets.
func ExtractWikiLinks(content string) []WikiLink {
	var links []WikiLink
	var openFence codeFence
	inlineCodeDelimiter := 0
	lines := strings.Split(content, "\n")
	for lineIndex, line := range lines {
		if openFence.length > 0 {
			if isCodeFenceClose(line, openFence) {
				openFence = codeFence{}
			}
			continue
		}
		if inlineCodeDelimiter == 0 {
			if fence, ok := parseCodeFenceOpen(line); ok {
				openFence = fence
				continue
			}
		}
		line = stripInlineCode(line, lines[lineIndex+1:], &inlineCodeDelimiter)
		for _, m := range wikiLinkRegexp.FindAllStringSubmatch(line, -1) {
			if m[1] == "!" {
				continue
			}
			target := strings.TrimSpace(m[2])
			if target == "" {
				continue
			}
			links = append(links, WikiLink{
				Target: target,
				Anchor: strings.TrimSpace(strings.TrimPrefix(m[3], "#")),
				Label:  strings.TrimSpace(strings.TrimPrefix(m[4], "|")),
			})
		}
	}
	return links
}

func stripInlineCode(line string, followingLines []string, delimiter *int) string {
	var visible strings.Builder
	for i := 0; i < len(line); {
		if line[i] != '`' {
			if *delimiter == 0 {
				visible.WriteByte(line[i])
			}
			i++
			continue
		}
		start := i
		for i < len(line) && line[i] == '`' {
			i++
		}
		run := i - start
		if *delimiter == 0 {
			if hasInlineCodeCloser(line[i:], followingLines, run) {
				*delimiter = run
			} else {
				visible.WriteString(line[start:i])
			}
		} else if run == *delimiter {
			*delimiter = 0
		}
	}
	return visible.String()
}

func hasInlineCodeCloser(line string, followingLines []string, delimiter int) bool {
	if hasBacktickRun(line, delimiter) {
		return true
	}
	for _, line := range followingLines {
		if _, ok := parseCodeFenceOpen(line); ok {
			return false
		}
		if hasBacktickRun(line, delimiter) {
			return true
		}
	}
	return false
}

func hasBacktickRun(line string, delimiter int) bool {
	for i := 0; i < len(line); {
		if line[i] != '`' {
			i++
			continue
		}
		start := i
		for i < len(line) && line[i] == '`' {
			i++
		}
		if i-start == delimiter {
			return true
		}
	}
	return false
}
