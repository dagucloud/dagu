// Copyright (C) 2026 Yota Hamada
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
	// ErrAttemptSuperseded reports that the attempt a retry was based on is no
	// longer the newest attempt of its dag-run.
	ErrAttemptSuperseded   = errors.New("attempt is no longer the newest attempt of the dag-run")
	ErrDAGRunActive        = errors.New("dag-run is active")
	ErrNoStatusData        = errors.New("no status data")
	ErrCorruptedStatusData = errors.New("corrupted status data")
)
