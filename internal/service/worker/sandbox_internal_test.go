// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// A call whose tickets come from two coordinators, as while the server
// withdraws it from the coordinator that the worker did not answer, is
// taken once.
func TestSandboxCallTakenOnce(t *testing.T) {
	t.Parallel()
	opened := make(chan string, 4)
	a := &sandboxAnswerer{
		workerID: "worker-1",
		open: func(_ context.Context, ticket *coordinatorv1.SandboxTicket) (coordinatorv1.CoordinatorService_AnswerSandboxClient, error) {
			opened <- ticket.CallId + " at " + ticket.OwnerCoordinatorId
			return nil, errors.New("the test answers no call")
		},
		taken: map[string]time.Time{},
	}
	ctx, cancel := context.WithCancel(t.Context())
	a.start(ctx)
	a.answer([]*coordinatorv1.SandboxTicket{{CallId: "call-1", OwnerCoordinatorId: "coord-1"}})
	a.answer([]*coordinatorv1.SandboxTicket{
		{CallId: "call-1", OwnerCoordinatorId: "coord-2"},
		{CallId: "call-2", OwnerCoordinatorId: "coord-2"},
	})
	cancel()
	a.stop()
	close(opened)

	var got []string
	for call := range opened {
		got = append(got, call)
	}
	assert.ElementsMatch(t, []string{"call-1 at coord-1", "call-2 at coord-2"}, got)
}

// What the server sends after the action, as input typed while a shell
// ends, does not keep the call from its end.
func TestSandboxCallEndsAfterLateRequest(t *testing.T) {
	t.Parallel()
	stream := &answerStream{
		requests: []*coordinatorv1.SandboxRequest{
			{Kind: &coordinatorv1.SandboxRequest_Action{Action: &coordinatorv1.SandboxAction{
				Operation: coordinatorv1.SandboxOperation_SANDBOX_OPERATION_LIST,
			}}},
			{Kind: &coordinatorv1.SandboxRequest_Input{Input: []byte("x")}},
		},
		closed: make(chan struct{}),
	}
	a := &sandboxAnswerer{
		workerID: "worker-1",
		host:     emptyHost{},
		open: func(context.Context, *coordinatorv1.SandboxTicket) (coordinatorv1.CoordinatorService_AnswerSandboxClient, error) {
			return stream, nil
		},
	}
	ended := make(chan error, 1)
	go func() { ended <- a.take(t.Context(), &coordinatorv1.SandboxTicket{CallId: "call-1"}) }()
	select {
	case err := <-ended:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the call did not end")
	}
}

// answerStream is the stream of a call as the coordinator serves it: it
// gives requests, and ends once the worker sent its last reply.
type answerStream struct {
	grpc.ClientStream
	requests []*coordinatorv1.SandboxRequest
	closed   chan struct{}
}

func (s *answerStream) Send(*coordinatorv1.SandboxReply) error { return nil }

func (s *answerStream) Recv() (*coordinatorv1.SandboxRequest, error) {
	if len(s.requests) > 0 {
		request := s.requests[0]
		s.requests = s.requests[1:]
		return request, nil
	}
	<-s.closed
	return nil, io.EOF
}

func (s *answerStream) CloseSend() error {
	close(s.closed)
	return nil
}

// emptyHost is a host without sandboxes.
type emptyHost struct{ SandboxHost }

func (emptyHost) List(context.Context) ([]storage.Info, error) { return nil, nil }
