// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package redis

import (
	"bytes"
	"context"
	"testing"

	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// noDataHook records the command a client sends and answers it with a nil
// reply, as Redis does when there is nothing to read.
type noDataHook struct {
	args []any
}

func (h *noDataHook) ProcessHook(goredis.ProcessHook) goredis.ProcessHook {
	return func(_ context.Context, cmd goredis.Cmder) error {
		h.args = cmd.Args()
		cmd.SetErr(goredis.Nil)
		return goredis.Nil
	}
}

func (h *noDataHook) DialHook(next goredis.DialHook) goredis.DialHook { return next }

func (h *noDataHook) ProcessPipelineHook(next goredis.ProcessPipelineHook) goredis.ProcessPipelineHook {
	return next
}

// XREAD and XREADGROUP send BLOCK only when the step sets block, since
// BLOCK 0 waits forever. BLPOP and BRPOP always need a limit, and take the
// step's timeout when block sets none.
func TestRedisBlock(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		config map[string]any
		want   []any
	}{
		{
			"XReadUnset",
			map[string]any{"command": "XREAD", "stream": "events", "stream_id": "0"},
			[]any{"xread", "streams", "events", "0"},
		},
		{
			"XReadLimit",
			map[string]any{"command": "XREAD", "stream": "events", "stream_id": "0", "block": 500},
			[]any{"xread", "block", int64(500), "streams", "events", "0"},
		},
		{
			"XReadZero",
			map[string]any{"command": "XREAD", "stream": "events", "stream_id": "0", "block": 0},
			[]any{"xread", "block", int64(0), "streams", "events", "0"},
		},
		{
			"XReadGroupUnset",
			map[string]any{"command": "XREADGROUP", "group": "g", "consumer": "c", "stream": "events", "stream_id": ">"},
			[]any{"xreadgroup", "group", "g", "c", "streams", "events", ">"},
		},
		{
			"XReadGroupLimit",
			map[string]any{"command": "XREADGROUP", "group": "g", "consumer": "c", "stream": "events", "stream_id": ">", "block": 500},
			[]any{"xreadgroup", "group", "g", "c", "block", int64(500), "streams", "events", ">"},
		},
		{
			"BLPopUnset",
			map[string]any{"command": "BLPOP", "key": "jobs", "timeout": 7},
			[]any{"blpop", "jobs", int64(7)},
		},
		{
			"BLPopZero",
			map[string]any{"command": "BLPOP", "key": "jobs", "timeout": 7, "block": 0},
			[]any{"blpop", "jobs", int64(7)},
		},
		{
			"BRPopUnset",
			map[string]any{"command": "BRPOP", "key": "jobs", "timeout": 7},
			[]any{"brpop", "jobs", int64(7)},
		},
		{
			"BRPopLimit",
			map[string]any{"command": "BRPOP", "key": "jobs", "timeout": 7, "block": 2000},
			[]any{"brpop", "jobs", int64(2)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg, err := ParseConfig(t.Context(), tc.config)
			require.NoError(t, err)
			client := goredis.NewClient(&goredis.Options{})
			t.Cleanup(func() { _ = client.Close() })
			hook := &noDataHook{}
			client.AddHook(hook)

			var stdout, stderr bytes.Buffer
			exec := &redisExecutor{cfg: cfg, client: client, stdout: &stdout, stderr: &stderr}
			require.NoError(t, exec.Run(t.Context()))
			assert.Equal(t, tc.want, hook.args)
			assert.Empty(t, stdout.String())
		})
	}
}
