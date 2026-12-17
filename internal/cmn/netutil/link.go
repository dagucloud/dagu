// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package netutil

import (
	"net/url"
	"strings"
	"unicode"
)

// IsHTTPLink accepts absolute HTTP(S) links without credentials or characters
// that browsers could reinterpret. It does not make any network requests.
func IsHTTPLink(value string) bool {
	if strings.Contains(value, "\\") || strings.ContainsFunc(value, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return false
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.User != nil || parsed.Hostname() == "" || parsed.Opaque != "" {
		return false
	}
	if !strings.EqualFold(parsed.Scheme, "http") && !strings.EqualFold(parsed.Scheme, "https") {
		return false
	}
	// Parse allows an invalid percent escape in RawQuery.
	_, err = url.PathUnescape(value)
	return err == nil
}
