// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"bytes"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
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

// callStream is the stream of a call of the server whose worker sends
// replies, and then ends.
type callStream struct {
	grpc.ClientStream
	replies []*coordinatorv1.SandboxReply
}

func (s *callStream) Send(*coordinatorv1.SandboxRequest) error { return nil }

func (s *callStream) Recv() (*coordinatorv1.SandboxReply, error) {
	if len(s.replies) == 0 {
		return nil, io.EOF
	}
	reply := s.replies[0]
	s.replies = s.replies[1:]
	return reply, nil
}
