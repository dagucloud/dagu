// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// A CLI's telemetry reads the usage of a model request from the event that
// the CLI exports for one, as the CLI wrote it, and from no other event.
func TestTelemetryUsage(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		cli   string
		event TelemetryEvent
		want  ir.ModelUsage
		ok    bool
	}{
		"claude request": {cli: "claude", ok: true,
			event: TelemetryEvent{Name: "api_request", Attrs: map[string]string{
				"model": "claude-haiku-5-5", "input_tokens": "2", "cache_read_tokens": "12023",
				"cache_creation_tokens": "21771", "output_tokens": "4", "cost_usd": "0.00447663",
			}},
			want: ir.ModelUsage{Model: "claude-haiku-5-5", Calls: 1, InputTokens: 33796, CachedInputTokens: 12023, CacheWriteTokens: 21771, OutputTokens: 4},
		},
		"claude prompt": {cli: "claude", event: TelemetryEvent{Name: "user_prompt", Attrs: map[string]string{"prompt_length": "18"}}},
		"codex request": {cli: "codex", ok: true,
			event: TelemetryEvent{Name: "codex.sse_event", Attrs: map[string]string{
				"event.kind": "response.completed", "model": "gpt-6.3-astra", "input_token_count": "18630",
				"cached_token_count": "11008", "cache_write_token_count": "0", "output_token_count": "5",
				"reasoning_token_count": "2", "tool_token_count": "18635",
			}},
			want: ir.ModelUsage{Model: "gpt-6.3-astra", Calls: 1, InputTokens: 18630, CachedInputTokens: 11008, OutputTokens: 5, ReasoningTokens: 2},
		},
		"codex end of stream": {cli: "codex", event: TelemetryEvent{Name: "codex.sse_event", Attrs: map[string]string{"event.kind": "response.completed", "model": "gpt-5.5", "duration_ms": "0"}}},
		"codex stream event":  {cli: "codex", event: TelemetryEvent{Name: "codex.sse_event", Attrs: map[string]string{"event.kind": "response.output_text.delta"}}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cli, found := Lookup(tt.cli)
			require.True(t, found)
			usage, ok := cli.Telemetry.Usage(tt.event)
			assert.Equal(t, tt.ok, ok)
			assert.Equal(t, tt.want, usage)
		})
	}
}
