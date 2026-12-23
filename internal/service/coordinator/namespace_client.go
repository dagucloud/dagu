// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"errors"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/runtime/workspacebundle"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// errClientWithoutNamespaces refuses a call that must address a namespace
// through a client that cannot.
var errClientWithoutNamespaces = errors.New("the coordinator client cannot address a namespace")

// namespaceCaller addresses a namespace in the calls of a Client whose arguments
// name none.
type namespaceCaller interface {
	getDAGRunStatus(ctx context.Context, scope dispatch.NamespaceScope, caller *coordinatorv1.CallerAttempt, dagName, dagRunID string, rootRef *ir.DAGRunRef, chatMessages bool) (*dispatch.DAGRunStatusResult, error)
	requestCancel(ctx context.Context, scope dispatch.NamespaceScope, dagName, dagRunID string, rootRef *ir.DAGRunRef) error
	getDAG(ctx context.Context, scope dispatch.NamespaceScope, caller *coordinatorv1.CallerAttempt, name string) (string, error)
}

var (
	_ namespaceCaller   = (*clientImpl)(nil)
	_ RetryStatusClient = (*clientImpl)(nil)
	_ RetryStatusClient = (*namespaceClient)(nil)
)

// RetryStatusClient reads the status that a retry of a DAG-run starts from.
type RetryStatusClient interface {
	// GetRetryStatus is Client.GetDAGRunStatus with the messages of the chat
	// and ask_user steps of the DAG-run in the status.
	GetRetryStatus(ctx context.Context, dagName, dagRunID string, rootRef *ir.DAGRunRef) (*dispatch.DAGRunStatusResult, error)
}

// InNamespace returns a client whose calls for runs address the runs that
// scope addresses: the tasks it dispatches, the statuses, logs, and
// artifacts it reports, and the runs and DAGs it reads or cancels. It
// returns c itself for the default namespace's own DAGs.
func InNamespace(c Client, scope dispatch.NamespaceScope) Client {
	if c == nil || scope == (dispatch.NamespaceScope{}) {
		return c
	}
	return &namespaceClient{Client: c, scope: scope, namespace: convert.NamespaceScopeToProto(scope)}
}

// InAttempt returns a client whose calls for runs address the namespace of the
// attempt run names, as InNamespace does, and name that attempt where the
// coordinator ties a call to its caller. It returns c itself for an attempt
// of the default namespace's own DAGs.
func InAttempt(c Client, run WorkerAttempt) Client {
	if c == nil || run.Namespace == (dispatch.NamespaceScope{}) {
		return c
	}
	return &namespaceClient{
		Client:    c,
		scope:     run.Namespace,
		namespace: convert.NamespaceScopeToProto(run.Namespace),
		caller:    callerAttemptOf(run),
	}
}

// namespaceClient is a Client that addresses one namespace's runs.
type namespaceClient struct {
	Client
	scope     dispatch.NamespaceScope
	namespace *coordinatorv1.NamespaceScope
	// caller is the attempt the client's calls act for, or nil.
	caller *coordinatorv1.CallerAttempt
}

func (c *namespaceClient) Dispatch(ctx context.Context, req dispatch.DispatchRequest) error {
	if req.Task != nil && req.Task.Namespace == (dispatch.NamespaceScope{}) {
		task := *req.Task
		task.Namespace = c.scope
		req.Task = &task
	}
	return c.Client.Dispatch(ctx, req)
}

func (c *namespaceClient) GetDAGRunStatus(ctx context.Context, dagName, dagRunID string, rootRef *ir.DAGRunRef) (*dispatch.DAGRunStatusResult, error) {
	caller, ok := c.Client.(namespaceCaller)
	if !ok {
		return nil, errClientWithoutNamespaces
	}
	return caller.getDAGRunStatus(ctx, c.scope, c.caller, dagName, dagRunID, rootRef, false)
}

func (c *namespaceClient) GetRetryStatus(ctx context.Context, dagName, dagRunID string, rootRef *ir.DAGRunRef) (*dispatch.DAGRunStatusResult, error) {
	caller, ok := c.Client.(namespaceCaller)
	if !ok {
		return nil, errClientWithoutNamespaces
	}
	return caller.getDAGRunStatus(ctx, c.scope, c.caller, dagName, dagRunID, rootRef, true)
}

func (c *namespaceClient) RequestCancel(ctx context.Context, dagName, dagRunID string, rootRef *ir.DAGRunRef) error {
	caller, ok := c.Client.(namespaceCaller)
	if !ok {
		return errClientWithoutNamespaces
	}
	return caller.requestCancel(ctx, c.scope, dagName, dagRunID, rootRef)
}

func (c *namespaceClient) GetDAG(ctx context.Context, name string) (string, error) {
	caller, ok := c.Client.(namespaceCaller)
	if !ok {
		return "", errClientWithoutNamespaces
	}
	return caller.getDAG(ctx, c.scope, c.caller, name)
}

func (c *namespaceClient) ReportStatus(ctx context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
	req.Namespace = c.namespace
	return c.Client.ReportStatus(ctx, req)
}

func (c *namespaceClient) ReportStatusTo(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
	req.Namespace = c.namespace
	return c.Client.ReportStatusTo(ctx, owner, req)
}

func (c *namespaceClient) StreamLogs(ctx context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
	return c.logStream(c.Client.StreamLogs(ctx))
}

func (c *namespaceClient) StreamLogsTo(ctx context.Context, owner serviceregistry.HostInfo) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
	return c.logStream(c.Client.StreamLogsTo(ctx, owner))
}

func (c *namespaceClient) logStream(stream coordinatorv1.CoordinatorService_StreamLogsClient, err error) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
	if err != nil {
		return nil, err
	}
	return &namespaceLogStream{CoordinatorService_StreamLogsClient: stream, namespace: c.namespace}, nil
}

func (c *namespaceClient) StreamArtifacts(ctx context.Context) (coordinatorv1.CoordinatorService_StreamArtifactsClient, error) {
	return c.artifactStream(c.Client.StreamArtifacts(ctx))
}

func (c *namespaceClient) StreamArtifactsTo(ctx context.Context, owner serviceregistry.HostInfo) (coordinatorv1.CoordinatorService_StreamArtifactsClient, error) {
	return c.artifactStream(c.Client.StreamArtifactsTo(ctx, owner))
}

func (c *namespaceClient) artifactStream(stream coordinatorv1.CoordinatorService_StreamArtifactsClient, err error) (coordinatorv1.CoordinatorService_StreamArtifactsClient, error) {
	if err != nil {
		return nil, err
	}
	return &namespaceArtifactStream{CoordinatorService_StreamArtifactsClient: stream, namespace: c.namespace}, nil
}

// PutWorkspaceBundle and GetWorkspaceBundle reach the server-wide bundle
// store, which every namespace shares.
func (c *namespaceClient) PutWorkspaceBundle(ctx context.Context, desc workspacebundle.Descriptor, data []byte) error {
	bundles, ok := c.Client.(workspacebundle.Client)
	if !ok {
		return errors.New("the coordinator client does not support workspace bundles")
	}
	return bundles.PutWorkspaceBundle(ctx, desc, data)
}

func (c *namespaceClient) GetWorkspaceBundle(ctx context.Context, digest string) ([]byte, error) {
	bundles, ok := c.Client.(workspacebundle.Client)
	if !ok {
		return nil, errors.New("the coordinator client does not support workspace bundles")
	}
	return bundles.GetWorkspaceBundle(ctx, digest)
}

// namespaceLogStream sends log chunks that address one namespace.
type namespaceLogStream struct {
	coordinatorv1.CoordinatorService_StreamLogsClient
	namespace *coordinatorv1.NamespaceScope
}

func (s *namespaceLogStream) Send(chunk *coordinatorv1.LogChunk) error {
	chunk.Namespace = s.namespace
	return s.CoordinatorService_StreamLogsClient.Send(chunk)
}

// namespaceArtifactStream sends artifact chunks that address one namespace.
type namespaceArtifactStream struct {
	coordinatorv1.CoordinatorService_StreamArtifactsClient
	namespace *coordinatorv1.NamespaceScope
}

func (s *namespaceArtifactStream) Send(chunk *coordinatorv1.ArtifactChunk) error {
	chunk.Namespace = s.namespace
	return s.CoordinatorService_StreamArtifactsClient.Send(chunk)
}
