// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// An attempt records the sandbox that it asked for, the image that the
// sandbox was made from, each refused destination once with the entry that
// allows it, each limit once, and each CLI without a sign-in once. The node
// keeps what the attempt recorded (Spec 117, "UI and REST API").
func TestSandboxRecord(t *testing.T) {
	t.Parallel()

	step := ir.Step{Name: "fix", Sandbox: &ir.Sandbox{Name: "dev"}}
	ctx, recorded := watchSandbox(context.Background(), step)
	record := SandboxRecordFrom(ctx)
	require.NotNil(t, record)
	assert.Nil(t, recorded(), "nothing before the attempt asks for its sandbox")

	record.Asked("dev", "")
	record.Opened("node:26", "sha256:0123")
	record.Refused("169.254.169.254:80", "")
	record.Refused("169.254.169.254:80", "")
	record.Refused("db.internal:5432", "host.internal:5432")
	record.Limited("memory")
	record.Limited("disk")
	record.Limited("memory")
	record.NotSignedIn("claude")
	record.NotSignedIn("claude")

	node := NewNode(step, NodeState{})
	node.SetSandbox(recorded())
	assert.Equal(t, &ir.NodeSandbox{
		Name:        "dev",
		Image:       "node:26",
		Digest:      "sha256:0123",
		Refused:     []string{"169.254.169.254:80", "db.internal:5432"},
		AllowedBy:   map[string]string{"db.internal:5432": "host.internal:5432"},
		Limits:      []string{"memory", "disk"},
		NotSignedIn: []string{"claude"},
	}, node.State().Sandbox)
}

// The record keeps the first MaxSandboxRefusals destinations, as the log of
// the step names them.
func TestSandboxRecordBound(t *testing.T) {
	t.Parallel()

	ctx, recorded := watchSandbox(context.Background(), ir.Step{Name: "fix", InheritsSandbox: true})
	record := SandboxRecordFrom(ctx)
	record.Asked("", "alpine")
	for port := range MaxSandboxRefusals + 1 {
		destination := fmt.Sprintf("10.0.0.1:%d", port+1)
		record.Refused(destination, destination)
	}
	got := recorded()
	require.Len(t, got.Refused, MaxSandboxRefusals)
	assert.Len(t, got.AllowedBy, MaxSandboxRefusals)
	assert.Equal(t, "10.0.0.1:1", got.Refused[0])
}

// A step on the host gets no record, and its node no sandbox.
func TestSandboxRecordHost(t *testing.T) {
	t.Parallel()

	ctx, recorded := watchSandbox(context.Background(), ir.Step{Name: "report"})
	assert.Nil(t, SandboxRecordFrom(ctx))
	assert.Nil(t, recorded())
}
