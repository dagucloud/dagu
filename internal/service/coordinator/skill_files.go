// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"slices"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/skill"
	"github.com/dagucloud/dagu/v2/internal/spec"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Spec 091, "The contract": a step on a worker gets every file of each skill
// that it names, as the skills directory of the run's namespace holds it now.
// The coordinator serves a skill only while the attempt runs, to a step of
// the attempt's DAG or of a local DAG of its file that names it, after the
// identity checks of the model relay, and runs them again while it sends.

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
	// maxSkillFetchesPerAttempt bounds how many times one attempt gets each
	// version of a skill. The worker keeps the files of a version for the
	// attempt, so it fetches each once, and again only after a transfer that
	// failed.
	maxSkillFetchesPerAttempt = 3
	// maxHeldSkillVersions bounds the versions of a skill that one request
	// names as held by the worker.
	maxHeldSkillVersions = 64
	// maxSkillLedgers bounds the attempts whose transfers the coordinator
	// counts. A full ledger refuses a new attempt.
	maxSkillLedgers = 1024
	// maxSkillReclaimChecks bounds the leases that one call reads to find an
	// attempt that has ended in a full ledger.
	maxSkillReclaimChecks = 8
)

// errSkillLedgerFull refuses the first transfer of an attempt while the
// ledger counts maxSkillLedgers attempts that their leases still authorize.
var errSkillLedgerFull = status.Errorf(codes.ResourceExhausted, "%s: the coordinator counts the transfers of %d attempts already", skillFilesDenied, maxSkillLedgers)

// skillTransfer is an authorized transfer of the files of one skill, which
// store read. Its skill is nil when the caller holds the version already,
// which held names.
type skillTransfer struct {
	id      relayIdentity
	attempt dagrun.Attempt
	store   *skill.RootStore
	skill   *skill.Skill
	held    string
}

// FetchSkillFiles sends every file of a skill that a step of the caller's
// attempt names, as the skills directory of the run's namespace holds it now.
// When the skill has a version that the caller holds, it sends no file and
// names that version.
func (h *Handler) FetchSkillFiles(req *coordinatorv1.FetchSkillFilesRequest, stream coordinatorv1.CoordinatorService_FetchSkillFilesServer) error {
	ctx, cancel := context.WithTimeout(stream.Context(), skillTransferTimeout)
	defer cancel()
	t, release, err := h.authorizeSkillFiles(ctx, req)
	if err != nil {
		return err
	}
	defer release()
	defer func() { _ = t.store.Close() }()
	if t.skill == nil {
		// The answer tells which version is live, so it comes after a check
		// too.
		if err := h.recheckSkillFiles(ctx, t); err != nil {
			return err
		}
		return stream.Send(&coordinatorv1.SkillFileChunk{HeldHash: t.held})
	}
	interval := h.relayRecheckInterval
	if interval <= 0 {
		interval = defaultRelayRecheckInterval
	}
	// The first chunk comes after a check, however long the preparation took.
	var checked time.Time
	var buf []byte
	for _, file := range t.skill.Files {
		if buf, err = stageSkillFile(t.store, t.skill, file, buf); err != nil {
			// The cause can name a folder of the coordinator, so only the log
			// has it.
			logger.Warn(ctx, "Skill file cannot be sent to a worker", tag.Name(t.skill.Name), tag.Path(file.Path), tag.Error(err))
			return status.Errorf(codes.FailedPrecondition, "skill %q changed while the coordinator sent its file %s", t.skill.Name, file.Path)
		}
		chunk := &coordinatorv1.SkillFileChunk{Path: file.Path, Size: file.Size, Executable: file.Executable}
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
// for the caller, checks that a step of the attempt's DAG names the skill,
// reads the skill from the skills directory of the run's namespace, and
// counts the transfer of its version against the budget of the attempt. A
// refusal is a gRPC error. The caller calls the returned func once the
// transfer ends.
func (h *Handler) authorizeSkillFiles(ctx context.Context, req *coordinatorv1.FetchSkillFilesRequest) (*skillTransfer, func(), error) {
	if req.GetStepName() == "" || req.GetSkillName() == "" {
		return nil, nil, status.Error(codes.InvalidArgument, "step_name and skill_name are required")
	}
	versions, err := heldVersions(req.GetSkillHashes())
	if err != nil {
		return nil, nil, err
	}
	held := heldSkill{versions: versions, executeBits: req.GetExecuteBitVersions()}
	id := relayIdentity{
		workerID: req.GetWorkerId(), attemptKey: req.GetAttemptKey(), attemptID: req.GetAttemptId(),
		claimToken: req.GetClaimToken(), dagName: req.GetDagName(), stepName: req.GetStepName(),
	}
	lease, err := h.dispatchLease(ctx, id, skillFilesDenied)
	if err != nil {
		return nil, nil, err
	}
	if ctx, err = h.inNamespace(ctx, lease.Namespace); err != nil {
		return nil, nil, err
	}
	if h.stores(ctx).SkillsDir == "" {
		return nil, nil, status.Error(codes.FailedPrecondition, "the coordinator has no skills directory for the run's namespace")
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
	var t *skillTransfer
	// A transfer that a check refuses, or panics on, ends here.
	defer func() {
		if t == nil {
			release()
		}
	}()
	if t, err = h.authorizeSkill(ctx, id, lease, req.GetSkillName(), held); err != nil {
		return nil, nil, err
	}
	return t, release, nil
}

// authorizeSkill runs the checks of authorizeSkillFiles that read the
// attempt, its DAG and the skill. held names the versions that the caller
// holds.
func (h *Handler) authorizeSkill(ctx context.Context, id relayIdentity, lease *dispatch.DAGRunLease, name string, held heldSkill) (*skillTransfer, error) {
	attempt, err := h.authorizedAttempt(ctx, lease, skillFilesDenied)
	if err != nil {
		return nil, err
	}
	if _, err := relayAttemptStatus(ctx, attempt, skillFilesDenied); err != nil {
		return nil, err
	}
	dag, err := h.authorizedDAG(ctx, attempt, "", skillFilesDenied)
	if err != nil {
		return nil, err
	}
	// The status of the attempt tells nothing of a step of a child DAG in
	// the worker's process, so the attempt alone must be live. A child DAG
	// of another file is not in the DAG that the coordinator holds.
	stepDAG := dag
	if id.dagName != "" && id.dagName != dag.Name {
		if stepDAG = localDAGByName(dag, id.dagName); stepDAG == nil {
			return nil, status.Errorf(codes.PermissionDenied,
				"%s: the DAG %q of the attempt has no local DAG %q; only a step of the DAG of the attempt or of a DAG of its file gets skill files",
				skillFilesDenied, dag.Name, id.dagName)
		}
	}
	// The skill comes from the DAG that the coordinator holds: a request gets
	// no other skill of the namespace.
	if !spec.StepNamesSkill(stepDAG, id.stepName, name) {
		return nil, status.Errorf(codes.PermissionDenied, "%s: the step %q of the DAG %q does not name the skill %q",
			skillFilesDenied, id.stepName, stepDAG.Name, name)
	}
	store, err := namespaceSkills(h.stores(ctx).SkillsDir, name)
	if err != nil {
		return nil, err
	}
	t, err := h.readSkill(ctx, id, store, name, held)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	t.attempt = attempt
	return t, nil
}

// readSkill reads the skill name from store and counts its transfer, unless
// the caller holds its version. The transfer holds store.
func (h *Handler) readSkill(ctx context.Context, id relayIdentity, store *skill.RootStore, name string, held heldSkill) (*skillTransfer, error) {
	sk, err := store.ReadValid(ctx, name)
	if err != nil {
		if ctx.Err() != nil {
			return nil, status.FromContextError(ctx.Err()).Err()
		}
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}
	t := &skillTransfer{id: id, store: store}
	version := sk.Hash
	if held.executeBits {
		version = skillVersion(sk.Hash, executablePaths(sk))
	}
	if slices.Contains(held.versions, version) {
		t.held = version
		return t, nil
	}
	if !h.skillTransfers.fetch(id.attemptKey, name+"@"+version) {
		return nil, status.Errorf(codes.ResourceExhausted, "%s: the attempt got the version %s of the skill %q %d times already",
			skillFilesDenied, version, name, maxSkillFetchesPerAttempt)
	}
	t.skill = sk
	return t, nil
}

// heldSkill names the versions of a skill that a worker holds.
type heldSkill struct {
	versions []string
	// executeBits is true when a version also names the files with an
	// execute bit. A worker of an earlier release names a version by its
	// hash alone, and never gets an execute bit.
	executeBits bool
}

// skillVersion identifies a version of a skill in a transfer: hash, which
// covers the paths and bytes of its files, and the paths of the files with
// an execute bit. A version without such a file is its hash.
func skillVersion(hash string, executable []string) string {
	if len(executable) == 0 {
		return hash
	}
	digest := sha256.New()
	_, _ = io.WriteString(digest, hash)
	for _, rel := range slices.Sorted(slices.Values(executable)) {
		_, _ = io.WriteString(digest, "\x00"+rel)
	}
	return hex.EncodeToString(digest.Sum(nil))
}

// executablePaths returns the paths of the files of sk with an execute bit.
func executablePaths(sk *skill.Skill) []string {
	var paths []string
	for _, file := range sk.Files {
		if file.Executable {
			paths = append(paths, file.Path)
		}
	}
	return paths
}

// heldVersions returns the versions that skill_hashes names: raw SHA-256
// digests, concatenated, at most maxHeldSkillVersions.
func heldVersions(raw []byte) ([]string, error) {
	if len(raw)%sha256.Size != 0 || len(raw) > maxHeldSkillVersions*sha256.Size {
		return nil, status.Errorf(codes.InvalidArgument,
			"skill_hashes must hold whole SHA-256 digests, at most %d", maxHeldSkillVersions)
	}
	held := make([]string, 0, len(raw)/sha256.Size)
	for digest := range slices.Chunk(raw, sha256.Size) {
		held = append(held, hex.EncodeToString(digest))
	}
	return held, nil
}

// namespaceSkills opens the skills directory dir of the run's namespace. Every
// read of a skill stays inside it, and a dir that is a link is refused, so
// a namespace never reads the skills of another.
func namespaceSkills(dir, name string) (*skill.RootStore, error) {
	store, err := skill.OpenRootStore(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, status.Errorf(codes.FailedPrecondition, "skill %q no longer exists in the skills directory", name)
	case errors.Is(err, skill.ErrLinkedDir):
		return nil, status.Errorf(codes.FailedPrecondition, "skill %q: the skills directory of the run's namespace is a symbolic link", name)
	case err != nil:
		return nil, status.Errorf(codes.FailedPrecondition, "skill %q: the skills directory of the run's namespace cannot be read", name)
	}
	return store, nil
}

// recheckSkillFiles runs the identity checks 1 to 3 again for an open
// transfer, with the attempt that it opened with.
func (h *Handler) recheckSkillFiles(ctx context.Context, t *skillTransfer) error {
	if _, err := h.dispatchLease(ctx, t.id, skillFilesDenied); err != nil {
		return err
	}
	_, err := relayAttemptStatus(ctx, t.attempt, skillFilesDenied)
	return err
}

// stageSkillFile reads the whole file into buf, so no byte of a file that no
// longer has the recorded SHA-256 is sent. A valid skill has no file above
// skill.MaxFileBytes.
func stageSkillFile(store *skill.RootStore, sk *skill.Skill, file skill.File, buf []byte) ([]byte, error) {
	src, err := store.Open(sk, file.Path)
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

// reclaimSkillLedger forgets up to maxSkillReclaimChecks attempts without
// an open transfer that have ended for good: the coordinator removes the
// lease of an attempt when it ends, while a stale lease can still be
// renewed.
func (h *Handler) reclaimSkillLedger(ctx context.Context) {
	for _, key := range h.skillTransfers.idle(maxSkillReclaimChecks) {
		if _, err := h.dagRunLeaseStore.Get(ctx, key); errors.Is(err, dispatch.ErrDAGRunLeaseNotFound) {
			h.skillTransfers.forget(key)
		}
	}
}

// skillTransfers counts the transfers of skill files of each attempt.
type skillTransfers struct {
	mu       sync.Mutex
	attempts map[string]*attemptTransfers
}

// attemptTransfers are the open transfers of one attempt, and how many times
// it got each version of a skill.
type attemptTransfers struct {
	open    int
	fetches map[string]int
}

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
		a = &attemptTransfers{fetches: make(map[string]int)}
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

// idle returns up to n attempts that have no open transfer, in no
// particular order.
func (t *skillTransfers) idle(n int) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var keys []string
	for key, a := range t.attempts {
		if len(keys) == n {
			break
		}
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

// fetch counts a transfer of the version key of a skill for the attempt,
// unless the attempt got it maxSkillFetchesPerAttempt times already. The
// attempt has a transfer open, so the ledger keeps it.
func (t *skillTransfers) fetch(attemptKey, version string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	a := t.attempts[attemptKey]
	if a.fetches[version] >= maxSkillFetchesPerAttempt {
		return false
	}
	a.fetches[version]++
	return true
}
