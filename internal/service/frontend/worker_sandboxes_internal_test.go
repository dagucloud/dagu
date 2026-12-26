// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"bytes"
	"cmp"
	"context"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// A worker sends the notes of the start of a shell, such as the download of
// an agent CLI, and can send the first output of the shell, before it says
// that the shell runs. The terminal gets both, and the shell starts. Notes
// of the sandbox reach the terminal while the shell runs too.
func TestWorkerShellEarlyReplies(t *testing.T) {
	t.Parallel()
	stream := &callStream{replies: []*coordinatorv1.SandboxReply{
		{Kind: &coordinatorv1.SandboxReply_Note{Note: []byte("Downloading claude\n")}},
		{Kind: &coordinatorv1.SandboxReply_Output{Output: []byte("$ ")}},
		{Kind: &coordinatorv1.SandboxReply_Started{Started: &coordinatorv1.SandboxDone{}}},
		{Kind: &coordinatorv1.SandboxReply_Note{Note: []byte("The sandbox reached its memory limit\n")}},
		{Kind: &coordinatorv1.SandboxReply_Exit{Exit: &coordinatorv1.SandboxExit{}}},
	}}
	var log, stdout bytes.Buffer
	box := &workerShellSandbox{
		host:   &workerSandboxHost{worker: "gpu-1"},
		stream: stream,
		cancel: func() {},
		log:    &log,
	}
	stdin, _ := io.Pipe()
	shell, err := box.StartShell(t.Context(), nil, guest.TerminalSize{Rows: 24, Cols: 80}, stdin, &stdout)
	require.NoError(t, err)
	require.NoError(t, shell.Wait())
	require.NoError(t, box.Close())
	assert.Equal(t, "Downloading claude\nThe sandbox reached its memory limit\n", log.String())
	assert.Equal(t, "$ ", stdout.String())
}

// A call to the sandboxes of a worker that fails, before the worker took it
// or after, names the worker but not the cause: the sandbox pages show the
// error to anyone who sees a namespace, and the cause can name the address
// of a coordinator. A stop whose call breaks after the sandbox agreed has an
// end whose answer is lost.
func TestWorkerSandboxCallFailures(t *testing.T) {
	t.Parallel()
	refused := status.Error(codes.Unavailable, `connection error: desc = "transport: Error while dialing: dial tcp 10.0.0.7:50055: connect: connection refused"`)

	notCalled := &workerSandboxHost{coordinator: callingCoordinator{err: refused}, worker: "gpu-1"}
	_, err := notCalled.List(t.Context())
	require.ErrorIs(t, err, apiv1.ErrSandboxCallFailed)
	assert.EqualError(t, err, "the server could not call the worker gpu-1")

	lost := &workerSandboxHost{coordinator: callingCoordinator{stream: &callStream{err: refused}}, worker: "gpu-1"}
	_, err = lost.Stop(t.Context(), storage.Namespace{Name: "default"}, "dev")
	require.ErrorIs(t, err, apiv1.ErrSandboxAnswerLost)
	assert.EqualError(t, err, "lost the answer of the worker gpu-1")

	agreed := &workerSandboxHost{coordinator: callingCoordinator{stream: &callStream{
		replies: []*coordinatorv1.SandboxReply{{Kind: &coordinatorv1.SandboxReply_Stopping{Stopping: &coordinatorv1.SandboxDone{}}}},
		err:     refused,
	}}, worker: "gpu-1"}
	ending, err := agreed.Stop(t.Context(), storage.Namespace{Name: "default"}, "dev")
	require.NoError(t, err)
	err = ending.Wait(t.Context())
	require.ErrorIs(t, err, apiv1.ErrSandboxAnswerLost)
	assert.EqualError(t, err, "lost the answer of the worker gpu-1")
}

// callingCoordinator is a client of the coordinators whose CallSandbox
// returns stream and err.
type callingCoordinator struct {
	coordinator.Client
	stream coordinatorv1.CoordinatorService_CallSandboxClient
	err    error
}

func (c callingCoordinator) CallSandbox(context.Context, *coordinatorv1.SandboxCall) (coordinatorv1.CoordinatorService_CallSandboxClient, error) {
	return c.stream, c.err
}

// callStream is the stream of a call of the server whose worker sends
// replies, and then ends with err, or with io.EOF when err is nil.
type callStream struct {
	grpc.ClientStream
	replies []*coordinatorv1.SandboxReply
	err     error
}

func (s *callStream) Send(*coordinatorv1.SandboxRequest) error { return nil }

func (s *callStream) Recv() (*coordinatorv1.SandboxReply, error) {
	if len(s.replies) == 0 {
		return nil, cmp.Or(s.err, io.EOF)
	}
	reply := s.replies[0]
	s.replies = s.replies[1:]
	return reply, nil
}
