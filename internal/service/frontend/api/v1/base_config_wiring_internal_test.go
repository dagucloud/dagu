// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	generated "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

func TestRestoreSnapshotSMTP(t *testing.T) {
	t.Parallel()

	basePath := filepath.Join(t.TempDir(), "base.yaml")
	require.NoError(t, os.WriteFile(basePath, []byte("smtp:\n  host: current.example\n"), 0600))
	a := &API{config: &config.Config{Paths: config.PathsConfig{BaseConfig: basePath}}}
	dag := &ir.DAG{
		Name: "snapshot", YamlData: []byte("steps:\n  - run: echo original\n"),
		BaseConfigData: []byte("smtp:\n  host: old.example\nenv:\n  ORIGINAL: original\n"),
	}
	restored, _, err := a.restoreDAGRunSnapshot(context.Background(), dag, &ir.DAGRunStatus{})
	require.NoError(t, err)
	require.NotNil(t, restored.SMTP)
	assert.Equal(t, "current.example", restored.SMTP.Host)
	assert.Contains(t, restored.Env, "ORIGINAL=original")
	assert.Equal(t, dag.YamlData, restored.YamlData)
}

type stubBaseConfigStore struct {
	spec string
}

func (s stubBaseConfigStore) GetSpec(context.Context) (string, error) {
	return s.spec, nil
}

func (stubBaseConfigStore) UpdateSpec(context.Context, []byte) error {
	return nil
}

// The llm block of a base config can list skills, which the validation reads
// from the skills directory of the DAGs directory.
func TestBaseConfigValidationFindsTheSkills(t *testing.T) {
	t.Parallel()

	dagsDir := t.TempDir()
	folder := filepath.Join(dagsDir, "skills", "tone")
	require.NoError(t, os.MkdirAll(folder, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "SKILL.md"), []byte("---\nname: tone\ndescription: Voice\n---\nBe kind.\n"), 0o600))
	validate := func(spec string) []string {
		a := &API{
			config:          &config.Config{Paths: config.PathsConfig{DAGsDir: dagsDir}},
			baseConfigStore: stubBaseConfigStore{spec: spec},
		}
		response, err := a.GetBaseConfig(context.Background(), generated.GetBaseConfigRequestObject{})
		require.NoError(t, err)
		return response.(generated.GetBaseConfig200JSONResponse).Errors
	}

	assert.Empty(t, validate("llm:\n  provider: local\n  model: m\n  skills: [tone]\n"))
	errs := validate("llm:\n  provider: local\n  model: m\n  skills: [nothing]\n")
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0], `skill "nothing" does not exist`)
}

type countingBaseConfigStore struct {
	stubBaseConfigStore
	updates int
}

func (s *countingBaseConfigStore) UpdateSpec(context.Context, []byte) error {
	s.updates++
	return nil
}

// A base config schedule that names a calendar the server cannot resolve is
// refused on update and reported on read, so it never reaches the DAGs that
// inherit the schedule.
func TestBaseConfigValidationChecksCalendars(t *testing.T) {
	t.Parallel()

	calendars := filepath.Join(t.TempDir(), "calendars")
	require.NoError(t, os.MkdirAll(calendars, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(calendars, "office.yaml"), []byte("holidays: []\n"), 0o600))
	newAPI := func(spec string) (*API, *countingBaseConfigStore) {
		store := &countingBaseConfigStore{stubBaseConfigStore: stubBaseConfigStore{spec: spec}}
		return &API{
			config: &config.Config{
				Paths:  config.PathsConfig{CalendarsDir: calendars},
				Server: config.Server{Permissions: map[config.Permission]bool{config.PermissionWriteDAGs: true}},
			},
			baseConfigStore: store,
		}, store
	}
	update := func(spec string) (*countingBaseConfigStore, error) {
		a, store := newAPI("")
		_, err := a.UpdateBaseConfig(context.Background(), generated.UpdateBaseConfigRequestObject{
			Body: &generated.UpdateBaseConfigJSONRequestBody{Spec: spec},
		})
		return store, err
	}

	store, err := update("calendar: ofice\nschedule: '0 9 * * *'\n")
	apiErr, ok := errors.AsType[*Error](err)
	require.True(t, ok, "expected an API error, got %v", err)
	assert.Equal(t, http.StatusBadRequest, apiErr.HTTPStatus)
	assert.Contains(t, apiErr.Message, `unknown calendar "ofice"; available: office, weekdays`)
	assert.Zero(t, store.updates, "an invalid base config must not be saved")

	a, _ := newAPI("calendar: ofice\nschedule: '0 9 * * *'\n")
	response, err := a.GetBaseConfig(context.Background(), generated.GetBaseConfigRequestObject{})
	require.NoError(t, err)
	errs := response.(generated.GetBaseConfig200JSONResponse).Errors
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0], `unknown calendar "ofice"`)

	store, err = update("calendar: office\nschedule: '0 9 * * *'\n")
	require.NoError(t, err)
	assert.Equal(t, 1, store.updates)
}
