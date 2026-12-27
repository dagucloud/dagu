// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/agentcli"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	profilepkg "github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/runtimeenv"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

// signInUse is a sandboxed step that runs an agent CLI on the sign-in that
// Dagu keeps, as far as the definition of its DAG tells.
type signInUse struct {
	cli  *agentcli.CLI
	step string
	// sandbox is the name of the sandbox of the step, or "" for a sandbox
	// of the run, and image the image that the step names, or "" where it
	// leaves it out.
	sandbox, image string
	// connection tells that a model connection of the step itself serves
	// the CLI: no fallback of the step runs it so.
	connection bool
}

// GetDAGSignIns names each agent CLI that a sandboxed step of a run of a DAG
// on the host of the server runs without a model connection, a credential
// of its own, or a sign-in, to a caller who can see the DAG (Spec 117, "UI
// and REST API").
func (a *API) GetDAGSignIns(ctx context.Context, request api.GetDAGSignInsRequestObject) (api.GetDAGSignInsResponseObject, error) {
	dag, err := a.dagRepository.GetDetails(ctx, request.FileName, persis.DAGLoadOptions{AllowBuildErrors: true})
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, persis.ErrDAGNotFound) {
		return nil, &Error{HTTPStatus: http.StatusNotFound, Code: api.ErrorCodeNotFound, Message: err.Error()}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to load DAG %s: %w", request.FileName, err)
	}
	if err := a.requireWorkspaceVisible(ctx, dagWorkspaceName(dag)); err != nil {
		return nil, err
	}
	host, err := os.Hostname()
	if err != nil {
		return nil, fmt.Errorf("read the name of the host of the server: %w", err)
	}
	missing, err := a.missingSignIns(ctx, request.FileName, dag)
	if err != nil {
		return nil, err
	}
	return api.GetDAGSignIns200JSONResponse{Host: host, Missing: missing}, nil
}

// missingSignIns returns the agent CLIs of signInUses to which a run of dag,
// started without a choice of profile, gives no credential of their own
// through its .env files and its profiles either, which have no sign-in for
// the namespace of the run on the host of the server, and whose sandbox is
// of the built-in default image, which holds nothing that Dagu does not see.
func (a *API) missingSignIns(ctx context.Context, fileName string, dag *ir.DAG) ([]api.MissingSignIn, error) {
	missing := []api.MissingSignIn{}
	uses := a.signInUses(dag)
	if len(uses) == 0 {
		return missing, nil
	}
	// A path that refers to a value, such as a param or the output of a
	// command, can name a .env file that only the run finds.
	if slices.ContainsFunc(append([]string{dag.WorkingDir}, dag.Dotenv...), func(path string) bool {
		return cmnvalue.HasReferenceBesides(path, "consts")
	}) {
		return missing, nil
	}
	env, err := runtimeenv.Resolve(ctx, dag)
	if err != nil || len(env.Warnings) > 0 {
		// A .env file that does not load can give what only the run reads.
		return missing, nil
	}
	given := make(variables)
	given.addEnv(env.Env)
	if err := a.addDefaultProfiles(ctx, given, fileName, dag); err != nil {
		return nil, err
	}
	uses = slices.DeleteFunc(uses, func(use signInUse) bool { return given.credential(use.cli) })
	if len(uses) == 0 {
		return missing, nil
	}

	ns := storage.Namespace{Name: namespace.DefaultName}
	if scope, ok := namespaceScopeFrom(ctx); ok {
		ns = storage.NamespaceOf(scope.Namespace)
	}
	signIns, err := a.sandboxes.SignIns(ctx, ns)
	if err != nil {
		return nil, fmt.Errorf("read the sign-ins of the host: %w", err)
	}
	images, err := a.sandboxImages(ctx, ns, uses)
	if err != nil {
		return nil, fmt.Errorf("read the sandboxes of the host: %w", err)
	}
	defaults, err := a.sandboxes.Defaults()
	if err != nil {
		return nil, fmt.Errorf("read the settings of the host: %w", err)
	}
	for _, use := range uses {
		// A named sandbox that exists keeps its image, and Dagu makes
		// another one from the image of the step or the default of the
		// host. One of another image than the built-in default can give
		// the CLI what Dagu does not read: its variables and files.
		image, made := images[use.sandbox]
		if !made {
			image = cmp.Or(use.image, defaults.Image)
		}
		signedIn := slices.ContainsFunc(signIns, func(in storage.SignIn) bool { return in.CLI == use.cli.Name && in.SignedIn })
		named := slices.ContainsFunc(missing, func(m api.MissingSignIn) bool { return m.Cli == use.cli.Name })
		if !signedIn && !named && image == sandbox.DefaultImage {
			missing = append(missing, api.MissingSignIn{Cli: use.cli.Name, Step: use.step, Connection: use.connection})
		}
	}
	return missing, nil
}

// signInUses returns the sandboxed steps of dag that run an agent CLI on
// the sign-in that Dagu keeps, as far as dag tells without reading a file:
// those of a run that goes to the host of the server, where Dagu starts
// sandboxes, in a sandbox without image or of the built-in default image, to
// whose CLI neither a model connection nor the variables of dag give a
// credential of its own. Dagu adds the CLI to that image, which gives it no
// variable, and a worker reads its own .env files.
func (a *API) signInUses(dag *ir.DAG) []signInUse {
	if !a.sandboxesOn() || len(dag.BuildErrors) > 0 || dag.NodeRequired ||
		dispatch.ShouldDispatchToCoordinator(dag, a.coordinatorCli != nil, a.defaultExecMode) ||
		a.sandboxes.Unsupported() != nil {
		return nil
	}
	shared := make(variables)
	shared.addEnv(dag.Env)
	shared.addParams(dag)
	type sandboxed struct {
		step    *ir.Step
		foreach []*ir.Step
	}
	var steps []sandboxed
	dag.WalkSteps(func(step *ir.Step, foreach []*ir.Step) {
		// The output of a step is a variable of the steps that run after
		// it, which the definition alone does not order.
		if step.Output != "" {
			shared[step.Output] = true
		}
		if step.Sandboxed() {
			steps = append(steps, sandboxed{step: step, foreach: foreach})
		}
	})

	requireConnections := a.config != nil && a.config.AI.RequireConnections
	var uses []signInUse
	for _, s := range steps {
		box := s.step.Sandbox
		if box == nil {
			box = dag.Sandbox
		}
		if box == nil || box.Image != "" && box.Image != sandbox.DefaultImage || cmnvalue.HasAnyReference(box.Name) {
			continue
		}
		given := shared.with(s.step.Env)
		// A foreach step hands its env to the steps of its body.
		for _, outer := range s.foreach {
			given.addEnv(outer.Env)
		}
		scope := dag.SecretScopeOf(*s.step)
		for _, secret := range dag.Secrets {
			if scope.Allows(secret.Name) {
				given[secret.Name] = true
			}
		}
		for _, own := range agentcli.OwnSignIns(*s.step, dag.Harnesses, dag.LLM, requireConnections) {
			if !given.credential(own.CLI) {
				uses = append(uses, signInUse{
					cli:        own.CLI,
					step:       s.step.Name,
					sandbox:    box.Name,
					image:      box.Image,
					connection: slices.Equal(own.Attempts, []int{0}),
				})
			}
		}
	}
	return uses
}

// addDefaultProfiles adds to given the variables that the profiles of a run
// of dag give it when the run names no profile: the global and workspace
// defaults, and the default profile of the DAG. A secret counts, as its
// value is not read.
func (a *API) addDefaultProfiles(ctx context.Context, given variables, fileName string, dag *ir.DAG) error {
	if a.profileStore == nil {
		return nil
	}
	// While namespaces are on, a run takes the defaults of no workspace.
	workspaceName := dagWorkspaceName(dag)
	if a.config != nil && a.config.NamespacesEnabled {
		workspaceName = ""
	}
	refs := []profilepkg.InheritedRef{profilepkg.GlobalInheritedRef()}
	if workspaceName != "" {
		ref, err := profilepkg.WorkspaceInheritedRef(workspaceName)
		if err != nil {
			return err
		}
		refs = append(refs, ref)
	}
	var profiles []*profilepkg.Profile
	for _, ref := range refs {
		p, err := a.profileStore.GetInherited(ctx, ref)
		switch {
		case errors.Is(err, profilepkg.ErrNotFound):
			continue
		case err != nil:
			return err
		}
		profiles = append(profiles, p)
	}
	name, err := a.defaultRunProfileName(ctx, fileName, workspaceName)
	if err != nil {
		return err
	}
	if name != "" {
		p, err := a.profileStore.GetByName(ctx, name)
		if err != nil {
			return a.defaultRunProfileError(err)
		}
		profiles = append(profiles, p)
	}
	for _, p := range profiles {
		for _, entry := range p.Entries {
			if entry.Kind == profilepkg.EntryKindSecret || entry.Value != "" {
				given[entry.Key] = true
			}
		}
	}
	return nil
}

// sandboxImages returns the image of each named sandbox of ns on the host
// of the server, by its name. It reads the sandboxes of the host only when
// a step of uses names one.
func (a *API) sandboxImages(ctx context.Context, ns storage.Namespace, uses []signInUse) (map[string]string, error) {
	if !slices.ContainsFunc(uses, func(use signInUse) bool { return use.sandbox != "" }) {
		return nil, nil
	}
	infos, err := a.sandboxes.List(ctx)
	if err != nil {
		return nil, err
	}
	images := make(map[string]string)
	for _, info := range infos {
		if info.Namespace.ID == ns.ID {
			images[info.Name] = info.Image
		}
	}
	return images, nil
}

// variables are the names of the variables that a run started without a
// choice may give a step with a value that is not empty.
type variables map[string]bool

// addEnv adds the name of each KEY=VALUE entry of env whose value is not
// empty. A reference or a command counts, as only the run resolves it.
func (v variables) addEnv(env []string) {
	for _, entry := range env {
		if name, value, _ := strings.Cut(entry, "="); value != "" {
			v[name] = true
		}
	}
}

// addParams adds each param of dag that a run started without a choice gets
// with a value that may not be empty: one with such a default, one whose
// value the run computes, and one that the run must be given.
func (v variables) addParams(dag *ir.DAG) {
	for _, def := range dag.ParamDefs {
		if def.Required || def.Eval != "" || slices.Contains(dag.DeferredParams, def.Name) ||
			def.Default != nil && fmt.Sprint(def.Default) != "" {
			v[def.Name] = true
		}
	}
}

// with returns a copy of v with the entries of env added as addEnv does.
func (v variables) with(env []string) variables {
	out := maps.Clone(v)
	out.addEnv(env)
	return out
}

// credential reports whether v gives cli a credential of its own, which
// takes the place of the sign-in that Dagu keeps.
func (v variables) credential(cli *agentcli.CLI) bool {
	return slices.ContainsFunc(cli.Sandbox.CredentialVars(), func(name string) bool { return v[name] })
}
