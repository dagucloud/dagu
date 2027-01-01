// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/incident"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/notification"
	"github.com/dagucloud/dagu/v3/internal/persis"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	filedagrun "github.com/dagucloud/dagu/v3/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/profile"
	"github.com/dagucloud/dagu/v3/internal/secret"
	"github.com/dagucloud/dagu/v3/internal/view"
)

// profileDefaultsRefPrefix starts the refs of the secrets of every
// inherited profile layer. v2 keeps a workspace's layer under
// profileDefaultsRefPrefix + "workspaces/<hex name>/", and the global one,
// which a namespace's own layer is, under profileDefaultsRefPrefix + "global/".
const profileDefaultsRefPrefix = "runtime-profile-defaults/"

// workspaceSettingsPlanner returns the planner that gives each namespace made
// from a v2 workspace the workspace's settings and saved views and the global
// settings it inherited, gives users and API keys limited to workspaces grants on those
// namespaces, and returns the moves that put the logs and artifacts of sub-DAG
// runs beside their records. The settings and grants are written while
// planning, each step after held confirms this process still holds the
// migration lock. Each write skips what an earlier attempt wrote, and the v2
// entries it reads are removed only after the namespace has its own, so a
// killed attempt resumes with the same result.
func workspaceSettingsPlanner(cfg *config.Config, held func() error) func(context.Context) ([]move, error) {
	return func(ctx context.Context) ([]move, error) {
		registry := namespaceregistry.New(cfg.Paths.DataDir)
		namespaces, err := registry.List(ctx)
		if err != nil {
			return nil, err
		}
		migrated := slices.DeleteFunc(namespaces, func(p namespace.Namespace) bool { return p.MigratedFrom == "" })
		server := persisfile.NewServerStores(cfg)
		// A v2 account limited to workspaces gets viewer on the default
		// namespace also when none of its workspaces is left.
		if err := grantWorkspaceRoles(ctx, cfg, server, registry, migrated, held); err != nil {
			return nil, err
		}
		if len(migrated) == 0 {
			return nil, nil
		}
		from, err := openSettings(cfg, server, namespace.DefaultName)
		if err != nil {
			return nil, err
		}
		workspaces := make([]string, 0, len(migrated))
		for _, p := range migrated {
			workspaces = append(workspaces, p.MigratedFrom)
		}
		for _, p := range migrated {
			to, err := openSettings(cfg, server, p.Name)
			if err != nil {
				return nil, err
			}
			if err := moveWorkspaceSettings(ctx, from, to, p, workspaces, held); err != nil {
				return nil, fmt.Errorf("give namespace %s the settings of workspace %s: %w", p.Name, p.MigratedFrom, err)
			}
		}
		return subRunMovePlanner(cfg)(ctx)
	}
}

// namespaceSettings holds the stores of one namespace's settings.
type namespaceSettings struct {
	// secrets is the raw collection, so a secret moves with every
	// encrypted version and its ID.
	secrets persis.Collection
	// profiles is the raw collection, which removes a workspace's layer
	// that the typed store refuses to delete.
	profiles      persis.Collection
	profileStore  profile.Store
	notifications notification.Store
	incidents     incident.Store
	// views is the raw collection, so a view moves with its ID and times.
	views persis.Collection
	// runsDir is the directory of the namespace's run records.
	runsDir string
}

func openSettings(cfg *config.Config, server *persisfile.ServerStores, name string) (*namespaceSettings, error) {
	settings, err := persisfile.NewNamespaceSettings(cfg, server, name)
	if err != nil {
		return nil, err
	}
	backend := persisfile.NewNamespaceBackend(settings.Paths)
	profiles := backend.Collection(persis.CollectionProfiles)
	notifications, err := settings.NotificationStore()
	if err != nil {
		return nil, fmt.Errorf("open the notification routes of namespace %s: %w", name, err)
	}
	incidents, err := settings.IncidentStore()
	if err != nil {
		return nil, fmt.Errorf("open the incident policies of namespace %s: %w", name, err)
	}
	profileStore := settings.ProfileStore(context.Background())
	if profileStore == nil {
		return nil, fmt.Errorf("open the profiles of namespace %s", name)
	}
	return &namespaceSettings{
		secrets:       backend.Collection(persis.CollectionSecrets),
		profiles:      profiles,
		profileStore:  profileStore,
		notifications: notifications,
		incidents:     incidents,
		views:         backend.Collection(persis.CollectionViews),
		runsDir:       settings.Paths.DAGRunsDir,
	}, nil
}

// moveWorkspaceSettings gives namespace p the settings and saved views of its
// workspace and a copy of each global setting the workspace inherited,
// without replacing an entry p has, and removes the workspace's settings and
// views from the default namespace's stores. workspaces are the names of the
// migrated workspaces.
func moveWorkspaceSettings(
	ctx context.Context, from, to *namespaceSettings, p namespace.Namespace, workspaces []string, held func() error,
) error {
	ws := p.MigratedFrom
	layers, err := profileSecrets(ctx, from.profiles)
	if err != nil {
		return err
	}
	inUse, err := profileSecrets(ctx, to.profiles)
	if err != nil {
		return err
	}
	secretIDs, err := moveSecrets(ctx, from.secrets, to.secrets, ws, layers, inUse, held)
	if err != nil {
		return err
	}
	if err := copyProfiles(ctx, from.profileStore, to.profileStore, ws, secretIDs, held); err != nil {
		return err
	}
	if err := moveRoutes(ctx, from.notifications, to.notifications, ws, p.MigratedDAGs, held); err != nil {
		return err
	}
	if err := movePolicies(
		ctx, from.incidents, to.incidents, ws, workspaces, p.MigratedDAGs, from.runsDir, to.runsDir, held,
	); err != nil {
		return err
	}
	if err := moveViews(ctx, from.views, to.views, ws, held); err != nil {
		return err
	}
	return removeWorkspaceSettings(ctx, from, ws, layers, secretIDs, held)
}

// moveViews moves each view saved for workspace ws into to as a view of the
// whole namespace, keeping its ID and times, and removes it from from once to
// has it. A view of every workspace, or of the DAGs without one, stays.
func moveViews(ctx context.Context, from, to persis.Collection, ws string, held func() error) error {
	records, err := listRecords(ctx, from)
	if err != nil {
		return err
	}
	for _, rec := range records {
		var stored view.ViewForStorage
		if err := persis.Decode(rec, &stored); err != nil {
			continue
		}
		v := stored.ToView()
		if strings.TrimSpace(v.Workspace) != ws {
			continue
		}
		if err := held(); err != nil {
			return err
		}
		v.Workspace = ""
		// A kanban view has no scope; the others serve the whole namespace.
		if v.WorkspaceScope != "" {
			v.WorkspaceScope = view.WorkspaceScopeAll
		}
		data, err := persis.Encode(v.ToStorage())
		if err != nil {
			return err
		}
		copied := *rec
		copied.Data = data
		// An earlier attempt may have written the view already.
		if err := to.Create(ctx, &copied); err != nil && !errors.Is(err, persis.ErrConflict) {
			return fmt.Errorf("write view %s: %w", v.Name, err)
		}
		if err := from.Delete(ctx, rec.ID); err != nil && !errors.Is(err, persis.ErrNotFound) {
			return err
		}
	}
	return nil
}

// profileSecrets returns, by the ID of each secret that a profile in the
// profiles collection col points at, the name of the workspace whose profile
// defaults point at it, or "" when another profile does.
func profileSecrets(ctx context.Context, col persis.Collection) (map[string]string, error) {
	records, err := listRecords(ctx, col)
	if err != nil {
		return nil, err
	}
	owners := make(map[string]string)
	for _, rec := range records {
		var stored struct {
			Profile *profile.Profile `json:"profile"`
		}
		if err := persis.Decode(rec, &stored); err != nil || stored.Profile == nil {
			continue
		}
		ws, _ := profile.InheritedWorkspaceName(stored.Profile.Name)
		for _, entry := range stored.Profile.Entries {
			if entry.Kind == profile.EntryKindSecret && entry.SecretID != "" {
				owners[entry.SecretID] = ws
			}
		}
	}
	return owners, nil
}

// storedSecret is a secret's record as the secret store keeps it. Only the
// secret's scope and ref change as it moves; its versions stay as they are.
type storedSecret struct {
	Secret   *secret.Secret  `json:"secret"`
	Versions json.RawMessage `json:"versions,omitempty"`
}

// moveSecrets writes the secrets of workspace ws, and every global secret
// whose ref ws has no secret of, into to as to's own. The secrets of ws's
// profile defaults, which layers maps to ws, take the refs of to's own
// profile defaults. A profile's secret whose ref an ordinary secret, or a
// secret no profile of to points at by inUse, holds is written under the ref
// with the first free suffix -v2, -v3, and so on. It returns, by the ID of each secret it read, the
// ID of the secret in to that stands for it.
func moveSecrets(
	ctx context.Context, from, to persis.Collection, ws string, layers, inUse map[string]string, held func() error,
) (map[string]string, error) {
	records, err := listRecords(ctx, from)
	if err != nil {
		return nil, err
	}
	present, err := listRecords(ctx, to)
	if err != nil {
		return nil, err
	}
	refs := make(map[string]string, len(present))
	// written holds the IDs to has, which an earlier attempt may have
	// written under any ref.
	written := make(map[string]bool, len(present))
	for _, rec := range present {
		if s, err := decodeSecret(rec); err == nil {
			refs[s.Secret.Ref] = s.Secret.ID
			written[s.Secret.ID] = true
		}
	}
	ids := make(map[string]string)
	// profileHeld holds the IDs of the secrets in to that a profile points
	// at: those of to's profiles and the profile secrets written so far.
	profileHeld := make(map[string]bool, len(inUse))
	for id := range inUse {
		profileHeld[id] = true
	}
	put := func(rec *persis.Record, s storedSecret) error {
		if err := held(); err != nil {
			return err
		}
		_, isProfile := layers[rec.ID]
		if written[s.Secret.ID] {
			ids[s.Secret.ID] = s.Secret.ID
			profileHeld[s.Secret.ID] = isProfile
			return nil
		}
		if taken, ok := refs[s.Secret.Ref]; ok {
			// A DAG reads an ordinary secret by its ref, so the ref stays
			// with the secret that holds it. A profile secret meets
			// another profile's on a ref only for one key, where the
			// namespace's entry wins, so it stands for that one.
			if !isProfile || profileHeld[taken] {
				ids[s.Secret.ID] = taken
				return nil
			}
			// A profile finds its secret by ID, so the profile secret
			// takes a ref of its own and the other one keeps its value.
			alternate := *s.Secret
			for n := 2; ; n++ {
				alternate.Ref = s.Secret.Ref + "-v" + strconv.Itoa(n)
				if _, ok := refs[alternate.Ref]; !ok {
					break
				}
			}
			s = storedSecret{Secret: &alternate, Versions: s.Versions}
		}
		data, err := json.Marshal(s)
		if err != nil {
			return err
		}
		copied := *rec
		copied.Data = data
		if err := to.Create(ctx, &copied); err != nil && !errors.Is(err, persis.ErrConflict) {
			return fmt.Errorf("write secret %s: %w", s.Secret.Ref, err)
		}
		refs[s.Secret.Ref] = s.Secret.ID
		ids[s.Secret.ID] = s.Secret.ID
		profileHeld[s.Secret.ID] = isProfile
		return nil
	}

	// Ordinary secrets go before profile secrets, so an ordinary secret,
	// which a DAG reads by ref, keeps its ref. The workspace's own go before
	// the global ones of each kind, as v2 read the workspace's first.
	var own, global, ownProfile, globalProfile []*persis.Record
	byID := make(map[string]storedSecret, len(records))
	for _, rec := range records {
		s, err := decodeSecret(rec)
		if err != nil {
			continue
		}
		_, isProfile := layers[rec.ID]
		if mine, ok := ownSecret(s, ws, layers); ok {
			byID[rec.ID] = mine
			if isProfile {
				ownProfile = append(ownProfile, rec)
			} else {
				own = append(own, rec)
			}
		} else if globalSecret(s, layers) {
			byID[rec.ID] = s
			if isProfile {
				globalProfile = append(globalProfile, rec)
			} else {
				global = append(global, rec)
			}
		}
	}
	for _, rec := range slices.Concat(own, global, ownProfile, globalProfile) {
		if err := put(rec, byID[rec.ID]); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// ownSecret returns s as a namespace's own secret when it is a secret of
// workspace ws, or one that ws's profile defaults point at by layers.
func ownSecret(s storedSecret, ws string, layers map[string]string) (storedSecret, bool) {
	own := *s.Secret
	switch {
	case own.Workspace == ws:
	case own.Workspace == secret.GlobalWorkspace && layers[own.ID] == ws:
		if rest, ok := strings.CutPrefix(own.Ref, workspaceDefaultsRefPrefix(ws)); ok {
			own.Ref = profileDefaultsRefPrefix + "global/" + rest
		}
	default:
		return storedSecret{}, false
	}
	own.Workspace = secret.GlobalWorkspace
	return storedSecret{Secret: &own, Versions: s.Versions}, true
}

// globalSecret reports whether s is a global secret that each namespace made
// from a workspace gets a copy of: one that no workspace's profile defaults
// point at by layers.
func globalSecret(s storedSecret, layers map[string]string) bool {
	layer, ok := layers[s.Secret.ID]
	return s.Secret.Workspace == secret.GlobalWorkspace && (!ok || layer == "")
}

func workspaceDefaultsRefPrefix(ws string) string {
	return profileDefaultsRefPrefix + "workspaces/" + hex.EncodeToString([]byte(ws)) + "/"
}

func decodeSecret(rec *persis.Record) (storedSecret, error) {
	var s storedSecret
	if err := persis.Decode(rec, &s); err != nil {
		return storedSecret{}, err
	}
	if s.Secret == nil {
		return storedSecret{}, errors.New("no secret in record")
	}
	return s, nil
}

// copyProfiles gives to a copy of each global profile it has none of the
// name of, and each profile default it has no key of, made of the global
// ones with workspace ws's over them, key by key, as v2 layered them. It
// also gives to workspace ws's default profile when it selects none. Secret
// entries of global layers point at the secrets secretIDs maps them to.
func copyProfiles(ctx context.Context, from, to profile.Store, ws string, secretIDs map[string]string, held func() error) error {
	named, err := from.List(ctx)
	if err != nil {
		return err
	}
	for _, p := range named {
		if err := held(); err != nil {
			return err
		}
		if err := createProfile(ctx, to, withSecretIDs(p, secretIDs)); err != nil {
			return err
		}
	}

	global, err := inheritedProfile(ctx, from, profile.GlobalInheritedRef())
	if err != nil {
		return err
	}
	own, err := workspaceDefaults(ctx, from, ws)
	if err != nil {
		return err
	}
	if global == nil && own == nil {
		return nil
	}
	defaults := global
	if defaults == nil {
		defaults = own
	}
	defaults = defaults.Clone()
	defaults.Name = profile.GlobalInheritedRef().StorageName()
	// v2 selected a default profile on a workspace's own defaults alone.
	defaults.DefaultProfile = ""
	if own != nil {
		defaults.DefaultProfile = own.DefaultProfile
	}
	if own != nil && global != nil {
		for _, entry := range own.Entries {
			if i := slices.IndexFunc(defaults.Entries, func(e profile.Entry) bool { return e.Key == entry.Key }); i >= 0 {
				defaults.Entries[i] = entry
			} else {
				defaults.Entries = append(defaults.Entries, entry)
			}
		}
	}
	defaults = withSecretIDs(defaults, secretIDs)
	present, err := inheritedProfile(ctx, to, profile.GlobalInheritedRef())
	if err != nil {
		return err
	}
	if err := held(); err != nil {
		return err
	}
	if present == nil {
		return createProfile(ctx, to, defaults)
	}
	// A key or default profile the namespace set after an earlier release
	// stays as it is.
	changed := false
	for _, entry := range defaults.Entries {
		if !slices.ContainsFunc(present.Entries, func(e profile.Entry) bool { return e.Key == entry.Key }) {
			present.Entries = append(present.Entries, entry)
			changed = true
		}
	}
	if present.DefaultProfile == "" && defaults.DefaultProfile != "" {
		present.DefaultProfile = defaults.DefaultProfile
		changed = true
	}
	if !changed {
		return nil
	}
	if err := to.Update(ctx, present); err != nil {
		return fmt.Errorf("write the profile defaults: %w", err)
	}
	return nil
}

// workspaceDefaults returns the profile defaults of workspace ws, or nil
// when it has none. A workspace whose name an older release accepted and
// today's rules reserve has none.
func workspaceDefaults(ctx context.Context, store profile.Store, ws string) (*profile.Profile, error) {
	ref, err := profile.WorkspaceInheritedRef(ws)
	if err != nil {
		return nil, nil
	}
	return inheritedProfile(ctx, store, ref)
}

func inheritedProfile(ctx context.Context, store profile.Store, ref profile.InheritedRef) (*profile.Profile, error) {
	p, err := store.GetInherited(ctx, ref)
	if errors.Is(err, profile.ErrNotFound) {
		return nil, nil
	}
	return p, err
}

func createProfile(ctx context.Context, store profile.Store, p *profile.Profile) error {
	if err := store.Create(ctx, p); err != nil && !errors.Is(err, profile.ErrAlreadyExists) {
		return fmt.Errorf("write profile %s: %w", p.Name, err)
	}
	return nil
}

// withSecretIDs returns a copy of p whose secret entries point at the
// secrets that ids maps theirs to.
func withSecretIDs(p *profile.Profile, ids map[string]string) *profile.Profile {
	p = p.Clone()
	for i, entry := range p.Entries {
		if id, ok := ids[entry.SecretID]; ok && entry.Kind == profile.EntryKindSecret {
			p.Entries[i].SecretID = id
		}
	}
	return p
}

// moveRoutes gives to the routes v2 sent workspace ws's events by, as to's
// own, when to has none yet, and the DAG routes of the DAGs in dags. A
// workspace route set that did not inherit the global one gives its own
// routes. One that did, or none at all, gives a copy of the global routes,
// and the workspace's own routes to other channels, which v2 did not send
// by, stay disabled.
func moveRoutes(ctx context.Context, from, to notification.Store, ws string, dags []string, held func() error) error {
	if _, err := to.GetRouteSet(ctx, notification.RouteScopeGlobal, ""); errors.Is(err, notification.ErrRouteSetNotFound) {
		global, err := routeSet(ctx, from, notification.RouteScopeGlobal, "")
		if err != nil {
			return err
		}
		own, err := routeSet(ctx, from, notification.RouteScopeWorkspace, ws)
		if err != nil {
			return err
		}
		if set := namespaceRouteSet(global, own); set != nil {
			if err := held(); err != nil {
				return err
			}
			if err := to.SaveRouteSet(ctx, set); err != nil {
				return fmt.Errorf("write the route set: %w", err)
			}
		}
	} else if err != nil {
		return err
	}
	for _, dag := range dags {
		settings, err := from.GetByDAGName(ctx, dag)
		if errors.Is(err, notification.ErrSettingsNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if err := held(); err != nil {
			return err
		}
		// Routes the namespace has for the DAG already are newer than v2's.
		switch _, err := to.GetByDAGName(ctx, dag); {
		case errors.Is(err, notification.ErrSettingsNotFound):
			if err := to.Save(ctx, settings); err != nil {
				return fmt.Errorf("write the routes of DAG %s: %w", dag, err)
			}
		case err != nil:
			return err
		}
		if err := from.DeleteByDAGName(ctx, dag); err != nil {
			return err
		}
	}
	return nil
}

func routeSet(ctx context.Context, store notification.Store, scope notification.RouteScope, ws string) (*notification.RouteSet, error) {
	set, err := store.GetRouteSet(ctx, scope, ws)
	if errors.Is(err, notification.ErrRouteSetNotFound) {
		return nil, nil
	}
	return set, err
}

// namespaceRouteSet returns the route set of a namespace made from a workspace
// whose route set was own: the set v2 sent the workspace's events by, or nil
// when it sent them by none. A set that inherited the global one gives the
// global routes; its own, which v2 never sent by, are dropped.
func namespaceRouteSet(global, own *notification.RouteSet) *notification.RouteSet {
	var set notification.RouteSet
	switch {
	case !inheritsRoutes(own):
		set = *own
	case global != nil:
		set = *global
	default:
		return nil
	}
	set.Scope, set.Workspace, set.InheritGlobal = notification.RouteScopeGlobal, "", true
	return &set
}

// inheritsRoutes reports whether v2 sent the events of a workspace whose
// route set was own by the global routes.
func inheritsRoutes(own *notification.RouteSet) bool {
	return own == nil || own.InheritGlobal
}

// movePolicies gives to the incident policies v2 applied to workspace ws's
// events, as to's own, when to has none yet, the policies of the DAGs in
// dags, and the open incidents whose label names ws among workspaces. The
// policies follow the rule of moveRoutes.
func movePolicies(
	ctx context.Context, from, to incident.Store, ws string, workspaces, dags []string, fromRuns, toRuns string,
	held func() error,
) error {
	if _, err := to.GetPolicySet(ctx, incident.PolicyScopeGlobal, "", ""); errors.Is(err, incident.ErrPolicySetNotFound) {
		global, err := policySet(ctx, from, incident.PolicyScopeGlobal, "", "")
		if err != nil {
			return err
		}
		own, err := policySet(ctx, from, incident.PolicyScopeWorkspace, ws, "")
		if err != nil {
			return err
		}
		if set := namespacePolicySet(global, own); set != nil {
			if err := held(); err != nil {
				return err
			}
			if err := to.SavePolicySet(ctx, set); err != nil {
				return fmt.Errorf("write the policy set: %w", err)
			}
		}
	} else if err != nil {
		return err
	}
	for _, dag := range dags {
		set, err := policySet(ctx, from, incident.PolicyScopeDAG, "", dag)
		if err != nil {
			return err
		}
		if set == nil {
			continue
		}
		if err := held(); err != nil {
			return err
		}
		// Policies the namespace has for the DAG already are newer than v2's.
		present, err := policySet(ctx, to, incident.PolicyScopeDAG, "", dag)
		if err != nil {
			return err
		}
		if present == nil {
			if err := to.SavePolicySet(ctx, set); err != nil {
				return fmt.Errorf("write the policies of DAG %s: %w", dag, err)
			}
		}
		if err := from.DeletePolicySet(ctx, incident.PolicyScopeDAG, "", dag); err != nil {
			return err
		}
	}
	states, err := from.ListOpenStates(ctx)
	if err != nil {
		return err
	}
	for _, state := range states {
		// After version 3 a workspace label is an ordinary label, so an
		// incident moves only when its DAG's runs are the namespace's alone.
		if workspaceOfLabel(workspaces, state.Workspace) != ws || !runsOnlyIn(toRuns, fromRuns, state.DAGName) {
			continue
		}
		if err := held(); err != nil {
			return err
		}
		switch _, err := to.GetState(ctx, state.ProviderID, state.DedupKey); {
		case err == nil:
			// The namespace's incident of the key is newer than v2's.
		case errors.Is(err, fs.ErrNotExist):
			if err := to.SaveState(ctx, state); err != nil {
				return fmt.Errorf("write an open incident of DAG %s: %w", state.DAGName, err)
			}
		default:
			return err
		}
		if err := from.DeleteState(ctx, state.ProviderID, state.DedupKey); err != nil {
			return err
		}
	}
	return nil
}

// runsOnlyIn reports whether the runs of the DAG called name are in the run
// directory toRuns and not in fromRuns.
func runsOnlyIn(toRuns, fromRuns, name string) bool {
	in := func(dir string) bool {
		found, err := exists(filepath.Join(dir, filedagrun.DAGDirName(dir, name)))
		return err == nil && found
	}
	return in(toRuns) && !in(fromRuns)
}

func policySet(ctx context.Context, store incident.Store, scope incident.PolicyScope, ws, dag string) (*incident.PolicySet, error) {
	set, err := store.GetPolicySet(ctx, scope, ws, dag)
	if errors.Is(err, incident.ErrPolicySetNotFound) {
		return nil, nil
	}
	return set, err
}

// namespacePolicySet returns the policy set of a namespace made from a
// workspace whose policy set was own: the set v2 applied to the workspace's
// events, or nil when v2 applied the global set's default. A set that
// inherited gives the global policies; its own, which v2 never applied, are
// dropped.
func namespacePolicySet(global, own *incident.PolicySet) *incident.PolicySet {
	var set incident.PolicySet
	switch {
	case !inheritsPolicies(own):
		set = *own
	case global != nil:
		set = *global
	default:
		return nil
	}
	set.Scope, set.Workspace, set.DAGName, set.InheritParent = incident.PolicyScopeGlobal, "", "", false
	return &set
}

// inheritsPolicies reports whether v2 applied the global policies to the
// events of a workspace whose policy set was own.
func inheritsPolicies(own *incident.PolicySet) bool {
	return own == nil || own.InheritParent
}

// removeWorkspaceSettings removes workspace ws's secrets that moved maps to
// a namespace secret, its profile defaults, route set, and policy set from
// the default namespace's stores.
func removeWorkspaceSettings(
	ctx context.Context, from *namespaceSettings, ws string, layers, moved map[string]string, held func() error,
) error {
	if err := held(); err != nil {
		return err
	}
	records, err := listRecords(ctx, from.secrets)
	if err != nil {
		return err
	}
	for _, rec := range records {
		s, err := decodeSecret(rec)
		if err != nil {
			continue
		}
		// Only a secret the namespace now has is removed.
		if _, own := ownSecret(s, ws, layers); own && moved[rec.ID] != "" {
			if err := from.secrets.Delete(ctx, rec.ID); err != nil {
				return err
			}
		}
	}
	// An older release accepted workspace names that today's rules
	// reserve, and kept no profile defaults for them.
	if ref, err := profile.WorkspaceInheritedRef(ws); err == nil {
		if err := from.profiles.Delete(ctx, ref.StorageName()); err != nil {
			return err
		}
	}
	if err := from.notifications.DeleteRouteSet(ctx, notification.RouteScopeWorkspace, ws); err != nil &&
		!errors.Is(err, notification.ErrRouteSetNotFound) {
		return err
	}
	if err := from.incidents.DeletePolicySet(ctx, incident.PolicyScopeWorkspace, ws, ""); err != nil &&
		!errors.Is(err, incident.ErrPolicySetNotFound) {
		return err
	}
	return nil
}

// recordIDsCollection is a collection that lists its record IDs without
// reading the records.
type recordIDsCollection interface {
	RecordIDs(ctx context.Context, prefix string) ([]string, error)
}

// listRecords returns every record of col. A record that is gone or cannot
// be decoded is left out; one the disk fails to read fails the listing, so
// the next start plans again instead of migrating without it.
func listRecords(ctx context.Context, col persis.Collection) ([]*persis.Record, error) {
	if ids, ok := col.(recordIDsCollection); ok {
		list, err := ids.RecordIDs(ctx, "")
		if err != nil {
			return nil, err
		}
		records := make([]*persis.Record, 0, len(list))
		for _, id := range list {
			rec, err := col.Get(ctx, id)
			switch {
			case err == nil:
				records = append(records, rec)
			case errors.Is(err, persis.ErrNotFound) || errors.Is(err, persis.ErrCorrupt):
			default:
				return nil, fmt.Errorf("read record %s: %w", id, err)
			}
		}
		return records, nil
	}
	var all []*persis.Record
	q := persis.ListQuery{}
	for {
		page, err := col.List(ctx, q)
		if err != nil {
			return nil, err
		}
		all = append(all, page.Records...)
		if page.NextCursor == "" {
			return all, nil
		}
		q.Cursor = page.NextCursor
	}
}
