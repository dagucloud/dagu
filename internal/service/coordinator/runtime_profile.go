// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"errors"
	"fmt"
	"time"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	profilepkg "github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	secretpkg "github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type RuntimeProfileClient interface {
	ResolveRuntimeProfile(context.Context, serviceregistry.HostInfo, profilepkg.RuntimeRequest, RuntimeProfileRun) (*profilepkg.RuntimeResolved, error)
}

type RuntimeProfileRun struct {
	WorkerID   string
	AttemptKey string
	AttemptID  string
	DAGName    string
	// Project is the project whose run the attempt runs.
	Project dispatch.ProjectScope
}

const runtimeProfileAccessDenied = "runtime profile access denied"

type runtimeProfileResolver struct {
	client   RuntimeProfileClient
	owner    serviceregistry.HostInfo
	run      RuntimeProfileRun
	fallback profilepkg.RuntimeResolver
}

func NewRuntimeProfileResolver(
	client RuntimeProfileClient,
	owner serviceregistry.HostInfo,
	run RuntimeProfileRun,
	fallback profilepkg.RuntimeResolver,
) profilepkg.RuntimeResolver {
	if client == nil {
		return fallback
	}
	return &runtimeProfileResolver{client: client, owner: owner, run: run, fallback: fallback}
}

func (r *runtimeProfileResolver) ResolveRuntime(ctx context.Context, req profilepkg.RuntimeRequest) (*profilepkg.RuntimeResolved, error) {
	resolved, err := r.client.ResolveRuntimeProfile(ctx, r.owner, req, r.run)
	if status.Code(err) == codes.Unimplemented && r.fallback != nil {
		return r.fallback.ResolveRuntime(ctx, req)
	}
	return resolved, err
}

func (cli *clientImpl) ResolveRuntimeProfile(
	ctx context.Context,
	owner serviceregistry.HostInfo,
	req profilepkg.RuntimeRequest,
	run RuntimeProfileRun,
) (*profilepkg.RuntimeResolved, error) {
	if emptyCoordinatorOwner(owner) {
		return cli.resolveRuntimeProfile(ctx, runtimeProfileRequest(req, run))
	}
	if !completeCoordinatorOwner(owner) {
		return nil, fmt.Errorf("runtime profile owner coordinator endpoint is incomplete")
	}

	var resp *coordinatorv1.ResolveRuntimeProfileResponse
	err := cli.callOwner(ctx, owner, false, func(ctx context.Context, member serviceregistry.HostInfo, client *client) error {
		var callErr error
		resp, callErr = resolveRuntimeProfileRPC(ctx, member.ID, client, runtimeProfileRequest(req, run))
		return callErr
	})
	if err != nil {
		return nil, err
	}
	return runtimeProfileFromProto(resp)
}

func (cli *clientImpl) resolveRuntimeProfile(ctx context.Context, req *coordinatorv1.ResolveRuntimeProfileRequest) (*profilepkg.RuntimeResolved, error) {
	members, err := cli.getCoordinatorMembers(ctx)
	if err != nil {
		return nil, err
	}

	var resp *coordinatorv1.ResolveRuntimeProfileResponse
	err = cli.attemptCall(ctx, members, func(ctx context.Context, member serviceregistry.HostInfo, client *client) error {
		var callErr error
		resp, callErr = resolveRuntimeProfileRPC(ctx, member.ID, client, req)
		return callErr
	})
	if err != nil {
		return nil, err
	}
	return runtimeProfileFromProto(resp)
}

func resolveRuntimeProfileRPC(
	ctx context.Context,
	coordinatorID string,
	client *client,
	req *coordinatorv1.ResolveRuntimeProfileRequest,
) (*coordinatorv1.ResolveRuntimeProfileResponse, error) {
	resp, err := client.client.ResolveRuntimeProfile(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("resolve runtime profile failed: %w", err)
	}
	if resp == nil {
		return nil, fmt.Errorf("coordinator %s returned empty runtime profile response", coordinatorID)
	}
	return resp, nil
}

func runtimeProfileRequest(req profilepkg.RuntimeRequest, run RuntimeProfileRun) *coordinatorv1.ResolveRuntimeProfileRequest {
	return &coordinatorv1.ResolveRuntimeProfileRequest{
		WorkerId:    run.WorkerID,
		AttemptKey:  run.AttemptKey,
		AttemptId:   run.AttemptID,
		ProfileName: req.ProfileName,
		Workspace:   req.Workspace,
		DagName:     run.DAGName,
		Project:     convert.ProjectScopeToProto(run.Project),
	}
}

func (h *Handler) ResolveRuntimeProfile(
	ctx context.Context,
	req *coordinatorv1.ResolveRuntimeProfileRequest,
) (*coordinatorv1.ResolveRuntimeProfileResponse, error) {
	ctx, err := h.inProjectOf(ctx, req.GetProject())
	if err != nil {
		return nil, err
	}
	if h.stores(ctx).ProfileStore == nil {
		return nil, status.Error(codes.FailedPrecondition, "profile store is not configured")
	}
	if err := h.authorizeRuntimeProfile(ctx, req); err != nil {
		return nil, err
	}

	resolved, err := h.runtimeProfileResolver(ctx).ResolveRuntime(ctx, profilepkg.RuntimeRequest{
		ProfileName: req.GetProfileName(),
		Workspace:   req.GetWorkspace(),
	})
	if err != nil {
		return nil, runtimeProfileRPCError(err)
	}
	return runtimeProfileToProto(resolved), nil
}

// runtimeProfileResolver returns the resolver for workers' requests. While
// projects are on, the workspace a request names adds no layer.
func (h *Handler) runtimeProfileResolver(ctx context.Context) profilepkg.RuntimeResolver {
	if h.projectsEnabled {
		return profilepkg.NewProjectResolver(h.stores(ctx).ProfileStore, h.stores(ctx).SecretStore)
	}
	return profilepkg.NewResolver(h.stores(ctx).ProfileStore, h.stores(ctx).SecretStore)
}

func (h *Handler) authorizeRuntimeProfile(ctx context.Context, req *coordinatorv1.ResolveRuntimeProfileRequest) error {
	if req == nil {
		return status.Error(codes.InvalidArgument, "runtime profile request is required")
	}
	if req.GetWorkerId() == "" || req.GetAttemptKey() == "" || req.GetAttemptId() == "" {
		return status.Error(codes.InvalidArgument, "worker_id, attempt_key, and attempt_id are required")
	}
	if h.dagRunLeaseStore == nil {
		return status.Error(codes.FailedPrecondition, "dag-run lease store is not configured")
	}
	if h.stores(ctx).DAGRunRepository == nil {
		return status.Error(codes.FailedPrecondition, "DAG-run repository is not configured")
	}

	lease, err := h.dagRunLeaseStore.Get(ctx, req.GetAttemptKey())
	if err != nil {
		if errors.Is(err, dispatch.ErrDAGRunLeaseNotFound) {
			return status.Error(codes.PermissionDenied, runtimeProfileAccessDenied)
		}
		return status.Error(codes.Internal, err.Error())
	}
	if lease.WorkerID != req.GetWorkerId() || lease.AttemptID != req.GetAttemptId() || !h.heldByCaller(ctx, lease) {
		return status.Error(codes.PermissionDenied, runtimeProfileAccessDenied)
	}
	if err := h.checkLeasePool(ctx, lease.WorkerPool); err != nil {
		return err
	}
	if !lease.IsFresh(time.Now().UTC(), h.staleLeaseThreshold) {
		return status.Error(codes.PermissionDenied, runtimeProfileAccessDenied)
	}

	attempt, err := h.authorizedAttempt(ctx, lease, runtimeProfileAccessDenied)
	if err != nil {
		return err
	}
	if err := h.authorizeProfileWorkspace(ctx, attempt, req.GetDagName(), req.GetWorkspace()); err != nil {
		return err
	}

	current, err := attempt.ReadStatus(ctx)
	if err != nil {
		if errors.Is(err, dagrun.ErrNoStatusData) || errors.Is(err, dagrun.ErrCorruptedStatusData) {
			return status.Error(codes.PermissionDenied, runtimeProfileAccessDenied)
		}
		return status.Error(codes.Internal, err.Error())
	}
	profileName, err := h.leaseProfileName(ctx, lease, current, lease.Root)
	if errors.Is(err, errProfileMismatch) {
		return status.Error(codes.PermissionDenied, runtimeProfileAccessDenied)
	}
	if err != nil {
		return status.Error(codes.Internal, err.Error())
	}
	if profileName != req.GetProfileName() {
		return status.Error(codes.PermissionDenied, runtimeProfileAccessDenied)
	}
	if err := h.pinLeaseProfile(ctx, lease, profileName); err != nil {
		if errors.Is(err, errProfileMismatch) {
			return status.Error(codes.PermissionDenied, runtimeProfileAccessDenied)
		}
		return status.Error(codes.Internal, err.Error())
	}
	return nil
}

// authorizeProfileWorkspace lets a request name the workspace of the DAG it
// acts for. Every child at any depth of a run on a worker acts under the
// run's lease. A DAG the run reaches through children named as written that
// runs a child named by a reference may run a child of any name, labeled
// with that DAG's workspace or with none, so a name the run does not reach is
// served for either workspace of such a DAG.
func (h *Handler) authorizeProfileWorkspace(ctx context.Context, attempt dagrun.Attempt, dagName, workspaceName string) error {
	requested := secretpkg.NormalizeWorkspace(workspaceName)
	dag, err := h.authorizedDAG(ctx, attempt, dagName, runtimeProfileAccessDenied)
	if status.Code(err) == codes.PermissionDenied {
		return h.authorizeUnreachedProfile(ctx, attempt, requested)
	}
	if err != nil {
		return err
	}
	if requested != dagWorkspace(dag) {
		return status.Error(codes.PermissionDenied, runtimeProfileAccessDenied)
	}
	return nil
}

func (h *Handler) authorizeUnreachedProfile(ctx context.Context, attempt dagrun.Attempt, requested string) error {
	dag, err := h.authorizedDAG(ctx, attempt, "", runtimeProfileAccessDenied)
	if err != nil {
		return err
	}
	workspaces := make(map[string]struct{})
	h.referenceParentWorkspaces(ctx, dag, map[string]struct{}{dag.Name: {}}, workspaces)
	if len(workspaces) == 0 {
		return status.Error(codes.PermissionDenied, runtimeProfileAccessDenied)
	}
	if _, found := workspaces[requested]; found || requested == secretpkg.GlobalWorkspace {
		return nil
	}
	return status.Error(codes.PermissionDenied, runtimeProfileAccessDenied)
}

// referenceParentWorkspaces adds to found the workspace of each DAG reached
// from dag through children named as written, dag and its local DAGs
// included, that runs a child whose name holds a reference.
func (h *Handler) referenceParentWorkspaces(ctx context.Context, dag *ir.DAG, visited, found map[string]struct{}) {
	eachLocalDAG(dag, func(current *ir.DAG) {
		eachOwnSubDAG(current, func(child *ir.SubDAG) {
			if cmnvalue.HasAnyReference(child.Name) {
				found[dagWorkspace(current)] = struct{}{}
			}
		})
	})
	if h.stores(ctx).DAGRepository == nil {
		return
	}
	for _, childName := range externalSubDAGNames(dag) {
		if _, seen := visited[childName]; seen || cmnvalue.HasAnyReference(childName) {
			continue
		}
		visited[childName] = struct{}{}
		child, err := h.stores(ctx).DAGRepository.GetDetails(ctx, childName, persis.DAGLoadOptions{})
		if err != nil {
			continue
		}
		h.referenceParentWorkspaces(ctx, child, visited, found)
	}
}

func runtimeProfileToProto(resolved *profilepkg.RuntimeResolved) *coordinatorv1.ResolveRuntimeProfileResponse {
	if resolved == nil {
		return &coordinatorv1.ResolveRuntimeProfileResponse{}
	}
	return &coordinatorv1.ResolveRuntimeProfileResponse{
		Defaults: runtimeProfileLayerToProto(resolved.Defaults),
		Selected: runtimeProfileLayerToProto(resolved.Selected),
	}
}

func runtimeProfileLayerToProto(layer *profilepkg.Resolved) *coordinatorv1.RuntimeProfileLayer {
	if layer == nil {
		return nil
	}
	entries := make([]*coordinatorv1.RuntimeProfileEntry, 0, len(layer.Entries))
	for _, entry := range layer.Entries {
		value := layer.Variables[entry.Key]
		if entry.Kind == profilepkg.EntryKindSecret {
			value = layer.Secrets[entry.Key]
		}
		entries = append(entries, &coordinatorv1.RuntimeProfileEntry{
			Key: entry.Key, Kind: string(entry.Kind), Value: value,
		})
	}
	return &coordinatorv1.RuntimeProfileLayer{Name: layer.Name, Entries: entries}
}

func runtimeProfileFromProto(resp *coordinatorv1.ResolveRuntimeProfileResponse) (*profilepkg.RuntimeResolved, error) {
	if resp == nil {
		return nil, fmt.Errorf("runtime profile response is empty")
	}
	defaults, err := runtimeProfileLayerFromProto(resp.GetDefaults())
	if err != nil {
		return nil, err
	}
	selected, err := runtimeProfileLayerFromProto(resp.GetSelected())
	if err != nil {
		return nil, err
	}
	return &profilepkg.RuntimeResolved{Defaults: defaults, Selected: selected}, nil
}

func runtimeProfileLayerFromProto(layer *coordinatorv1.RuntimeProfileLayer) (*profilepkg.Resolved, error) {
	if layer == nil {
		return nil, nil
	}
	resolved := &profilepkg.Resolved{
		Name: layer.GetName(), Variables: make(map[string]string), Secrets: make(map[string]string),
		Entries: make([]profilepkg.ResolvedEntry, 0, len(layer.GetEntries())),
	}
	for _, entry := range layer.GetEntries() {
		kind := profilepkg.EntryKind(entry.GetKind())
		switch kind {
		case profilepkg.EntryKindVariable:
			resolved.Variables[entry.GetKey()] = entry.GetValue()
		case profilepkg.EntryKindSecret:
			resolved.Secrets[entry.GetKey()] = entry.GetValue()
		default:
			return nil, fmt.Errorf("unsupported runtime profile entry kind %q", entry.GetKind())
		}
		resolved.Entries = append(resolved.Entries, profilepkg.ResolvedEntry{Key: entry.GetKey(), Kind: kind})
	}
	return resolved, nil
}

func runtimeProfileRPCError(err error) error {
	switch {
	case errors.Is(err, profilepkg.ErrInvalidName), errors.Is(err, secretpkg.ErrInvalidWorkspace):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, profilepkg.ErrNotFound), errors.Is(err, secretpkg.ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, profilepkg.ErrDisabled), errors.Is(err, secretpkg.ErrDisabled), errors.Is(err, secretpkg.ErrNoValue):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, err.Error())
	default:
		return status.Error(codes.Internal, err.Error())
	}
}
