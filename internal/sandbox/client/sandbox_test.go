// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package client

import (
	"bytes"
	"context"
	"net"
	"testing"

	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox/ownerwire"
)

// A step that the owner makes a new sandbox for hears the notes of the
// owner, OnMake gets the image of the new sandbox, and the lease tells the
// image and its variables.
func TestLeaseMaking(t *testing.T) {
	d := digest.FromString("image")
	conn := scriptedOwner(t,
		ownerwire.Reply{Note: "Dagu pulls alpine"},
		ownerwire.Reply{Making: "alpine"},
		ownerwire.Reply{Ready: &ownerwire.Ready{Lease: "1", Env: []string{"HOME=/home"}, Image: "alpine", Digest: d}},
	)
	var log bytes.Buffer
	var made []string
	sb, err := askLease(t.Context(), conn, leaseAsk(), &log, func(image string) { made = append(made, image) })
	require.NoError(t, err)
	t.Cleanup(func() { _ = sb.lease.Close() })

	assert.Equal(t, "Dagu pulls alpine\n", log.String())
	assert.Equal(t, []string{"alpine"}, made)
	image, got := sb.Image()
	assert.Equal(t, "alpine", image)
	assert.Equal(t, d, got)
	assert.Equal(t, []string{"HOME=/home"}, sb.Env())
}

// An owner that ends before it answers, as one that a person stopped, makes
// Open try again.
func TestLeaseOwnerGone(t *testing.T) {
	_, err := askLease(t.Context(), scriptedOwner(t), leaseAsk(), &bytes.Buffer{}, nil)
	require.ErrorIs(t, err, errGone)
}

// An owner of another build of dagu retires, and Open waits for its end.
func TestLeaseRetired(t *testing.T) {
	_, err := askLease(t.Context(), scriptedOwner(t, ownerwire.Reply{Retired: true}), leaseAsk(), &bytes.Buffer{}, nil)
	require.ErrorIs(t, err, errRetired)
}

// A step that gave up on the lease fails with the cause, and not as if the
// owner ended, which would make Open try again.
func TestLeaseCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := askLease(ctx, scriptedOwner(t), leaseAsk(), &bytes.Buffer{}, nil)
	require.ErrorIs(t, err, context.Canceled)
}

func leaseAsk() ownerwire.Request {
	return ownerwire.Request{Lease: &ownerwire.LeaseRequest{Build: "test"}}
}

// scriptedOwner returns the end of a step of a connection to an owner that
// reads the request of a lease, answers with replies, and ends.
func scriptedOwner(t *testing.T, replies ...ownerwire.Reply) net.Conn {
	t.Helper()
	step, owner := net.Pipe()
	t.Cleanup(func() { _ = step.Close() })
	go func() {
		defer func() { _ = owner.Close() }()
		var req ownerwire.Request
		if err := ownerwire.ReadFrame(owner, &req); err != nil || req.Lease == nil {
			return
		}
		for _, rep := range replies {
			if err := ownerwire.WriteFrame(owner, rep); err != nil {
				return
			}
		}
	}()
	return step
}
