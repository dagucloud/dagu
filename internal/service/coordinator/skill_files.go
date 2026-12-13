// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/skill"
	"github.com/dagucloud/dagu/v2/internal/spec"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Spec 092, "agent.run on a worker": a step on a worker gets every file of
// the version of each skill that it names. The coordinator serves a skill
// only to a step of the dispatched attempt's own DAG that names it at that
// version, after the identity checks of the model relay, and runs them
// again while it sends.

const (
	skillFilesDenied = "skill files access denied"
	// skillChunkBytes is the largest content of a file in one message, and
	// skillChunkMessageBytes the largest message, with its path and size.
	skillChunkBytes        = 64 << 10
	skillChunkMessageBytes = skillChunkBytes + skill.MaxPathLength + 64
	// skillTransferTimeout bounds the transfer of one skill, on both sides.
	skillTransferTimeout = 5 * time.Minute
	// maxSkillStreamsPerAttempt bounds the open transfers of one attempt.
	maxSkillStreamsPerAttempt = 4
	// maxSkillFetchesPerStep bounds how many times a step of one attempt gets
	// each of its skills, whatever its retry and repeat policies allow.
	maxSkillFetchesPerStep = 8
	// maxSkillLedgers bounds the attempts whose transfers the coordinator
	// counts. A full ledger refuses a new attempt.
	maxSkillLedgers = 1024
)

// errSkillLedgerFull refuses the first transfer of an attempt while the
// ledger counts maxSkillLedgers attempts that their leases still authorize.
var errSkillLedgerFull = status.Errorf(codes.ResourceExhausted, "%s: the coordinator counts the transfers of %d attempts already", skillFilesDenied, maxSkillLedgers)

// skillTransfer is an authorized transfer of the files of one skill.
type skillTransfer struct {
	id      relayIdentity
	attempt dagrun.Attempt
	dag     *ir.DAG
	skill   *skill.Skill
}

// FetchSkillFiles sends every file of the version of a skill that a step of
// the caller's attempt names.
func (h *Handler) FetchSkillFiles(req *coordinatorv1.FetchSkillFilesRequest, stream coordinatorv1.CoordinatorService_FetchSkillFilesServer) error {
	ctx, cancel := context.WithTimeout(stream.Context(), skillTransferTimeout)
	defer cancel()
	t, release, err := h.authorizeSkillFiles(ctx, req)
	if release != nil {
		defer release()
	}
	if err != nil {
		return err
	}
	interval := h.relayRecheckInterval
	if interval <= 0 {
		interval = defaultRelayRecheckInterval
	}
	// The first chunk comes after a check, however long the preparation took.
	var checked time.Time
	var buf []byte
	for _, file := range t.skill.Files {
		if buf, err = stageSkillFile(t.skill, file, buf); err != nil {
			// The cause can name a folder of the coordinator, so only the log
			// has it.
			logger.Warn(ctx, "Skill file cannot be sent to a worker", tag.Name(t.skill.Name), tag.Path(file.Path), tag.Error(err))
			return status.Errorf(codes.FailedPrecondition, "skill %q changed while the coordinator sent its file %s", t.skill.Name, file.Path)
		}
		chunk := &coordinatorv1.SkillFileChunk{Path: file.Path, Size: file.Size}
		for sent := 0; ; {
			if time.Since(checked) >= interval {
				if err := h.recheckSkillFiles(ctx, t); err != nil {
					return err
				}
				checked = time.Now()
			}
			n := min(len(buf)-sent, skillChunkBytes)
			chunk.Data = buf[sent : sent+n]
			if err := h.sendSkillChunk(ctx, stream, chunk, t, interval); err != nil {
				return err
			}
			if sent += n; sent == len(buf) {
				break
			}
			chunk = &coordinatorv1.SkillFileChunk{}
		}
	}
	return nil
}

// authorizeSkillFiles runs the identity checks 1 to 3 of the model relay
// for the caller, checks that a step of the attempt's own DAG names the
// skill at the version that the request names, counts the transfer against
// the budget of the attempt, and reads that version. A refusal is a gRPC
// error. The caller calls the returned func, when not nil, once the
// transfer ends.
func (h *Handler) authorizeSkillFiles(ctx context.Context, req *coordinatorv1.FetchSkillFilesRequest) (*skillTransfer, func(), error) {
	if req.GetStepName() == "" || req.GetSkillName() == "" || req.GetSkillHash() == "" {
		return nil, nil, status.Error(codes.InvalidArgument, "step_name, skill_name and skill_hash are required")
	}
	if h.skillsDir == "" {
		return nil, nil, status.Error(codes.FailedPrecondition, "the coordinator has no skills directory")
	}
	id := relayIdentity{
		workerID: req.GetWorkerId(), attemptKey: req.GetAttemptKey(), attemptID: req.GetAttemptId(),
		claimToken: req.GetClaimToken(), dagName: req.GetDagName(), stepName: req.GetStepName(),
	}
	lease, err := h.relayLease(ctx, id, skillFilesDenied, "skills")
	if err != nil {
		return nil, nil, err
	}
	// The count of open transfers comes before the reads of the attempt and
	// of the skill, which a refused transfer does not need.
	release, err := h.skillTransfers.open(id.attemptKey)
	if errors.Is(err, errSkillLedgerFull) {
		h.reclaimSkillLedger(ctx)
		release, err = h.skillTransfers.open(id.attemptKey)
	}
	if err != nil {
		return nil, nil, err
	}
	t, err := h.authorizeSkillVersion(ctx, id, lease, req.GetSkillName(), req.GetSkillHash())
	return t, release, err
}

// authorizeSkillVersion runs the checks of authorizeSkillFiles that read the
// attempt, its DAG and the skill.
func (h *Handler) authorizeSkillVersion(ctx context.Context, id relayIdentity, lease *dispatch.DAGRunLease, name, hash string) (*skillTransfer, error) {
	attempt, err := h.authorizedAttempt(ctx, lease, skillFilesDenied)
	if err != nil {
		return nil, err
	}
	runStatus, err := relayAttemptStatus(ctx, attempt, skillFilesDenied)
	if err != nil {
		return nil, err
	}
	dag, err := h.authorizedDAG(ctx, attempt, "", skillFilesDenied)
	if err != nil {
		return nil, err
	}
	// The status of the attempt tells whether a step of its own DAG is live,
	// and not whether one of a child DAG in the worker's process is.
	if id.dagName != "" && id.dagName != dag.Name {
		return nil, status.Errorf(codes.PermissionDenied,
			"%s: only a step of the DAG %q of the attempt gets skill files; a step of a child DAG that runs in the process of the worker does not yet",
			skillFilesDenied, dag.Name)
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
	// The definition, not a count that the worker reports, sets how many
	// times the step runs.
	limit := spec.StepExecutionLimit(dag, id.stepName)
	if limit == 0 || limit > maxSkillFetchesPerStep {
		limit = maxSkillFetchesPerStep
	}
	if !h.skillTransfers.fetch(id.attemptKey, skillFetch{step: id.stepName, skill: name}, limit) {
		return nil, status.Errorf(codes.ResourceExhausted, "%s: the step %q got the skill %q %d times, as many as its retry and repeat policies allow, at most %d",
			skillFilesDenied, id.stepName, name, limit, maxSkillFetchesPerStep)
	}
	sk, err := skill.NewStore(h.skillsDir).ReadVersion(ctx, name, hash)
	if err != nil {
		if ctx.Err() != nil {
			return nil, status.FromContextError(ctx.Err()).Err()
		}
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}
	return &skillTransfer{id: id, attempt: attempt, dag: dag, skill: sk}, nil
}

// recheckSkillFiles runs the identity checks 1 to 3 again for an open
// transfer, with the attempt and the DAG that it opened with.
func (h *Handler) recheckSkillFiles(ctx context.Context, t *skillTransfer) error {
	if _, err := h.relayLease(ctx, t.id, skillFilesDenied, "skills"); err != nil {
		return err
	}
	runStatus, err := relayAttemptStatus(ctx, t.attempt, skillFilesDenied)
	if err != nil {
		return err
	}
	return relayStepLive(t.dag, runStatus, t.id.stepName, skillFilesDenied)
}

// stageSkillFile reads the whole file into buf, so no byte of a file that no
// longer has the recorded SHA-256 is sent. A valid skill has no file above
// skill.MaxFileBytes.
func stageSkillFile(sk *skill.Skill, file skill.File, buf []byte) ([]byte, error) {
	src, err := sk.Open(file.Path)
	if err != nil {
		return buf, err
	}
	defer func() { _ = src.Close() }()
	buf = slices.Grow(buf[:0], int(file.Size))[:file.Size]
	_, err = io.ReadFull(src, buf)
	return buf, err
}

// sendSkillChunk sends chunk. While a receiver that does not read blocks
// the send, it runs the checks of the transfer again at each interval and
// ends the transfer on a refusal, or on the end of ctx.
func (h *Handler) sendSkillChunk(ctx context.Context, stream coordinatorv1.CoordinatorService_FetchSkillFilesServer, chunk *coordinatorv1.SkillFileChunk, t *skillTransfer, interval time.Duration) error {
	done := make(chan error, 1)
	go func() { done <- stream.Send(chunk) }()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			// The send ends when the handler returns and gRPC closes the
			// stream.
			return status.FromContextError(ctx.Err()).Err()
		case <-ticker.C:
			if err := h.recheckSkillFiles(ctx, t); err != nil {
				return err
			}
		}
	}
}

// reclaimSkillLedger forgets the attempts without an open transfer whose
// lease no longer authorizes them. A lease that cannot be read keeps its
// attempt.
func (h *Handler) reclaimSkillLedger(ctx context.Context) {
	for _, key := range h.skillTransfers.idle() {
		lease, err := h.dagRunLeaseStore.Get(ctx, key)
		switch {
		case errors.Is(err, dispatch.ErrDAGRunLeaseNotFound):
		case err != nil:
			continue
		case lease.IsFresh(time.Now().UTC(), h.staleLeaseThreshold):
			continue
		}
		h.skillTransfers.forget(key)
	}
}

// skillTransfers counts the transfers of skill files of each attempt.
type skillTransfers struct {
	mu       sync.Mutex
	attempts map[string]*attemptTransfers
}

// attemptTransfers are the open transfers of one attempt, and how many times
// each of its steps got each skill.
type attemptTransfers struct {
	open    int
	fetches map[skillFetch]int
}

type skillFetch struct{ step, skill string }

// open counts a new transfer of the attempt. It refuses one beyond
// maxSkillStreamsPerAttempt, and the first of an attempt while the ledger
// is full. The returned func ends the transfer.
func (t *skillTransfers) open(attemptKey string) (func(), error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	a := t.attempts[attemptKey]
	if a == nil {
		if len(t.attempts) >= maxSkillLedgers {
			return nil, errSkillLedgerFull
		}
		if t.attempts == nil {
			t.attempts = make(map[string]*attemptTransfers)
		}
		a = &attemptTransfers{fetches: make(map[skillFetch]int)}
		t.attempts[attemptKey] = a
	}
	if a.open >= maxSkillStreamsPerAttempt {
		return nil, status.Errorf(codes.ResourceExhausted, "%s: the attempt has %d transfers of skill files open",
			skillFilesDenied, maxSkillStreamsPerAttempt)
	}
	a.open++
	return func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		a.open--
	}, nil
}

// idle returns the attempts that have no open transfer.
func (t *skillTransfers) idle() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var keys []string
	for key, a := range t.attempts {
		if a.open == 0 {
			keys = append(keys, key)
		}
	}
	return keys
}

// forget drops the count of the attempt, unless a transfer of it opened
// meanwhile.
func (t *skillTransfers) forget(attemptKey string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if a := t.attempts[attemptKey]; a != nil && a.open == 0 {
		delete(t.attempts, attemptKey)
	}
}

// fetch counts a transfer of f for the attempt, unless the step got the
// skill limit times already. The attempt has a transfer open, so the ledger
// keeps it.
func (t *skillTransfers) fetch(attemptKey string, f skillFetch, limit int) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	a := t.attempts[attemptKey]
	if a.fetches[f] >= limit {
		return false
	}
	a.fetches[f]++
	return true
}
