// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build unix

package action

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A git command returns once its context ends, even when a process it started
// still holds its output, as a transport does on a network that drops packets.
func TestGitOutputReturnsWhenContextEnds(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := gitOutput(ctx, "", "-c", "protocol.ext.allow=always", "ls-remote", "ext::sleep 30")
	require.Error(t, err)
	assert.Less(t, time.Since(started), 10*time.Second)
}
