// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// ConversationClient opens the streams that read and keep a conversation of
// the root DAG-run of an attempt on a worker. The client that New returns
// implements it.
type ConversationClient interface {
	// FetchConversation opens the stream of a conversation on owner, the
	// coordinator that owns the attempt, or on any healthy coordinator when
	// owner is empty.
	FetchConversation(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.FetchConversationRequest) (coordinatorv1.CoordinatorService_FetchConversationClient, error)
	// KeepConversationTurn opens the stream of a kept turn on owner, or on
	// any healthy coordinator when owner is empty.
	KeepConversationTurn(ctx context.Context, owner serviceregistry.HostInfo) (coordinatorv1.CoordinatorService_KeepConversationTurnClient, error)
}

var _ ConversationClient = (*clientImpl)(nil)

func (cli *clientImpl) FetchConversation(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.FetchConversationRequest) (coordinatorv1.CoordinatorService_FetchConversationClient, error) {
	return openOwnerStream(cli, ctx, owner, "conversation", func(ctx context.Context, client *client) (coordinatorv1.CoordinatorService_FetchConversationClient, error) {
		return client.client.FetchConversation(ctx, req)
	})
}

func (cli *clientImpl) KeepConversationTurn(ctx context.Context, owner serviceregistry.HostInfo) (coordinatorv1.CoordinatorService_KeepConversationTurnClient, error) {
	return openOwnerStream(cli, ctx, owner, "conversation turn", func(ctx context.Context, client *client) (coordinatorv1.CoordinatorService_KeepConversationTurnClient, error) {
		return client.client.KeepConversationTurn(ctx)
	})
}

// openOwnerStream opens a stream with open on owner, or on any healthy
// coordinator when owner is incomplete.
func openOwnerStream[T any](cli *clientImpl, ctx context.Context, owner serviceregistry.HostInfo, streamType string, open func(context.Context, *client) (T, error)) (T, error) {
	if !completeCoordinatorOwner(owner) {
		return openStreamWithFailover(cli, ctx, streamType, open)
	}
	var stream T
	err := cli.callOwner(ctx, owner, true, func(ctx context.Context, _ serviceregistry.HostInfo, client *client) error {
		var callErr error
		stream, callErr = open(ctx, client)
		return callErr
	})
	return stream, err
}
