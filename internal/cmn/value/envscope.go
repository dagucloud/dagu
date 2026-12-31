// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package value

import (
	"context"
	"fmt"
	"maps"
	"os"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/masking"
	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
)

// internalSecretPrefix must match secrets.PresolvedEnvPrefix.
// Duplicated here to avoid a circular import (eval <- secrets).
const internalSecretPrefix = "_DAGU_PRESOLVED_SECRET_" //nolint:gosec // Not a credential; this is an env var prefix for transport.

// internalBuildEnvFileKey must match buildenv.PresolvedEnvFileKey.
// Duplicated here to avoid a circular import (eval <- buildenv).
const internalBuildEnvFileKey = "_DAGU_PRESOLVED_BUILD_ENV_FILE"

const internalTransportPrefix = "_DAGU_INTERNAL_"

// EnvSource tracks where an environment variable came from (for debugging)
type EnvSource string

const (
	EnvSourceOS        EnvSource = "os"              // From os.Environ()
	EnvSourceDAGEnv    EnvSource = "dag_env"         // From DAG env: field
	EnvSourceDotEnv    EnvSource = "dotenv"          // From .env file
	EnvSourceParam     EnvSource = "param"           // From params
	EnvSourceOutput    EnvSource = "output"          // From step output
	EnvSourcePresolved EnvSource = "presolved_build" // From presolved build env transport
	EnvSourceSecret    EnvSource = "secret"          // From secrets
	EnvSourceStepEnv   EnvSource = "step_env"        // From step.env field
	EnvSourceTools     EnvSource = "tools"           // From the tools of the DAG on this host
)

// EnvSourceStep is deprecated: use EnvSourceOutput instead
const EnvSourceStep = EnvSourceOutput

// EnvEntry represents a single environment variable with metadata
type EnvEntry struct {
	Key    string
	Value  string
	Source EnvSource
	Origin string // stepID for outputs, filepath for dotenv (optional metadata)
	// Masked marks an output variable restored with a secret masked. A read
	// of it is recorded (see TrackMaskedReads).
	Masked bool
}

// EnvScope is an isolated, immutable environment scope for DAG loading/execution.
// It does NOT modify the global os.Env.
type EnvScope struct {
	mu      sync.RWMutex
	entries map[string]EnvEntry
	// masked holds secret values that are not environment variables, keyed
	// by label. Only AllSecrets returns them.
	masked map[string]string
	parent *EnvScope
	// holdsMaskedOutput is set when this scope or a parent holds an entry
	// marked Masked.
	holdsMaskedOutput bool
	// dollarMasker is what dollarSecrets returns, built on its first call.
	dollarMasker *masking.Masker
	dollarOnce   sync.Once
}

func (e *EnvScope) hasMaskedOutput() bool {
	return e != nil && e.holdsMaskedOutput
}

// NewEnvScope creates a new EnvScope, optionally inheriting from parent.
// If includeOS is true, it includes os.Environ() as the base layer.
func NewEnvScope(parent *EnvScope, includeOS bool) *EnvScope {
	e := &EnvScope{
		entries:           make(map[string]EnvEntry),
		parent:            parent,
		holdsMaskedOutput: parent.hasMaskedOutput(),
	}
	if includeOS {
		for _, env := range os.Environ() {
			if k, v, ok := strings.Cut(env, "="); ok && !hiddenFromWorkflows(k) {
				e.entries[k] = EnvEntry{Key: k, Value: v, Source: EnvSourceOS}
			}
		}
	}
	return e
}

// hiddenFromWorkflows reports whether a process environment variable stays
// out of everything a workflow sees or expands. The internal transport
// variables for pre-resolved secrets are consumed only by the env secret
// resolver, through a direct os.LookupEnv; Dagu's own credentials are for the
// processes Dagu starts for itself. DAG_DIR of the process names the folder
// of another DAG, such as that of the run whose step started this process,
// and the run gives the workflow its own.
func hiddenFromWorkflows(key string) bool {
	// Must match secrets.PresolvedEnvPrefix (duplicated to avoid circular
	// import: eval <- secrets).
	normalizedKey := strings.ToUpper(key)
	return strings.HasPrefix(normalizedKey, internalSecretPrefix) ||
		strings.HasPrefix(normalizedKey, internalTransportPrefix) ||
		normalizedKey == internalBuildEnvFileKey ||
		normalizedKey == runenv.EnvKeyDAGDir ||
		config.IsCredentialEnv(key)
}

// inheritedRunEnvKey reports whether a process environment variable is one
// that Dagu sets for a run or a step, and so belongs to another run, such as
// the run whose step started this process. PWD is left out, as a shell sets
// it too.
func inheritedRunEnvKey(key string) bool {
	return !strings.EqualFold(key, runenv.EnvKeyPWD) && runenv.IsNonTransferableRunEnvKey(key)
}

// LookupProcessEnv looks name up in the process environment as a workflow
// sees it: a credential of Dagu and an internal variable count as not set.
// Code that looks up a name that a workflow chose must use it in place of
// os.LookupEnv.
func LookupProcessEnv(name string) (string, bool) {
	if hiddenFromWorkflows(name) {
		return "", false
	}
	return os.LookupEnv(name)
}

// ResolvePath is fileutil.ResolvePath for a path that a workflow gives: it
// expands the variables that LookupProcessEnv finds.
func ResolvePath(path string) (string, error) {
	return fileutil.ResolvePathLiteral(os.Expand(path, func(name string) string {
		value, _ := LookupProcessEnv(name)
		return value
	}))
}

// WithEntry returns a new EnvScope with the given entry added.
// The original scope is not modified (immutable).
func (e *EnvScope) WithEntry(key, value string, source EnvSource) *EnvScope {
	return e.WithEntryOrigin(key, value, source, "")
}

// WithEntryOrigin returns a new EnvScope with the given entry and origin metadata.
// The original scope is not modified (immutable).
func (e *EnvScope) WithEntryOrigin(key, value string, source EnvSource, origin string) *EnvScope {
	newScope := &EnvScope{
		entries:           make(map[string]EnvEntry, 1),
		parent:            e,
		holdsMaskedOutput: e.hasMaskedOutput(),
	}
	newScope.entries[key] = EnvEntry{Key: key, Value: value, Source: source, Origin: origin}
	return newScope
}

// WithEntries returns a new EnvScope with the given entries added.
// The original scope is not modified (immutable).
func (e *EnvScope) WithEntries(entries map[string]string, source EnvSource) *EnvScope {
	return e.WithEntriesOrigin(entries, source, "")
}

// WithStepOutputs returns a new EnvScope with step output variables added.
// The stepID is recorded as the origin. The variables named in masked were
// restored with a secret masked.
func (e *EnvScope) WithStepOutputs(outputs map[string]string, stepID string, masked ...string) *EnvScope {
	if len(outputs) == 0 {
		return e
	}
	newScope := &EnvScope{
		entries:           make(map[string]EnvEntry, len(outputs)),
		parent:            e,
		holdsMaskedOutput: e.hasMaskedOutput(),
	}
	for k, v := range outputs {
		entry := EnvEntry{Key: k, Value: v, Source: EnvSourceOutput, Origin: stepID, Masked: slices.Contains(masked, k)}
		newScope.entries[k] = entry
		newScope.holdsMaskedOutput = newScope.holdsMaskedOutput || entry.Masked
	}
	return newScope
}

// Get retrieves a variable value, checking this scope then parent scopes.
func (e *EnvScope) Get(key string) (string, bool) {
	entry, ok := e.GetEntry(key)
	if !ok {
		return "", false
	}
	return entry.Value, true
}

// GetEntry retrieves the full entry with metadata, checking this scope then parent scopes.
func (e *EnvScope) GetEntry(key string) (EnvEntry, bool) {
	if e == nil {
		return EnvEntry{}, false
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	if entry, ok := e.entries[key]; ok {
		return entry, true
	}
	if e.parent != nil {
		return e.parent.GetEntry(key)
	}
	return EnvEntry{}, false
}

// ToSlice returns all variables as KEY=value strings (for cmd.Env)
func (e *EnvScope) ToSlice() []string {
	if e == nil {
		return nil
	}
	all := e.ToMap()
	result := make([]string, 0, len(all))
	for k, v := range all {
		result = append(result, k+"="+v)
	}
	return result
}

// ToSliceWithoutOrigin returns variables except entries from one origin.
func (e *EnvScope) ToSliceWithoutOrigin(origin string) []string {
	entries := e.EntriesWithoutOrigin(origin)
	result := make([]string, 0, len(entries))
	for _, entry := range entries {
		result = append(result, entry.Key+"="+entry.Value)
	}
	return result
}

// EntriesWithoutOrigin returns the effective entries except those carrying the
// given origin. Each entry keeps the source and origin metadata it holds in
// this scope, so provenance survives transport into another run's scope.
// When an excluded entry shadows a lower-precedence entry with the same name,
// the shadowed entry is still collected. The result is sorted by key for a
// stable representation.
func (e *EnvScope) EntriesWithoutOrigin(origin string) []EnvEntry {
	if e == nil {
		return nil
	}
	entries := make(map[string]EnvEntry)
	keys := make(map[string]string)
	e.collectEntries(entries, keys, func(entry EnvEntry) bool { return entry.Origin != origin })
	result := make([]EnvEntry, 0, len(entries))
	for _, entry := range entries {
		result = append(result, entry)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Key < result[j].Key })
	return result
}

// ToSliceWithoutOriginOrSources returns variables except those whose effective
// entry comes from one origin or from any of the given sources. Exclusion is
// decided on the entry that wins the scope chain, so a name shadowed by an
// excluded entry is dropped rather than falling back to the value it shadows.
// The result is sorted so callers that transmit or persist it produce a stable
// representation.
func (e *EnvScope) ToSliceWithoutOriginOrSources(origin string, sources ...EnvSource) []string {
	if e == nil {
		return nil
	}
	excluded := make(map[EnvSource]struct{}, len(sources))
	for _, source := range sources {
		excluded[source] = struct{}{}
	}
	entries := e.collectAllEntries()
	result := make([]string, 0, len(entries))
	for key, entry := range entries {
		if entry.Origin == origin {
			continue
		}
		if _, skip := excluded[entry.Source]; skip {
			continue
		}
		result = append(result, key+"="+entry.Value)
	}
	sort.Strings(result)
	return result
}

// Without returns a scope with the effective entries of this scope except the
// entries that drop reports. The decision applies to the entry that wins the
// scope chain, so a dropped name is absent, and no value that it shadows takes
// its place. Each kept entry keeps its source and origin, and the values added
// with WithMaskedSecrets stay. The entries of EnvSourceTools stay a layer above
// the rest, so that Except(EnvSourceTools) still finds the entries they shadow.
func (e *EnvScope) Without(drop func(EnvEntry) bool) *EnvScope {
	result := &EnvScope{entries: make(map[string]EnvEntry), masked: make(map[string]string)}
	if e == nil {
		return result
	}
	winners := make(map[string]EnvEntry)
	tools := make(map[string]EnvEntry)
	for key, entry := range e.collectAllEntries() {
		winners[envScopeKeyID(key)] = entry
		if entry.Source == EnvSourceTools && !drop(entry) {
			tools[key] = entry
		}
	}
	for key, entry := range e.collectMatchingEntries(func(entry EnvEntry) bool { return entry.Source != EnvSourceTools }) {
		if drop(entry) || drop(winners[envScopeKeyID(key)]) {
			continue
		}
		result.entries[key] = entry
		result.holdsMaskedOutput = result.holdsMaskedOutput || entry.Masked
	}
	e.collectMasked(result.masked)
	return result.WithEnvEntries(slices.Collect(maps.Values(tools)))
}

// withoutInheritedRunEnv returns the scope without the entries from the
// process environment that inheritedRunEnvKey reports. The other entries keep
// their layers and spellings, so a name that loses such an entry finds the one
// it shadowed, if any.
func (e *EnvScope) withoutInheritedRunEnv() *EnvScope {
	if e == nil {
		return nil
	}
	parent := e.parent.withoutInheritedRunEnv()
	e.mu.RLock()
	defer e.mu.RUnlock()

	var filtered map[string]EnvEntry
	for key, entry := range e.entries {
		if entry.Source == EnvSourceOS && inheritedRunEnvKey(key) {
			if filtered == nil {
				filtered = maps.Clone(e.entries)
			}
			delete(filtered, key)
		}
	}
	if filtered == nil {
		if parent == e.parent {
			return e
		}
		filtered = e.entries
	}

	scope := &EnvScope{entries: filtered, masked: e.masked, parent: parent, holdsMaskedOutput: parent.hasMaskedOutput()}
	for _, entry := range filtered {
		scope.holdsMaskedOutput = scope.holdsMaskedOutput || entry.Masked
	}
	return scope
}

// Except returns a scope with one layer: the effective entries of this scope
// as if the entries of sources were absent, so that a name whose entry is
// excluded keeps the entry that it shadows, if any. Each entry keeps its
// source and origin, and the values added with WithMaskedSecrets stay.
func (e *EnvScope) Except(sources ...EnvSource) *EnvScope {
	result := &EnvScope{entries: make(map[string]EnvEntry), masked: make(map[string]string)}
	if e == nil {
		return result
	}
	for key, entry := range e.collectMatchingEntries(func(entry EnvEntry) bool { return !slices.Contains(sources, entry.Source) }) {
		result.entries[key] = entry
		result.holdsMaskedOutput = result.holdsMaskedOutput || entry.Masked
	}
	e.collectMasked(result.masked)
	return result
}

// WithEntriesOrigin returns a new scope with source and origin metadata.
func (e *EnvScope) WithEntriesOrigin(entries map[string]string, source EnvSource, origin string) *EnvScope {
	if len(entries) == 0 {
		return e
	}
	newScope := &EnvScope{entries: make(map[string]EnvEntry, len(entries)), parent: e, holdsMaskedOutput: e.hasMaskedOutput()}
	for key, value := range entries {
		newScope.entries[key] = EnvEntry{Key: key, Value: value, Source: source, Origin: origin}
	}
	return newScope
}

// WithEnvEntries returns a new scope holding the given entries as one layer.
// Each entry keeps the source and origin it already carries.
func (e *EnvScope) WithEnvEntries(entries []EnvEntry) *EnvScope {
	if len(entries) == 0 {
		return e
	}
	newScope := &EnvScope{entries: make(map[string]EnvEntry, len(entries)), parent: e, holdsMaskedOutput: e.hasMaskedOutput()}
	for _, entry := range entries {
		newScope.entries[entry.Key] = entry
		newScope.holdsMaskedOutput = newScope.holdsMaskedOutput || entry.Masked
	}
	return newScope
}

// ToMap returns all variables as a map, with child entries overriding parent entries.
func (e *EnvScope) ToMap() map[string]string {
	return e.collectAll(func(_ EnvEntry) bool { return true })
}

// expandWithLookup expands $VAR and ${VAR} using the provided lookup function.
// Single-quoted variables ('$VAR' or '${VAR}') and unknown variables are preserved.
func expandWithLookup(s string, lookup func(key string) (string, bool), recognizeEscapedDollar bool) string {
	matches := reVarSubstitution.FindAllStringSubmatchIndex(s, -1)
	if len(matches) == 0 {
		return s
	}

	var b strings.Builder
	last := 0
	for _, loc := range matches {
		b.WriteString(s[last:loc[0]])
		last = loc[1]

		match := s[loc[0]:loc[1]]
		if isSingleQuotedVar(s, loc[0], loc[1]) ||
			(recognizeEscapedDollar && isEscapedDollar(s, loc[0])) {
			b.WriteString(match)
			continue
		}

		var key string
		var unbracedPositional bool
		if loc[2] >= 0 { // Group 1: ${...}
			key = s[loc[2]:loc[3]]
		} else if loc[4] >= 0 { // Group 2: $VAR
			key = s[loc[4]:loc[5]]
		} else if loc[6] >= 0 { // Group 3: positional $1
			key = s[loc[6]:loc[7]]
			unbracedPositional = true
		} else {
			// Neither group captured — preserve original text.
			b.WriteString(match)
			continue
		}

		if !validVariableTokenName(key) ||
			(unbracedPositional && numericVarContinues(s, key, loc[1])) {
			b.WriteString(match)
			continue
		}
		if val, found := lookup(key); found {
			b.WriteString(val)
			continue
		}
		b.WriteString(match)
	}
	b.WriteString(s[last:])
	return b.String()
}

// Expand expands ${VAR} and $VAR in s using this scope.
// Variables not found in the scope are preserved in their original form.
func (e *EnvScope) Expand(s string) string {
	if e == nil {
		return s
	}
	return expandWithLookup(s, e.Get, true)
}

// ExpandPath expands ${VAR} and $VAR in the filesystem path s using this
// scope. A backslash in s is path text, never an escape marker. Variables not
// found in the scope are preserved in their original form.
func (e *EnvScope) ExpandPath(s string) string {
	if e == nil {
		return s
	}
	return expandWithLookup(s, e.Get, false)
}

// Debug returns a string representation for debugging
func (e *EnvScope) Debug() string {
	if e == nil {
		return "EnvScope{nil}"
	}
	e.mu.RLock()
	defer e.mu.RUnlock()

	var b strings.Builder
	b.WriteString("EnvScope{\n")
	for k, entry := range e.entries {
		fmt.Fprintf(&b, "  %s=%q (source: %s)\n", k, entry.Value, entry.Source)
	}
	if e.parent != nil {
		b.WriteString("  parent: <yes>\n")
	}
	b.WriteString("}")
	return b.String()
}

type envScopeKey struct{}

// WithEnvScope returns a context with the given EnvScope
func WithEnvScope(ctx context.Context, scope *EnvScope) context.Context {
	return context.WithValue(ctx, envScopeKey{}, scope)
}

// GetEnvScope retrieves the EnvScope from context.
// Returns nil if context is nil or no EnvScope is set.
func GetEnvScope(ctx context.Context) *EnvScope {
	if ctx == nil {
		return nil
	}
	if scope, ok := ctx.Value(envScopeKey{}).(*EnvScope); ok {
		return scope
	}
	return nil
}

// AllBySource returns all entries with the given source.
// This is useful for getting all secrets for masking, all params, etc.
func (e *EnvScope) AllBySource(source EnvSource) map[string]string {
	return e.collectAll(func(entry EnvEntry) bool { return entry.Source == source })
}

// WithMaskedSecrets returns a new EnvScope whose AllSecrets also returns
// values, keyed by label. The values are masked as secrets are, but they are
// not environment variables: lookups, expansion, and exported environments
// never see them. Labels must not collide with variable names.
func (e *EnvScope) WithMaskedSecrets(values map[string]string) *EnvScope {
	if len(values) == 0 {
		return e
	}
	return &EnvScope{
		entries:           make(map[string]EnvEntry),
		masked:            maps.Clone(values),
		parent:            e,
		holdsMaskedOutput: e.hasMaskedOutput(),
	}
}

// AllSecrets returns all entries with EnvSourceSecret and every value added
// with WithMaskedSecrets. It is meant for output masking.
func (e *EnvScope) AllSecrets() map[string]string {
	secrets := e.AllBySource(EnvSourceSecret)
	e.collectMasked(secrets)
	return secrets
}

// dollarSecrets finds the secrets of the scope that contain a "$", in each
// spelling that masking knows.
func (e *EnvScope) dollarSecrets() *masking.Masker {
	if e == nil {
		return masking.NewValueMasker(nil)
	}
	e.dollarOnce.Do(func() {
		var secrets []string
		for _, secret := range e.AllSecrets() {
			if strings.Contains(secret, "$") {
				secrets = append(secrets, secret)
			}
		}
		e.dollarMasker = masking.NewValueMasker(secrets)
	})
	return e.dollarMasker
}

func (e *EnvScope) collectMasked(result map[string]string) {
	if e == nil {
		return
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	e.parent.collectMasked(result)
	maps.Copy(result, e.masked)
}

// AllUserEnvs returns all entries excluding OS environment.
func (e *EnvScope) AllUserEnvs() map[string]string {
	return e.collectAll(func(entry EnvEntry) bool { return entry.Source != EnvSourceOS })
}

// collectAllEntries gathers the effective entry for every name across the full
// scope chain, so callers can decide on the entry that actually wins.
func (e *EnvScope) collectAllEntries() map[string]EnvEntry {
	return e.collectMatchingEntries(nil)
}

// collectMatchingEntries gathers the effective entry for every name matching
// include across the full scope chain. A nil include collects everything. When
// a winning entry is excluded, a shadowed entry it covered is collected
// instead, so the result reflects the scope as if the excluded entries were
// absent.
func (e *EnvScope) collectMatchingEntries(include func(EnvEntry) bool) map[string]EnvEntry {
	if e == nil {
		return make(map[string]EnvEntry)
	}
	result := make(map[string]EnvEntry)
	keys := make(map[string]string)
	e.collectEntries(result, keys, include)
	return result
}

func (e *EnvScope) collectEntries(result map[string]EnvEntry, keys map[string]string, include func(EnvEntry) bool) {
	if e == nil {
		return
	}
	e.mu.RLock()
	defer e.mu.RUnlock()

	if e.parent != nil {
		e.parent.collectEntries(result, keys, include)
	}
	for k, entry := range e.entries {
		if include != nil && !include(entry) {
			continue
		}
		id := envScopeKeyID(k)
		if previous, ok := keys[id]; ok && previous != k {
			delete(result, previous)
		}
		keys[id] = k
		result[k] = entry
	}
}

// collectAll gathers entries matching include across the full scope chain.
// Parent entries are collected first so child entries override them.
func (e *EnvScope) collectAll(include func(EnvEntry) bool) map[string]string {
	if e == nil {
		return make(map[string]string)
	}
	result := make(map[string]string)
	keys := make(map[string]string)
	e.collect(result, keys, include)
	return result
}

func (e *EnvScope) collect(result map[string]string, keys map[string]string, include func(EnvEntry) bool) {
	if e == nil {
		return
	}
	e.mu.RLock()
	defer e.mu.RUnlock()

	if e.parent != nil {
		e.parent.collect(result, keys, include)
	}
	for k, entry := range e.entries {
		if include(entry) {
			setCollectedEnv(result, keys, k, entry.Value)
		}
	}
}

func setCollectedEnv(result map[string]string, keys map[string]string, key string, value string) {
	id := envScopeKeyID(key)
	if previous, ok := keys[id]; ok && previous != key {
		delete(result, previous)
	}
	keys[id] = key
	result[key] = value
}

func envScopeKeyID(key string) string {
	if runtime.GOOS == "windows" {
		return strings.ToUpper(key)
	}
	return key
}

// Provenance returns a human-readable description of where a variable came from.
// Returns empty string if the variable is not found.
func (e *EnvScope) Provenance(key string) string {
	entry, ok := e.GetEntry(key)
	if !ok {
		return ""
	}
	if entry.Origin != "" {
		return fmt.Sprintf("%s (from %s)", entry.Source, entry.Origin)
	}
	return string(entry.Source)
}
