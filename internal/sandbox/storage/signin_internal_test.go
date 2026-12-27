// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package storage

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// A sign-out waits while another process holds disk.lock, as one that
// deletes an image does. A sign-in that ends meanwhile keeps its credential
// only until the sign-out goes on, which then removes it and reports it.
func TestSignOutDuringSignIn(t *testing.T) {
	host := Host{Dir: t.TempDir()}
	ns := Namespace{Name: "default"}
	pending, err := StartSignIn(host, ns, "codex")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(pending.Dir, "auth.json"), []byte("{}"), fileMode))
	lock := sandbox.NewLock(filepath.Join(host.Dir, diskLockFile))
	require.NoError(t, lock.Lock())

	signedOut := make(chan error, 1)
	go func() { signedOut <- SignOut(context.Background(), host, ns, "codex") }()
	select {
	case err := <-signedOut:
		t.Fatalf("the sign-out did not wait for disk.lock: %v", err)
	case <-time.After(4 * sandbox.LockPoll):
	}
	kept, err := pending.End()
	require.NoError(t, err)
	assert.True(t, kept)
	require.NoError(t, lock.Unlock())
	require.NoError(t, receive(t, signedOut))
	signedIn, err := SignedIn(host, ns, "codex")
	require.NoError(t, err)
	assert.False(t, signedIn)
}
