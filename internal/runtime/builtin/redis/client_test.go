// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package redis

import (
	"testing"

	goredis "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateStandaloneClientAddr(t *testing.T) {
	tests := []struct {
		name string
		host string
		want string
	}{
		{name: "hostname", host: "localhost", want: "localhost:6379"},
		{name: "IPv4", host: "127.0.0.1", want: "127.0.0.1:6379"},
		{name: "IPv6", host: "::1", want: "[::1]:6379"},
		{name: "bracketed IPv6", host: "[::1]", want: "[::1]:6379"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, err := createClient(&Config{Host: tt.host, Port: 6379})
			require.NoError(t, err)
			t.Cleanup(func() { _ = client.Close() })

			standalone, ok := client.(*goredis.Client)
			require.True(t, ok)
			assert.Equal(t, tt.want, standalone.Options().Addr)
		})
	}
}
