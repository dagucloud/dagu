// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	generated "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
)

type recordingBaseConfigStore struct {
	spec   string
	saved  string
	update int
}

func (s *recordingBaseConfigStore) GetSpec(context.Context) (string, error) {
	return s.spec, nil
}

func (s *recordingBaseConfigStore) UpdateSpec(_ context.Context, data []byte) error {
	s.saved = string(data)
	s.update++
	return nil
}

// A base config schedule that names a calendar the server cannot resolve must
// be refused on update and reported on read, so it never reaches the DAGs that
// inherit the schedule.
func TestBaseConfigValidationChecksCalendars(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	calendars := filepath.Join(dir, "calendars")
	require.NoError(t, os.MkdirAll(calendars, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(calendars, "office.yaml"), []byte("holidays: []\n"), 0o600))

	newAPI := func(spec string) (*API, *recordingBaseConfigStore) {
		store := &recordingBaseConfigStore{spec: spec}
		return &API{
			config: &config.Config{Paths: config.PathsConfig{
				BaseConfig:   filepath.Join(dir, "base.yaml"),
				CalendarsDir: calendars,
			}},
			baseConfigStore: store,
		}, store
	}

	t.Run("update refuses an unknown calendar", func(t *testing.T) {
		t.Parallel()

		a, store := newAPI("")
		_, err := a.UpdateBaseConfig(context.Background(), generated.UpdateBaseConfigRequestObject{
			Body: &generated.UpdateBaseConfigJSONRequestBody{Spec: "calendar: ofice\nschedule: '0 9 * * *'\n"},
		})
		require.Error(t, err)
		apiErr, ok := err.(*Error)
		require.True(t, ok, "expected an API error, got %T", err)
		assert.Equal(t, http.StatusBadRequest, apiErr.HTTPStatus)
		assert.Contains(t, apiErr.Message, `unknown calendar "ofice"`)
		assert.Contains(t, apiErr.Message, "available: office, weekdays")
		assert.Empty(t, store.saved, "the invalid base config must not be saved")
	})

	t.Run("read reports an unknown calendar", func(t *testing.T) {
		t.Parallel()

		a, _ := newAPI("calendar: ofice\nschedule: '0 9 * * *'\n")
		response, err := a.GetBaseConfig(context.Background(), generated.GetBaseConfigRequestObject{})
		require.NoError(t, err)
		errs := response.(generated.GetBaseConfig200JSONResponse).Errors
		require.Len(t, errs, 1)
		assert.Contains(t, errs[0], `unknown calendar "ofice"`)
	})

	t.Run("update accepts a known calendar", func(t *testing.T) {
		t.Parallel()

		a, store := newAPI("")
		_, err := a.UpdateBaseConfig(context.Background(), generated.UpdateBaseConfigRequestObject{
			Body: &generated.UpdateBaseConfigJSONRequestBody{Spec: "calendar: office\nschedule: '0 9 * * *'\n"},
		})
		require.NoError(t, err)
		assert.Equal(t, 1, store.update)
	})
}
