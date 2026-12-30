// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package redis

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"

	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// serveTTL answers TTL and PTTL with the integers in replies, by command and
// key, and every other command with an error. It returns its address.
func serveTTL(t *testing.T, replies map[string]int64) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })

	answer := func(conn net.Conn) {
		defer func() { _ = conn.Close() }()
		reader := bufio.NewReader(conn)
		for {
			var count int
			if _, err := fmt.Fscanf(reader, "*%d\r\n", &count); err != nil {
				return
			}
			args := make([]string, count)
			for i := range args {
				var size int
				if _, err := fmt.Fscanf(reader, "$%d\r\n", &size); err != nil {
					return
				}
				arg := make([]byte, size+len("\r\n"))
				if _, err := io.ReadFull(reader, arg); err != nil {
					return
				}
				args[i] = string(arg[:size])
			}
			reply := "-ERR unknown command\r\n"
			if n, ok := replies[strings.ToLower(strings.Join(args, " "))]; ok {
				reply = fmt.Sprintf(":%d\r\n", n)
			}
			if _, err := io.WriteString(conn, reply); err != nil {
				return
			}
		}
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go answer(conn)
		}
	}()
	return listener.Addr().String()
}

// TTL is in seconds and PTTL in milliseconds, with -1 for a key without expiry
// and -2 for a missing key, as Redis replies.
func TestRedisTTLUnits(t *testing.T) {
	t.Parallel()

	addr := serveTTL(t, map[string]int64{
		"ttl session": 60, "pttl session": 59500,
		"ttl forever": -1, "pttl forever": -1,
		"ttl missing": -2, "pttl missing": -2,
	})
	ttl := func(key string) map[string]any { return map[string]any{"command": "TTL", "key": key} }
	pttl := func(key string) map[string]any { return map[string]any{"command": "PTTL", "key": key} }
	raw := func(config map[string]any) map[string]any {
		config["output_format"] = "raw"
		return config
	}

	for _, tc := range []struct {
		name   string
		config map[string]any
		want   string
	}{
		{"TTL", ttl("session"), "60\n"},
		{"TTLRaw", raw(ttl("session")), "60\n"},
		{"TTLNoExpiry", ttl("forever"), "-1\n"},
		{"TTLMissingRaw", raw(ttl("missing")), "-2\n"},
		{"PTTL", pttl("session"), "59500\n"},
		{"PTTLNoExpiryRaw", raw(pttl("forever")), "-1\n"},
		{"PTTLMissing", pttl("missing"), "-2\n"},
		{"Pipeline", raw(map[string]any{
			"pipeline": []map[string]any{ttl("session"), ttl("forever"), ttl("missing")},
		}), "60\n-1\n-2\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg, err := ParseConfig(t.Context(), tc.config)
			require.NoError(t, err)
			client := goredis.NewClient(&goredis.Options{Addr: addr})
			t.Cleanup(func() { _ = client.Close() })

			var stdout, stderr bytes.Buffer
			exec := &redisExecutor{cfg: cfg, client: client, stdout: &stdout, stderr: &stderr}
			require.NoError(t, exec.Run(t.Context()))
			assert.Equal(t, tc.want, stdout.String())
		})
	}
}
