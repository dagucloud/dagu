// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"io"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/skill"
	"github.com/dagucloud/dagu/v2/internal/spec"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Spec 092, "agent.run on a worker": a step on a worker gets every file of
// the version of each skill that it names. The coordinator serves a skill
// only to an attempt whose DAG names it at that version, after the identity
// checks of the model relay.

const (
	skillFilesDenied = "skill files access denied"
	// skillChunkBytes is the largest content of a file in one message.
	skillChunkBytes = 64 << 10
)

// FetchSkillFiles sends every file of the version of a skill that a step of
// the caller's attempt names.
func (h *Handler) FetchSkillFiles(req *coordinatorv1.FetchSkillFilesRequest, stream coordinatorv1.CoordinatorService_FetchSkillFilesServer) error {
	ctx := stream.Context()
	sk, err := h.authorizeSkillFiles(ctx, req)
	if err != nil {
		return err
	}
	buf := make([]byte, skillChunkBytes)
	for _, file := range sk.Files {
		if err := sendSkillFile(ctx, stream, sk, file, buf); err != nil {
			return err
		}
	}
	return nil
}

// authorizeSkillFiles runs the identity checks 1 to 4 of the model relay for
// the caller, checks that the step names the skill at the version that the
// request names, and reads that version. A refusal is a gRPC error.
func (h *Handler) authorizeSkillFiles(ctx context.Context, req *coordinatorv1.FetchSkillFilesRequest) (*skill.Skill, error) {
	name, hash := req.GetSkillName(), req.GetSkillHash()
	if req.GetStepName() == "" || name == "" || hash == "" {
		return nil, status.Error(codes.InvalidArgument, "step_name, skill_name and skill_hash are required")
	}
	if h.skillsDir == "" {
		return nil, status.Error(codes.FailedPrecondition, "the coordinator has no skills directory")
	}
	id := relayIdentity{
		workerID: req.GetWorkerId(), attemptKey: req.GetAttemptKey(), attemptID: req.GetAttemptId(),
		claimToken: req.GetClaimToken(), dagName: req.GetDagName(), stepName: req.GetStepName(),
	}
	lease, err := h.relayLease(ctx, id, skillFilesDenied, "skills")
	if err != nil {
		return nil, err
	}
	attempt, err := h.authorizedAttempt(ctx, lease, skillFilesDenied)
	if err != nil {
		return nil, err
	}
	runStatus, err := relayAttemptStatus(ctx, attempt, skillFilesDenied)
	if err != nil {
		return nil, err
	}
	dag, err := h.authorizedDAG(ctx, attempt, id.dagName, skillFilesDenied)
	if err != nil {
		return nil, err
	}
	if err := relayStepLive(dag, runStatus, id.stepName, skillFilesDenied); err != nil {
		return nil, err
	}
	// The skill and its version come from the DAG that the coordinator holds:
	// a request gets no other skill of the project.
	if !spec.StepNamesSkill(dag, id.stepName, name, hash) {
		return nil, status.Errorf(codes.PermissionDenied, "%s: the step %q of the DAG %q does not name the version %s of the skill %q",
			skillFilesDenied, id.stepName, dag.Name, hash, name)
	}
	sk, err := skill.NewStore(h.skillsDir).ReadVersion(ctx, name, hash)
	if err != nil {
		if ctx.Err() != nil {
			return nil, status.FromContextError(ctx.Err()).Err()
		}
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}
	return sk, nil
}

// sendSkillFile sends the content of file, with the bytes that its hash
// covers, in chunks of buf's size. The first chunk names the file.
func sendSkillFile(ctx context.Context, stream coordinatorv1.CoordinatorService_FetchSkillFilesServer, sk *skill.Skill, file skill.File, buf []byte) error {
	// The cause can name a folder of the coordinator, so only the log has it.
	changed := func(err error) error {
		logger.Warn(ctx, "Skill file cannot be sent to a worker", tag.Name(sk.Name), tag.Path(file.Path), tag.Error(err))
		return status.Errorf(codes.FailedPrecondition, "skill %q changed while the coordinator sent its file %s", sk.Name, file.Path)
	}
	src, err := sk.Open(file.Path)
	if err != nil {
		return changed(err)
	}
	defer func() { _ = src.Close() }()
	chunk := &coordinatorv1.SkillFileChunk{Path: file.Path, Size: file.Size}
	for left := file.Size; ; {
		n, err := io.ReadFull(src, buf[:min(int64(len(buf)), left)])
		if err != nil {
			return changed(err)
		}
		chunk.Data = buf[:n]
		if err := stream.Send(chunk); err != nil {
			return err
		}
		if left -= int64(n); left == 0 {
			return nil
		}
		chunk = &coordinatorv1.SkillFileChunk{}
	}
}
