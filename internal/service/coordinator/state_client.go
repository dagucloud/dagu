// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var _ StateClient = (*clientImpl)(nil)
var _ dagrun.StateStore = (*stateStoreClient)(nil)

func (cli *clientImpl) GetState(ctx context.Context, req *coordinatorv1.GetStateRequest) (*coordinatorv1.GetStateResponse, error) {
	var resp *coordinatorv1.GetStateResponse
	err := cli.callPinnedStateCoordinator(ctx, stateRefRoutingKey(req.GetRef()), func(ctx context.Context, _ serviceregistry.HostInfo, client *client) error {
		var callErr error
		resp, callErr = client.client.GetState(ctx, req)
		return callErr
	})
	return resp, err
}

func (cli *clientImpl) PutState(ctx context.Context, req *coordinatorv1.PutStateRequest) (*coordinatorv1.PutStateResponse, error) {
	var resp *coordinatorv1.PutStateResponse
	err := cli.callPinnedStateCoordinator(ctx, stateRefRoutingKey(req.GetRef()), func(ctx context.Context, _ serviceregistry.HostInfo, client *client) error {
		var callErr error
		resp, callErr = client.client.PutState(ctx, req)
		return callErr
	})
	return resp, err
}

func (cli *clientImpl) DeleteState(ctx context.Context, req *coordinatorv1.DeleteStateRequest) (*coordinatorv1.DeleteStateResponse, error) {
	var resp *coordinatorv1.DeleteStateResponse
	err := cli.callPinnedStateCoordinator(ctx, stateRefRoutingKey(req.GetRef()), func(ctx context.Context, _ serviceregistry.HostInfo, client *client) error {
		var callErr error
		resp, callErr = client.client.DeleteState(ctx, req)
		return callErr
	})
	return resp, err
}

func (cli *clientImpl) ListState(ctx context.Context, req *coordinatorv1.ListStateRequest) (*coordinatorv1.ListStateResponse, error) {
	var resp *coordinatorv1.ListStateResponse
	err := cli.callPinnedStateCoordinator(ctx, stateListRoutingKey(req), func(ctx context.Context, _ serviceregistry.HostInfo, client *client) error {
		var callErr error
		resp, callErr = client.client.ListState(ctx, req)
		return callErr
	})
	return resp, err
}

func stateRefRoutingKey(ref *coordinatorv1.StateRef) string {
	if ref == nil {
		return "\x00"
	}
	return ref.GetScope() + "\x00" + ref.GetStore()
}

func stateListRoutingKey(req *coordinatorv1.ListStateRequest) string {
	if req == nil {
		return "\x00"
	}
	return req.GetScope() + "\x00" + req.GetStore()
}

type stateStoreClient struct {
	client    StateClient
	namespace *coordinatorv1.NamespaceScope
	caller    *coordinatorv1.CallerAttempt
}

// NewStateStoreClient adapts coordinator state RPCs to the persistent state
// store interface, for the DAG state of the namespace of the attempt run
// names. The zero run addresses the default namespace's own DAGs.
func NewStateStoreClient(client StateClient, run WorkerAttempt) dagrun.StateStore {
	if client == nil {
		return nil
	}
	return &stateStoreClient{
		client:    client,
		namespace: convert.NamespaceScopeToProto(run.Namespace),
		caller:    callerAttemptOf(run),
	}
}

func (s *stateStoreClient) Get(ctx context.Context, ref dagrun.StateRef) (*dagrun.StateEntry, error) {
	if err := ref.Validate(); err != nil {
		return nil, err
	}
	resp, err := s.client.GetState(ctx, &coordinatorv1.GetStateRequest{Ref: stateRefToProto(ref), Namespace: s.namespace, Caller: s.caller})
	if err != nil {
		return nil, stateClientError(err)
	}
	if resp == nil || !resp.GetFound() {
		return nil, dagrun.ErrStateNotFound
	}
	return stateEntryFromProto(resp.GetEntry())
}

func (s *stateStoreClient) Put(ctx context.Context, ref dagrun.StateRef, value json.RawMessage, opts dagrun.StatePutOptions) (*dagrun.StateEntry, error) {
	if err := ref.Validate(); err != nil {
		return nil, err
	}
	normalized, err := dagrun.NormalizeStateValue(value)
	if err != nil {
		return nil, err
	}
	req := &coordinatorv1.PutStateRequest{
		Ref:        stateRefToProto(ref),
		Value:      append([]byte(nil), normalized...),
		CreateOnly: opts.CreateOnly,
		UpdatedBy:  stateUpdateSourceToProto(opts.UpdatedBy),
		Namespace:  s.namespace,
		Caller:     s.caller,
	}
	if opts.ExpectedVersion != nil {
		req.HasExpectedVersion = true
		req.ExpectedVersion = *opts.ExpectedVersion
	}
	resp, err := s.client.PutState(ctx, req)
	if err != nil {
		return nil, stateClientError(err)
	}
	return stateEntryFromProto(resp.GetEntry())
}

func (s *stateStoreClient) Delete(ctx context.Context, ref dagrun.StateRef) (bool, error) {
	if err := ref.Validate(); err != nil {
		return false, err
	}
	resp, err := s.client.DeleteState(ctx, &coordinatorv1.DeleteStateRequest{Ref: stateRefToProto(ref), Namespace: s.namespace, Caller: s.caller})
	if err != nil {
		return false, stateClientError(err)
	}
	return resp.GetDeleted(), nil
}

func (s *stateStoreClient) List(ctx context.Context, opts dagrun.StateListOptions) ([]*dagrun.StateEntry, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	limit := int32(opts.Limit) //nolint:gosec // ListOptions.Validate bounds-checks limit for the proto field.
	resp, err := s.client.ListState(ctx, &coordinatorv1.ListStateRequest{
		Scope:     string(opts.Scope),
		Store:     opts.Store,
		KeyPrefix: opts.KeyPrefix,
		Limit:     limit,
		Namespace: s.namespace,
		Caller:    s.caller,
	})
	if err != nil {
		return nil, stateClientError(err)
	}
	entries := make([]*dagrun.StateEntry, 0, len(resp.GetEntries()))
	for _, item := range resp.GetEntries() {
		entry, err := stateEntryFromProto(item)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func stateEntryFromProto(entry *coordinatorv1.StateEntry) (*dagrun.StateEntry, error) {
	if entry == nil {
		return nil, dagrun.ErrStateNotFound
	}
	ref, err := stateRefFromProto(entry.GetRef())
	if err != nil {
		return nil, err
	}
	return &dagrun.StateEntry{
		StateRef:  ref,
		Value:     append(json.RawMessage(nil), entry.GetValue()...),
		Version:   entry.GetVersion(),
		Hash:      entry.GetHash(),
		CreatedAt: time.Unix(0, entry.GetCreatedAt()).UTC(),
		UpdatedAt: time.Unix(0, entry.GetUpdatedAt()).UTC(),
		UpdatedBy: stateUpdateSourceFromProto(entry.GetUpdatedBy()),
	}, nil
}

func stateClientError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, dagrun.ErrStateNotFound) || errors.Is(err, dagrun.ErrStateConflict) || errors.Is(err, dagrun.ErrInvalidStateRef) || errors.Is(err, dagrun.ErrInvalidStateValue) || errors.Is(err, dagrun.ErrStateValueTooLarge) {
		return err
	}
	st, ok := status.FromError(err)
	if !ok {
		return err
	}
	switch st.Code() { //nolint:exhaustive // State RPCs only translate domain-specific status codes.
	case codes.NotFound:
		return dagrun.ErrStateNotFound
	case codes.Aborted:
		return dagrun.ErrStateConflict
	case codes.InvalidArgument:
		return stateInvalidArgumentError(st.Message())
	default:
		return err
	}
}

func stateInvalidArgumentError(message string) error {
	switch {
	case strings.Contains(message, dagrun.ErrInvalidStateRef.Error()):
		return dagrun.ErrInvalidStateRef
	case strings.Contains(message, dagrun.ErrStateValueTooLarge.Error()):
		return dagrun.ErrStateValueTooLarge
	case strings.Contains(message, dagrun.ErrInvalidStateValue.Error()):
		return dagrun.ErrInvalidStateValue
	default:
		return dagrun.ErrInvalidStateValue
	}
}
