// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// childRunClient is a coordinator that answers ChangeChildRun with err.
type childRunClient struct {
	coordinator.Client
	err error
}

func (c childRunClient) ChangeChildRun(context.Context, serviceregistry.HostInfo, *coordinatorv1.ChangeChildRunRequest) (*coordinatorv1.ChangeChildRunResponse, error) {
	return nil, c.err
}

// A coordinator without the call refuses the command for good. One that fails leaves
// it open.
func TestChangeChildRunFails(t *testing.T) {
	t.Parallel()
	change := func(code codes.Code) (string, error) {
		commands := remoteCommands{client: childRunClient{err: status.Error(code, "no")}}
		goesOn, reason, err := commands.ChangeChild(t.Context(), "run-1", dagrun.Command{ID: "command-1"})
		assert.False(t, goesOn)
		return reason, err
	}

	reason, err := change(codes.Unimplemented)
	require.NoError(t, err)
	assert.Equal(t, dagrun.RefusedUnsupported, reason)
	reason, err = change(codes.Unavailable)
	require.Error(t, err)
	assert.Empty(t, reason)
}
