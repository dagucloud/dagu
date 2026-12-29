// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/sandbox/storage"
)

// GetSandboxSettings returns the settings of the sandboxes of a host to a
// caller who can see the DAGs of a namespace (Spec 117, "Settings of a
// Host").
func (a *API) GetSandboxSettings(ctx context.Context, request api.GetSandboxSettingsRequestObject) (api.GetSandboxSettingsResponseObject, error) {
	if err := a.requireSandboxViewer(ctx); err != nil {
		return nil, err
	}
	host, _, err := a.sandboxHost(ctx, request.Params.Host)
	if err != nil {
		return nil, err
	}
	report, err := host.Settings(ctx)
	if err != nil {
		return nil, sandboxHostError(err)
	}
	return api.GetSandboxSettings200JSONResponse(toSandboxSettings(report)), nil
}

// UpdateSandboxSettings makes the values of the request what the UI sets on
// a host, in place of all that it set before, for an admin. It refuses a
// value of a setting that the configuration of the host sets, and names
// the variable or the file.
func (a *API) UpdateSandboxSettings(ctx context.Context, request api.UpdateSandboxSettingsRequestObject) (api.UpdateSandboxSettingsResponseObject, error) {
	if err := a.requireAdmin(ctx); err != nil {
		return nil, err
	}
	if request.Body == nil {
		return nil, settingsError(fmt.Errorf("%w: the request has no settings", storage.ErrInvalidSetting))
	}
	set, err := fromSandboxSettingValues(*request.Body)
	if err != nil {
		return nil, settingsError(err)
	}
	host, worker, err := a.sandboxHost(ctx, request.Params.Host)
	if err != nil {
		return nil, err
	}
	before, err := host.Settings(ctx)
	if err != nil {
		return nil, sandboxHostError(err)
	}
	if err := setByConfiguration(before, set); err != nil {
		return nil, err
	}
	after, err := host.SetSettings(ctx, set)
	details := map[string]any{"settings": *request.Body, "previous_settings": setInUI(before)}
	if err := a.auditHostAction(ctx, "sandbox_settings_update", details, request.Params.Host, worker, err, settingsError); err != nil {
		return nil, err
	}
	return api.UpdateSandboxSettings200JSONResponse(toSandboxSettings(after)), nil
}

// settingsError returns the API error of err, an error of a change of the
// settings of a host.
func settingsError(err error) error {
	switch {
	case errors.Is(err, storage.ErrSetByConfiguration):
		return &Error{HTTPStatus: http.StatusConflict, Code: api.ErrorCodeConflict, Message: err.Error()}
	case errors.Is(err, storage.ErrInvalidSetting):
		return &Error{HTTPStatus: http.StatusBadRequest, Code: api.ErrorCodeBadRequest, Message: err.Error()}
	}
	return sandboxHostError(err)
}

// setByConfiguration returns the API error that names the variable or the
// file when set has a value of a setting that the configuration of the
// host sets, as report tells.
func setByConfiguration(report storage.SettingsReport, set storage.HostSettings) error {
	for _, s := range []struct {
		key    string
		set    bool
		source storage.SettingSource
	}{
		{config.SandboxMaxMemoryKey, set.MaxMemory != nil, report.MaxMemory.Source},
		{config.SandboxMaxCPUsKey, set.MaxCPUs != nil, report.MaxCPUs.Source},
		{config.SandboxMaxDiskKey, set.MaxDisk != nil, report.MaxDisk.Source},
		{config.SandboxKeepUnusedKey, set.KeepUnused != nil, report.KeepUnused.Source},
		{config.SandboxDefaultImageKey, set.DefaultImage != nil, report.DefaultImage.Source},
		{config.SandboxDefaultCPUsKey, set.DefaultCPUs != nil, report.DefaultCPUs.Source},
		{config.SandboxDefaultMemoryKey, set.DefaultMemory != nil, report.DefaultMemory.Source},
		{config.SandboxDefaultDiskKey, set.DefaultDisk != nil, report.DefaultDisk.Source},
	} {
		if !s.set {
			continue
		}
		var where string
		switch s.source.Kind {
		case storage.SourceEnv:
			where = "the variable " + s.source.Name
		case storage.SourceFile:
			where = "the config file " + s.source.Name
		case storage.SourceUI, storage.SourceDefault:
			continue
		}
		return &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeConflict,
			Message:    fmt.Sprintf("%s is set by %s, which comes before the UI", s.key, where),
		}
	}
	return nil
}

// fromSandboxSettingValues converts the values of a request to the settings
// of a host, or returns an error that wraps storage.ErrInvalidSetting for a
// number that its setting cannot hold.
func fromSandboxSettingValues(v api.SandboxHostSettingValues) (storage.HostSettings, error) {
	set := storage.HostSettings{
		MaxMemory:     v.MaxMemory,
		MaxDisk:       v.MaxDisk,
		DefaultImage:  v.DefaultImage,
		DefaultMemory: v.DefaultMemory,
		DefaultDisk:   v.DefaultDisk,
	}
	var err error
	if set.MaxCPUs, err = settingCPUs(config.SandboxMaxCPUsKey, v.MaxCpus); err != nil {
		return storage.HostSettings{}, err
	}
	if set.DefaultCPUs, err = settingCPUs(config.SandboxDefaultCPUsKey, v.DefaultCpus); err != nil {
		return storage.HostSettings{}, err
	}
	if v.KeepUnused != nil {
		switch seconds := *v.KeepUnused; {
		case seconds < 0:
			return storage.HostSettings{}, fmt.Errorf("%w: %s must be 0, for never, or more, got %d seconds", storage.ErrInvalidSetting, config.SandboxKeepUnusedKey, seconds)
		case seconds > math.MaxInt64/int64(time.Second):
			return storage.HostSettings{}, fmt.Errorf("%w: %s of %d seconds is too long", storage.ErrInvalidSetting, config.SandboxKeepUnusedKey, seconds)
		}
		set.KeepUnused = new(time.Duration(*v.KeepUnused) * time.Second)
	}
	return set, nil
}

// settingCPUs returns cpus, a number of CPUs of the setting key, as an int.
func settingCPUs(key string, cpus *int64) (*int, error) {
	switch {
	case cpus == nil:
		return nil, nil
	case *cpus > math.MaxInt32:
		return nil, fmt.Errorf("%w: %s of %d is too large", storage.ErrInvalidSetting, key, *cpus)
	}
	return new(int(*cpus)), nil
}

// setInUI returns the values that the UI sets in report, for the audit log.
func setInUI(report storage.SettingsReport) api.SandboxHostSettingValues {
	var v api.SandboxHostSettingValues
	if report.MaxMemory.Source.Kind == storage.SourceUI {
		v.MaxMemory = new(report.MaxMemory.Value)
	}
	if report.MaxCPUs.Source.Kind == storage.SourceUI {
		v.MaxCpus = new(int64(report.MaxCPUs.Value))
	}
	if report.MaxDisk.Source.Kind == storage.SourceUI {
		v.MaxDisk = new(report.MaxDisk.Value)
	}
	if report.KeepUnused.Source.Kind == storage.SourceUI {
		v.KeepUnused = new(int64(report.KeepUnused.Value.Seconds()))
	}
	if report.DefaultImage.Source.Kind == storage.SourceUI {
		v.DefaultImage = new(report.DefaultImage.Value)
	}
	if report.DefaultCPUs.Source.Kind == storage.SourceUI {
		v.DefaultCpus = new(int64(report.DefaultCPUs.Value))
	}
	if report.DefaultMemory.Source.Kind == storage.SourceUI {
		v.DefaultMemory = new(report.DefaultMemory.Value)
	}
	if report.DefaultDisk.Source.Kind == storage.SourceUI {
		v.DefaultDisk = new(report.DefaultDisk.Value)
	}
	return v
}

// toSandboxSettings converts the settings of a host to the API shape, where
// a limit of 0 CPUs and a keep_unused of 0 are absent.
func toSandboxSettings(r storage.SettingsReport) api.SandboxHostSettings {
	return api.SandboxHostSettings{
		MaxMemory: toSandboxHostLimit(r.MaxMemory.Setting, r.MaxMemory.Used, r.MaxMemory.Total),
		MaxCpus: toSandboxHostLimit(
			storage.Setting[int64]{Value: int64(r.MaxCPUs.Value), BuiltIn: int64(r.MaxCPUs.BuiltIn), Source: r.MaxCPUs.Source},
			int64(r.MaxCPUs.Used), int64(r.MaxCPUs.Total)),
		MaxDisk: toSandboxHostLimit(r.MaxDisk.Setting, r.MaxDisk.Used, r.MaxDisk.Total),
		KeepUnused: api.SandboxHostKeepUnused{
			Value:   nonZero(int64(r.KeepUnused.Value.Seconds())),
			Default: nonZero(int64(r.KeepUnused.BuiltIn.Seconds())),
			Source:  toSandboxSettingSource(r.KeepUnused.Source),
		},
		DefaultImage: api.SandboxHostDefaultImage{
			Value: r.DefaultImage.Value, Default: r.DefaultImage.BuiltIn, Source: toSandboxSettingSource(r.DefaultImage.Source),
		},
		DefaultCpus: api.SandboxHostDefault{
			Value: int64(r.DefaultCPUs.Value), Default: int64(r.DefaultCPUs.BuiltIn), Source: toSandboxSettingSource(r.DefaultCPUs.Source),
		},
		DefaultMemory: api.SandboxHostDefault{
			Value: r.DefaultMemory.Value, Default: r.DefaultMemory.BuiltIn, Source: toSandboxSettingSource(r.DefaultMemory.Source),
		},
		DefaultDisk: api.SandboxHostDefault{
			Value: r.DefaultDisk.Value, Default: r.DefaultDisk.BuiltIn, Source: toSandboxSettingSource(r.DefaultDisk.Source),
		},
	}
}

func toSandboxHostLimit(s storage.Setting[int64], used, total int64) api.SandboxHostLimit {
	return api.SandboxHostLimit{
		Value:   nonZero(s.Value),
		Default: nonZero(s.BuiltIn),
		Source:  toSandboxSettingSource(s.Source),
		Used:    used,
		Total:   total,
	}
}

func toSandboxSettingSource(s storage.SettingSource) api.SandboxHostSettingSource {
	out := api.SandboxHostSettingSource{Kind: api.SandboxHostSettingSourceKind(s.Kind)}
	if s.Name != "" {
		out.Name = new(s.Name)
	}
	return out
}

// nonZero returns v, or nil for 0, which is none.
func nonZero(v int64) *int64 {
	if v == 0 {
		return nil
	}
	return &v
}
