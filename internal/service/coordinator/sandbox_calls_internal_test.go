// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// joinStream is the stream of a worker that sends its join and then waits
// for the end of its context.
type joinStream struct {
	grpc.ServerStream
	ctx  context.Context
	join *coordinatorv1.SandboxReply
}

func (s *joinStream) Context() context.Context { return s.ctx }

func (s *joinStream) Recv() (*coordinatorv1.SandboxReply, error) {
	if join := s.join; join != nil {
		s.join = nil
		return join, nil
	}
	<-s.ctx.Done()
	return nil, s.ctx.Err()
}

func (s *joinStream) Send(*coordinatorv1.SandboxRequest) error { return nil }

// A worker with a certificate answers no call for another worker, which
// still waits for its own worker.
func TestAnswerSandboxRefusesAnotherWorker(t *testing.T) {
	t.Parallel()
	f := newRemovalFixture(t)
	a, b := f.enroll(t, "worker-a"), f.enroll(t, "worker-b")
	f.heartbeat(t, f.h, a)
	f.heartbeat(t, f.h, b)

	taken := make(chan error, 1)
	go func() {
		_, err := f.h.sandboxCalls.await(t.Context(), &coordinatorv1.SandboxCall{Id: "call-1", WorkerId: "worker-a", HostId: "host-a"}, time.Minute)
		taken <- err
	}()
	require.Eventually(t, func() bool { return len(f.h.sandboxCalls.tickets("worker-a", "host-a")) == 1 }, 5*time.Second, 10*time.Millisecond)
	join := func() *coordinatorv1.SandboxReply {
		return &coordinatorv1.SandboxReply{Kind: &coordinatorv1.SandboxReply_Join{
			Join: &coordinatorv1.SandboxJoin{WorkerId: "worker-a", CallId: "call-1"},
		}}
	}

	err := f.h.AnswerSandbox(&joinStream{ctx: b.ctx, join: join()})
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.Equal(t, []string{"call-1"}, f.h.sandboxCalls.tickets("worker-a", "host-a"))

	ctx, cancel := context.WithCancel(a.ctx)
	answered := make(chan error, 1)
	go func() { answered <- f.h.AnswerSandbox(&joinStream{ctx: ctx, join: join()}) }()
	require.NoError(t, <-taken)
	cancel()
	assert.Equal(t, context.Canceled, <-answered)
}
