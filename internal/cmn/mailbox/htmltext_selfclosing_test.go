// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mailbox

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// A self-closing raw-text tag must not leave the tokenizer in raw mode nor
// the skip counter stuck: either would drop the following body or leak its
// markup into the plain-text preview used by mail search.
func TestHTMLToTextSelfClosingRawTextTag(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		html string
		want string
	}{
		{"in head", "<head><style/></head><body>Hello</body>", "Hello"},
		{"outside head", "<style/>Hello<body>World</body>", "World"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := htmlToText(strings.NewReader(tc.html))
			assert.Contains(t, got, tc.want)
			assert.NotContains(t, got, "<body>")
			assert.NotContains(t, got, "</head>")
		})
	}
}

// An end tag that never had a matching start tag must not close the skip
// opened by an ancestor (e.g. <head>), which would expose its hidden text.
func TestHTMLToTextUnmatchedEndTagDoesNotCloseOuterSkip(t *testing.T) {
	t.Parallel()

	got := htmlToText(strings.NewReader("<head><title/></title>hidden</head><body>visible</body>"))
	assert.NotContains(t, got, "hidden")
	assert.Contains(t, got, "visible")
}

// A missing </head> is implied by the first start tag that cannot appear in
// <head>, with or without an explicit <body>. Template content stays hidden,
// so a <body> inside a head <template> does not end the head.
func TestHTMLToTextOmittedHeadEndTag(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		html string
		want string
	}{
		{"title before body", "<html><head><title>Subject</title><body><p>Hello world</p></body></html>", "Hello world"},
		{"style before body", "<head><style>p{color:red}</style><body>Visible text</body>", "Visible text"},
		{"hidden head text still dropped", "<head>hidden<body>visible</body>", "visible"},
		{"implied body", "<head><meta charset=utf-8><title>Subject</title><p>Visible</p>", "Visible"},
		{"body inside head template", "<head><template><body>Hidden</body></template></head><body>Visible</body>", "Visible"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := htmlToText(strings.NewReader(tc.html))
			assert.Equal(t, tc.want, got)
		})
	}
}
