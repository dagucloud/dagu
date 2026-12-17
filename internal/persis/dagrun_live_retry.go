// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package persis

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

const liveRetryOfferPrefix = "pending/"

var ErrLiveRetryPickupExpired = errors.New(dagrun.LiveRetryPickupTimeout)

func (r *DAGRunRepository) LiveRetryInbox() *LiveRetryInbox {
	if r == nil || r.liveRetries == nil {
		return nil
	}
	return &LiveRetryInbox{records: r.liveRetries, repository: r}
}

// LiveRetryInbox stores requests separately from run history.
type LiveRetryInbox struct {
	records    Collection
	repository *DAGRunRepository
}

func liveRetryPrefix(root ir.DAGRunRef) string {
	if root.Zero() {
		return ""
	}
	return fmt.Sprintf("%x/", sha256.Sum256([]byte(root.Name+"\x00"+root.ID)))
}

func setLiveRetryDeadlines(req *dagrun.LiveRetry) {
	if req.CreatedAt.IsZero() {
		req.CreatedAt = time.Now().UTC()
	}
	if req.PickupDeadline.IsZero() {
		req.PickupDeadline = req.CreatedAt.Add(dagrun.LiveRetryPickupWindow)
	}
	if req.DecisionDeadline.IsZero() {
		req.DecisionDeadline = req.PickupDeadline.Add(dagrun.LiveRetryDecisionWindow)
	}
}

// Create stores a request as given. API callers use Submit for admission.
func (s *LiveRetryInbox) Create(ctx context.Context, req dagrun.LiveRetry) error {
	setLiveRetryDeadlines(&req)
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	key := liveRetryPrefix(req.Root) + req.ID
	if req.State == dagrun.LiveRetryPending {
		// Publish the pointer first. A scan racing creation can miss one
		// tick, but a claim cannot race ahead of the pointer's creation.
		deadline, err := req.PickupDeadline.MarshalJSON()
		if err != nil {
			return err
		}
		if err := s.records.Create(ctx, &Record{ID: liveRetryOfferPrefix + key, Data: deadline}); err != nil {
			return err
		}
	}
	return s.records.Create(ctx, &Record{ID: key, Data: data})
}

func (s *LiveRetryInbox) Get(ctx context.Context, root ir.DAGRunRef, id string) (dagrun.LiveRetry, error) {
	req, _, err := s.read(ctx, liveRetryPrefix(root)+id)
	return req, err
}

func (s *LiveRetryInbox) read(ctx context.Context, key string) (dagrun.LiveRetry, *Record, error) {
	record, err := s.records.Get(ctx, key)
	if err != nil {
		return dagrun.LiveRetry{}, nil, err
	}
	var req dagrun.LiveRetry
	err = json.Unmarshal(record.Data, &req)
	return req, record, err
}

func (s *LiveRetryInbox) Delete(ctx context.Context, root ir.DAGRunRef, id string) error {
	return s.records.Delete(ctx, liveRetryPrefix(root)+id)
}

// Reject changes only an unanswered request, including one whose decision
// deadline elapsed while its owner was deciding.
func (s *LiveRetryInbox) Reject(ctx context.Context, root ir.DAGRunRef, id, worker string, from dagrun.LiveRetryState, reason string) (dagrun.LiveRetry, error) {
	if from != dagrun.LiveRetryPending && from != dagrun.LiveRetryClaimed {
		return dagrun.LiveRetry{}, ErrConflict
	}
	return s.transition(ctx, root, id, worker, "", from, dagrun.LiveRetryRejected, reason, nil, nil)
}

func (s *LiveRetryInbox) Claim(ctx context.Context, root ir.DAGRunRef, id, worker, carrier string) (dagrun.LiveRetry, error) {
	if (worker == "") != (carrier == "") {
		return dagrun.LiveRetry{}, ErrConflict
	}
	return s.transition(ctx, root, id, worker, carrier, dagrun.LiveRetryPending, dagrun.LiveRetryClaimed, "", nil, nil)
}

func (s *LiveRetryInbox) RejectClaim(ctx context.Context, root ir.DAGRunRef, id, worker, carrier, reason string) (dagrun.LiveRetry, error) {
	return s.transition(ctx, root, id, worker, carrier, dagrun.LiveRetryClaimed, dagrun.LiveRetryRejected, reason, nil, nil)
}

func (s *LiveRetryInbox) Confirm(ctx context.Context, root ir.DAGRunRef, id, worker, carrier string) error {
	_, err := s.transition(ctx, root, id, worker, carrier, dagrun.LiveRetryAuthorized, dagrun.LiveRetryAccepted, "", nil, nil)
	return err
}

type liveRetryLock func(dagrun.LiveRetry) (func() error, func(), error)

func (s *LiveRetryInbox) transition(ctx context.Context, root ir.DAGRunRef, id, worker, carrier string, from, to dagrun.LiveRetryState, reason string, check func(dagrun.LiveRetry) error, lock liveRetryLock) (dagrun.LiveRetry, error) {
	key := liveRetryPrefix(root) + id
	req, record, err := s.read(ctx, key)
	if err != nil {
		return dagrun.LiveRetry{}, err
	}
	if req.OwnerWorker != worker || (from != dagrun.LiveRetryPending && (to != dagrun.LiveRetryRejected || carrier != "") && req.CarrierAttemptKey != carrier) {
		return req, ErrConflict
	}
	if req.State == to && req.CarrierAttemptKey == carrier && replayLiveRetryTransition(req, to) {
		if to == dagrun.LiveRetryClaimed {
			_ = s.records.Delete(ctx, liveRetryOfferPrefix+key)
		}
		return req, nil
	}
	if req.State != from {
		return req, ErrConflict
	}
	if to == dagrun.LiveRetryAuthorized && !time.Now().Before(req.DecisionDeadline) {
		return req, errors.New(dagrun.LiveRetryOwnerGone)
	}
	if check != nil {
		if err := check(req); err != nil {
			return req, err
		}
	}
	now := time.Now()
	if to == dagrun.LiveRetryClaimed {
		if !now.Before(req.PickupDeadline) {
			return req, ErrLiveRetryPickupExpired
		}
		req.CarrierAttemptKey = carrier
	}
	if to == dagrun.LiveRetryAuthorized && !now.Before(req.DecisionDeadline) {
		return req, errors.New(dagrun.LiveRetryOwnerGone)
	}
	if err := ctx.Err(); err != nil {
		return req, err
	}
	req.State, req.Reason = to, reason
	err = s.publish(ctx, record, req, check, lock)
	if errors.Is(err, ErrConflict) && to != dagrun.LiveRetryRejected {
		current, readErr := s.Get(ctx, root, id)
		if readErr == nil && current.State == to && current.OwnerWorker == worker &&
			current.CarrierAttemptKey == carrier && replayLiveRetryTransition(current, to) {
			req, err = current, nil
		}
	}
	if err == nil && from == dagrun.LiveRetryPending {
		_ = s.records.Delete(ctx, liveRetryOfferPrefix+key)
	}
	return req, err
}

func (s *LiveRetryInbox) publish(ctx context.Context, record *Record, req dagrun.LiveRetry, check func(dagrun.LiveRetry) error, lock liveRetryLock) error {
	to := req.State
	next, err := json.Marshal(req)
	if err != nil {
		return err
	}
	var decision []byte
	if to == dagrun.LiveRetryAuthorized {
		// A rename can be visible before its directory sync succeeds. Keep
		// this guarded write claim-shaped and rejectable. Only its writer
		// can commit the decision after sync, using this unique revision.
		decision = next
		req.State = dagrun.LiveRetryClaimed
		next, err = json.Marshal(struct {
			dagrun.LiveRetry
			Authorization string `json:"authorization"`
		}{req, rand.Text()})
		if err != nil {
			return err
		}
	}
	var unlock func()
	writeCtx := ctx
	if to == dagrun.LiveRetryClaimed || lock != nil {
		writeCtx = WithWriteGuard(ctx, func() error {
			// Windows may retry a rename. Release the locks from the failed
			// publication before running the caller's guard again.
			if unlock != nil {
				unlock()
				unlock = nil
			}
			if err := CheckWriteGuard(ctx); err != nil {
				return err
			}
			if lock != nil {
				held, release, err := lock(req)
				if err != nil {
					return err
				}
				unlock = release
				if err := check(req); err != nil {
					return err
				}
				if err := held(); err != nil {
					return err
				}
			}
			now := time.Now()
			if to == dagrun.LiveRetryClaimed && !now.Before(req.PickupDeadline) {
				return ErrLiveRetryPickupExpired
			}
			if to == dagrun.LiveRetryAuthorized && !now.Before(req.DecisionDeadline) {
				return errors.New(dagrun.LiveRetryOwnerGone)
			}
			return ctx.Err()
		})
	}
	err = s.records.CompareAndSwap(writeCtx, record.ID, record.Data, next)
	if unlock != nil {
		unlock()
	}
	if err != nil || decision == nil {
		return err
	}
	// Receipt of the first durable write is the authorization point.
	// A stale publisher cannot replace a rejection or a newer revision.
	commit, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	err = s.records.CompareAndSwap(commit, record.ID, next, decision)
	if err != nil && !errors.Is(err, ErrConflict) {
		// The guarded revision already synced. If only the announcement's
		// sync failed, the owner must still enqueue the published decision.
		current, readErr := s.records.Get(commit, record.ID)
		if readErr == nil && bytes.Equal(current.Data, decision) {
			return nil
		}
	}
	return err
}

func replayLiveRetryTransition(req dagrun.LiveRetry, to dagrun.LiveRetryState) bool {
	switch to {
	case dagrun.LiveRetryClaimed:
		return req.CarrierAttemptKey != "" && time.Now().Before(req.DecisionDeadline)
	case dagrun.LiveRetryAuthorized:
		return time.Now().Before(req.DecisionDeadline.Add(dagrun.LiveRetryConfirmWindow))
	case dagrun.LiveRetryAccepted:
		return true
	case dagrun.LiveRetryPending, dagrun.LiveRetryRejected:
		fallthrough
	default:
		return false
	}
}

func (s *LiveRetryInbox) Pending(ctx context.Context, root ir.DAGRunRef) ([]dagrun.LiveRetry, error) {
	q := ListQuery{Prefix: liveRetryOfferPrefix + liveRetryPrefix(root)}
	var pending []dagrun.LiveRetry
	for {
		page, err := s.records.List(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, record := range page.Records {
			var deadline time.Time
			if deadline.UnmarshalJSON(record.Data) != nil || !time.Now().Before(deadline) {
				continue
			}
			req, _, err := s.read(ctx, strings.TrimPrefix(record.ID, liveRetryOfferPrefix))
			if errors.Is(err, ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if req.State == dagrun.LiveRetryPending && time.Now().Before(req.PickupDeadline) {
				pending = append(pending, req)
			}
		}
		if page.NextCursor == "" {
			return pending, nil
		}
		q.Cursor = page.NextCursor
	}
}

const liveRetryRetention = 10 * time.Minute

// PruneLiveRetries expires inbox records across all roots, including requests
// left behind when the API or owner exited. Remote confirmations are kept
// throughout the retention window so the same worker can replay them.
func (r *DAGRunRepository) PruneLiveRetries(ctx context.Context, now time.Time) error {
	if r.liveRetries == nil {
		return nil
	}
	cutoff := now.Add(-liveRetryRetention)
	offerCutoff := now.Add(-dagrun.LiveRetryPickupWindow)
	var pruneErr error
	for _, records := range append([]Collection{r.liveRetries}, r.retiredLiveRetries...) {
		// The file backend scans this namespace for every List and returns
		// all matches with its default limit.
		query := ListQuery{Until: &offerCutoff}
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			page, err := records.List(ctx, query)
			if err != nil {
				pruneErr = errors.Join(pruneErr, err)
				break
			}
			for _, record := range page.Records {
				if err := ctx.Err(); err != nil {
					return err
				}
				if !record.CreatedAt.Before(cutoff) && !strings.HasPrefix(record.ID, liveRetryOfferPrefix) {
					continue
				}
				if err := records.CompareAndDelete(ctx, record); err != nil &&
					!errors.Is(err, ErrConflict) && !errors.Is(err, ErrNotFound) {
					pruneErr = errors.Join(pruneErr, err)
				}
			}
			if page.NextCursor == "" {
				break
			}
			query.Cursor = page.NextCursor
		}
	}
	return pruneErr
}

// Deliver claims the record before looking up the in-process owner.
func (s *LiveRetryInbox) Deliver(ctx context.Context, req dagrun.LiveRetry, registry *dagrun.LiveRetryRegistry) {
	req, err := s.Claim(ctx, req.Root, req.ID, "", "")
	if err != nil {
		return
	}
	err = registry.Deliver(ctx, dagrun.LiveRetryDelivery{
		Request: req,
		Accept: func(ctx context.Context) error {
			return s.Accept(ctx, req.Root, req.ID, "", "", nil)
		},
		Confirm: func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			return s.Confirm(ctx, req.Root, req.ID, "", "")
		},
	})
	if err != nil && !errors.Is(err, ErrConflict) {
		replyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_, _ = s.RejectClaim(replyCtx, req.Root, req.ID, "", "", err.Error())
	}
}

// Accept authorizes a retry while holding the cancellation locks of the
// root and owner at publication.
func (s *LiveRetryInbox) Accept(ctx context.Context, root ir.DAGRunRef, id, worker, carrier string, checkCarrier func() error) error {
	return s.AcceptWithCarrier(ctx, root, id, worker, carrier, LiveRetryCarrier{Check: checkCarrier})
}

// LiveRetryCarrier protects the remote task that hosts the owner.
type LiveRetryCarrier struct {
	Run   ir.DAGRunRef
	Check func() error
	Lock  func() (held func() error, unlock func(), err error)
}

// AcceptWithCarrier includes the carrier's cancellation and lease in the
// authorization decision.
func (s *LiveRetryInbox) AcceptWithCarrier(ctx context.Context, root ir.DAGRunRef, id, worker, carrier string, task LiveRetryCarrier) error {
	// Discovery is repeated under the cancellation locks. The initial
	// checks avoid staging writes for requests that already lost admission.
	check := func(req dagrun.LiveRetry) error {
		if err := s.checkAttempts(ctx, req); err != nil {
			return err
		}
		if !task.Run.Zero() && task.Run != req.Root && task.Run != req.Owner {
			attempt, err := s.repository.FindSubAttempt(ctx, root, task.Run.ID)
			if err != nil {
				return err
			}
			stopping, err := attempt.IsAborting(ctx)
			if err != nil {
				return err
			}
			if stopping {
				return errors.New("the carrier DAG-run is stopping")
			}
		}
		if task.Check != nil {
			return task.Check()
		}
		return nil
	}
	lock := func(req dagrun.LiveRetry) (func() error, func(), error) {
		return s.lockLiveRetryCancellation(ctx, root, req.Owner, task)
	}
	_, err := s.transition(ctx, root, id, worker, carrier, dagrun.LiveRetryClaimed, dagrun.LiveRetryAuthorized, "", check, lock)
	return err
}

// Always take the lease first, then cancellation locks from root to owner.
// Stops take only one of these locks and retain it across their write.
func (s *LiveRetryInbox) lockLiveRetryCancellation(ctx context.Context, root, owner ir.DAGRunRef, task LiveRetryCarrier) (func() error, func(), error) {
	var checks []func() error
	var releases []func()
	unlock := func() {
		for _, release := range slices.Backward(releases) {
			release()
		}
	}
	if task.Lock != nil {
		held, release, err := task.Lock()
		if err != nil {
			return nil, nil, err
		}
		checks, releases = append(checks, held), append(releases, release)
	}
	for i, ref := range []ir.DAGRunRef{root, task.Run, owner} {
		if i > 0 && (ref.Zero() || ref == root || (i == 2 && ref == task.Run)) {
			continue
		}
		var attempt dagrun.Attempt
		var err error
		if i == 0 {
			attempt, err = s.repository.FindAttempt(ctx, root)
		} else {
			attempt, err = s.repository.FindSubAttempt(ctx, root, ref.ID)
		}
		if err != nil {
			unlock()
			return nil, nil, err
		}
		locker, ok := attempt.(dagrun.CancellationLocker)
		if !ok {
			unlock()
			return nil, nil, errors.New("run store cannot lock live retry authorization")
		}
		held, release, err := locker.LockCancellation(ctx)
		if err != nil {
			unlock()
			return nil, nil, err
		}
		checks, releases = append(checks, held), append(releases, release)
	}
	return func() error {
		for _, held := range checks {
			if err := held(); err != nil {
				return err
			}
		}
		return nil
	}, unlock, nil
}

func (s *LiveRetryInbox) checkAttempts(ctx context.Context, req dagrun.LiveRetry) error {
	root := req.Root
	rootAttempt, err := s.repository.FindAttempt(ctx, root)
	if err != nil {
		return errors.New(dagrun.LiveRetryOwnerGone)
	}
	rootStatus, err := readRetryStatus(ctx, rootAttempt)
	if err != nil {
		return err
	}
	if rootStatus.AttemptID != req.RootAttempt || rootStatus.Status != ir.Running {
		return errors.New(dagrun.LiveRetryOwnerGone)
	}
	stopping, err := rootAttempt.IsAborting(ctx)
	if err != nil {
		return err
	}
	if stopping {
		return errors.New("the root DAG-run is stopping")
	}
	if req.Owner.ID != req.Root.ID {
		ownerAttempt, err := s.repository.FindSubAttempt(ctx, root, req.Owner.ID)
		if err != nil {
			return errors.New(dagrun.LiveRetryOwnerGone)
		}
		owner, err := readRetryStatus(ctx, ownerAttempt)
		if err != nil {
			return err
		}
		if owner.AttemptID != req.OwnerAttempt || owner.Status != ir.Running {
			return errors.New(dagrun.LiveRetryOwnerGone)
		}
		stopping, err = ownerAttempt.IsAborting(ctx)
		if err != nil {
			return err
		}
		if stopping {
			return errors.New("the owner DAG-run is stopping")
		}
	}
	target, err := s.repository.FindSubAttempt(ctx, root, req.TargetRunID())
	if err != nil {
		return errors.New("the child run changed before the retry was scheduled")
	}
	targetStatus, err := readRetryStatus(ctx, target)
	if err != nil {
		return err
	}
	step, err := targetStatus.NodeByName(req.Path.Step)
	if err != nil || targetStatus.AttemptID != req.TargetAttempt ||
		!dagrun.LiveRetryableRun(targetStatus.Status) || targetStatus.FinishedAt == "" ||
		(step.Status != ir.NodeFailed && step.Status != ir.NodeAborted) || !dagrun.LiveRetryableStep(step.Step) {
		return errors.New("the child step changed before the retry was scheduled")
	}
	return nil
}
