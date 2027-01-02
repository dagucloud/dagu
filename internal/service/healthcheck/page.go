// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package healthcheck

import (
	"cmp"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"html"
	"mime"
	"net/http"
	"strconv"
	"strings"
)

// pageSource is the page that the gate gives a browser. Its script reads
// the progress at the health path that replaces healthPlaceholder, and
// loads its address again once the migration is over.
//
//go:embed migration.html
var pageSource string

const healthPlaceholder = "{{health}}"

// pagePolicy is the Content-Security-Policy of the page: its own inline
// style and script, requests to its own origin, and its icon, a data URL.
var pagePolicy = "default-src 'none'; style-src " + inlineHash("style") +
	"; script-src " + inlineHash("script") +
	"; connect-src 'self'; img-src data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// inlineHash returns the hash source of the inline element tag of the page.
func inlineHash(tag string) string {
	_, rest, opened := strings.Cut(pageSource, "<"+tag+">")
	content, _, closed := strings.Cut(rest, "</"+tag+">")
	if !opened || !closed {
		panic("the migration page has no inline " + tag)
	}
	sum := sha256.Sum256([]byte(content))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

// migrationPage returns the page of an endpoint whose health endpoint is at
// healthPath.
func migrationPage(healthPath string) []byte {
	return []byte(strings.Replace(pageSource, healthPlaceholder, html.EscapeString(healthPath), 1))
}

// servePage answers with page and the status of a refused request.
func servePage(w http.ResponseWriter, page []byte) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", pagePolicy)
	h.Set("Content-Length", strconv.Itoa(len(page)))
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write(page)
}

// prefersHTML reports whether the Accept fields of a request rank text/html
// above text/plain. A tie, as for */* or no Accept, keeps the text.
func prefersHTML(accept []string) bool {
	ranges := strings.Join(accept, ",")
	return acceptQuality(ranges, "text/html") > acceptQuality(ranges, "text/plain")
}

// acceptQuality returns the quality that the media ranges of an Accept field
// give mediaType: that of the most specific range that matches it, 1 without
// ranges, and 0 when none matches (RFC 9110, section 12.5.1).
func acceptQuality(ranges, mediaType string) float64 {
	if strings.TrimSpace(ranges) == "" {
		return 1
	}
	group, _, _ := strings.Cut(mediaType, "/")
	quality, matched := 0.0, 0
	for mediaRange := range strings.SplitSeq(ranges, ",") {
		name, params, err := mime.ParseMediaType(mediaRange)
		if err != nil {
			continue
		}
		var specificity int
		switch name {
		case mediaType:
			specificity = 3
		case group + "/*":
			specificity = 2
		case "*/*":
			specificity = 1
		default:
			continue
		}
		q, err := strconv.ParseFloat(cmp.Or(params["q"], "1"), 64)
		if err != nil || specificity <= matched {
			continue
		}
		quality, matched = q, specificity
	}
	return quality
}
