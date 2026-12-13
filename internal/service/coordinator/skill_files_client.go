// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// SkillFilesClient opens the stream of the files of one skill. The client
// that New returns implements it.
type SkillFilesClient interface {
	// FetchSkillFiles opens the stream on owner, the coordinator that owns
	// the attempt, or on any healthy coordinator when owner is empty.
	FetchSkillFiles(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.FetchSkillFilesRequest) (coordinatorv1.CoordinatorService_FetchSkillFilesClient, error)
}

var _ SkillFilesClient = (*clientImpl)(nil)

func (cli *clientImpl) FetchSkillFiles(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.FetchSkillFilesRequest) (coordinatorv1.CoordinatorService_FetchSkillFilesClient, error) {
	// A message above one chunk fails before it is decoded.
	limit := grpc.MaxCallRecvMsgSize(skillChunkMessageBytes)
	if !completeCoordinatorOwner(owner) {
		return openStreamWithFailover(cli, ctx, "skill files", func(ctx context.Context, client *client) (coordinatorv1.CoordinatorService_FetchSkillFilesClient, error) {
			return client.client.FetchSkillFiles(ctx, req, limit)
		})
	}
	var stream coordinatorv1.CoordinatorService_FetchSkillFilesClient
	err := cli.callOwner(ctx, owner, true, func(ctx context.Context, _ serviceregistry.HostInfo, client *client) error {
		var callErr error
		stream, callErr = client.client.FetchSkillFiles(ctx, req, limit)
		return callErr
	})
	if err != nil {
		return nil, err
	}
	return stream, nil
}

// NewSkillFiles returns the source of the skill files of a run on a worker:
// each skill comes over its own stream from the coordinator. run and
// claimToken prove the attempt that asks for them.
func NewSkillFiles(client SkillFilesClient, owner serviceregistry.HostInfo, run WorkerAttempt, claimToken string) runctx.SkillFiles {
	return &skillFiles{client: client, owner: owner, run: run, claimToken: claimToken, timeout: skillTransferTimeout}
}

type skillFiles struct {
	client     SkillFilesClient
	owner      serviceregistry.HostInfo
	run        WorkerAttempt
	claimToken string
	// timeout bounds the transfer of one skill.
	timeout time.Duration
}

// ReadSkill passes each file that the stream carries to file as it arrives.
// It checks the framing of the stream alone: the caller checks the paths,
// the sizes and the version. A transfer that outlasts its timeout fails.
func (s *skillFiles) ReadSkill(ctx context.Context, dagName, stepName string, entry ir.SkillEntry, file func(rel string, size int64, content io.Reader) error) error {
	transferCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	err := s.read(transferCtx, dagName, stepName, entry, file)
	if err != nil && ctx.Err() == nil && errors.Is(transferCtx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("skill %q: the coordinator did not send the files within %s", entry.Name, s.timeout)
	}
	return err
}

func (s *skillFiles) read(ctx context.Context, dagName, stepName string, entry ir.SkillEntry, file func(rel string, size int64, content io.Reader) error) error {
	stream, err := s.client.FetchSkillFiles(ctx, s.owner, &coordinatorv1.FetchSkillFilesRequest{
		WorkerId: s.run.WorkerID, AttemptKey: s.run.AttemptKey, AttemptId: s.run.AttemptID, ClaimToken: s.claimToken,
		DagName: dagName, StepName: stepName, SkillName: entry.Name, SkillHash: entry.Hash,
	})
	if err != nil {
		return skillFilesError(entry.Name, err)
	}
	for {
		head, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return skillFilesError(entry.Name, err)
		}
		content, err := newSkillContent(stream, head)
		if err != nil {
			return fmt.Errorf("skill %q: %w", entry.Name, err)
		}
		if err := file(head.GetPath(), head.GetSize(), content); err != nil {
			return err
		}
		if !content.done() {
			return fmt.Errorf("skill %q: file %s: the mount did not read the whole file", entry.Name, head.GetPath())
		}
	}
}

var (
	errSkillChunkWithoutPath = errors.New("the coordinator sent the content of a file before its path")
	errSkillFileShort        = errors.New("the coordinator ended the file before its size")
	errSkillFileLong         = errors.New("the coordinator sent more of the file than its size")
	errSkillChunkLarge       = errors.New("the coordinator sent a chunk above its size limit")
)

// skillContent reads the content of one file from the chunks of a stream:
// the data of the chunk that starts it, then that of the chunks without a
// path that follow, until the file has its size.
type skillContent struct {
	stream coordinatorv1.CoordinatorService_FetchSkillFilesClient
	data   []byte
	// left is the size of the content that is still to come over the stream.
	left int64
}

func newSkillContent(stream coordinatorv1.CoordinatorService_FetchSkillFilesClient, head *coordinatorv1.SkillFileChunk) (*skillContent, error) {
	switch {
	case head.GetPath() == "":
		return nil, errSkillChunkWithoutPath
	case len(head.GetData()) > skillChunkBytes:
		return nil, errSkillChunkLarge
	case head.GetSize() < int64(len(head.GetData())):
		return nil, errSkillFileLong
	}
	return &skillContent{stream: stream, data: head.GetData(), left: head.GetSize() - int64(len(head.GetData()))}, nil
}

func (c *skillContent) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		if c.left == 0 {
			return 0, io.EOF
		}
		chunk, err := c.stream.Recv()
		switch {
		case errors.Is(err, io.EOF):
			return 0, errSkillFileShort
		case err != nil:
			return 0, err
		case chunk.GetPath() != "" || len(chunk.GetData()) == 0:
			return 0, errSkillFileShort
		case len(chunk.GetData()) > skillChunkBytes:
			return 0, errSkillChunkLarge
		case int64(len(chunk.GetData())) > c.left:
			return 0, errSkillFileLong
		}
		c.data = chunk.GetData()
		c.left -= int64(len(c.data))
	}
	n := copy(p, c.data)
	c.data = c.data[n:]
	return n, nil
}

// done reports whether the whole content was read.
func (c *skillContent) done() bool { return len(c.data) == 0 && c.left == 0 }

// skillFilesError tells why the coordinator did not send the files of the
// skill name. An older coordinator does not know the call.
func skillFilesError(name string, err error) error {
	st, ok := status.FromError(err)
	switch {
	case !ok:
		return fmt.Errorf("skill %q: %w", name, err)
	case st.Code() == codes.Unimplemented:
		return fmt.Errorf("skill %q: the coordinator cannot send the files of a skill to a worker; upgrade the coordinator", name)
	case strings.Contains(st.Message(), strconv.Quote(name)):
		return errors.New(st.Message())
	}
	return fmt.Errorf("skill %q: %s", name, st.Message())
}
