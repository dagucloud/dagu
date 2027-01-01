// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package convert

import (
	"errors"
	"strings"
	"time"

	"github.com/opencontainers/go-digest"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/sandbox"
	"github.com/dagucloud/dagu/v3/internal/sandbox/client"
	"github.com/dagucloud/dagu/v3/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v3/internal/sandbox/storage"
	coordinatorv1 "github.com/dagucloud/dagu/v3/proto/coordinator/v1"
)

// SandboxNamespaceToProto converts the namespace of a named sandbox to the
// wire shape.
func SandboxNamespaceToProto(ns storage.Namespace) *coordinatorv1.SandboxNamespace {
	return &coordinatorv1.SandboxNamespace{Id: ns.ID, Name: ns.Name, Remote: ns.Remote}
}

// ProtoToSandboxNamespace converts the namespace of a named sandbox to the
// domain shape.
func ProtoToSandboxNamespace(ns *coordinatorv1.SandboxNamespace) storage.Namespace {
	return storage.Namespace{ID: ns.GetId(), Name: ns.GetName(), Remote: ns.GetRemote()}
}

// sandboxStates are the wire shapes of the states of a sandbox.
var sandboxStates = map[storage.State]coordinatorv1.SandboxState{
	storage.StateRunning:  coordinatorv1.SandboxState_SANDBOX_STATE_RUNNING,
	storage.StateStopping: coordinatorv1.SandboxState_SANDBOX_STATE_STOPPING,
	storage.StateStopped:  coordinatorv1.SandboxState_SANDBOX_STATE_STOPPED,
}

// SandboxInfoToProto converts a named sandbox to the wire shape.
func SandboxInfoToProto(info storage.Info) *coordinatorv1.SandboxInfo {
	out := &coordinatorv1.SandboxInfo{
		Namespace: SandboxNamespaceToProto(info.Namespace),
		Name:      info.Name,
		State:     sandboxStates[info.State],
		Image:     info.Image,
		Digest:    info.Digest.String(),
		Size:      info.Size,
		Unsaved:   info.Unsaved,
		Cpus:      int64(info.CPUs),
		Memory:    info.Memory,
		Disk:      info.Disk,
	}
	if !info.LastUsed.IsZero() {
		out.LastUsed = info.LastUsed.UnixMilli()
	}
	for _, use := range info.Uses {
		out.Uses = append(out.Uses, &coordinatorv1.SandboxUse{
			DagName: use.DAG, DagRunName: use.Run.Name, DagRunId: use.Run.ID, StepName: use.Step,
		})
	}
	return out
}

// ProtoToSandboxInfo converts a named sandbox to the domain shape.
func ProtoToSandboxInfo(info *coordinatorv1.SandboxInfo) storage.Info {
	out := storage.Info{
		Namespace: ProtoToSandboxNamespace(info.GetNamespace()),
		Name:      info.GetName(),
		State:     storage.StateStopped,
		Image:     info.GetImage(),
		Digest:    digest.Digest(info.GetDigest()),
		Size:      info.GetSize(),
		Unsaved:   info.GetUnsaved(),
		CPUs:      int(info.GetCpus()),
		Memory:    info.GetMemory(),
		Disk:      info.GetDisk(),
	}
	for state, wire := range sandboxStates {
		if wire == info.GetState() {
			out.State = state
		}
	}
	if info.GetLastUsed() != 0 {
		out.LastUsed = time.UnixMilli(info.GetLastUsed())
	}
	for _, use := range info.GetUses() {
		out.Uses = append(out.Uses, storage.Use{
			DAG: use.GetDagName(), Run: ir.DAGRunRef{Name: use.GetDagRunName(), ID: use.GetDagRunId()}, Step: use.GetStepName(),
		})
	}
	return out
}

// SandboxSignInsToProto converts the sign-ins of the agent CLIs of a
// namespace of a host to the wire shape.
func SandboxSignInsToProto(list []storage.SignIn) *coordinatorv1.SandboxSignIns {
	out := &coordinatorv1.SandboxSignIns{}
	for _, in := range list {
		out.SignIns = append(out.SignIns, &coordinatorv1.SandboxSignIn{Cli: in.CLI, SignedIn: in.SignedIn})
	}
	return out
}

// ProtoToSandboxSignIns converts the sign-ins of the agent CLIs of a
// namespace of a host to the domain shape.
func ProtoToSandboxSignIns(list *coordinatorv1.SandboxSignIns) []storage.SignIn {
	out := make([]storage.SignIn, 0, len(list.GetSignIns()))
	for _, in := range list.GetSignIns() {
		out = append(out, storage.SignIn{CLI: in.GetCli(), SignedIn: in.GetSignedIn()})
	}
	return out
}

// sandboxCacheKinds are the wire shapes of the kinds of the images and the
// agent CLIs that a host keeps.
var sandboxCacheKinds = map[storage.CacheKind]coordinatorv1.SandboxCacheKind{
	storage.CacheImage: coordinatorv1.SandboxCacheKind_SANDBOX_CACHE_KIND_IMAGE,
	storage.CacheCLI:   coordinatorv1.SandboxCacheKind_SANDBOX_CACHE_KIND_CLI,
}

// SandboxCacheToProto converts the images and the agent CLIs that a host
// keeps to the wire shape.
func SandboxCacheToProto(items []storage.CacheItem) *coordinatorv1.SandboxCache {
	out := &coordinatorv1.SandboxCache{}
	for _, item := range items {
		wire := &coordinatorv1.SandboxCacheItem{Id: item.ID, Kind: sandboxCacheKinds[item.Kind], Names: item.Names, Size: item.Size}
		if !item.LastUsed.IsZero() {
			wire.LastUsed = item.LastUsed.UnixMilli()
		}
		for _, need := range item.NeededBy {
			wire.Needs = append(wire.Needs, &coordinatorv1.SandboxCacheNeed{Namespace: SandboxNamespaceToProto(need.Namespace), Name: need.Name})
		}
		out.Items = append(out.Items, wire)
	}
	return out
}

// ProtoToSandboxCache converts the images and the agent CLIs that a host
// keeps to the domain shape.
func ProtoToSandboxCache(cache *coordinatorv1.SandboxCache) []storage.CacheItem {
	out := make([]storage.CacheItem, 0, len(cache.GetItems()))
	for _, wire := range cache.GetItems() {
		item := storage.CacheItem{ID: wire.GetId(), Names: wire.GetNames(), Size: wire.GetSize()}
		for kind, k := range sandboxCacheKinds {
			if k == wire.GetKind() {
				item.Kind = kind
			}
		}
		if wire.GetLastUsed() != 0 {
			item.LastUsed = time.UnixMilli(wire.GetLastUsed())
		}
		for _, need := range wire.GetNeeds() {
			item.NeededBy = append(item.NeededBy, storage.CacheNeed{Namespace: ProtoToSandboxNamespace(need.GetNamespace()), Name: need.GetName()})
		}
		out = append(out, item)
	}
	return out
}

// UnknownSandboxOperation starts the error with which a worker answers a
// sandbox operation that it does not know. Released workers send it without
// a kind, so its text must not change.
const UnknownSandboxOperation = "this worker knows no sandbox operation"

// SandboxErrorToProto converts an error of the named sandboxes of a host to
// the wire shape, with its kind and its text.
func SandboxErrorToProto(err error) *coordinatorv1.SandboxError {
	out := &coordinatorv1.SandboxError{Message: strings.ToValidUTF8(err.Error(), "\uFFFD")}
	switch {
	case errors.Is(err, client.ErrInUse):
		out.Kind = coordinatorv1.SandboxErrorKind_SANDBOX_ERROR_KIND_IN_USE
	case errors.Is(err, storage.ErrNotFound), errors.Is(err, storage.ErrNoSignIn):
		out.Kind = coordinatorv1.SandboxErrorKind_SANDBOX_ERROR_KIND_NOT_FOUND
	case errors.Is(err, storage.ErrSetByConfiguration):
		out.Kind = coordinatorv1.SandboxErrorKind_SANDBOX_ERROR_KIND_SET_BY_CONFIGURATION
	case errors.Is(err, storage.ErrInvalidSetting):
		out.Kind = coordinatorv1.SandboxErrorKind_SANDBOX_ERROR_KIND_INVALID_SETTING
	case errors.Is(err, storage.ErrCacheInUse):
		out.Kind = coordinatorv1.SandboxErrorKind_SANDBOX_ERROR_KIND_CACHE_IN_USE
	}
	return out
}

// ProtoToSandboxError converts an error of the named sandboxes of a host to
// the domain shape: an error with the text of the host, which wraps
// client.ErrInUse, storage.ErrNotFound, storage.ErrSetByConfiguration,
// storage.ErrInvalidSetting, or storage.ErrCacheInUse for those kinds.
func ProtoToSandboxError(e *coordinatorv1.SandboxError) error {
	out := &sandboxError{message: e.GetMessage()}
	switch e.GetKind() {
	case coordinatorv1.SandboxErrorKind_SANDBOX_ERROR_KIND_IN_USE:
		out.kind = client.ErrInUse
	case coordinatorv1.SandboxErrorKind_SANDBOX_ERROR_KIND_NOT_FOUND:
		out.kind = storage.ErrNotFound
	case coordinatorv1.SandboxErrorKind_SANDBOX_ERROR_KIND_SET_BY_CONFIGURATION:
		out.kind = storage.ErrSetByConfiguration
	case coordinatorv1.SandboxErrorKind_SANDBOX_ERROR_KIND_INVALID_SETTING:
		out.kind = storage.ErrInvalidSetting
	case coordinatorv1.SandboxErrorKind_SANDBOX_ERROR_KIND_CACHE_IN_USE:
		out.kind = storage.ErrCacheInUse
	case coordinatorv1.SandboxErrorKind_SANDBOX_ERROR_KIND_UNSPECIFIED:
		// Any other error of the host wraps no kind.
	}
	return out
}

// sandboxError is an error of the named sandboxes of another host.
type sandboxError struct {
	kind    error
	message string
}

func (e *sandboxError) Error() string { return e.message }

func (e *sandboxError) Unwrap() error { return e.kind }

// SandboxExitToProto converts the end of a shell, which Wait of guest.Cmd
// returned as nil or a *guest.ExitError, to the wire shape.
func SandboxExitToProto(exit *guest.ExitError) *coordinatorv1.SandboxExit {
	if exit == nil {
		return &coordinatorv1.SandboxExit{}
	}
	return &coordinatorv1.SandboxExit{
		Code:         int32(exit.Code), //nolint:gosec // An exit code fits.
		Signal:       exit.Signal,
		SignalNumber: int32(exit.SignalNumber), //nolint:gosec // So does a signal number.
		Limit:        exit.Limit,
	}
}

// ProtoToSandboxExit converts the end of a shell to what Wait of guest.Cmd
// returns: nil, or a *guest.ExitError.
func ProtoToSandboxExit(exit *coordinatorv1.SandboxExit) error {
	if exit.GetCode() == 0 && exit.GetSignal() == "" {
		return nil
	}
	return &guest.ExitError{
		Code:         int(exit.GetCode()),
		Signal:       exit.GetSignal(),
		SignalNumber: int(exit.GetSignalNumber()),
		Limit:        exit.GetLimit(),
	}
}

// SandboxCheckToProto converts what a host lacks to start a sandbox to the
// wire shape: nothing for nil.
func SandboxCheckToProto(lacks *sandbox.HostError) *coordinatorv1.SandboxCheck {
	out := &coordinatorv1.SandboxCheck{}
	if lacks == nil {
		return out
	}
	for _, need := range lacks.Missing {
		out.Needs = append(out.Needs, &coordinatorv1.SandboxNeed{What: need.What, Fix: need.Fix})
	}
	return out
}

// ProtoToSandboxCheck converts what a host lacks to start a sandbox to what
// a check returns: nil when it lacks nothing, or a *sandbox.HostError.
func ProtoToSandboxCheck(check *coordinatorv1.SandboxCheck) error {
	if len(check.GetNeeds()) == 0 {
		return nil
	}
	lacks := &sandbox.HostError{}
	for _, need := range check.GetNeeds() {
		lacks.Missing = append(lacks.Missing, sandbox.Need{What: need.GetWhat(), Fix: need.GetFix()})
	}
	return lacks
}

// SandboxHostSettingsToProto converts the settings that a person sets on a
// host to the wire shape.
func SandboxHostSettingsToProto(set storage.HostSettings) *coordinatorv1.SandboxHostSettings {
	out := &coordinatorv1.SandboxHostSettings{
		MaxMemory:     set.MaxMemory,
		MaxDisk:       set.MaxDisk,
		DefaultImage:  set.DefaultImage,
		DefaultMemory: set.DefaultMemory,
		DefaultDisk:   set.DefaultDisk,
	}
	if set.MaxCPUs != nil {
		out.MaxCpus = new(int64(*set.MaxCPUs))
	}
	if set.KeepUnused != nil {
		out.KeepUnused = new(int64(set.KeepUnused.Seconds()))
	}
	if set.DefaultCPUs != nil {
		out.DefaultCpus = new(int64(*set.DefaultCPUs))
	}
	return out
}

// ProtoToSandboxHostSettings converts the settings that a person sets on a
// host to the domain shape.
func ProtoToSandboxHostSettings(set *coordinatorv1.SandboxHostSettings) storage.HostSettings {
	out := storage.HostSettings{
		MaxMemory:     set.MaxMemory,
		MaxDisk:       set.MaxDisk,
		DefaultImage:  set.DefaultImage,
		DefaultMemory: set.DefaultMemory,
		DefaultDisk:   set.DefaultDisk,
	}
	if set.MaxCpus != nil {
		out.MaxCPUs = new(int(*set.MaxCpus))
	}
	if set.KeepUnused != nil {
		out.KeepUnused = new(time.Duration(*set.KeepUnused) * time.Second)
	}
	if set.DefaultCpus != nil {
		out.DefaultCPUs = new(int(*set.DefaultCpus))
	}
	return out
}

// sandboxSources are the wire shapes of the places of the settings of a
// host.
var sandboxSources = map[storage.SourceKind]coordinatorv1.SandboxSettingSourceKind{
	storage.SourceDefault: coordinatorv1.SandboxSettingSourceKind_SANDBOX_SETTING_SOURCE_KIND_DEFAULT,
	storage.SourceUI:      coordinatorv1.SandboxSettingSourceKind_SANDBOX_SETTING_SOURCE_KIND_UI,
	storage.SourceFile:    coordinatorv1.SandboxSettingSourceKind_SANDBOX_SETTING_SOURCE_KIND_FILE,
	storage.SourceEnv:     coordinatorv1.SandboxSettingSourceKind_SANDBOX_SETTING_SOURCE_KIND_ENV,
}

// SandboxSettingsToProto converts the settings of a host to the wire shape.
func SandboxSettingsToProto(r storage.SettingsReport) *coordinatorv1.SandboxSettings {
	return &coordinatorv1.SandboxSettings{
		MaxMemory:     sandboxLimitToProto(r.MaxMemory, identity),
		MaxCpus:       sandboxLimitToProto(r.MaxCPUs, intToWire),
		MaxDisk:       sandboxLimitToProto(r.MaxDisk, identity),
		KeepUnused:    sandboxSettingToProto(r.KeepUnused, secondsToWire),
		DefaultImage:  &coordinatorv1.SandboxImageSetting{Value: r.DefaultImage.Value, BuiltIn: r.DefaultImage.BuiltIn, Source: sandboxSourceToProto(r.DefaultImage.Source)},
		DefaultCpus:   sandboxSettingToProto(r.DefaultCPUs, intToWire),
		DefaultMemory: sandboxSettingToProto(r.DefaultMemory, identity),
		DefaultDisk:   sandboxSettingToProto(r.DefaultDisk, identity),
	}
}

// ProtoToSandboxSettings converts the settings of a host to the domain
// shape.
func ProtoToSandboxSettings(s *coordinatorv1.SandboxSettings) storage.SettingsReport {
	image := s.GetDefaultImage()
	return storage.SettingsReport{
		MaxMemory:     protoToSandboxLimit(s.GetMaxMemory(), identity),
		MaxCPUs:       protoToSandboxLimit(s.GetMaxCpus(), wireToInt),
		MaxDisk:       protoToSandboxLimit(s.GetMaxDisk(), identity),
		KeepUnused:    protoToSandboxSetting(s.GetKeepUnused(), wireToSeconds),
		DefaultImage:  storage.Setting[string]{Value: image.GetValue(), BuiltIn: image.GetBuiltIn(), Source: protoToSandboxSource(image.GetSource())},
		DefaultCPUs:   protoToSandboxSetting(s.GetDefaultCpus(), wireToInt),
		DefaultMemory: protoToSandboxSetting(s.GetDefaultMemory(), identity),
		DefaultDisk:   protoToSandboxSetting(s.GetDefaultDisk(), identity),
	}
}

// The conversions of the values of the settings of a host to and from the
// wire, which has them as int64, a duration in seconds.
func identity(v int64) int64              { return v }
func intToWire(v int) int64               { return int64(v) }
func wireToInt(v int64) int               { return int(v) }
func secondsToWire(v time.Duration) int64 { return int64(v.Seconds()) }
func wireToSeconds(v int64) time.Duration { return time.Duration(v) * time.Second }

func sandboxSettingToProto[T any](s storage.Setting[T], wire func(T) int64) *coordinatorv1.SandboxSetting {
	return &coordinatorv1.SandboxSetting{Value: wire(s.Value), BuiltIn: wire(s.BuiltIn), Source: sandboxSourceToProto(s.Source)}
}

func protoToSandboxSetting[T any](s *coordinatorv1.SandboxSetting, domain func(int64) T) storage.Setting[T] {
	return storage.Setting[T]{Value: domain(s.GetValue()), BuiltIn: domain(s.GetBuiltIn()), Source: protoToSandboxSource(s.GetSource())}
}

func sandboxLimitToProto[T any](l storage.Limit[T], wire func(T) int64) *coordinatorv1.SandboxLimit {
	return &coordinatorv1.SandboxLimit{Setting: sandboxSettingToProto(l.Setting, wire), Used: wire(l.Used), Total: wire(l.Total)}
}

func protoToSandboxLimit[T any](l *coordinatorv1.SandboxLimit, domain func(int64) T) storage.Limit[T] {
	return storage.Limit[T]{Setting: protoToSandboxSetting(l.GetSetting(), domain), Used: domain(l.GetUsed()), Total: domain(l.GetTotal())}
}

func sandboxSourceToProto(s storage.SettingSource) *coordinatorv1.SandboxSettingSource {
	return &coordinatorv1.SandboxSettingSource{Kind: sandboxSources[s.Kind], Name: s.Name}
}

// protoToSandboxSource converts the place of a setting of a host to the
// domain shape: the built-in value for a kind that this build does not
// know.
func protoToSandboxSource(s *coordinatorv1.SandboxSettingSource) storage.SettingSource {
	for kind, wire := range sandboxSources {
		if wire == s.GetKind() {
			return storage.SettingSource{Kind: kind, Name: s.GetName()}
		}
	}
	return storage.SettingSource{Kind: storage.SourceDefault}
}
