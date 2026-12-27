// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package client

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// A shell finds the programs of tools after those of the image, also in an
// image without PATH, whose shell would otherwise search a default of its
// own. vars come after the variables of the image, since the last entry for
// a name applies.
func TestShellEnv(t *testing.T) {
	tools := []string{"/clis/a", "/clis/b"}
	assert.Equal(t,
		[]string{"PATH=/usr/bin:/bin", "TERM=xterm", "HOME=/root", "IS_SANDBOX=1", "PATH=/usr/bin:/bin:/clis/a:/clis/b", "TERM=dumb"},
		shellEnv([]string{"PATH=/usr/bin:/bin", "TERM=xterm", "HOME=/root"}, tools, []string{"TERM=dumb"}))
	assert.Equal(t,
		[]string{"HOME=/root", "IS_SANDBOX=1", "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/clis/a:/clis/b"},
		shellEnv([]string{"HOME=/root"}, tools, nil))
	assert.Equal(t, []string{"HOME=/root", "IS_SANDBOX=1"}, shellEnv([]string{"HOME=/root"}, nil, nil))
}
