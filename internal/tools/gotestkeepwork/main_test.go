// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Only the event that reports the kept build directory is dropped; every
// other line, the last one without a newline included, passes unchanged.
func TestDropWorkEvent(t *testing.T) {
	t.Parallel()

	in := strings.Join([]string{
		`{"ImportPath":"","Action":"build-output","Output":"WORK=D:\\a\\_temp\\go-build1\n"}`,
		`{"Action":"start","Package":"example.com/a"}`,
		`{"Action":"output","Package":"example.com/a","Output":"WORK=in a test's own output\n"}`,
		`{"Action":"pass","Package":"example.com/a"}`,
	}, "\n")
	var out bytes.Buffer
	require.NoError(t, dropWorkEvent(strings.NewReader(in), &out))
	assert.Equal(t, strings.Join([]string{
		`{"Action":"start","Package":"example.com/a"}`,
		`{"Action":"output","Package":"example.com/a","Output":"WORK=in a test's own output\n"}`,
		`{"Action":"pass","Package":"example.com/a"}`,
	}, "\n"), out.String())
}
