// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

const (
	dispatchAdmissionStoreVersion = 1

	dispatchAdmissionAttemptsPrefix = "admissions/attempts/"
	dispatchAdmissionSlotsPrefix    = "admissions/slots/"
	dispatchAdmissionTokensPrefix   = "admissions/tokens/"
)

type dispatchAdmissionState string

const (
	dispatchAdmissionReserved dispatchAdmissionState = "reserved"
	dispatchAdmissionBinding  dispatchAdmissionState = "binding"
	dispatchAdmissionBound    dispatchAdmissionState = "bound"
)

type dispatchAdmissionAttemptPayload struct {
	Version          int                     `json:"version"`
	QueueName        string                  `json:"queueName"`
	Namespace        dispatch.NamespaceScope `json:"namespace,omitzero"`
	AttemptKey       string                  `json:"attemptKey"`
	AttemptID        string                  `json:"attemptId"`
	DAGRun           ir.DAGRunRef            `json:"dagRun"`
	State            dispatchAdmissionState  `json:"state"`
	ReservationToken string                  `json:"reservationToken"`
	SlotID           string                  `json:"slotId,omitempty"`
	PendingRecordID  string                  `json:"pendingRecordId"`
	PendingFileName  string                  `json:"pendingFileName"`
	TaskFingerprint  string                  `json:"taskFingerprint,omitempty"`
	CreatedAt        int64                   `json:"createdAt"`
	UpdatedAt        int64                   `json:"updatedAt"`
	BindStartedAt    int64                   `json:"bindStartedAt,omitempty"`
	BoundAt          int64                   `json:"boundAt,omitempty"`
}

type dispatchAdmissionSlotPayload struct {
	Version          int                     `json:"version"`
	QueueName        string                  `json:"queueName"`
	Namespace        dispatch.NamespaceScope `json:"namespace,omitzero"`
	AttemptKey       string                  `json:"attemptKey"`
	AttemptID        string                  `json:"attemptId"`
	DAGRun           ir.DAGRunRef            `json:"dagRun"`
	ReservationToken string                  `json:"reservationToken"`
	CreatedAt        int64                   `json:"createdAt"`
}

type dispatchAdmissionTokenPayload struct {
	Version          int    `json:"version"`
	ReservationToken string `json:"reservationToken"`
	AttemptRecordID  string `json:"attemptRecordId"`
	AttemptKey       string `json:"attemptKey"`
	CreatedAt        int64  `json:"createdAt"`
}

func (s *DispatchTaskStore) ReserveAdmission(
	ctx context.Context,
	req dispatch.DispatchAdmissionRequest,
) (*dispatch.DispatchAdmissionDecision, error) {
	if err := s.validateAdmissionRequest(req); err != nil {
		return nil, err
	}

	staleThreshold := normalizeDispatchReservationTTL(req.StaleThreshold)
	if err := s.CleanupAdmissions(ctx, staleThreshold); err != nil {
		return nil, err
	}

	queue := admissionQueue{scope: req.Namespace, name: req.QueueName}
	occupied, err := s.dispatchAdmissionOccupancy(ctx, queue, req.NonAdmissionOccupancy, staleThreshold)
	if err != nil {
		return nil, err
	}
	if occupied >= req.MaxConcurrency {
		return &dispatch.DispatchAdmissionDecision{Reason: dispatch.DispatchAdmissionRejectedNoCapacity}, nil
	}

	now := time.Now().UTC()
	token := uuid.NewString()
	pendingFileName := deterministicAdmissionPendingFileName(req.QueueName, req.AttemptKey, token, now)
	pendingID, err := pendingDispatchRecordID(pendingFileName)
	if err != nil {
		return nil, err
	}

	attemptID := dispatchAdmissionAttemptRecordID(req.AttemptKey)
	attemptPayload := dispatchAdmissionAttemptPayload{
		Version:          dispatchAdmissionStoreVersion,
		QueueName:        req.QueueName,
		Namespace:        req.Namespace,
		AttemptKey:       req.AttemptKey,
		AttemptID:        req.AttemptID,
		DAGRun:           req.DAGRun,
		State:            dispatchAdmissionReserved,
		ReservationToken: token,
		PendingRecordID:  pendingID,
		PendingFileName:  pendingFileName,
		CreatedAt:        now.UnixMilli(),
		UpdatedAt:        now.UnixMilli(),
	}
	attemptRec, err := newDispatchAdmissionRecord(attemptID, attemptPayload, now, now)
	if err != nil {
		return nil, err
	}
	if err := s.col.Create(ctx, attemptRec); err != nil {
		if errors.Is(err, persis.ErrConflict) {
			return &dispatch.DispatchAdmissionDecision{Reason: dispatch.DispatchAdmissionRejectedDuplicate}, nil
		}
		return nil, err
	}

	for {
		slots, err := s.listDispatchAdmissionSlots(ctx, queue)
		if err != nil {
			cleanupErr := s.deleteAdmissionRecordIfPresent(context.WithoutCancel(ctx), attemptID)
			return nil, joinAdmissionCleanupError(err, cleanupErr)
		}
		legacyOccupancy, err := s.dispatchLegacyAdmissionOccupancy(ctx, queue, staleThreshold)
		if err != nil {
			cleanupErr := s.deleteAdmissionRecordIfPresent(context.WithoutCancel(ctx), attemptID)
			return nil, joinAdmissionCleanupError(err, cleanupErr)
		}
		occupied = req.NonAdmissionOccupancy + len(slots) + legacyOccupancy
		if occupied >= req.MaxConcurrency {
			if err := s.deleteAdmissionRecordIfPresent(context.WithoutCancel(ctx), attemptID); err != nil {
				return nil, err
			}
			return &dispatch.DispatchAdmissionDecision{Reason: dispatch.DispatchAdmissionRejectedNoCapacity}, nil
		}

		for slotNo := 0; slotNo < req.MaxConcurrency; slotNo++ {
			slotID := dispatchAdmissionSlotRecordID(queue, slotNo)
			if _, ok := slots[slotID]; ok {
				continue
			}

			slotPayload := dispatchAdmissionSlotPayload{
				Version:          dispatchAdmissionStoreVersion,
				QueueName:        req.QueueName,
				Namespace:        req.Namespace,
				AttemptKey:       req.AttemptKey,
				AttemptID:        req.AttemptID,
				DAGRun:           req.DAGRun,
				ReservationToken: token,
				CreatedAt:        now.UnixMilli(),
			}
			slotRec, err := newDispatchAdmissionRecord(slotID, slotPayload, now, now)
			if err != nil {
				cleanupErr := s.deleteAdmissionRecordIfPresent(context.WithoutCancel(ctx), attemptID)
				return nil, joinAdmissionCleanupError(err, cleanupErr)
			}
			if err := s.col.Create(ctx, slotRec); err != nil {
				if errors.Is(err, persis.ErrConflict) {
					continue
				}
				cleanupErr := s.deleteAdmissionRecordIfPresent(context.WithoutCancel(ctx), attemptID)
				return nil, joinAdmissionCleanupError(err, cleanupErr)
			}
			attemptPayload.SlotID = slotID

			tokenRec, err := newDispatchAdmissionRecord(dispatchAdmissionTokenRecordID(token), dispatchAdmissionTokenPayload{
				Version:          dispatchAdmissionStoreVersion,
				ReservationToken: token,
				AttemptRecordID:  attemptID,
				AttemptKey:       req.AttemptKey,
				CreatedAt:        now.UnixMilli(),
			}, now, now)
			if err != nil {
				cleanupErr := s.deleteAdmissionReservationRecords(context.WithoutCancel(ctx), attemptPayload, attemptID)
				return nil, joinAdmissionCleanupError(err, cleanupErr)
			}
			if err := s.col.Create(ctx, tokenRec); err != nil {
				cleanupErr := s.deleteAdmissionReservationRecords(context.WithoutCancel(ctx), attemptPayload, attemptID)
				return nil, joinAdmissionCleanupError(err, cleanupErr)
			}

			updatedAt := time.Now().UTC()
			attemptPayload.UpdatedAt = updatedAt.UnixMilli()
			nextAttemptRec, err := newDispatchAdmissionRecord(attemptID, attemptPayload, attemptRec.CreatedAt, updatedAt)
			if err != nil {
				cleanupErr := s.deleteAdmissionReservationRecords(context.WithoutCancel(ctx), attemptPayload, attemptID)
				return nil, joinAdmissionCleanupError(err, cleanupErr)
			}
			if err := s.col.CompareAndSwap(ctx, attemptID, attemptRec.Data, nextAttemptRec.Data); err != nil {
				cleanupErr := s.deleteAdmissionReservationRecords(context.WithoutCancel(ctx), attemptPayload, attemptID)
				if cleanupErr != nil {
					return nil, errors.Join(err, cleanupErr)
				}
				if errors.Is(err, persis.ErrConflict) || errors.Is(err, persis.ErrNotFound) {
					return &dispatch.DispatchAdmissionDecision{Reason: dispatch.DispatchAdmissionRejectedDuplicate}, nil
				}
				return nil, err
			}

			return &dispatch.DispatchAdmissionDecision{
				Reserved:         true,
				ReservationToken: token,
			}, nil
		}
	}
}

func (s *DispatchTaskStore) BindAdmission(ctx context.Context, req dispatch.DispatchAdmissionBindRequest) error {
	if err := s.validateAdmissionConfigured(); err != nil {
		return err
	}
	if strings.TrimSpace(req.ReservationToken) == "" {
		return fmt.Errorf("reservation token is required")
	}
	if req.Task == nil {
		return fmt.Errorf("dispatch task is required")
	}

	taskFingerprint, err := dispatchAdmissionTaskFingerprint(req.Task)
	if err != nil {
		return err
	}

	return retryConflict(ctx, func(ctx context.Context) error {
		attemptRec, attemptPayload, err := s.loadAdmissionAttemptByToken(ctx, req.ReservationToken)
		if err != nil {
			return err
		}
		if attemptPayload.QueueName != req.Task.QueueName ||
			attemptPayload.Namespace != req.Task.Namespace ||
			attemptPayload.AttemptKey != req.Task.AttemptKey ||
			attemptPayload.AttemptID != "" && req.Task.AttemptID != "" && attemptPayload.AttemptID != req.Task.AttemptID {
			return dispatch.ErrDispatchAdmissionConflict
		}
		if err := s.verifyAdmissionSlot(ctx, attemptPayload); err != nil {
			return err
		}
		if attemptPayload.State == dispatchAdmissionReserved &&
			dispatchAdmissionAttemptExpired(attemptRec, attemptPayload, s.reservationTTL) {
			evidence, err := s.dispatchAdmissionHasExecutionEvidence(ctx, attemptPayload, s.reservationTTL)
			if err != nil {
				return err
			}
			if !evidence {
				if err := s.deleteAdmissionReservationRecords(ctx, attemptPayload, attemptRec.ID); err != nil {
					return err
				}
				return dispatch.ErrDispatchAdmissionNotFound
			}
		}

		switch attemptPayload.State {
		case dispatchAdmissionBound:
			if attemptPayload.TaskFingerprint != taskFingerprint {
				return dispatch.ErrDispatchAdmissionConflict
			}
			return nil
		case dispatchAdmissionBinding:
			if attemptPayload.TaskFingerprint != taskFingerprint {
				return dispatch.ErrDispatchAdmissionConflict
			}
			evidence, err := s.dispatchAdmissionHasExecutionEvidence(ctx, attemptPayload, s.reservationTTL)
			if err != nil {
				return err
			}
			if evidence {
				return s.markAdmissionAttemptBound(ctx, attemptRec, attemptPayload)
			}
		case dispatchAdmissionReserved:
			now := time.Now().UTC()
			nextPayload := attemptPayload
			nextPayload.State = dispatchAdmissionBinding
			nextPayload.TaskFingerprint = taskFingerprint
			nextPayload.BindStartedAt = now.UnixMilli()
			nextPayload.UpdatedAt = now.UnixMilli()
			nextData, err := persis.Encode(nextPayload)
			if err != nil {
				return err
			}
			if err := s.col.CompareAndSwap(ctx, attemptRec.ID, attemptRec.Data, nextData); err != nil {
				return err
			}
			attemptRec.Data = nextData
			attemptPayload = nextPayload
		default:
			return dispatch.ErrDispatchAdmissionConflict
		}

		if err := s.createAdmissionPendingRecord(ctx, attemptPayload, req.Task, taskFingerprint); err != nil {
			return err
		}
		return s.markAdmissionAttemptBound(ctx, attemptRec, attemptPayload)
	})
}

func (s *DispatchTaskStore) ReleaseAdmissionToken(ctx context.Context, reservationToken string) error {
	if err := s.validateAdmissionConfigured(); err != nil {
		return err
	}
	attemptRec, attemptPayload, err := s.loadAdmissionAttemptByToken(ctx, reservationToken)
	if err != nil {
		return err
	}
	if attemptPayload.State != dispatchAdmissionReserved {
		evidence, err := s.dispatchAdmissionHasExecutionEvidence(ctx, attemptPayload, s.reservationTTL)
		if err != nil {
			return err
		}
		if evidence {
			return dispatch.ErrDispatchAdmissionConflict
		}
	}
	return s.deleteAdmissionReservationRecords(ctx, attemptPayload, attemptRec.ID)
}

// FinalizeAdmissionAttempt drops the reservation of an attempt whose run
// ended. An attempt record that cannot be read goes too, which leaves its slot
// to the next cleanup of orphans.
func (s *DispatchTaskStore) FinalizeAdmissionAttempt(ctx context.Context, attemptKey string) error {
	if attemptKey == "" {
		return nil
	}
	attemptID := dispatchAdmissionAttemptRecordID(attemptKey)
	rec, err := s.col.Get(ctx, attemptID)
	if err != nil {
		if errors.Is(err, persis.ErrNotFound) {
			return nil
		}
		if errors.Is(err, persis.ErrCorrupt) {
			return s.removeCorruptAdmissionRecord(ctx, attemptID)
		}
		return err
	}
	payload, err := dispatchAdmissionAttemptPayloadFromRecord(rec)
	if err != nil {
		return s.compareAndDeleteRecord(ctx, rec)
	}
	return s.deleteAdmissionReservationRecords(ctx, payload, attemptID)
}

func (s *DispatchTaskStore) CleanupAdmissions(ctx context.Context, staleThreshold time.Duration) error {
	if err := s.validateAdmissionConfigured(); err != nil {
		return err
	}
	staleThreshold = normalizeDispatchReservationTTL(staleThreshold)
	now := time.Now().UTC()

	recs, err := s.listReadableAdmissionRecords(ctx, dispatchAdmissionAttemptsPrefix)
	if err != nil {
		return err
	}
	for _, rec := range recs {
		payload, err := dispatchAdmissionAttemptPayloadFromRecord(rec)
		if err != nil {
			logSkippedAdmissionRecord(ctx, rec.ID, err)
			continue
		}
		updatedAt := dispatchRecordTimestamp(payload.UpdatedAt, rec.UpdatedAt)
		if now.Sub(updatedAt) < staleThreshold {
			continue
		}
		evidence, err := s.dispatchAdmissionHasExecutionEvidence(ctx, payload, staleThreshold)
		if err != nil {
			return err
		}
		if evidence {
			continue
		}
		if err := s.dropStaleReservation(ctx, rec, payload); err != nil {
			return err
		}
	}
	return s.cleanupOrphanAdmissionSlots(ctx, staleThreshold, now)
}

// dropStaleReservation drops the reservation of the attempt record rec,
// read as payload. The attempt record goes first, and only as read: a bind
// or a retry that wrote it since keeps it, and with it the slot. A bind
// that comes after finds the reservation gone.
func (s *DispatchTaskStore) dropStaleReservation(ctx context.Context, rec *persis.Record, payload dispatchAdmissionAttemptPayload) error {
	err := s.col.CompareAndDelete(ctx, rec)
	switch {
	case errors.Is(err, persis.ErrNotFound), errors.Is(err, persis.ErrConflict):
		return nil
	case err != nil:
		return err
	}
	return s.deleteAdmissionReservationRecords(ctx, payload, "")
}

func (s *DispatchTaskStore) validateAdmissionRequest(req dispatch.DispatchAdmissionRequest) error {
	if err := s.validateAdmissionConfigured(); err != nil {
		return err
	}
	if strings.TrimSpace(req.QueueName) == "" {
		return fmt.Errorf("queue name is required")
	}
	if req.MaxConcurrency <= 0 {
		return fmt.Errorf("max concurrency must be positive")
	}
	if req.NonAdmissionOccupancy < 0 {
		return fmt.Errorf("non-admission occupancy must be non-negative")
	}
	if strings.TrimSpace(req.AttemptKey) == "" {
		return fmt.Errorf("attempt key is required")
	}
	if strings.TrimSpace(req.AttemptID) == "" {
		return fmt.Errorf("attempt ID is required")
	}
	if req.DAGRun.Zero() {
		return fmt.Errorf("DAG run is required")
	}
	return nil
}

func (s *DispatchTaskStore) validateAdmissionConfigured() error {
	if s.admissionLeaseStore == nil || s.admissionActiveRunStore == nil {
		return dispatch.ErrDispatchAdmissionLivenessNotConfigured
	}
	return nil
}

// dispatchAdmissionOccupancy counts the dispatched runs of queue. Two
// namespaces' queues of the same name are apart.
func (s *DispatchTaskStore) dispatchAdmissionOccupancy(
	ctx context.Context,
	queue admissionQueue,
	nonAdmissionOccupancy int,
	staleThreshold time.Duration,
) (int, error) {
	slots, err := s.listDispatchAdmissionSlots(ctx, queue)
	if err != nil {
		return 0, err
	}
	legacy, err := s.dispatchLegacyAdmissionOccupancy(ctx, queue, staleThreshold)
	if err != nil {
		return 0, err
	}
	return nonAdmissionOccupancy + len(slots) + legacy, nil
}

func (s *DispatchTaskStore) dispatchLegacyAdmissionOccupancy(
	ctx context.Context,
	queue admissionQueue,
	staleThreshold time.Duration,
) (int, error) {
	seen := make(map[string]struct{})
	if err := s.addLegacyDispatchRecords(ctx, seen, queue, dispatchPendingPrefix, staleThreshold); err != nil {
		return 0, err
	}
	if err := s.addLegacyDispatchRecords(ctx, seen, queue, dispatchClaimsPrefix, staleThreshold); err != nil {
		return 0, err
	}

	leases, err := s.admissionLeaseStore.ListByQueue(ctx, queue.name)
	if err != nil {
		return 0, err
	}
	now := time.Now().UTC()
	for _, lease := range leases {
		if lease.AttemptKey == "" || lease.Namespace != queue.scope || !lease.IsFresh(now, staleThreshold) {
			continue
		}
		if s.admissionAttemptExists(ctx, lease.AttemptKey) {
			continue
		}
		seen[dispatchLegacyOccupancyKey("lease", lease.AttemptKey)] = struct{}{}
	}
	return len(seen), nil
}

func (s *DispatchTaskStore) addLegacyDispatchRecords(
	ctx context.Context,
	seen map[string]struct{},
	queue admissionQueue,
	prefix string,
	staleThreshold time.Duration,
) error {
	recs, err := s.listDispatchRecords(ctx, prefix)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, rec := range recs {
		payload, err := dispatchTaskPayloadFromRecord(rec)
		if err != nil {
			return err
		}
		if payload.Task == nil || payload.Task.QueueName != queue.name || payload.Task.Namespace != queue.scope {
			continue
		}
		if payload.AdmissionReservationToken != "" {
			continue
		}
		// A pending task holds its place until it is claimed or dropped; a
		// stale claim is about to return to pending and is counted there.
		if prefix == dispatchClaimsPrefix &&
			now.Sub(dispatchRecordTimestamp(payload.ClaimedAt, rec.UpdatedAt)) >= staleThreshold {
			continue
		}
		key := payload.Task.AttemptKey
		if key == "" {
			key = rec.ID
		}
		seen[dispatchLegacyOccupancyKey("dispatch", key)] = struct{}{}
	}
	return nil
}

func (s *DispatchTaskStore) admissionAttemptExists(ctx context.Context, attemptKey string) bool {
	if attemptKey == "" {
		return false
	}
	_, err := s.col.Get(ctx, dispatchAdmissionAttemptRecordID(attemptKey))
	return err == nil || errors.Is(err, persis.ErrCorrupt)
}

// loadAdmissionAttemptByToken loads the attempt that token reserved. A token
// can outlive its attempt record, and does not reach a later reservation of
// the same attempt.
func (s *DispatchTaskStore) loadAdmissionAttemptByToken(
	ctx context.Context,
	token string,
) (*persis.Record, dispatchAdmissionAttemptPayload, error) {
	tokenRec, err := s.col.Get(ctx, dispatchAdmissionTokenRecordID(token))
	if err != nil {
		if errors.Is(err, persis.ErrNotFound) {
			return nil, dispatchAdmissionAttemptPayload{}, dispatch.ErrDispatchAdmissionNotFound
		}
		return nil, dispatchAdmissionAttemptPayload{}, err
	}
	var tokenPayload dispatchAdmissionTokenPayload
	if err := persis.Decode(tokenRec, &tokenPayload); err != nil {
		return nil, dispatchAdmissionAttemptPayload{}, fmt.Errorf("dispatch admission token: decode %q: %w", tokenRec.ID, err)
	}
	if tokenPayload.ReservationToken != token || tokenPayload.AttemptRecordID == "" {
		return nil, dispatchAdmissionAttemptPayload{}, dispatch.ErrDispatchAdmissionConflict
	}

	attemptRec, err := s.col.Get(ctx, tokenPayload.AttemptRecordID)
	if err != nil {
		if errors.Is(err, persis.ErrNotFound) {
			return nil, dispatchAdmissionAttemptPayload{}, dispatch.ErrDispatchAdmissionNotFound
		}
		return nil, dispatchAdmissionAttemptPayload{}, err
	}
	attemptPayload, err := dispatchAdmissionAttemptPayloadFromRecord(attemptRec)
	if err != nil {
		return nil, dispatchAdmissionAttemptPayload{}, err
	}
	if attemptPayload.ReservationToken != token {
		return nil, dispatchAdmissionAttemptPayload{}, dispatch.ErrDispatchAdmissionConflict
	}
	return attemptRec, attemptPayload, nil
}

func (s *DispatchTaskStore) verifyAdmissionSlot(ctx context.Context, attempt dispatchAdmissionAttemptPayload) error {
	if attempt.SlotID == "" {
		return dispatch.ErrDispatchAdmissionConflict
	}
	slotRec, err := s.col.Get(ctx, attempt.SlotID)
	if err != nil {
		if errors.Is(err, persis.ErrNotFound) {
			return dispatch.ErrDispatchAdmissionNotFound
		}
		return err
	}
	var slot dispatchAdmissionSlotPayload
	if err := persis.Decode(slotRec, &slot); err != nil {
		return fmt.Errorf("dispatch admission slot: decode %q: %w", attempt.SlotID, err)
	}
	if slot.QueueName != attempt.QueueName ||
		slot.AttemptKey != attempt.AttemptKey ||
		slot.ReservationToken != attempt.ReservationToken {
		return dispatch.ErrDispatchAdmissionConflict
	}
	return nil
}

func (s *DispatchTaskStore) createAdmissionPendingRecord(
	ctx context.Context,
	attempt dispatchAdmissionAttemptPayload,
	task *dispatch.DispatchTask,
	taskFingerprint string,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if task.WorkspaceBundleDigest == "" {
		return s.createPendingRecord(ctx, attempt, task, taskFingerprint)
	}
	return s.withTransitionLock(ctx, func(lockCtx context.Context) error {
		return s.createPendingRecord(lockCtx, attempt, task, taskFingerprint)
	})
}

func (s *DispatchTaskStore) createPendingRecord(
	ctx context.Context,
	attempt dispatchAdmissionAttemptPayload,
	task *dispatch.DispatchTask,
	taskFingerprint string,
) error {
	now := time.Now().UTC()
	payload := dispatchTaskPayload{
		Version:                   dispatchTaskStoreVersion,
		Task:                      cloneDispatchTask(task),
		TaskFileName:              attempt.PendingFileName,
		EnqueuedAt:                now.UnixMilli(),
		AdmissionReservationToken: attempt.ReservationToken,
	}
	rec, err := s.newDispatchRecord(attempt.PendingRecordID, payload, now, now)
	if err != nil {
		return err
	}
	if err := s.col.Create(ctx, rec); err != nil {
		if !errors.Is(err, persis.ErrConflict) {
			return err
		}
		existing, getErr := s.col.Get(ctx, attempt.PendingRecordID)
		if getErr != nil {
			if errors.Is(getErr, persis.ErrNotFound) {
				return persis.ErrConflict
			}
			return getErr
		}
		existingPayload, err := dispatchTaskPayloadFromRecord(existing)
		if err != nil {
			return err
		}
		if existingPayload.AdmissionReservationToken != attempt.ReservationToken {
			return dispatch.ErrDispatchAdmissionConflict
		}
		existingFingerprint, err := dispatchAdmissionTaskFingerprint(existingPayload.Task)
		if err != nil {
			return err
		}
		if existingFingerprint != taskFingerprint {
			return dispatch.ErrDispatchAdmissionConflict
		}
		return nil
	}
	if s.index != nil {
		s.index.addPending(rec, payload)
	}
	return nil
}

func (s *DispatchTaskStore) markAdmissionAttemptBound(
	ctx context.Context,
	rec *persis.Record,
	payload dispatchAdmissionAttemptPayload,
) error {
	if payload.State == dispatchAdmissionBound {
		return nil
	}
	now := time.Now().UTC()
	nextPayload := payload
	nextPayload.State = dispatchAdmissionBound
	nextPayload.BoundAt = now.UnixMilli()
	nextPayload.UpdatedAt = now.UnixMilli()
	nextData, err := persis.Encode(nextPayload)
	if err != nil {
		return err
	}
	if err := s.col.CompareAndSwap(ctx, rec.ID, rec.Data, nextData); err != nil {
		return err
	}
	rec.Data = nextData
	return nil
}

// dispatchAdmissionHasExecutionEvidence reports whether the attempt's task
// or run is still alive. A task moving between pending and claims writes
// the new record before it deletes the old one, so the pending record is
// read on both sides of the claims: a move either way during the reads
// leaves one of the three hits.
func (s *DispatchTaskStore) dispatchAdmissionHasExecutionEvidence(
	ctx context.Context,
	attempt dispatchAdmissionAttemptPayload,
	staleThreshold time.Duration,
) (bool, error) {
	pending, err := s.admissionPendingExists(ctx, attempt)
	if err != nil || pending {
		return pending, err
	}
	hasClaim, err := s.dispatchAdmissionHasClaim(ctx, attempt)
	if err != nil || hasClaim {
		return hasClaim, err
	}
	if pending, err = s.admissionPendingExists(ctx, attempt); err != nil || pending {
		return pending, err
	}

	lease, err := s.admissionLeaseStore.Get(ctx, attempt.AttemptKey)
	switch {
	case err == nil:
		if lease.IsFresh(time.Now().UTC(), staleThreshold) {
			return true, nil
		}
	case errors.Is(err, dispatch.ErrDAGRunLeaseNotFound):
	default:
		return false, err
	}

	_, err = s.admissionActiveRunStore.Get(ctx, attempt.AttemptKey)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, dispatch.ErrActiveRunNotFound):
		return false, nil
	default:
		return false, err
	}
}

// admissionPendingExists reports whether the attempt's pending task record
// exists.
func (s *DispatchTaskStore) admissionPendingExists(ctx context.Context, attempt dispatchAdmissionAttemptPayload) (bool, error) {
	if attempt.PendingRecordID == "" {
		return false, nil
	}
	_, err := s.col.Get(ctx, attempt.PendingRecordID)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, persis.ErrNotFound):
		return false, nil
	default:
		return false, err
	}
}

func (s *DispatchTaskStore) dispatchAdmissionHasClaim(
	ctx context.Context,
	attempt dispatchAdmissionAttemptPayload,
) (bool, error) {
	recs, err := s.listDispatchRecords(ctx, dispatchClaimsPrefix)
	if err != nil {
		return false, err
	}
	for _, rec := range recs {
		payload, err := dispatchTaskPayloadFromRecord(rec)
		if err != nil {
			return false, err
		}
		if payload.AdmissionReservationToken == attempt.ReservationToken {
			return true, nil
		}
		if payload.Task != nil && payload.Task.AttemptKey != "" && payload.Task.AttemptKey == attempt.AttemptKey {
			return true, nil
		}
	}
	return false, nil
}

// listDispatchAdmissionSlots returns the IDs of the queue's slot records. A
// slot is taken while its record exists, even one that cannot be read:
// ReserveAdmission cannot create that record again, and would retry forever
// if the slot counted as free.
func (s *DispatchTaskStore) listDispatchAdmissionSlots(
	ctx context.Context,
	queue admissionQueue,
) (map[string]struct{}, error) {
	ids, err := s.listDispatchRecordIDs(ctx, dispatchAdmissionSlotQueuePrefix(queue))
	if err != nil {
		return nil, err
	}
	slots := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		slots[id] = struct{}{}
	}
	return slots, nil
}

func (s *DispatchTaskStore) cleanupOrphanAdmissionSlots(
	ctx context.Context,
	staleThreshold time.Duration,
	now time.Time,
) error {
	recs, err := s.listReadableAdmissionRecords(ctx, dispatchAdmissionSlotsPrefix)
	if err != nil {
		return err
	}
	for _, rec := range recs {
		var slot dispatchAdmissionSlotPayload
		if err := persis.Decode(rec, &slot); err != nil {
			logSkippedAdmissionRecord(ctx, rec.ID, err)
			continue
		}
		createdAt := dispatchRecordTimestamp(slot.CreatedAt, rec.CreatedAt)
		if now.Sub(createdAt) < staleThreshold {
			continue
		}
		attemptRec, err := s.col.Get(ctx, dispatchAdmissionAttemptRecordID(slot.AttemptKey))
		switch {
		case errors.Is(err, persis.ErrNotFound):
		case errors.Is(err, persis.ErrCorrupt):
			// The run of an unreadable attempt may still be going.
			continue
		case err != nil:
			return err
		default:
			attempt, err := dispatchAdmissionAttemptPayloadFromRecord(attemptRec)
			if err != nil || attempt.SlotID == rec.ID && attempt.ReservationToken == slot.ReservationToken {
				continue
			}
		}
		// The slot is dropped only as read, so a reservation that took it
		// meanwhile keeps it.
		if err := s.compareAndDeleteRecord(ctx, rec); err != nil {
			return err
		}
	}
	return nil
}

func (s *DispatchTaskStore) deleteAdmissionReservationRecords(
	ctx context.Context,
	attempt dispatchAdmissionAttemptPayload,
	attemptRecordID string,
) error {
	if attempt.SlotID != "" {
		if err := s.deleteAdmissionSlotOf(ctx, attempt); err != nil {
			return err
		}
	}
	if attempt.ReservationToken != "" {
		if err := s.deleteAdmissionRecordIfPresent(ctx, dispatchAdmissionTokenRecordID(attempt.ReservationToken)); err != nil {
			return err
		}
	}
	if attemptRecordID != "" {
		if err := s.deleteAdmissionAttemptOf(ctx, attempt, attemptRecordID); err != nil {
			return err
		}
	}
	return nil
}

// deleteAdmissionAttemptOf deletes the attempt record attemptRecordID while
// it still holds the attempt's reservation. A retry of the same attempt may
// have reserved again since, and its record stays.
func (s *DispatchTaskStore) deleteAdmissionAttemptOf(ctx context.Context, attempt dispatchAdmissionAttemptPayload, attemptRecordID string) error {
	rec, err := s.col.Get(ctx, attemptRecordID)
	if errors.Is(err, persis.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	current, err := dispatchAdmissionAttemptPayloadFromRecord(rec)
	if err == nil && current.ReservationToken != attempt.ReservationToken {
		return nil
	}
	return s.compareAndDeleteRecord(ctx, rec)
}

// compareAndDeleteRecord deletes rec as read; a record changed or gone
// since is left alone.
func (s *DispatchTaskStore) compareAndDeleteRecord(ctx context.Context, rec *persis.Record) error {
	if err := s.col.CompareAndDelete(ctx, rec); err != nil &&
		!errors.Is(err, persis.ErrNotFound) && !errors.Is(err, persis.ErrConflict) {
		return err
	}
	return nil
}

// deleteAdmissionSlotOf deletes the attempt's slot while the slot still
// holds the attempt's reservation. Another reservation may have taken the
// slot since, and its slot stays.
func (s *DispatchTaskStore) deleteAdmissionSlotOf(ctx context.Context, attempt dispatchAdmissionAttemptPayload) error {
	rec, err := s.col.Get(ctx, attempt.SlotID)
	if errors.Is(err, persis.ErrNotFound) {
		return nil
	}
	if errors.Is(err, persis.ErrCorrupt) {
		return s.removeCorruptAdmissionRecord(ctx, attempt.SlotID)
	}
	if err != nil {
		return err
	}
	var slot dispatchAdmissionSlotPayload
	if err := persis.Decode(rec, &slot); err == nil && slot.ReservationToken != attempt.ReservationToken {
		return nil
	}
	return s.compareAndDeleteRecord(ctx, rec)
}

func (s *DispatchTaskStore) deleteAdmissionRecordIfPresent(ctx context.Context, recordID string) error {
	if err := s.col.Delete(ctx, recordID); err != nil && !errors.Is(err, persis.ErrNotFound) {
		return err
	}
	return nil
}

// removeCorruptAdmissionRecord removes the record recordID while it cannot be
// read; a record rewritten or gone since is left alone.
func (s *DispatchTaskStore) removeCorruptAdmissionRecord(ctx context.Context, recordID string) error {
	if _, err := removeCorruptRecord(ctx, s.col, recordID, time.Time{}); err != nil &&
		!errors.Is(err, persis.ErrNotFound) && !errors.Is(err, persis.ErrConflict) {
		return err
	}
	return nil
}

// listReadableAdmissionRecords lists the records under prefix without the
// corrupt ones. A cleanup reads the records of every queue, so one corrupt
// record would otherwise stop them all.
func (s *DispatchTaskStore) listReadableAdmissionRecords(ctx context.Context, prefix string) ([]*persis.Record, error) {
	return listAllStrictWithReadError(ctx, s.col, persis.ListQuery{Prefix: prefix}, func(id string, readErr error) (bool, error) {
		if !errors.Is(readErr, persis.ErrCorrupt) {
			return false, nil
		}
		logSkippedAdmissionRecord(ctx, id, readErr)
		return true, nil
	})
}

func logSkippedAdmissionRecord(ctx context.Context, id string, err error) {
	logger.Warn(ctx, "Skipping corrupted dispatch admission record",
		tag.Name(id),
		tag.Error(err),
	)
}

func joinAdmissionCleanupError(err, cleanupErr error) error {
	if cleanupErr != nil {
		return errors.Join(err, cleanupErr)
	}
	return err
}

func dispatchAdmissionAttemptPayloadFromRecord(rec *persis.Record) (dispatchAdmissionAttemptPayload, error) {
	var payload dispatchAdmissionAttemptPayload
	if err := persis.Decode(rec, &payload); err != nil {
		return dispatchAdmissionAttemptPayload{}, fmt.Errorf("dispatch admission attempt: decode %q: %w", rec.ID, err)
	}
	return payload, nil
}

func newDispatchAdmissionRecord(id string, payload any, createdAt, updatedAt time.Time) (*persis.Record, error) {
	data, err := persis.Encode(payload)
	if err != nil {
		return nil, err
	}
	return &persis.Record{
		ID:        id,
		Data:      data,
		CreatedAt: createdAt,
		UpdatedAt: updatedAt,
	}, nil
}

func dispatchAdmissionAttemptRecordID(attemptKey string) string {
	return dispatchAdmissionAttemptsPrefix + distributedRecordKey(attemptKey)
}

// admissionQueue is a queue of one namespace's runs. Two namespaces' queues of
// the same name hold separate slots.
type admissionQueue struct {
	scope dispatch.NamespaceScope
	name  string
}

// key names the queue's slots. The default namespace's own DAGs keep the key
// of the queue name alone, which earlier releases sharing the store use. The
// key is persisted, so its "project" prefix is part of the stored format.
func (q admissionQueue) key() string {
	if q.scope == (dispatch.NamespaceScope{}) {
		return q.name
	}
	return strings.Join([]string{"project", q.scope.ID, strconv.FormatBool(q.scope.Library), q.name}, "\x00")
}

func dispatchAdmissionSlotQueuePrefix(queue admissionQueue) string {
	return dispatchAdmissionSlotsPrefix + distributedRecordKey(queue.key()) + "/"
}

func dispatchAdmissionSlotRecordID(queue admissionQueue, slotNo int) string {
	return dispatchAdmissionSlotQueuePrefix(queue) + fmt.Sprintf("slot_%06d", slotNo)
}

func dispatchAdmissionTokenRecordID(token string) string {
	return dispatchAdmissionTokensPrefix + distributedRecordKey(token)
}

func deterministicAdmissionPendingFileName(queueName, attemptKey, token string, createdAt time.Time) string {
	input := strings.Join([]string{queueName, attemptKey, token}, "\x00")
	return fmt.Sprintf("task_%020d_%s.json", createdAt.UnixMilli(), distributedRecordKey(input))
}

func dispatchLegacyOccupancyKey(kind, key string) string {
	return kind + "\x00" + key
}

func dispatchAdmissionTaskFingerprint(task *dispatch.DispatchTask) (string, error) {
	if task == nil {
		return "", fmt.Errorf("dispatch task is required")
	}
	stable := cloneDispatchTask(task)
	stable.Owner = dispatch.CoordinatorEndpoint{}
	stable.ClaimToken = ""
	data, err := json.Marshal(stable)
	if err != nil {
		return "", err
	}
	return distributedRecordKey(string(data)), nil
}

func dispatchAdmissionAttemptExpired(
	rec *persis.Record,
	payload dispatchAdmissionAttemptPayload,
	ttl time.Duration,
) bool {
	updatedAt := dispatchRecordTimestamp(payload.UpdatedAt, rec.UpdatedAt)
	return time.Since(updatedAt) >= normalizeDispatchReservationTTL(ttl)
}
