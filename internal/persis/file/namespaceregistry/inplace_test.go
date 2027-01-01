// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package namespaceregistry_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/stretchr/testify/require"
)

// A migrated namespace records the files that run in place as its own. A
// record stays while its file is absent, and ends for good once the
// namespace's DAG directory holds a DAG file of the same name.
func TestInPlaceRecords(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	dags, namespaces := filepath.Join(root, "dags"), filepath.Join(root, "namespaces")
	invoices, reports := filepath.Join(dags, "invoices.yaml"), filepath.Join(dags, "reports.yml")
	reg := namespaceregistry.New(filepath.Join(root, "data"))
	created, err := reg.Create(ctx, namespace.CreateInput{
		Name:         "billing",
		MigratedFrom: "billing",
		MigratedDAGs: []string{"invoices", "reports"},
		InPlaceFiles: []string{invoices, reports},
	})
	require.NoError(t, err)
	require.Equal(t, []string{"invoices", "reports"}, created.MigratedDAGs)
	got, err := namespaceregistry.New(filepath.Join(root, "data")).Get(ctx, "billing")
	require.NoError(t, err)
	require.Equal(t, created, got)

	records := reg.InPlace(namespaces)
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
		"keyed by the name as given, with no entry for a namespace without records")

	// The file in the namespace's DAG directory wins, whatever its extension,
	// and the record stays ended once that file is gone again.
	moved := filepath.Join(namespaces, "billing", "reports.yaml")
	writeDAGFile(t, moved)
	byName, err = records.InPlaceFilesOf(ctx, []string{"billing"})
	require.NoError(t, err)
	require.Equal(t, map[string][]string{"billing": {invoices}}, byName)
	require.NoError(t, os.Remove(moved))
	for _, other := range []namespace.InPlaceRecords{records, reg.InPlace(namespaces)} {
		files, err = other.InPlaceFiles(ctx, "billing")
		require.NoError(t, err)
		require.Equal(t, []string{invoices}, files)
		owner, err = other.InPlaceOwner(ctx, reports)
		require.NoError(t, err)
		require.Empty(t, owner)
	}

	// A lookup by path that finds a record ended ends it as well.
	moved = filepath.Join(namespaces, "billing", "invoices.yml")
	writeDAGFile(t, moved)
	owner, err = records.InPlaceOwner(ctx, invoices)
	require.NoError(t, err)
	require.Empty(t, owner)
	require.NoError(t, os.Remove(moved))
	files, err = records.InPlaceFiles(ctx, "billing")
	require.NoError(t, err)
	require.Empty(t, files)

	// The namespace keeps the DAGs it migrated with.
	renamed, err := reg.SetDisplayName(ctx, created.ID, "Billing")
	require.NoError(t, err)
	require.Equal(t, created.MigratedDAGs, renamed.MigratedDAGs)
}

// Registering a workspace's namespace again keeps its ID and name and
// replaces its records with the new ones.
// The records of the files with an unsettled workspace label say whether a
// file loads, survive a reload of the registry, and are replaced as a
// whole by a later record of migration.
func TestUnsettledRecords(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	typo, gone := filepath.Join(root, "dags", "typo.yaml"), filepath.Join(root, "dags", "gone.yaml")
	reg := namespaceregistry.New(filepath.Join(root, "data"))
	require.NoError(t, reg.RecordUnsettled(ctx, map[string]string{typo: "workspace=nowhere"}, nil))

	records := namespaceregistry.New(filepath.Join(root, "data")).InPlace(filepath.Join(root, "namespaces"))
	require.Equal(t, &namespace.UnsettledFile{Label: "workspace=nowhere"}, unsettled(t, records, typo))
	require.Nil(t, unsettled(t, records, gone))

	require.NoError(t, reg.RecordUnsettled(ctx, nil, map[string]string{gone: "workspace=gone"}))
	require.Equal(t, &namespace.UnsettledFile{Label: "workspace=gone", HideOnly: true}, unsettled(t, records, gone))
	require.Nil(t, unsettled(t, records, typo), "a later record replaces the earlier one")

	// Paths that differ only in case keep their own records, as on a file
	// system that tells them apart. Another spelling of either finds the
	// record that does not load only where it names the same file.
	upper, lower := filepath.Join(root, "dags", "Case.yaml"), filepath.Join(root, "dags", "case.yaml")
	require.NoError(t, reg.RecordUnsettled(ctx,
		map[string]string{upper: "workspace=blocked"}, map[string]string{lower: "workspace=hidden"}))
	blocked := &namespace.UnsettledFile{Label: "workspace=blocked"}
	require.Equal(t, blocked, unsettled(t, records, upper))
	require.Equal(t, &namespace.UnsettledFile{Label: "workspace=hidden", HideOnly: true}, unsettled(t, records, lower))
	other := filepath.Join(root, "dags", "CASE.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(upper), 0o750))
	require.NoError(t, os.WriteFile(upper, nil, 0o600))
	require.NoError(t, os.WriteFile(other, nil, 0o600))
	if sameFile(t, upper, other) {
		require.Equal(t, blocked, unsettled(t, records, other))
	} else {
		require.Nil(t, unsettled(t, records, other), "a file made later under another spelling has no record")
	}

	// A record that ends is gone for every reader; the others stay, as the
	// record of a file that migration could not read, which has no label.
	broken := filepath.Join(root, "dags", "broken.yaml")
	require.NoError(t, reg.RecordUnsettled(ctx,
		map[string]string{typo: "workspace=nowhere", broken: ""}, map[string]string{gone: "workspace=gone"}))
	require.NoError(t, records.EndUnsettled(ctx, typo))
	require.NoError(t, records.EndUnsettled(ctx, upper), "a file without a record is left as it is")
	reread := namespaceregistry.New(filepath.Join(root, "data")).InPlace(filepath.Join(root, "namespaces"))
	require.Nil(t, unsettled(t, reread, typo))
	require.Equal(t, &namespace.UnsettledFile{Label: "workspace=gone", HideOnly: true}, unsettled(t, reread, gone))
	require.Equal(t, &namespace.UnsettledFile{}, unsettled(t, reread, broken))
}

// unsettled returns the record of the file at path, or nil when there is
// none.
func unsettled(t *testing.T, records namespace.InPlaceRecords, path string) *namespace.UnsettledFile {
	t.Helper()
	record, ok, err := records.Unsettled(t.Context(), path)
	require.NoError(t, err)
	if !ok {
		return nil
	}
	return &record
}

// A workspace label names a namespace made from a v2 workspace by the
// namespace's name or by the workspace's, in any case. A namespace made on v3
// is named by none.
func TestMigratedNamespace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	reg := namespaceregistry.New(filepath.Join(root, "data"))
	_, err := reg.RegisterMigrated(ctx, namespace.CreateInput{Name: "weather", MigratedFrom: "forecast"})
	require.NoError(t, err)
	_, err = reg.RegisterMigrated(ctx, namespace.CreateInput{Name: "Con-2", MigratedFrom: "Con"})
	require.NoError(t, err)
	_, err = reg.Create(ctx, namespace.CreateInput{Name: "ops"})
	require.NoError(t, err)

	records := reg.InPlace(filepath.Join(root, "namespaces"))
	for label, want := range map[string]string{
		"forecast": "weather", "weather": "weather", "Weather": "weather", "con": "Con-2", "ops": "", "nowhere": "",
	} {
		got, err := records.MigratedNamespace(ctx, label)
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
	reg := namespaceregistry.New(filepath.Join(root, "data"))
	_, err := reg.Create(ctx, namespace.CreateInput{Name: "billing", MigratedFrom: "billing", InPlaceFiles: []string{invoices}})
	require.NoError(t, err)
	require.NoError(t, reg.RecordUnsettled(ctx, map[string]string{typo: "workspace=nowhere"}, nil))
	for _, path := range []string{invoices, invoicesComposed, typo, typoComposed} {
		require.NoError(t, os.WriteFile(path, nil, 0o600))
	}

	records := reg.InPlace(filepath.Join(root, "namespaces"))
	owner, err := records.InPlaceOwner(ctx, invoicesComposed)
	require.NoError(t, err)
	record := unsettled(t, records, typoComposed)
	if sameFile(t, typo, typoComposed) {
		require.Equal(t, "billing", owner)
		require.Equal(t, &namespace.UnsettledFile{Label: "workspace=nowhere"}, record)
	} else {
		require.Empty(t, owner)
		require.Nil(t, record)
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
	reg := namespaceregistry.New(filepath.Join(root, "data"))
	first, err := reg.RegisterMigrated(ctx, namespace.CreateInput{
		Name: "billing", MigratedFrom: "billing",
		MigratedDAGs: []string{"invoices"}, InPlaceFiles: []string{filepath.Join(root, "invoices.yaml")},
	})
	require.NoError(t, err)

	again, err := reg.RegisterMigrated(ctx, namespace.CreateInput{
		Name: "billing-2", MigratedFrom: "billing",
		MigratedDAGs: []string{"reports"}, InPlaceFiles: []string{filepath.Join(root, "reports.yaml")},
	})
	require.NoError(t, err)
	require.Equal(t, first.ID, again.ID)
	require.Equal(t, "billing", again.Name)
	require.Equal(t, []string{"reports"}, again.MigratedDAGs)
	files, err := reg.InPlace(filepath.Join(root, "namespaces")).InPlaceFiles(ctx, "billing")
	require.NoError(t, err)
	require.Equal(t, []string{filepath.Join(root, "reports.yaml")}, files)

	_, err = reg.Create(ctx, namespace.CreateInput{Name: "ops"})
	require.NoError(t, err)
	_, err = reg.RegisterMigrated(ctx, namespace.CreateInput{Name: "OPS", MigratedFrom: "OPS"})
	require.ErrorIs(t, err, namespace.ErrNameTaken)
}

// EndInPlace ends the records of the files it names for the namespace it
// names, and leaves the registry unwritten when no record ends.
func TestEndInPlace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	data, namespaces := filepath.Join(root, "data"), filepath.Join(root, "namespaces")
	invoices, reports := filepath.Join(root, "dags", "invoices.yaml"), filepath.Join(root, "dags", "reports.yaml")
	reg := namespaceregistry.New(data)
	_, err := reg.Create(ctx, namespace.CreateInput{Name: "billing", MigratedFrom: "billing", InPlaceFiles: []string{invoices, reports}})
	require.NoError(t, err)
	_, err = reg.Create(ctx, namespace.CreateInput{Name: "sales", MigratedFrom: "sales"})
	require.NoError(t, err)
	records := reg.InPlace(namespaces)
	stored := filepath.Join(data, "namespaces.json")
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
	files, err := reg.InPlace(namespaces).InPlaceFiles(ctx, "billing")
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
	data, namespaces := filepath.Join(root, "data"), filepath.Join(root, "namespaces")
	invoices := filepath.Join(root, "dags", "invoices.yaml")
	reg := namespaceregistry.New(data)
	_, err := reg.Create(ctx, namespace.CreateInput{Name: "billing", MigratedFrom: "billing", InPlaceFiles: []string{invoices}})
	require.NoError(t, err)
	moved := filepath.Join(namespaces, "billing", "invoices.yaml")
	writeDAGFile(t, moved)
	records := reg.InPlace(namespaces)

	require.NoError(t, os.Chmod(data, 0o500))
	files, err := records.InPlaceFiles(ctx, "billing")
	require.NoError(t, os.Chmod(data, 0o700))
	require.NoError(t, err)
	require.Empty(t, files)
	stored, err := os.ReadFile(filepath.Join(data, "namespaces.json"))
	require.NoError(t, err)
	require.Contains(t, string(stored), "invoices.yaml", "the end could not be stored")

	files, err = records.InPlaceFiles(ctx, "billing")
	require.NoError(t, err)
	require.Empty(t, files)
	stored, err = os.ReadFile(filepath.Join(data, "namespaces.json"))
	require.NoError(t, err)
	require.NotContains(t, string(stored), "invoices.yaml", "the next lookup stored the end")
}

func writeDAGFile(t *testing.T, path string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte("steps: []\n"), 0o600))
}
