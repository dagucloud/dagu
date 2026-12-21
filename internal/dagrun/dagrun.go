// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"errors"
)

// Errors related to dag-run management
var (
	ErrDAGRunIDNotFound    = errors.New("dag-run ID not found")
	ErrDAGRunIDEmpty       = errors.New("dag-run ID is empty")
	ErrDAGRunAlreadyExists = errors.New("dag-run already exists")
	ErrAttemptIDExists     = errors.New("attempt ID already exists in the dag-run")
	ErrDAGRunActive        = errors.New("dag-run is active")
	ErrNoStatusData        = errors.New("no status data")
	ErrCorruptedStatusData = errors.New("corrupted status data")
	// ErrStopSyncUnconfirmed means the agent can see the marker, but the
	// directory sync failed after publication.
	ErrStopSyncUnconfirmed = errors.New("cancel marker is visible and the run may already be stopping")
	// ErrStopStatusUnconfirmed means a waiting run's marker was recorded
	// before its status update failed.
	ErrStopStatusUnconfirmed = errors.New("stop recorded but status update unconfirmed")
)
