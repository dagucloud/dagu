// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package projectregistry_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/stretchr/testify/require"
)

// A migrated project records the files that run in place as its own. A
// record stays while its file is absent, and ends for good once the
// project's DAG directory holds a DAG file of the same name.
func TestInPlaceRecords(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	dags, projects := filepath.Join(root, "dags"), filepath.Join(root, "projects")
	invoices, reports := filepath.Join(dags, "invoices.yaml"), filepath.Join(dags, "reports.yml")
	reg := projectregistry.New(filepath.Join(root, "data"))
	created, err := reg.Create(ctx, project.CreateInput{
		Name:         "billing",
		MigratedFrom: "billing",
		MigratedDAGs: []string{"invoices", "reports"},
		InPlaceFiles: []string{invoices, reports},
	})
	require.NoError(t, err)
	require.Equal(t, []string{"invoices", "reports"}, created.MigratedDAGs)
	got, err := projectregistry.New(filepath.Join(root, "data")).Get(ctx, "billing")
	require.NoError(t, err)
	require.Equal(t, created, got)

	records := reg.InPlace(projects)
	files, err := records.InPlaceFiles(ctx, "BILLING")
	require.NoError(t, err)
	require.Equal(t, []string{invoices, reports}, files, "a record stays while its file is absent")
	owner, err := records.InPlaceOwner(ctx, invoices)
	require.NoError(t, err)
	require.Equal(t, "billing", owner)
	owner, err = records.InPlaceOwner(ctx, filepath.Join(dags, "other.yaml"))
	require.NoError(t, err)
	require.Empty(t, owner)
	files, err = records.InPlaceFiles(ctx, "unknown")
	require.NoError(t, err)
	require.Empty(t, files)
	byName, err := records.InPlaceFilesOf(ctx, []string{"Billing", "unknown"})
	require.NoError(t, err)
	require.Equal(t, map[string][]string{"Billing": {invoices, reports}}, byName,
		"keyed by the name as given, with no entry for a project without records")

	// The file in the project's DAG directory wins, whatever its extension,
	// and the record stays ended once that file is gone again.
	moved := filepath.Join(projects, "billing", "reports.yaml")
	writeDAGFile(t, moved)
	byName, err = records.InPlaceFilesOf(ctx, []string{"billing"})
	require.NoError(t, err)
	require.Equal(t, map[string][]string{"billing": {invoices}}, byName)
	require.NoError(t, os.Remove(moved))
	for _, other := range []project.InPlaceRecords{records, reg.InPlace(projects)} {
		files, err = other.InPlaceFiles(ctx, "billing")
		require.NoError(t, err)
		require.Equal(t, []string{invoices}, files)
		owner, err = other.InPlaceOwner(ctx, reports)
		require.NoError(t, err)
		require.Empty(t, owner)
	}

	// A lookup by path that finds a record ended ends it as well.
	moved = filepath.Join(projects, "billing", "invoices.yml")
	writeDAGFile(t, moved)
	owner, err = records.InPlaceOwner(ctx, invoices)
	require.NoError(t, err)
	require.Empty(t, owner)
	require.NoError(t, os.Remove(moved))
	files, err = records.InPlaceFiles(ctx, "billing")
	require.NoError(t, err)
	require.Empty(t, files)

	// The project keeps the DAGs it migrated with.
	renamed, err := reg.SetDisplayName(ctx, created.ID, "Billing")
	require.NoError(t, err)
	require.Equal(t, created.MigratedDAGs, renamed.MigratedDAGs)
}

// Registering a workspace's project again keeps its ID and name and
// replaces its records with the new ones.
// The records of the files with an unsettled workspace label say whether a
// file loads, survive a reload of the registry, and are replaced as a
// whole by a later record of migration.
func TestUnsettledRecords(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	typo, gone := filepath.Join(root, "dags", "typo.yaml"), filepath.Join(root, "dags", "gone.yaml")
	reg := projectregistry.New(filepath.Join(root, "data"))
	require.NoError(t, reg.RecordUnsettled(ctx, map[string]string{typo: "workspace=nowhere"}, nil))

	records := projectregistry.New(filepath.Join(root, "data")).InPlace(filepath.Join(root, "projects"))
	label, hideOnly, err := records.UnsettledLabel(ctx, typo)
	require.NoError(t, err)
	require.Equal(t, "workspace=nowhere", label)
	require.False(t, hideOnly)
	label, _, err = records.UnsettledLabel(ctx, gone)
	require.NoError(t, err)
	require.Empty(t, label)

	require.NoError(t, reg.RecordUnsettled(ctx, nil, map[string]string{gone: "workspace=gone"}))
	label, hideOnly, err = records.UnsettledLabel(ctx, gone)
	require.NoError(t, err)
	require.Equal(t, "workspace=gone", label)
	require.True(t, hideOnly)
	label, _, err = records.UnsettledLabel(ctx, typo)
	require.NoError(t, err)
	require.Empty(t, label, "a later record replaces the earlier one")

	// Paths that differ only in case keep their own records, as on a file
	// system that tells them apart. Another spelling of either finds the
	// record that does not load only where it names the same file.
	upper, lower := filepath.Join(root, "dags", "Case.yaml"), filepath.Join(root, "dags", "case.yaml")
	require.NoError(t, reg.RecordUnsettled(ctx,
		map[string]string{upper: "workspace=blocked"}, map[string]string{lower: "workspace=hidden"}))
	label, hideOnly, err = records.UnsettledLabel(ctx, upper)
	require.NoError(t, err)
	require.Equal(t, "workspace=blocked", label)
	require.False(t, hideOnly)
	label, hideOnly, err = records.UnsettledLabel(ctx, lower)
	require.NoError(t, err)
	require.Equal(t, "workspace=hidden", label)
	require.True(t, hideOnly)
	other := filepath.Join(root, "dags", "CASE.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(upper), 0o750))
	require.NoError(t, os.WriteFile(upper, nil, 0o600))
	require.NoError(t, os.WriteFile(other, nil, 0o600))
	label, hideOnly, err = records.UnsettledLabel(ctx, other)
	require.NoError(t, err)
	if sameFile(t, upper, other) {
		require.Equal(t, "workspace=blocked", label)
		require.False(t, hideOnly)
	} else {
		require.Empty(t, label, "a file made later under another spelling has no record")
	}

	// A record that ends is gone for every reader; the others stay.
	require.NoError(t, reg.RecordUnsettled(ctx,
		map[string]string{typo: "workspace=nowhere"}, map[string]string{gone: "workspace=gone"}))
	require.NoError(t, records.EndUnsettled(ctx, typo))
	require.NoError(t, records.EndUnsettled(ctx, upper), "a file without a record is left as it is")
	reread := projectregistry.New(filepath.Join(root, "data")).InPlace(filepath.Join(root, "projects"))
	label, _, err = reread.UnsettledLabel(ctx, typo)
	require.NoError(t, err)
	require.Empty(t, label)
	label, _, err = reread.UnsettledLabel(ctx, gone)
	require.NoError(t, err)
	require.Equal(t, "workspace=gone", label)
}

// A workspace label names a project made from a v2 workspace by the
// project's name, in any case, or by the workspace's name. A project made
// on v3 is named by none.
func TestMigratedProject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	reg := projectregistry.New(filepath.Join(root, "data"))
	_, err := reg.RegisterMigrated(ctx, project.CreateInput{Name: "weather", MigratedFrom: "forecast"})
	require.NoError(t, err)
	_, err = reg.Create(ctx, project.CreateInput{Name: "ops"})
	require.NoError(t, err)

	records := reg.InPlace(filepath.Join(root, "projects"))
	for label, want := range map[string]string{
		"forecast": "weather", "weather": "weather", "Weather": "weather", "ops": "", "nowhere": "",
	} {
		got, err := records.MigratedProject(ctx, label)
		require.NoError(t, err)
		require.Equal(t, want, got, label)
	}
}

// A name may be written composed or decomposed, as macOS lists it. Where
// the file system opens both forms as one file, each record matches the
// other form; where they are two files, neither does.
func TestRecordsMatchOtherUnicodeForm(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	dags := filepath.Join(root, "dags")
	require.NoError(t, os.MkdirAll(dags, 0o750))
	// "が" and "ば", each decomposed and composed.
	invoices, invoicesComposed := filepath.Join(dags, "が.yaml"), filepath.Join(dags, "が.yaml")
	typo, typoComposed := filepath.Join(dags, "ば.yaml"), filepath.Join(dags, "ば.yaml")
	reg := projectregistry.New(filepath.Join(root, "data"))
	_, err := reg.Create(ctx, project.CreateInput{Name: "billing", MigratedFrom: "billing", InPlaceFiles: []string{invoices}})
	require.NoError(t, err)
	require.NoError(t, reg.RecordUnsettled(ctx, map[string]string{typo: "workspace=nowhere"}, nil))
	for _, path := range []string{invoices, invoicesComposed, typo, typoComposed} {
		require.NoError(t, os.WriteFile(path, nil, 0o600))
	}

	records := reg.InPlace(filepath.Join(root, "projects"))
	owner, err := records.InPlaceOwner(ctx, invoicesComposed)
	require.NoError(t, err)
	label, _, err := records.UnsettledLabel(ctx, typoComposed)
	require.NoError(t, err)
	if sameFile(t, typo, typoComposed) {
		require.Equal(t, "billing", owner)
		require.Equal(t, "workspace=nowhere", label)
	} else {
		require.Empty(t, owner)
		require.Empty(t, label)
	}
}

// sameFile reports whether a and b name one existing file, as where the
// file system ignores case.
func sameFile(t *testing.T, a, b string) bool {
	t.Helper()
	ai, err := os.Stat(a)
	require.NoError(t, err)
	bi, err := os.Stat(b)
	require.NoError(t, err)
	return os.SameFile(ai, bi)
}

func TestRegisterMigrated(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	reg := projectregistry.New(filepath.Join(root, "data"))
	first, err := reg.RegisterMigrated(ctx, project.CreateInput{
		Name: "billing", MigratedFrom: "billing",
		MigratedDAGs: []string{"invoices"}, InPlaceFiles: []string{filepath.Join(root, "invoices.yaml")},
	})
	require.NoError(t, err)

	again, err := reg.RegisterMigrated(ctx, project.CreateInput{
		Name: "billing-2", MigratedFrom: "billing",
		MigratedDAGs: []string{"reports"}, InPlaceFiles: []string{filepath.Join(root, "reports.yaml")},
	})
	require.NoError(t, err)
	require.Equal(t, first.ID, again.ID)
	require.Equal(t, "billing", again.Name)
	require.Equal(t, []string{"reports"}, again.MigratedDAGs)
	files, err := reg.InPlace(filepath.Join(root, "projects")).InPlaceFiles(ctx, "billing")
	require.NoError(t, err)
	require.Equal(t, []string{filepath.Join(root, "reports.yaml")}, files)

	_, err = reg.Create(ctx, project.CreateInput{Name: "ops"})
	require.NoError(t, err)
	_, err = reg.RegisterMigrated(ctx, project.CreateInput{Name: "OPS", MigratedFrom: "OPS"})
	require.ErrorIs(t, err, project.ErrNameTaken)
}

// EndInPlace ends the records of the files it names for the project it
// names, and leaves the registry unwritten when no record ends.
func TestEndInPlace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	data, projects := filepath.Join(root, "data"), filepath.Join(root, "projects")
	invoices, reports := filepath.Join(root, "dags", "invoices.yaml"), filepath.Join(root, "dags", "reports.yaml")
	reg := projectregistry.New(data)
	_, err := reg.Create(ctx, project.CreateInput{Name: "billing", MigratedFrom: "billing", InPlaceFiles: []string{invoices, reports}})
	require.NoError(t, err)
	_, err = reg.Create(ctx, project.CreateInput{Name: "sales", MigratedFrom: "sales"})
	require.NoError(t, err)
	records := reg.InPlace(projects)
	stored := filepath.Join(data, "projects.json")
	before, err := os.Stat(stored)
	require.NoError(t, err)

	require.NoError(t, records.EndInPlace(ctx, "sales", []string{invoices}))
	require.NoError(t, records.EndInPlace(ctx, "billing", []string{filepath.Join(root, "dags", "other.yaml")}))
	require.NoError(t, records.EndInPlace(ctx, "unknown", []string{invoices}))
	after, err := os.Stat(stored)
	require.NoError(t, err)
	require.True(t, os.SameFile(before, after) && before.ModTime().Equal(after.ModTime()),
		"no record ended, so the registry is not written")

	require.NoError(t, records.EndInPlace(ctx, "BILLING", []string{reports}))
	files, err := reg.InPlace(projects).InPlaceFiles(ctx, "billing")
	require.NoError(t, err)
	require.Equal(t, []string{invoices}, files)
}

// A lookup that cannot store the end of a record still treats the record
// as ended, and a later lookup stores it.
func TestInPlaceEndRetried(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a read-only directory still takes new files on Windows")
	}
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	data, projects := filepath.Join(root, "data"), filepath.Join(root, "projects")
	invoices := filepath.Join(root, "dags", "invoices.yaml")
	reg := projectregistry.New(data)
	_, err := reg.Create(ctx, project.CreateInput{Name: "billing", MigratedFrom: "billing", InPlaceFiles: []string{invoices}})
	require.NoError(t, err)
	moved := filepath.Join(projects, "billing", "invoices.yaml")
	writeDAGFile(t, moved)
	records := reg.InPlace(projects)

	require.NoError(t, os.Chmod(data, 0o500))
	files, err := records.InPlaceFiles(ctx, "billing")
	require.NoError(t, os.Chmod(data, 0o700))
	require.NoError(t, err)
	require.Empty(t, files)
	stored, err := os.ReadFile(filepath.Join(data, "projects.json"))
	require.NoError(t, err)
	require.Contains(t, string(stored), "invoices.yaml", "the end could not be stored")

	files, err = records.InPlaceFiles(ctx, "billing")
	require.NoError(t, err)
	require.Empty(t, files)
	stored, err = os.ReadFile(filepath.Join(data, "projects.json"))
	require.NoError(t, err)
	require.NotContains(t, string(stored), "invoices.yaml", "the next lookup stored the end")
}

func writeDAGFile(t *testing.T, path string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte("steps: []\n"), 0o600))
}
