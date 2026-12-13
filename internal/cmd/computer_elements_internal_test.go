// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/desktop"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Listing and --match read the accessibility tree. A missing Screen
// Recording permission is not a reason for them to fail, even when Check
// reports it first, ahead of Accessibility. --at-pointer and --watch also
// open the desktop driver, so they still fail on that permission.
func TestElementsBlockSkipsScreenRecording(t *testing.T) {
	t.Parallel()

	screen := desktop.Problem{Code: "screen_recording", Message: "Screen Recording permission is missing"}
	access := desktop.Problem{Code: "accessibility", Message: "Accessibility permission is missing"}
	display := desktop.Problem{Code: "no_display", Message: "screen size is unavailable"}

	assert.Nil(t, elementsBlock(desktop.Diagnostics{Problems: []desktop.Problem{screen}}, false))

	err := elementsBlock(desktop.Diagnostics{Problems: []desktop.Problem{screen, access}}, false)
	require.NotNil(t, err)
	assert.Equal(t, "accessibility", err.Code)
	assert.Equal(t, access.Message, err.Message)
	assert.NotContains(t, err.Message, "Screen Recording")

	err = elementsBlock(desktop.Diagnostics{Problems: []desktop.Problem{display, screen}}, false)
	require.NotNil(t, err)
	assert.Equal(t, "no_display", err.Code)
	assert.Equal(t, display.Message, err.Message)

	err = elementsBlock(desktop.Diagnostics{Problems: []desktop.Problem{screen}}, true)
	require.NotNil(t, err)
	assert.Equal(t, "screen_recording", err.Code)
	assert.Equal(t, screen.Message, err.Message)

	err = elementsBlock(desktop.Diagnostics{Problems: []desktop.Problem{screen, access}}, true)
	require.NotNil(t, err)
	assert.Equal(t, "screen_recording", err.Code)
	assert.Contains(t, err.Message, screen.Message)
	assert.Contains(t, err.Message, access.Message)

	err = elementsBlock(desktop.Diagnostics{Problems: []desktop.Problem{access}}, false)
	require.NotNil(t, err)
	assert.Equal(t, "accessibility", err.Code)
	assert.Equal(t, access.Message, err.Message)

	assert.Nil(t, elementsBlock(desktop.Diagnostics{}, false))
}
