// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/setup"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/pagination"
	"github.com/dagucloud/dagu/v2/internal/persis"
	secretpkg "github.com/dagucloud/dagu/v2/internal/secret"
)

// inlineSubjectNote warns of a sub that names a DAG by its name alone.
var inlineSubjectNote = api.IdentitySetupNote{
	Code: api.IdentitySetupNoteCodeInlineSubject,
	Message: "The sub holds only the name of this DAG, since its file is outside the DAG directory. " +
		"Anyone who may run an inline spec in this namespace can give it the same name, and its run gets the same sub. " +
		"For a sub that names the file, keep the file or a link to it in the DAG directory. " +
		"Whoever can write DAGs on this server can still get a token with that sub.",
}

// errNoIdentityKey is why a caller who may not create the server's first key
// gets no setup that holds it.
var errNoIdentityKey = errors.New("this server has no signing key yet, and the setup for this provider must hold it. " +
	"Someone who may create connections here, such as a manager or an admin, creates the key by opening this setup")

// errCannotSign stands for the reason of a server that cannot sign tokens, for
// a caller who may not read it.
var errCannotSign = errors.New("the server cannot sign identity tokens. An admin finds the reason in the server's log")

// GetIdentitySetup returns what the provider of an identity must trust, and
// the documents that make it do so.
func (a *API) GetIdentitySetup(ctx context.Context, request api.GetIdentitySetupRequestObject) (api.GetIdentitySetupResponseObject, error) {
	id, err := a.namedIdentity(ctx, request.Params.Workspace, request.Body)
	if err != nil {
		return nil, err
	}
	resp := api.GetIdentitySetup200JSONResponse{
		Provider:      api.ConnectionProviderName(id.target.Provider),
		Identity:      *toConnectionIdentity(&id.target),
		TrustBoundary: setup.TrustBoundary,
		Notes:         []api.IdentitySetupNote{},
	}
	if err := a.setUpIdentity(ctx, id, &resp); err != nil {
		if refused, ok := errors.AsType[*Error](err); ok {
			return nil, refused
		}
		resp.Error = new(err.Error())
		switch {
		case errors.Is(err, errNoIdentityKey):
			resp.ErrorCode = new(api.IdentitySetupErrorCodeNoKey)
		case errors.Is(err, identity.ErrNotConnected):
			resp.ErrorCode = new(api.IdentitySetupErrorCodeNotConnected)
		}
	}
	return resp, nil
}

// namedIdentity is an identity that a request names, and whose tokens it is
// about.
type namedIdentity struct {
	identityOwner
	// name is the identity's in its tokens: that of a connection, or the
	// provider of a target that the DAG holds.
	name   string
	target ir.IdentityTarget
	// definition is the DAG of the tokens, or nil without one.
	definition *ir.DAG
}

// identityOwner is what the subject of an identity token names besides the
// server.
type identityOwner struct {
	// workspace is the workspace whose connections the owner uses, as a
	// request names it.
	workspace *string
	// namespace is what the subject names, or empty for the default one.
	namespace string
	// dag is zero for an owner that is no DAG.
	dag identity.DAGRef
}

// namedIdentity returns the identity that body names, with its defaults, once
// the caller may see it and its DAG.
func (a *API) namedIdentity(ctx context.Context, rawWorkspace *string, body *api.IdentityRequest) (namedIdentity, error) {
	if body == nil {
		return namedIdentity{}, ErrInvalidRequestBody
	}
	dagFile, name := valueOf(body.Dag), valueOf(body.Identity)
	named := ir.Identity{Connection: name}
	var owner identityOwner
	var definition *ir.DAG
	if dagFile == "" {
		if name == "" {
			return namedIdentity{}, badConnectionRequest("Name a DAG, or an identity connection as identity")
		}
		ws, err := a.connectionOwner(ctx, rawWorkspace, auth.Role.IsSet)
		if err != nil {
			return namedIdentity{}, err
		}
		owner = identityOwner{workspace: rawWorkspace, namespace: a.identityNamespace(ws)}
	} else {
		var err error
		if definition, err = a.identityDAG(ctx, dagFile); err != nil {
			return namedIdentity{}, err
		}
		if owner, err = a.identityOwnerOf(ctx, rawWorkspace, dagFile, definition); err != nil {
			return namedIdentity{}, err
		}
		if named, err = pickIdentity(dagFile, definition, name); err != nil {
			return namedIdentity{}, err
		}
	}

	id := namedIdentity{identityOwner: owner, name: named.Connection, definition: definition}
	target := named.Target
	if target == nil {
		conn, err := a.identityConnection(ctx, owner.workspace, named.Connection, dagFile)
		if err != nil {
			return namedIdentity{}, err
		}
		target = conn.Identity
	} else {
		id.name = string(target.Provider)
	}
	id.target = target.WithDefaults()
	if id.target.Scope == ir.IdentityScopeDAG && dagFile == "" {
		return namedIdentity{}, badConnectionRequest(fmt.Sprintf(
			"The scope of %s is dag, so a provider trusts it for one DAG at a time. Name the DAG too, as in 'dagu identity setup <dag> --identity %s'", name, name))
	}
	return id, nil
}

// identityDAG returns the DAG that name, a file name, finds, as a run of it
// loads it.
func (a *API) identityDAG(ctx context.Context, name string) (*ir.DAG, error) {
	if err := ir.ValidateDAGName(name); err != nil {
		return nil, badConnectionRequest(err.Error())
	}
	listed, err := a.listedDAGName(ctx, name)
	if err != nil {
		return nil, err
	}
	if _, external := a.externalSubject(ctx); external && listed != name {
		// The policy was asked about name, which may not be what it calls the DAG.
		return nil, a.noDAGFile(ctx, name)
	}
	dag, err := a.dagRepository.GetDetails(ctx, listed, persis.DAGLoadOptions{AllowBuildErrors: true})
	if err == nil {
		dag, err = a.libraryDAGByLink(ctx, listed, dag)
	}
	if errors.Is(err, persis.ErrDAGNotFound) || errors.Is(err, os.ErrNotExist) {
		return nil, a.noDAGFile(ctx, name)
	}
	if err != nil {
		return nil, err
	}
	if err := a.requireWorkspaceVisible(ctx, dagWorkspaceName(dag)); err != nil {
		return nil, err
	}
	if err := a.checkNamespaceDAGRun(ctx, name, dag); err != nil {
		return nil, badConnectionRequest(fmt.Sprintf("%s is a DAG of the library. Name it with library=true, or --library in the CLI", name))
	}
	if err := buildErrorsToAPIError(dag.BuildErrors); err != nil {
		return nil, err
	}
	return dag, nil
}

// noDAGFile returns the error for name, which is no DAG's file name. It gives the
// file name of a DAG that has name in its definition, as dagu ls lists it.
func (a *API) noDAGFile(ctx context.Context, name string) error {
	missing := &Error{Code: api.ErrorCodeNotFound, Message: fmt.Sprintf("There is no DAG %s. Use the name of its file, without .yaml", name), HTTPStatus: http.StatusNotFound}
	if _, external := a.externalSubject(ctx); external {
		// The policy allowed name, and was not asked about another file.
		return missing
	}
	all := pagination.NewPaginator(1, math.MaxInt)
	found, _, err := a.dagRepository.List(ctx, persis.DAGListOptions{Paginator: &all, Name: name})
	if err != nil {
		return err
	}
	for _, item := range found.Items {
		if item.Name == name && a.requireWorkspaceVisible(ctx, dagWorkspaceName(item.DAG)) == nil {
			missing.Message = fmt.Sprintf("The DAG %s is in the file %s. Use the name of the file", name, item.ID)
			break
		}
	}
	return missing
}

// identityOwnerOf returns the owner that dag, the DAG of file, is. It refuses a
// rawWorkspace that is not the DAG's.
func (a *API) identityOwnerOf(ctx context.Context, rawWorkspace *string, file string, dag *ir.DAG) (identityOwner, error) {
	owner := identityOwner{workspace: rawWorkspace, namespace: a.connectionNamespace(), dag: identity.DAGFile{
		Path:       dag.SubjectFile(),
		Name:       dag.Name,
		DAGsDir:    a.config.Paths.DAGsDir,
		LibraryDir: a.config.Paths.AltDAGsDir,
	}.Ref()}
	if owner.namespace != "" {
		// Its connections take no workspace.
		_, err := a.connectionOwner(ctx, rawWorkspace, auth.Role.IsSet)
		return owner, err
	}

	workspaceName := dagWorkspaceName(dag)
	if workspaceName == invalidWorkspaceLabelName {
		return identityOwner{}, badConnectionRequest(fmt.Sprintf("The workspace labels of the DAG %s name no single valid workspace", file))
	}
	if rawWorkspace != nil {
		given, err := parseConnectionWorkspace(rawWorkspace)
		if err != nil {
			return identityOwner{}, err
		}
		if given != secretpkg.NormalizeWorkspace(workspaceName) {
			return identityOwner{}, badConnectionRequest(fmt.Sprintf(
				"The DAG %s is not of the workspace %s", file, connectionWorkspaceToAPI(given)))
		}
	}
	owner.workspace, owner.namespace = &workspaceName, workspaceName
	return owner, nil
}

// pickIdentity returns the identity of dag, the DAG of file, that name stands
// for, or its only one for an empty name. A name that the DAG lacks is that of a
// connection, which a provider may trust before the DAG names it.
func pickIdentity(file string, dag *ir.DAG, name string) (ir.Identity, error) {
	identities := identitiesIn(dag)
	if i := slices.IndexFunc(identities, func(id ir.Identity) bool { return identityName(id) == name }); i >= 0 {
		return identities[i], nil
	}
	var found []ir.Identity
	count := map[string]int{} // By shortIdentityName.
	for _, id := range identities {
		if short := shortIdentityName(id); name == "" || name == short {
			found = append(found, id)
			count[short]++
		}
	}
	switch {
	case len(found) == 1:
		return found[0], nil
	case len(found) > 1:
		names := make([]string, len(found))
		for i, id := range found {
			if names[i] = shortIdentityName(id); count[names[i]] > 1 {
				names[i] = identityName(id)
			}
		}
		return ir.Identity{}, badConnectionRequest(fmt.Sprintf(
			"The DAG %s has several identities. Choose one with identity, or --identity in the CLI: %s", file, strings.Join(names, " or ")))
	case name != "":
		return ir.Identity{Connection: name}, nil
	}
	return ir.Identity{}, badConnectionRequest(fmt.Sprintf("The DAG %s names no identity. Add one to its YAML, as in "+
		"'identity: {aws: arn:aws:iam::<account>:role/<role>}', or 'identity: <name>' for an identity connection", file))
}

// identitiesIn returns the identities that dag and the DAGs in its file name,
// each once. Their tokens have one sub, since it names the file.
func identitiesIn(dag *ir.DAG) []ir.Identity {
	dags := []*ir.DAG{dag}
	for _, name := range slices.Sorted(maps.Keys(dag.LocalDAGs)) {
		dags = append(dags, dag.LocalDAGs[name])
	}
	var identities []ir.Identity
	for _, dag := range dags {
		for _, use := range dag.IdentityUses() {
			if !slices.ContainsFunc(identities, func(id ir.Identity) bool { return reflect.DeepEqual(id, use.Identity) }) {
				identities = append(identities, use.Identity)
			}
		}
	}
	return identities
}

// identityName returns the name that id alone has among the identities of a DAG:
// that of a connection, which holds no colon, or the provider of a target with
// all its settings.
func identityName(id ir.Identity) string {
	if id.Target == nil {
		return id.Connection
	}
	var settings []string
	for _, setting := range id.Target.Settings() {
		value := *setting.Value
		if value == "" {
			continue
		}
		// Quoted, a value cannot read as another setting.
		if strings.ContainsAny(value, `,="`) {
			value = strconv.Quote(value)
		}
		settings = append(settings, setting.Name+"="+value)
	}
	return string(id.Target.Provider) + ":" + strings.Join(settings, ",")
}

// shortIdentityName returns the name that a person gives id where no other
// identity of the DAG has it, such as the ARN of a role.
func shortIdentityName(id ir.Identity) string {
	if id.Target == nil || id.Target.Provider == ir.IdentityProviderOIDC {
		// An audience can be the name of a connection that the DAG lacks.
		return identityName(id)
	}
	return id.Target.Name()
}

// identityConnection returns the identity connection name of workspace. dagFile
// is the DAG that uses it, or empty.
func (a *API) identityConnection(ctx context.Context, workspace *string, name, dagFile string) (*connection.Connection, error) {
	if !a.ConnectionsEnabled() {
		return nil, errConnectionsUnavailable
	}
	conn, err := a.getConnection(ctx, name, workspace, auth.Role.IsSet)
	if errors.Is(err, errConnectionNotFound) {
		message := fmt.Sprintf("There is no connection %s. 'dagu connection add' adds one", name)
		if dagFile != "" {
			message = fmt.Sprintf("The DAG %s holds no identity %s, and there is no connection of that name. "+
				"Leave the name out for what the DAG holds, or add a connection with 'dagu connection add'", dagFile, name)
		}
		return nil, &Error{Code: api.ErrorCodeNotFound, Message: message, HTTPStatus: http.StatusNotFound}
	}
	if err != nil {
		return nil, err
	}
	if conn.Identity == nil {
		return nil, badConnectionRequest(fmt.Sprintf("Connection %q is no identity connection", conn.Name))
	}
	return conn, nil
}

// listedDAGName returns name, or the file name that the directory of its DAG
// lists when the two differ. A file system that ignores case also finds a DAG by
// other spellings, which are not in the sub of the runs that a schedule starts.
func (a *API) listedDAGName(ctx context.Context, name string) (string, error) {
	path, err := a.dagRepository.Locate(ctx, name)
	if err != nil || path == "" || !fileutil.IsCaseInsensitiveFS(path) {
		// Loading the DAG says why there is none.
		return name, nil
	}
	entries, err := fileutil.ReadDir(filepath.Dir(path))
	if err != nil {
		return "", fmt.Errorf("list the directory of the DAG %s: %w", name, err)
	}
	found, listed := filepath.Base(path), name
	for _, entry := range entries {
		if entry.Name() == found {
			return name, nil
		}
		if strings.EqualFold(entry.Name(), found) {
			listed = entry.Name()
		}
	}
	return listed, nil
}

// identityNamespace returns the namespace that the subject of a DAG names
// whose connections belong to ws, or empty for the default one.
func (a *API) identityNamespace(ws string) string {
	if a.connectionNamespace() == "" && ws == secretpkg.GlobalWorkspace {
		return ""
	}
	return ws
}

// identitySubject returns the sub of the tokens for id.
func (a *API) identitySubject(id namedIdentity) (string, error) {
	if id.dag != (identity.DAGRef{}) {
		// A DAG whose path a sub cannot hold gets no token of any scope.
		if _, err := a.identity.Subject(ir.IdentityScopeDAG, id.namespace, id.dag); err != nil {
			return "", err
		}
	}
	return a.identity.Subject(id.target.Scope, id.namespace, id.dag)
}

// setUpIdentity sets the claims of the tokens for id in resp, and the documents
// that make its provider trust them. The error says why there are no documents;
// resp then holds the claims that are known.
func (a *API) setUpIdentity(ctx context.Context, id namedIdentity, resp *api.GetIdentitySetup200JSONResponse) error {
	status := a.identity.Status(ctx)
	resp.Issuer = ptrOf(status.Issuer)
	if status.ServerID == "" {
		// No sub is known either.
		return a.cannotSign(ctx, status.Err)
	}

	subject, err := a.identitySubject(id)
	if err != nil {
		return err
	}
	resp.Subject = &subject
	if id.target.Scope == ir.IdentityScopeDAG && id.dag.Source == identity.DAGSourceInline {
		resp.Notes = append(resp.Notes, inlineSubjectNote)
	}
	if status.Err != nil {
		return a.cannotSign(ctx, status.Err)
	}
	holdsKeys, keys := setup.HoldsKeys(id.target.Provider), status.Keys
	if len(keys) == 0 {
		// Without a key, only a setup that holds the keys cannot be made.
		if keys, err = a.createIdentityKey(ctx, id.workspace); err != nil && (holdsKeys || !errors.Is(err, errNoIdentityKey)) {
			return err
		}
	}
	var jwks []byte
	if holdsKeys {
		if jwks, err = json.Marshal(keys.JWKS(time.Now())); err != nil {
			return err
		}
	}
	if len(keys) > 0 && a.identityUploader != nil {
		if !holdsKeys {
			// The provider reads the keys at the issuer.
			a.identityUploader.UploadForRun(ctx)
		}
		a.identityUploader.KeysChanged()
	}
	documents, err := setup.For(id.target, status.Issuer, subject, jwks)
	if errors.Is(err, setup.ErrNoSetup) {
		return nil
	}
	if err != nil {
		return err
	}
	resp.Terraform = &documents.Terraform
	resp.Cli = &documents.CLI
	resp.Keys = ptrOf(documents.Keys)
	return nil
}

// cannotSign logs cause, why the server cannot sign a token, and returns it for
// a caller who may read it, and errCannotSign for another one. Every caller
// learns that the server is not connected.
func (a *API) cannotSign(ctx context.Context, cause error) error {
	if errors.Is(cause, identity.ErrNotConnected) {
		return identity.ErrNotConnected
	}
	logger.Warn(ctx, "The server cannot sign identity tokens", tag.Error(cause))
	if !a.readsServerErrors(ctx) {
		return errCannotSign
	}
	return cause
}

// readsServerErrors reports whether the caller may read an error that can name
// files of the server. That is an admin, and nobody while an external policy,
// which knows no admin, decides.
func (a *API) readsServerErrors(ctx context.Context) bool {
	_, external := a.externalSubject(ctx)
	return !external && a.requireAdmin(ctx) == nil
}

// createIdentityKey creates the server's first key for a caller who may create
// connections of workspace, and fails with errNoIdentityKey for another one.
func (a *API) createIdentityKey(ctx context.Context, workspace *string) (identity.KeySet, error) {
	_, err := a.connectionOwner(ctx, workspace, auth.Role.CanManageAudit)
	if err == nil {
		err = a.requireExternalConnectionsWrite(ctx)
	}
	switch {
	case errors.Is(err, errInsufficientPermissions), errors.Is(err, errExternalDenied),
		// The caller has no role for these connections.
		errors.Is(err, errConnectionNotFound):
		return nil, errNoIdentityKey
	case err != nil:
		return nil, err
	}
	keys, err := a.identity.EnsureKeys(ctx)
	if err != nil {
		return nil, a.cannotSign(ctx, err)
	}
	return keys, nil
}

// setIdentityClaims sets in resp what the tokens for conn, an identity
// connection, name. It sets nothing for another connection.
func (a *API) setIdentityClaims(ctx context.Context, resp *api.Connection, conn *connection.Connection) {
	if !conn.Provider.WorkloadIdentity() {
		return
	}
	prefix, err := a.identity.Subject(ir.IdentityScopeNamespace, a.identityNamespace(conn.Workspace), identity.DAGRef{})
	if err != nil {
		logger.Warn(ctx, "A connection's identity has no subject", tag.Name(conn.Name), tag.Error(err))
		return
	}
	resp.SubjectPrefix = &prefix
	// The setup says why there is no issuer.
	if issuer, err := a.identity.IssuerURL(); err == nil {
		resp.Issuer = &issuer
	}
}

// toDAGIdentities returns the identities that dag names, or nil when it names
// none.
func toDAGIdentities(dag *ir.DAG) *[]api.DAGIdentity {
	uses := dag.IdentityUses()
	if len(uses) == 0 {
		return nil
	}
	identities := make([]api.DAGIdentity, len(uses))
	for i, use := range uses {
		identities[i] = api.DAGIdentity{
			Name:       identityName(use.Identity),
			Connection: ptrOf(use.Identity.Connection),
			Identity:   toConnectionIdentity(use.Identity.Target),
			OfDag:      use.OfDAG,
			Steps:      nonNil(use.Steps),
			Secrets:    nonNil(use.Secrets),
		}
		if target := use.Identity.Target; target != nil {
			identities[i].Provider = new(api.ConnectionProviderName(target.Provider))
		}
	}
	return &identities
}

// setIdentityErrorCode sets in dags, the details of the DAGs of one file, that
// their identities get no token while the server is not connected to Dagu Cloud.
// It reads the license once, only for a DAG with an identity, and creates nothing
// on a server without an activation.
func (a *API) setIdentityErrorCode(ctx context.Context, dags ...*api.DAGDetails) {
	hasIdentity := func(dag *api.DAGDetails) bool { return dag != nil && dag.Identities != nil }
	if !slices.ContainsFunc(dags, hasIdentity) {
		return
	}
	if _, external := a.externalSubject(ctx); external {
		// The policy allowed the DAG alone. The setup, which tells this too, also
		// needs the right to read connections.
		return
	}
	// The setup tells why the server cannot know whether it is connected.
	if connected, err := a.identityProber.Server.Licensed(ctx); err != nil || connected {
		return
	}
	for _, dag := range dags {
		if hasIdentity(dag) {
			dag.IdentityErrorCode = new(api.IdentitySetupErrorCodeNotConnected)
		}
	}
}
