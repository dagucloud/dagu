// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"errors"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/stretchr/testify/assert"
)

func TestRepeatCheckOutput(t *testing.T) {
	t.Parallel()

	reason := errors.New("condition was not met: exit status 1")
	mask := func(b []byte) []byte { return []byte(strings.ReplaceAll(string(b), "hunter2", "*******")) }

	// Masking comes first, so the cut cannot leave part of a secret.
	got := repeatCheckOutput([]byte(strings.Repeat("a", maxRepeatCheckOutput)+"hunter2"), reason, mask)
	assert.Len(t, got, maxRepeatCheckOutput)
	assert.True(t, strings.HasSuffix(string(got), "a*******"))

	// A check that printed nothing leaves its reason, masked and cut the same way.
	got = repeatCheckOutput([]byte(" \n"), errors.New(strings.Repeat("b", maxRepeatCheckOutput)+"hunter2"), mask)
	assert.Len(t, got, maxRepeatCheckOutput)
	assert.True(t, strings.HasSuffix(string(got), "b*******\n"))
}

// A step run again from the start, as an agent loop does, does not carry the
// failed check of its previous run.
func TestResetForRerunClearsRepeatCheck(t *testing.T) {
	t.Parallel()

	node := NewNode(ir.Step{Name: "fix"}, NodeState{})
	node.setRepeatCheck(&executor.RepeatCheck{Attempt: 3, Limit: 3, OutputFile: "/tmp/fix.check"})

	node.ResetForRerun(node.Step())

	_, ok := node.repeatCheckResult()
	assert.False(t, ok)
}
