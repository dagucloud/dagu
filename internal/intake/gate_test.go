// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package intake_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/stretchr/testify/assert"
)

func TestGate(t *testing.T) {
	t.Parallel()

	var none *intake.Gate
	_, closed := none.Closed()
	assert.False(t, closed, "a nil gate admits")

	gate := new(intake.Gate)
	_, closed = gate.Closed()
	assert.False(t, closed, "a new gate admits")

	gate.Close("first")
	gate.Close("second")
	reason, closed := gate.Closed()
	assert.True(t, closed)
	assert.Equal(t, "second", reason, "a refused request gets the latest reason")
}
