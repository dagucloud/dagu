// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package redis

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type evalShaStubClient struct {
	goredis.UniversalClient
	called bool
	sha    string
	keys   []string
	args   []any
	result any
	err    error
}

func (c *evalShaStubClient) EvalSha(_ context.Context, sha1 string, keys []string, args ...any) *goredis.Cmd {
	c.called = true
	c.sha = sha1
	c.keys = append([]string(nil), keys...)
	c.args = append([]any(nil), args...)
	return goredis.NewCmdResult(c.result, c.err)
}

func TestRedisRunDispatchesScriptSHA(t *testing.T) {
	t.Parallel()

	const sha = "0123456789abcdef0123456789abcdef01234567"

	for _, tc := range []struct {
		name   string
		config map[string]any
	}{
		{
			name: "ScriptSHAOnly",
			config: map[string]any{
				"script_sha":    sha,
				"script_keys":   []string{"k1"},
				"script_args":   []any{"v1"},
				"output_format": "raw",
			},
		},
		{
			name: "EvalSHACommandWithScriptSHA",
			config: map[string]any{
				"command":       "EVALSHA",
				"script_sha":    sha,
				"script_keys":   []string{"k1"},
				"script_args":   []any{"v1"},
				"output_format": "raw",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg, err := ParseConfig(context.Background(), tc.config)
			require.NoError(t, err)

			stub := &evalShaStubClient{result: "ok"}
			var stdout, stderr bytes.Buffer
			exec := &redisExecutor{
				cfg:    cfg,
				client: stub,
				stdout: &stdout,
				stderr: &stderr,
			}

			require.NoError(t, exec.Run(context.Background()))
			assert.True(t, stub.called, "expected EvalSha to be invoked")
			assert.Equal(t, sha, stub.sha)
			assert.Equal(t, []string{"k1"}, stub.keys)
			assert.Equal(t, []any{"v1"}, stub.args)
			assert.Equal(t, "ok\n", stdout.String())

			var metrics ExecutionMetrics
			require.NoError(t, json.Unmarshal(stderr.Bytes(), &metrics))
			assert.Equal(t, "success", metrics.Status)
			assert.Equal(t, "EVAL", metrics.Command)
		})
	}
}

type nilScriptStubClient struct {
	goredis.UniversalClient
	evalShaErr error
}

func (c *nilScriptStubClient) EvalSha(context.Context, string, []string, ...any) *goredis.Cmd {
	return goredis.NewCmdResult(nil, c.evalShaErr)
}

func (c *nilScriptStubClient) Eval(context.Context, string, []string, ...any) *goredis.Cmd {
	return goredis.NewCmdResult(nil, goredis.Nil)
}

// A script without a return value, or one that returns nil or false, gets a
// nil reply. The step succeeds without output, as a GET of a missing key does.
func TestRedisScriptNilReply(t *testing.T) {
	t.Parallel()

	const script = "redis.call('SET', KEYS[1], ARGV[1])"
	const sha = "0123456789abcdef0123456789abcdef01234567"
	noScript := errors.New("NOSCRIPT No matching script. Please use EVAL.")

	for _, tc := range []struct {
		name       string
		config     map[string]any
		evalShaErr error
	}{
		{"FirstRun", map[string]any{"script": script}, noScript},
		{"CachedScript", map[string]any{"script": script}, goredis.Nil},
		{"SHA", map[string]any{"script_sha": sha}, goredis.Nil},
		{"SHAWithFallback", map[string]any{"script_sha": sha, "script": script}, noScript},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg, err := ParseConfig(context.Background(), tc.config)
			require.NoError(t, err)

			var stdout, stderr bytes.Buffer
			exec := &redisExecutor{
				cfg:    cfg,
				client: &nilScriptStubClient{evalShaErr: tc.evalShaErr},
				stdout: &stdout,
				stderr: &stderr,
			}

			require.NoError(t, exec.Run(context.Background()))
			assert.Empty(t, stdout.String())
			assert.Contains(t, stderr.String(), `"status":"success"`)
		})
	}
}
