// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"runtime"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
)

const (
	webhookAuthorizationHeader = "authorization"
	webhookProfileHeader       = "x-dagu-profile"
)

// WebhookPayloadParam is the param that holds a webhook run's request body.
const WebhookPayloadParam = "WEBHOOK_PAYLOAD"

// WithholdsWebhookPayload reports whether a run's webhook body is withheld
// from its params, given paramsJSON, the params JSON built with the body in
// it. The body is withheld when it holds a NUL byte, which no environment
// value can, or when an environment entry that carries it would not fit in
// one entry where the run executes: its own, or either params JSON entry.
// A withheld body reaches the run's steps only as a file.
func WithholdsWebhookPayload(payload, paramsJSON string) bool {
	if strings.ContainsRune(payload, '\x00') {
		return true
	}
	entries := [...]struct{ key, value string }{
		{WebhookPayloadParam, payload},
		{runenv.EnvKeyDAGParamsJSON, paramsJSON},
		{runenv.EnvKeyDAGParamsJSONCompat, paramsJSON},
	}
	for _, entry := range entries {
		if len(entry.key)+len("=")+len(entry.value) >= maxEnvEntry() {
			return true
		}
	}
	return false
}

// ReferencedParams returns the NAME=value params as references to them see
// them: with the webhook body empty when it is withheld.
func ReferencedParams(params []string, payloadWithheld bool) []string {
	if !payloadWithheld {
		return params
	}
	prefix := WebhookPayloadParam + "="
	referenced := slices.Clone(params)
	for i, param := range referenced {
		if strings.HasPrefix(param, prefix) {
			referenced[i] = prefix
		}
	}
	return referenced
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
