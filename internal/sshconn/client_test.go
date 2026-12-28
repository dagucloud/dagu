// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sshconn

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewClient_WithBastionConfig(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		User:     "testuser",
		Host:     "target.example.com",
		Port:     "22",
		Password: "targetpass",
		Bastion: &BastionConfig{
			Host:     "bastion.example.com",
			Port:     "2222",
			User:     "bastionuser",
			Password: "bastionpass",
		},
	}

	client, err := NewClient(context.Background(), cfg)
	require.NoError(t, err)
	require.NotNil(t, client)

	// Verify bastion config is properly set
	assert.NotNil(t, client.bastionCfg)
	assert.Equal(t, "bastion.example.com:2222", client.bastionCfg.hostPort)
}

func TestDefaultIfZero(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		val        time.Duration
		defaultVal time.Duration
		expected   time.Duration
	}{
		{
			name:       "ZeroValue",
			val:        0,
			defaultVal: 30 * time.Second,
			expected:   30 * time.Second,
		},
		{
			name:       "NonZeroValue",
			val:        1 * time.Minute,
			defaultVal: 30 * time.Second,
			expected:   1 * time.Minute,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := defaultIfZero(tt.val, tt.defaultVal)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestDefaultIfEmpty(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		val        string
		defaultVal string
		expected   string
	}{
		{
			name:       "EmptyValue",
			val:        "",
			defaultVal: "22",
			expected:   "22",
		},
		{
			name:       "ZeroString",
			val:        "0",
			defaultVal: "22",
			expected:   "22",
		},
		{
			name:       "NonEmptyValue",
			val:        "2222",
			defaultVal: "22",
			expected:   "2222",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := defaultIfEmpty(tt.val, tt.defaultVal)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestGetHostKeyCallback_InsecureMode(t *testing.T) {
	t.Parallel()

	// When strict_host_key is false, should return InsecureIgnoreHostKey
	callback, err := getHostKeyCallback(false, "")
	require.NoError(t, err)
	require.NotNil(t, callback)

	// The callback should accept any host key (insecure mode)
	// We can't easily test the callback itself, but we verify it's not nil
}
