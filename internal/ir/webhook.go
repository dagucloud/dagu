// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"runtime"
	"strings"
)

const (
	webhookAuthorizationHeader = "authorization"
	webhookProfileHeader       = "x-dagu-profile"
)

// WebhookPayloadParam is the param that holds a webhook run's request body.
const WebhookPayloadParam = "WEBHOOK_PAYLOAD"

// WithheldParam reports whether the param name with value is withheld from
// the run's steps: no reference to the params sees it, and it is not in the
// steps' environment. It holds for a webhook body that holds a NUL byte,
// which no environment value can, or that would not fit in one environment
// entry where the run executes. Such a body reaches the steps only as a file.
func WithheldParam(name, value string) bool {
	return name == WebhookPayloadParam &&
		(len(name)+1+len(value) >= maxEnvEntry() || strings.ContainsRune(value, '\x00'))
}

// ReferencedParamValue returns the value a reference to the param name sees:
// empty when WithheldParam holds, else value.
func ReferencedParamValue(name, value string) string {
	if WithheldParam(name, value) {
		return ""
	}
	return value
}

// maxEnvEntry bounds one NAME=VALUE environment entry: Linux refuses to start
// a process with an entry of 128 KiB or more, and Windows caps a variable at
// 32,767 characters. macOS is held to the Linux bound, well inside its limit
// on the whole environment.
func maxEnvEntry() int {
	if runtime.GOOS == "windows" {
		return 32_767
	}
	return 128 << 10
}

// NormalizeWebhookForwardHeader canonicalizes a webhook header name for
// config validation and runtime matching.
func NormalizeWebhookForwardHeader(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// IsValidWebhookHeaderToken reports whether name matches the RFC 9110 token
// grammar used by HTTP header field names.
func IsValidWebhookHeaderToken(name string) bool {
	if name == "" {
		return false
	}

	for i := 0; i < len(name); i++ {
		c := name[i]
		if ('0' <= c && c <= '9') || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}

	return true
}

// IsDeniedWebhookForwardHeader reports whether a webhook header must never be
// forwarded into DAG runtime params.
func IsDeniedWebhookForwardHeader(name string) bool {
	switch NormalizeWebhookForwardHeader(name) {
	case webhookAuthorizationHeader, webhookProfileHeader:
		return true
	default:
		return false
	}
}
