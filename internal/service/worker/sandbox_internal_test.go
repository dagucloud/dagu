// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// A call whose tickets come from two coordinators, as while the server
// withdraws it from the coordinator that the worker did not answer, is
// taken once.
func TestSandboxCallTakenOnce(t *testing.T) {
	t.Parallel()
	opened := make(chan string, 4)
	a := &sandboxAnswerer{
		workerID: "worker-1",
		open: func(_ context.Context, ticket *coordinatorv1.SandboxTicket) (coordinatorv1.CoordinatorService_AnswerSandboxClient, error) {
			opened <- ticket.CallId + " at " + ticket.OwnerCoordinatorId
			return nil, errors.New("the test answers no call")
		},
		taken: map[string]time.Time{},
	}
	ctx, cancel := context.WithCancel(t.Context())
	a.start(ctx)
	a.answer([]*coordinatorv1.SandboxTicket{{CallId: "call-1", OwnerCoordinatorId: "coord-1"}})
	a.answer([]*coordinatorv1.SandboxTicket{
		{CallId: "call-1", OwnerCoordinatorId: "coord-2"},
		{CallId: "call-2", OwnerCoordinatorId: "coord-2"},
	})
	cancel()
	a.stop()
	close(opened)

	var got []string
	for call := range opened {
		got = append(got, call)
	}
	assert.ElementsMatch(t, []string{"call-1 at coord-1", "call-2 at coord-2"}, got)
}
