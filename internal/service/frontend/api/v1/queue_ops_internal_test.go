// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/stretchr/testify/require"
)

func TestMapAbortQueuedDAGRunAPIError_NotFoundOnlyWhenAbsent(t *testing.T) {
	t.Parallel()

	err := mapAbortQueuedDAGRunAPIError("d", "r", fmt.Errorf("find: %w", dagrun.ErrDAGRunIDNotFound))
	var apiErr *Error
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusNotFound, apiErr.HTTPStatus)

	// An unreadable status leaves the run's existence unknown: not a 404.
	err = mapAbortQueuedDAGRunAPIError("d", "r", fmt.Errorf("read: %w", dagrun.ErrNoStatusData))
	require.ErrorIs(t, err, dagrun.ErrNoStatusData)
	require.False(t, errorsAsAPI(err))
}

func errorsAsAPI(err error) bool {
	_, ok := err.(*Error)
	return ok
}
