// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// Spec 116, "Naming an identity". The key identity of a DAG or a step. The
// parsers read its value; resolveStepIdentities applies the rules that need
// the whole DAG.

// identityKey is the key that names workload identities.
const identityKey = "identity"

// foreachIdentityHint says how the work of a foreach body gets an identity.
const foreachIdentityHint = "move the work to a DAG that has the key identity, and call that DAG with action: dag.run"

// identityShortForms maps each provider whose target can be written as text to
// the setting that the text sets.
var identityShortForms = map[ir.IdentityProvider]string{
	ir.IdentityProviderAWS:  "role_arn",
	ir.IdentityProviderGCP:  "pool_provider",
	ir.IdentityProviderOIDC: "audience",
}

// secretIdentityProviders are the secret providers that can read a secret with
// an identity. Each takes the identity provider of the same name.
var secretIdentityProviders = []ir.IdentityProvider{
	ir.IdentityProviderAWS, ir.IdentityProviderGCP, ir.IdentityProviderAzure, ir.IdentityProviderVault,
}

// identityEnabled reports whether the configuration turns workload identity on.
func identityEnabled(ctx buildContext) bool {
	return ctx.ctx != nil && config.GetConfig(ctx.ctx).WorkloadIdentityEnabled
}

// checkIdentityEnabled returns an error for the key identity of the DAG or
// step that location names when the configuration leaves workload identity
// off. The key then reads as one that does not exist.
func checkIdentityEnabled(ctx buildContext, location string) error {
	if identityEnabled(ctx) {
		return nil
	}
	return &ir.ValidationError{Field: identityKey, Err: fmt.Errorf("%s: unknown field %q", location, identityKey), Located: true}
}

// buildIdentity reads the key identity of the DAG.
func buildIdentity(ctx buildContext, d *dag) ([]ir.Identity, error) {
	if d.Identity == nil && !d.identitySet {
		return nil, nil
	}
	if err := checkIdentityEnabled(ctx, dagLocation("")); err != nil {
		return nil, err
	}
	if d.Identity == false {
		return nil, ir.NewValidationError(identityKey, nil,
			errors.New("false is valid only on a step, which it opts out of the identity of the DAG"))
	}
	return parseIdentities(d.Identity)
}

// buildStepIdentity reads the key identity of the step.
func buildStepIdentity(ctx stepBuildContext, s *step, result *ir.Step) error {
	if s.Identity == nil && !s.identitySet {
		return nil
	}
	location := "Step"
	if name := cmp.Or(s.ID, s.Name); name != "" {
		location = fmt.Sprintf("Step %q", name)
	}
	if err := checkIdentityEnabled(ctx.buildContext, location); err != nil {
		return err
	}
	if s.Identity == false {
		result.Identities = []ir.Identity{}
		return nil
	}
	identities, err := parseIdentities(s.Identity)
	result.Identities = identities
	return err
}

// parseSecretIdentity returns the identity that the options of the secret def
// name, or "", and the options that are left for its provider. While the
// configuration leaves workload identity off, the provider gets every option.
func parseSecretIdentity(ctx buildContext, def secretRef) (identity string, options map[string]string, err error) {
	identity, ok := def.Options[identityKey]
	if !ok || !identityEnabled(ctx) {
		return "", def.Options, nil
	}
	if !slices.Contains(secretIdentityProviders, ir.IdentityProvider(def.Provider)) {
		return "", nil, fmt.Errorf("a secret of %s cannot be read with an identity; the providers that can are %s",
			def.Provider, listNames(secretIdentityProviders))
	}
	if err := validateLiteralName(identity); err != nil {
		return "", nil, fmt.Errorf("the connection name %w; %q reads the secret without an identity", err, secretref.IdentityNone)
	}
	options = maps.Clone(def.Options)
	delete(options, identityKey)
	return identity, options, nil
}

// parseIdentities reads value, a value of the key identity that names at
// least one identity: a map from provider to target, the name of a
// connection, or a list of either.
func parseIdentities(value any) ([]ir.Identity, error) {
	entries, isList := value.([]any)
	if !isList {
		entries = []any{value}
	}
	var identities []ir.Identity
	named := make(map[string]struct{})
	for i, entry := range entries {
		field := identityKey
		if isList {
			field = fmt.Sprintf("%s[%d]", identityKey, i)
		}
		parsed, err := parseIdentityEntry(field, entry)
		if err != nil {
			return nil, err
		}
		for _, identity := range parsed {
			name := fmt.Sprintf("the connection %q", identity.Connection)
			if identity.Target != nil {
				name = fmt.Sprintf("the provider %s", identity.Target.Provider)
			}
			if _, dup := named[name]; dup {
				return nil, ir.NewValidationError(field, nil,
					fmt.Errorf("%s occurs two times; a step gets at most one identity per provider", name))
			}
			named[name] = struct{}{}
			identities = append(identities, identity)
		}
	}
	if len(identities) == 0 {
		return nil, ir.NewValidationError(identityKey, nil, errors.New("the list names no identity"))
	}
	return identities, nil
}

// parseIdentityEntry reads value, the entry of the key identity at field: the
// name of a connection, or a map from provider to target.
func parseIdentityEntry(field string, value any) ([]ir.Identity, error) {
	switch entry := value.(type) {
	case string:
		if err := validateLiteralName(entry); err != nil {
			return nil, ir.NewValidationError(field, nil, fmt.Errorf("the connection name %w", err))
		}
		return []ir.Identity{{Connection: entry}}, nil
	case map[string]any:
		providers := ir.IdentityProviders()
		for _, key := range slices.Sorted(maps.Keys(entry)) {
			if !slices.Contains(providers, ir.IdentityProvider(key)) {
				return nil, ir.NewValidationError(field, nil,
					fmt.Errorf("unknown provider %q; the providers are %s", key, listNames(providers)))
			}
		}
		var identities []ir.Identity
		for _, provider := range providers {
			raw, ok := entry[string(provider)]
			if !ok {
				continue
			}
			target, err := parseIdentityTarget(provider, raw)
			if err != nil {
				return nil, ir.NewValidationError(field+"."+string(provider), nil, err)
			}
			identities = append(identities, ir.Identity{Target: target})
		}
		if len(identities) == 0 {
			return nil, ir.NewValidationError(field, nil, fmt.Errorf("the map names no provider; the providers are %s", listNames(providers)))
		}
		return identities, nil
	default:
		return nil, ir.NewValidationError(field, nil,
			fmt.Errorf("must be a map from a provider to its target, the name of a connection, or a list of either, got %T", value))
	}
}

// parseIdentityTarget reads value, the target of provider: a map of settings,
// or the text of the setting that identityShortForms gives the provider. The
// target it returns holds the provider's defaults.
func parseIdentityTarget(provider ir.IdentityProvider, value any) (*ir.IdentityTarget, error) {
	target := ir.IdentityTarget{Provider: provider}
	fields := identityTargetFields(&target)
	names := make([]string, len(fields))
	for i, field := range fields {
		names[i] = field.name
	}

	settings, ok := value.(map[string]any)
	if text, isText := value.(string); isText && identityShortForms[provider] != "" {
		settings, ok = map[string]any{identityShortForms[provider]: text}, true
	}
	if !ok {
		return nil, fmt.Errorf("the target must be a map of the settings %s, got %T", listNames(names), value)
	}
	for _, key := range slices.Sorted(maps.Keys(settings)) {
		i := slices.Index(names, key)
		if i < 0 {
			return nil, fmt.Errorf("unknown setting %q; the settings are %s", key, listNames(names))
		}
		text, ok := settings[key].(string)
		if !ok {
			return nil, fmt.Errorf("%s must be a string, got %T", key, settings[key])
		}
		*fields[i].value = text
	}
	if err := target.Validate(); err != nil {
		return nil, err
	}
	target = target.WithDefaults()
	return &target, nil
}

// identityTargetField is a setting of a target, as the key identity spells
// it, and where the target holds it.
type identityTargetField struct {
	name  string
	value *string
}

// identityTargetFields gives target the empty settings of its provider and
// returns the fields of the target that the key identity sets.
func identityTargetFields(target *ir.IdentityTarget) []identityTargetField {
	var fields []identityTargetField
	switch target.Provider {
	case ir.IdentityProviderAWS:
		target.AWS = &ir.AWSIdentity{}
		fields = []identityTargetField{
			{"role_arn", &target.AWS.RoleARN},
			{"region", &target.AWS.Region},
		}
	case ir.IdentityProviderGCP:
		target.GCP = &ir.GCPIdentity{}
		fields = []identityTargetField{
			{"pool_provider", &target.GCP.PoolProvider},
			{"service_account", &target.GCP.ServiceAccount},
			{"project", &target.GCP.Project},
		}
	case ir.IdentityProviderAzure:
		target.Azure = &ir.AzureIdentity{}
		fields = []identityTargetField{
			{"tenant_id", &target.Azure.TenantID},
			{"client_id", &target.Azure.ClientID},
			{"authority_host", &target.Azure.AuthorityHost},
		}
	case ir.IdentityProviderVault:
		target.Vault = &ir.VaultIdentity{}
		fields = []identityTargetField{
			{"address", &target.Vault.Address},
			{"role", &target.Vault.Role},
			{"mount", &target.Vault.Mount},
			{"vault_namespace", &target.Vault.Namespace},
			{"ca_cert", &target.Vault.CACert},
		}
	case ir.IdentityProviderOIDC:
		// Its one setting is the audience, which every target has.
	}
	return append(fields,
		identityTargetField{"scope", (*string)(&target.Scope)},
		identityTargetField{"audience", &target.Audience},
	)
}

// listNames joins names as an error message lists them.
func listNames[T ~string](names []T) string {
	texts := make([]string, len(names))
	for i, name := range names {
		texts[i] = string(name)
	}
	if len(texts) < 2 {
		return strings.Join(texts, "")
	}
	last := len(texts) - 1
	return strings.Join(texts[:last], ", ") + " and " + texts[last]
}

// legacyCommandKeys are the keys in place of run and action by which a step
// says what it runs.
var legacyCommandKeys = []string{"command", "exec", "script", "call", "foreach", "type", "llm", "messages"}

// settingCommandKeys are the settings of an action, under with or config, that
// hold the command of a step that can have an identity.
var settingCommandKeys = []string{"command", "args", "prompt", "prompt_files"}

// bringsCommand reports whether raw, a step merged over another, says what it
// runs. Without, it only changes the settings of the other's command. A step
// has run and action only in lowercase, and the legacy keys in any letter case.
func bringsCommand(raw map[string]any) bool {
	_, hasRun := raw["run"]
	_, hasAction := raw["action"]
	return hasRun || hasAction || hasAnyKey(raw, legacyCommandKeys)
}

// handlerBringsCommand reports whether d says what its handler name runs. The
// build has the raw handler only under lowercase keys, and ignores run and
// action without it.
func (d *dag) handlerBringsCommand(name ir.HandlerType) bool {
	if raw := d.rawHandler(name); raw != nil {
		return bringsCommand(raw)
	}
	return hasAnyKey(rawMapAt(d.handlerOnAnyCase, handlerFieldName(name)), legacyCommandKeys)
}

// rawStepSection is a key of a raw DAG or base config that maps names to
// steps.
type rawStepSection struct {
	key string
	// template says that an entry holds its step under the key template.
	template bool
}

// rawStepSections are all places where a raw DAG or base config holds a step
// that merges key by key. A list of steps never merges, so a foreach body,
// which is always a list, is none.
var rawStepSections = []rawStepSection{
	{key: "steps"},
	{key: "handler_on"},
	{key: "actions", template: true},
	{key: "step_types", template: true},
}

// replaceMergedIdentities corrects the key identity in merged, the raw base
// config override merged key by key over another. An identity replaces the
// other's whole, and one that override does not write stays only with the
// command it was written for.
func replaceMergedIdentities(merged, override map[string]any) {
	replaceMergedIdentity(merged, override, false)
	for _, section := range rawStepSections {
		mergedEntries := rawMapAt(merged, section.key)
		for name, value := range rawMapAt(override, section.key) {
			entry, mergedStep := asRawMap(value), asRawMap(mergedEntries[name])
			step := entry
			if section.template {
				step, mergedStep = rawMapAt(entry, "template"), rawMapAt(mergedStep, "template")
			}
			// The type of a step_types entry, beside its template, says what
			// the template runs.
			replaces := bringsCommand(entry) || bringsCommand(step) ||
				hasAnyKey(rawMapAt(step, "with"), settingCommandKeys) ||
				hasAnyKey(rawMapAt(step, "config"), settingCommandKeys)
			replaceMergedIdentity(mergedStep, step, replaces)
		}
	}
}

// asRawMap returns value as a raw map, or nil when it is none.
func asRawMap(value any) map[string]any {
	raw, _ := value.(map[string]any)
	return raw
}

// rawMapAt returns the map that raw holds at key in any letter case, as the
// decoder matches keys. The decoder refuses a key in two letter cases.
func rawMapAt(raw map[string]any, key string) map[string]any {
	for name, value := range raw {
		if strings.EqualFold(name, key) {
			return asRawMap(value)
		}
	}
	return nil
}

// replaceMergedIdentity gives merged, a DAG or a step, the key identity of
// override when override has the key or drops the inherited one.
func replaceMergedIdentity(merged, override map[string]any, dropsInherited bool) {
	isIdentity := func(key string, _ any) bool { return strings.EqualFold(key, identityKey) }
	if dropsInherited || hasAnyKey(override, []string{identityKey}) {
		maps.DeleteFunc(merged, isIdentity)
	}
	for key, value := range override {
		if isIdentity(key, value) {
			merged[key] = cloneAny(value)
		}
	}
}

// hasAnyKey reports whether raw has one of keys in any letter case, as the
// step decoder matches keys.
func hasAnyKey(raw map[string]any, keys []string) bool {
	for key := range raw {
		if slices.ContainsFunc(keys, func(want string) bool { return strings.EqualFold(key, want) }) {
			return true
		}
	}
	return false
}

// resolveStepIdentities marks the steps and the handlers that inherit the
// identity of the DAG, and refuses an identity on every step that cannot have
// one. An opt-out asks for nothing, so any step can have it.
func resolveStepIdentities(dag *ir.DAG) ir.ErrorList {
	if len(dag.Identities) > 0 {
		// The steps of a DAG that writes none are those of its base config,
		// which other DAGs share.
		dag.Steps = slices.Clone(dag.Steps)
	}
	var errs ir.ErrorList
	for _, ts := range trustSteps(dag) {
		step := ts.step
		refusal := identityRefusal(dag, step)
		if refusal != "" && len(step.Identities) > 0 {
			errs = append(errs, ir.NewValidationError(ts.path+"."+identityKey, nil,
				fmt.Errorf("step %q cannot have the key %q: %s", step.Name, identityKey, refusal)))
		}
		step.InheritsIdentity = inheritsIdentity(dag, step)
		if step.Foreach != nil && step.Identities == nil {
			errs = append(errs, foreachIdentityErrors(dag, ts)...)
		}
	}
	return errs
}

// inheritsIdentity reports whether step gets the identity of dag.
func inheritsIdentity(dag *ir.DAG, step *ir.Step) bool {
	return len(dag.Identities) > 0 && step.Identities == nil && identityRefusal(dag, step) == "" &&
		step.ExecutorConfig.Type != "harness"
}

// foreachIdentityErrors returns an error when the body of the foreach step at
// each has steps that would inherit the identity of dag anywhere else. A body
// gets none, and its steps must not silently act as another principal.
func foreachIdentityErrors(dag *ir.DAG, each trustStep) ir.ErrorList {
	var names []string
	walkSteps(&ir.DAG{Steps: each.step.Foreach.Steps}, func(step ir.Step, _ string) {
		if inheritsIdentity(dag, &step) {
			names = append(names, strconv.Quote(step.Name))
		}
	})
	if len(names) == 0 {
		return nil
	}
	return ir.ErrorList{ir.NewValidationError(each.path+"."+identityKey, nil,
		fmt.Errorf("the identity of the DAG does not reach %s in foreach.steps of step %q: %s, or set identity: false on step %q to run them without it",
			listNames(names), each.step.Name, foreachIdentityHint, each.step.Name))}
}

// identityRefusal returns why the process of step cannot get the credentials
// of an identity, or "" when it can. Dagu hands them over in files, so it must
// start the process, on its own host or in a container that it starts.
func identityRefusal(dag *ir.DAG, step *ir.Step) string {
	switch {
	case step.Nodes != nil:
		return "a step with nodes runs on other hosts"
	case step.HumanTask != nil || !registry.ExecutorCapabilitiesFor(step.ExecutorConfig.Type).Identity:
		return "only a step whose process Dagu starts gets an identity: run, container.run, docker.run, harness.run, agent.run, and s3 actions"
	case dag.NodeRequired && isShellStep(step):
		return "it runs on the node that the run is bound to"
	case runsInExistingContainer(dag, step):
		return "it runs in a container that Dagu does not start"
	case step.ExecutorConfig.Type == "harness" && harnessRunsRemotely(step.ExecutorConfig.Config, dag.Harnesses):
		return "its agent runs on another host"
	default:
		return ""
	}
}

// isShellStep reports whether the step runs its own command or script on the
// host, which a run bound to a node moves to the node.
func isShellStep(step *ir.Step) bool {
	return step.ExecutorConfig.IsCommand() || step.ExecutorConfig.Type == "shell"
}

// runsInExistingContainer reports whether the step runs in a container that is
// there before the run: one that its container, its with block, or the
// container of the DAG names in place of an image.
func runsInExistingContainer(dag *ir.DAG, step *ir.Step) bool {
	if step.Container != nil {
		return step.Container.IsExecMode()
	}
	switch step.ExecutorConfig.Type {
	case "docker", "container":
		if cfg := step.ExecutorConfig.Config; len(cfg) > 0 {
			image, _ := cfg["image"].(string)
			name, _ := cfg["container_name"].(string)
			return strings.TrimSpace(image) == "" && strings.TrimSpace(name) != ""
		}
	case "harness":
	default:
		return false
	}
	return dag.Container != nil && dag.Container.IsExecMode()
}

// setIdentityWorkspace gives each DAG of a file the workspace of the file,
// which is that of its first DAG. Labels that name no single valid workspace
// leave it unknown.
func setIdentityWorkspace(ctx buildContext, dags []*ir.DAG) {
	if len(dags) == 0 || !identityEnabled(ctx) {
		return
	}
	name, state := workspace.WorkspaceLabelFromLabels(dags[0].Labels)
	if state == workspace.WorkspaceLabelInvalid {
		return
	}
	for _, dag := range dags {
		dag.IdentityWorkspace = &name
	}
}

// setIdentityFile gives each DAG of the file at filePath, which was just read,
// the entry of the file in its DAG directory, unless that is filePath.
func setIdentityFile(ctx buildContext, dags []*ir.DAG, filePath string) {
	entryFile := ctx.opts.EntryFile
	if !identityEnabled(ctx) || entryFile == filePath || !EntryLeadsTo(entryFile, filePath) {
		return
	}
	for _, dag := range dags {
		dag.IdentityFile = entryFile
	}
}

// KeepIdentityFile gives dag, which was loaded again from the definition of
// known, the IdentityFile of known. A text that was read again from the DAG's
// file and is another one gets it only while the entry leads to the file.
func KeepIdentityFile(dag, known *ir.DAG) {
	readAgain := dag.Location != "" && dag.Location == known.SourceFile
	if !readAgain || bytes.Equal(dag.YamlData, known.YamlData) || EntryLeadsTo(known.IdentityFile, known.SourceFile) {
		dag.IdentityFile = known.IdentityFile
	}
}

// EntryLeadsTo reports whether the links of entryFile, a path in a DAG
// directory, lead to file, a path without links. A path that was recorded, or
// was found before file was read, names file in a workload identity only while
// they do. A link can be pointed elsewhere, and whoever may edit the file that
// it led to before would else get the identity of the DAG.
func EntryLeadsTo(entryFile, file string) bool {
	if entryFile == "" {
		return false
	}
	target, err := filepath.EvalSymlinks(entryFile)
	return err == nil && target == file
}
