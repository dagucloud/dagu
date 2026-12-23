// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package redis

import (
	"bytes"
	"context"
	"errors"
	"testing"

	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// replyHook answers commands without a server: GET finds no key and INCR
// fails with incrErr. Like go-redis, a pipeline returns its first error.
type replyHook struct {
	incrErr error
}

func (h replyHook) DialHook(next goredis.DialHook) goredis.DialHook { return next }

func (h replyHook) ProcessHook(goredis.ProcessHook) goredis.ProcessHook {
	return func(context.Context, goredis.Cmder) error { return nil }
}

func (h replyHook) ProcessPipelineHook(goredis.ProcessPipelineHook) goredis.ProcessPipelineHook {
	return func(_ context.Context, cmds []goredis.Cmder) error {
		var first error
		for _, cmd := range cmds {
			switch cmd.Name() {
			case "get":
				cmd.SetErr(goredis.Nil)
			case "incr":
				cmd.SetErr(h.incrErr)
			}
			if first == nil {
				first = cmd.Err()
			}
		}
		return first
	}
}

// A GET of a missing key must not hide the failure of a later command.
func TestRedisPipelineNilReply(t *testing.T) {
	t.Parallel()

	wrongType := errors.New("WRONGTYPE Operation against a key holding the wrong kind of value")

	for _, mode := range []struct {
		name   string
		config map[string]any
	}{
		{"Pipeline", map[string]any{}},
		{"Multi", map[string]any{"multi": true}},
		{"Watch", map[string]any{"watch": []string{"list"}}},
	} {
		for _, tc := range []struct {
			name    string
			incrErr error
		}{
			{"LaterCommandFails", wrongType},
			{"LaterCommandSucceeds", nil},
		} {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				config := map[string]any{
					"pipeline": []map[string]any{
						{"command": "GET", "key": "missing"},
						{"command": "INCR", "key": "list"},
					},
				}
				for key, value := range mode.config {
					config[key] = value
				}
				cfg, err := ParseConfig(context.Background(), config)
				require.NoError(t, err)

				client := goredis.NewClient(&goredis.Options{})
				t.Cleanup(func() { _ = client.Close() })
				client.AddHook(replyHook{incrErr: tc.incrErr})

				var stdout, stderr bytes.Buffer
				exec := &redisExecutor{cfg: cfg, client: client, stdout: &stdout, stderr: &stderr}
				err = exec.Run(context.Background())

				if tc.incrErr != nil {
					require.ErrorIs(t, err, tc.incrErr)
					assert.Empty(t, stdout.String())
					return
				}
				require.NoError(t, err)
				assert.JSONEq(t, `["", 0]`, stdout.String())
			})
		}
	}
}
