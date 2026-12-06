// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Protocol is the form of the HTTP API of a model provider.
type Protocol string

// The protocols of Spec 093, "Terms".
const (
	ProtocolAnthropicMessages Protocol = "anthropic-messages"
	ProtocolOpenAIChat        Protocol = "openai-chat"
	ProtocolOpenAIResponses   Protocol = "openai-responses"
)

// Auth is the form of the header that carries a model connection's key.
type Auth string

// The authentication forms of Spec 093, "Fields".
const (
	AuthXAPIKey Auth = "x-api-key"
	AuthBearer  Auth = "bearer"
)

// maxKeyBytes is the longest key, in bytes.
const maxKeyBytes = 8192

// ValidateKey checks a key before it is saved. A key is not empty, has no
// control character and has at most 8192 bytes.
func ValidateKey(key string) error {
	switch {
	case key == "":
		return invalidf("key must not be empty")
	case len(key) > maxKeyBytes:
		return invalidf("key has %d bytes, above the limit of %d", len(key), maxKeyBytes)
	case !utf8.ValidString(key):
		return invalidf("key is not valid UTF-8")
	}
	for _, r := range key {
		if unicode.IsControl(r) {
			return invalidf("key must not have a control character")
		}
	}
	return nil
}

// validateURL checks a base URL. The scheme is https. The scheme http is
// valid only when allowHTTP is true. The URL has a host, no user
// information, no query and no fragment.
func validateURL(field, raw string, allowHTTP bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Opaque != "" {
		return invalidf("%s %q: expected an absolute URL", field, redactURL(raw))
	}
	switch {
	case u.Scheme == "https", u.Scheme == "http" && allowHTTP:
	case u.Scheme == "http":
		return invalidf("%s %q: the scheme http is valid only for a local model and for custom; use https", field, redactURL(raw))
	default:
		return invalidf("%s %q: expected the scheme https", field, redactURL(raw))
	}
	if u.User != nil {
		return invalidf("%s must not have user information", field)
	}
	if u.RawQuery != "" || u.ForceQuery {
		return invalidf("%s %q must not have a query", field, redactURL(raw))
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return invalidf("%s %q must not have a fragment", field, redactURL(raw))
	}
	return nil
}

// redactURL gives the form of a URL for an error message. It drops the query
// and the fragment and hides the password, since each can hold a credential.
func redactURL(raw string) string {
	cut := withoutQuery(raw)
	u, err := url.Parse(cut)
	switch {
	case err == nil && u.User != nil:
		return u.Redacted()
	case err == nil && u.Opaque == "":
		return cut
	}
	// The user information of the whole text is hidden first: a password can
	// hold the ? or the # that would cut it before its @.
	return withoutQuery(hideUserInfo(raw))
}

// withoutQuery cuts text at its first ? or #.
func withoutQuery(text string) string {
	if i := strings.IndexAny(text, "?#"); i >= 0 {
		return text[:i]
	}
	return text
}

// hideUserInfo replaces the text before the last @ of a URL with xxxxx, and
// keeps only a scheme in front of it. It works on the text because a URL that
// does not parse can still hold a credential.
func hideUserInfo(text string) string {
	at := strings.LastIndex(text, "@")
	if at < 0 {
		return text
	}
	prefix := ""
	if scheme, _, ok := strings.Cut(text[:at], "://"); ok && isURLScheme(scheme) {
		prefix = scheme + "://"
	}
	return prefix + "xxxxx" + text[at:]
}

// isURLScheme reports whether text has the form of a URL scheme (RFC 3986).
func isURLScheme(text string) bool {
	for i, r := range text {
		letter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		other := r >= '0' && r <= '9' || r == '+' || r == '-' || r == '.'
		if !letter && (i == 0 || !other) {
			return false
		}
	}
	return text != ""
}
