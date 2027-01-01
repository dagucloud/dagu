// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/cmn/yamlutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	filedag "github.com/dagucloud/dagu/v3/internal/persis/file/dag"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespacerecord"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/dagucloud/dagu/v3/internal/workspace"
	"github.com/goccy/go-yaml"
	"golang.org/x/text/unicode/norm"
)

// maxNameLength is the most characters a namespace name holds.
const maxNameLength = 64

// fallbackName is the name made from a workspace name that has no letter or
// digit to start a namespace name with.
const fallbackName = "workspace"

// scannedDAG is a DAG file in paths.dags_dir, read as v2 read it.
type scannedDAG struct {
	// name is the DAG's name, which keys its runs and most of its state.
	name string
	// fileName is the file's name without its extension, which keys the
	// rest of its state and which v2's webhook URL of the DAG names.
	fileName string
	// path is the file, absolute with its symbolic links resolved.
	path string
	// queue is the queue the DAG's runs wait in, "" for the DAG's own.
	queue string
	// workspace is the v2 workspace whose label the file's first document
	// carries, or "" when the file is the default namespace's.
	workspace string
	// label is the workspace label of the file's first document as written,
	// such as "workspace=ops", or "" when it has none.
	label string
	// broken reports a file that does not build, placed by what its first
	// document says read as YAML alone.
	broken bool
	// unreadable reports a broken file that could not be read, or whose
	// first document does not parse as YAML either, so its workspace label
	// is unknown.
	unreadable bool
}

// unsure reports whether the file may not be the one its name's runs ran
// from: it does not build, or its label placed it in no workspace, so it
// does not load until that label is settled.
func (dag scannedDAG) unsure() bool {
	return dag.broken || (dag.label != "" && dag.workspace == "")
}

// workspaceLabel is the key of the label that placed a DAG in a v2
// workspace.
const workspaceLabel = "workspace"

// workspaceOfLabel returns the workspace of workspaces that the workspace
// label value names: the one of that name, else the only one whose name
// differs from it in case alone, since v2 read label values in lower case
// but kept the case of workspace names. It returns "" when none does, or
// when several do in case alone.
func workspaceOfLabel(workspaces []string, value string) string {
	if slices.Contains(workspaces, value) {
		return value
	}
	found := ""
	for _, ws := range workspaces {
		if !strings.EqualFold(ws, value) {
			continue
		}
		if found != "" {
			return ""
		}
		found = ws
	}
	return found
}

// workspaceMovePlanner returns the planner that makes each v2 workspace a
// namespace and moves the state of the workspace's DAGs from the default
// namespace into it. It registers each namespace, with the workspace's DAG files
// as files that run in place, before it plans the moves. A namespace
// registered by an earlier attempt keeps its ID and name and gets the
// records of the current files, so a resumed plan places state in the same
// namespaces.
//
// It also records each DAG file in paths.dags_dir with an unsettled
// workspace label. With workspaces, such a file does not load, nor does one
// that could not be read, which may be a workspace's. Without workspaces,
// it loads and is hidden from a caller whose role in the default namespace
// is the Fallback grant alone, as v2 showed such a file to no user limited
// to workspaces. Only v2's default access keys and migration give a
// Fallback grant, so such a record changes nothing on an install that never
// ran v2.
func workspaceMovePlanner(
	cfg *config.Config, sameFileSystem func(a, b string) (bool, error), held func() error,
) func(context.Context) ([]move, error) {
	return func(ctx context.Context) ([]move, error) {
		plan, err := planWorkspaces(ctx, cfg)
		if err != nil {
			return nil, err
		}
		if len(plan.workspaces) == 0 {
			return nil, recordUnsettled(ctx, cfg, nil, plan.hidden, held)
		}
		if err := registerWorkspaces(ctx, cfg, plan); err != nil {
			return nil, err
		}
		if err := recordUnsettled(ctx, cfg, plan.blocked, plan.hidden, held); err != nil {
			return nil, err
		}
		return planWorkspaceMoves(ctx, cfg, plan.names, plan.dags, sameFileSystem)
	}
}

// workspacePlan is what the migration of the v2 workspaces decides before it
// writes anything. The first start applies it, and the preview reports it.
type workspacePlan struct {
	// workspaces are the names of the v2 workspaces, sorted.
	workspaces []string
	// dags are the DAG files in paths.dags_dir, sorted by path.
	dags []scannedDAG
	// names gives the name of each workspace's namespace.
	names map[string]string
	// blocked and hidden hold, by path, the label of each file recorded for
	// an unsettled workspace label, "" for one that could not be read: one of
	// blocked does not load, and one of hidden loads hidden from users whose
	// only role in the default namespace is the Fallback grant.
	blocked, hidden map[string]string
}

// planWorkspaces decides what the migration of the v2 workspaces does,
// reading the workspaces, the DAG files, and the registry, and changes
// nothing.
func planWorkspaces(ctx context.Context, cfg *config.Config) (workspacePlan, error) {
	workspaces, err := v2Workspaces(ctx, cfg)
	if err != nil {
		return workspacePlan{}, err
	}
	nested, err := unlistedLabels(cfg)
	if err != nil {
		return workspacePlan{}, err
	}
	dags, err := scanDAGs(ctx, cfg, workspaces)
	if err != nil {
		return workspacePlan{}, err
	}
	if len(workspaces) == 0 {
		maps.Copy(nested, unsettledFiles(dags))
		// Without workspaces, a file that could not be read is no
		// workspace's, so it is not recorded.
		maps.DeleteFunc(nested, func(_, label string) bool { return label == "" })
		return workspacePlan{dags: dags, hidden: nested}, nil
	}
	registered, err := namespaceregistry.New(cfg.Paths.DataDir).List(ctx)
	if err != nil {
		return workspacePlan{}, err
	}
	names, err := namespaceNames(cfg, workspaces, registered)
	if err != nil {
		return workspacePlan{}, err
	}
	return workspacePlan{
		workspaces: workspaces, dags: dags, names: names, blocked: unsettledFiles(dags), hidden: nested,
	}, nil
}

// unsettledFiles returns, by path, the label of each of dags whose workspace
// label placed it in no v2 workspace, a label that names a migrated
// namespace by its new name included, and "" for each that could not be
// read.
func unsettledFiles(dags []scannedDAG) map[string]string {
	files := make(map[string]string)
	for _, dag := range dags {
		if dag.unreadable || dag.label != "" && dag.workspace == "" {
			files[dag.path] = dag.label
		}
	}
	return files
}

// recordUnsettled records the files of blocked, which do not load, and of
// hidden, which load hidden from fallback-only users, in the registry,
// replacing the records of an earlier attempt, and logs each with how to
// settle it.
func recordUnsettled(
	ctx context.Context, cfg *config.Config, blocked, hidden map[string]string, held func() error,
) error {
	if err := held(); err != nil {
		return err
	}
	if err := namespaceregistry.New(cfg.Paths.DataDir).RecordUnsettled(ctx, blocked, hidden); err != nil {
		return fmt.Errorf("record the DAG files with an unsettled workspace label: %w", err)
	}
	settle := "remove the workspace label from the file's first document, or move the file into <paths.namespaces_dir>/<namespace>/"
	unreadable := "DAG file that could not be read, and may be a workspace's,"
	for _, path := range slices.Sorted(maps.Keys(blocked)) {
		if blocked[path] == "" {
			logger.Warn(ctx, unreadable+" does not load; to load it, correct it, then "+settle, tag.File(path))
			continue
		}
		logger.Warn(ctx, "DAG file whose workspace label names no workspace that became a namespace does not load; "+
			"to load it, "+settle,
			tag.File(path), slog.String("label", blocked[path]))
	}
	hiddenFrom := "is hidden from users whose only role in the default namespace is the viewer role v2 gave users " +
		"limited to workspaces; to show it to them, "
	for _, path := range slices.Sorted(maps.Keys(hidden)) {
		if _, ok := blocked[path]; ok {
			continue
		}
		if hidden[path] == "" {
			logger.Warn(ctx, unreadable+" "+hiddenFrom+"correct it, then "+settle, tag.File(path))
			continue
		}
		logger.Warn(ctx, "DAG file whose workspace label placed it in no namespace "+hiddenFrom+settle,
			tag.File(path), slog.String("label", hidden[path]))
	}
	return nil
}

// unlistedLabels returns, by path, the workspace label of each DAG file in
// paths.dags_dir that discovery leaves out: a file in a subdirectory while
// discovery is not recursive, or in a hidden directory or one of
// dag_discovery.skip_dirs. No DAG is listed or scheduled from such a file,
// which migration places in no namespace, but a lookup by path still
// reaches it, as a dag.run step does. A link that discovery leaves out
// counts as the file in the directory it leads to. The workspace base
// configs, the skills, and the other DAG roots are no such files. A file
// that could not be read has the label "".
func unlistedLabels(cfg *config.Config) (map[string]string, error) {
	labels := make(map[string]string)
	root := cfg.Paths.DAGsDir
	if root == "" {
		return labels, nil
	}
	scan, err := filedag.Discover(root, filedag.DiscoveryOptions{
		Recursive:       cfg.DAGDiscovery.Recursive,
		Symlinks:        cfg.DAGDiscovery.Symlinks,
		SkipDirs:        cfg.DAGDiscovery.SkipDirs,
		SkipRoots:       cfg.DiscoverySkipRoots(),
		ConfineSymlinks: true,
	})
	if errors.Is(err, fs.ErrNotExist) {
		return labels, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find the DAGs of the DAG directory: %w", err)
	}
	listed := make(map[string]bool, len(scan.Files))
	for _, file := range scan.Files {
		listed[file.RelPath] = true
	}
	// A link can lead to a listed file by another spelling of its path,
	// where the file system ignores case or Unicode form, or through a
	// linked directory, so a link's target is compared by identity.
	listedFiles := sync.OnceValue(func() map[string][]string {
		files := make(map[string][]string, len(scan.Files))
		for _, file := range scan.Files {
			if real, err := filepath.EvalSymlinks(file.ResolvedPath); err == nil {
				if real, err = filepath.Abs(real); err == nil {
					files[foldPath(real)] = append(files[foldPath(real)], real)
				}
			}
		}
		return files
	})
	isListed := func(target string, info os.FileInfo) bool {
		return slices.ContainsFunc(listedFiles()[foldPath(target)], func(path string) bool {
			other, err := os.Stat(path)
			return err == nil && os.SameFile(info, other)
		})
	}
	// The walk follows no link, so it starts where a linked DAG directory
	// leads, and compares the other roots by where they lead.
	resolve := func(dir string) string {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			return real
		}
		return dir
	}
	walkRoot := resolve(root)
	otherRoots := make(map[string]bool)
	for _, dir := range []string{cfg.Paths.NamespacesDir, cfg.Paths.AltDAGsDir} {
		if dir != "" {
			otherRoots[planKey(resolve(dir))] = true
		}
	}
	// The workspace base configs and the skills lie in the directories of
	// these names at the top, which the file system may name in any case.
	reservedNames := []string{workspace.BaseConfigDirName, spec.SkillsDirName}
	var reserved []os.FileInfo
	for _, name := range reservedNames {
		if info, err := os.Stat(filepath.Join(walkRoot, name)); err == nil {
			reserved = append(reserved, info)
		}
	}
	// skipped reports whether the walk leaves out the directory at rel, in
	// slash form.
	skipped := func(rel string) bool {
		dir := filepath.Join(walkRoot, filepath.FromSlash(rel))
		if otherRoots[planKey(dir)] {
			return true
		}
		if !slices.ContainsFunc(reservedNames, func(name string) bool { return strings.EqualFold(rel, name) }) {
			return false
		}
		info, err := os.Stat(dir)
		return err == nil && slices.ContainsFunc(reserved, func(r os.FileInfo) bool { return os.SameFile(info, r) })
	}
	// linked returns the file the link at path leads to, when that file
	// lies in the directory where the walk would record it.
	linked := func(path string) (string, bool) {
		target, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", false
		}
		if target, err = filepath.Abs(target); err != nil {
			return "", false
		}
		info, err := os.Stat(target)
		if err != nil || !info.Mode().IsRegular() || isListed(target, info) {
			return "", false
		}
		rel, err := filepath.Rel(walkRoot, target)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", false
		}
		for dir := filepath.Dir(rel); dir != "."; dir = filepath.Dir(dir) {
			if skipped(filepath.ToSlash(dir)) {
				return "", false
			}
		}
		return target, true
	}
	err = filepath.WalkDir(walkRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			// An unreadable directory holds nothing a lookup reaches.
			return nil
		}
		rel, err := filepath.Rel(walkRoot, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if entry.IsDir() {
			if rel != "." && skipped(rel) {
				return filepath.SkipDir
			}
			return nil
		}
		if !fileutil.IsYAMLFile(entry.Name()) || listed[rel] {
			return nil
		}
		switch {
		case entry.Type().IsRegular():
		case entry.Type()&fs.ModeSymlink != 0:
			// A lookup follows the link, so the file it leads to is
			// recorded even where the walk does not reach it as a DAG
			// file, as when its name has no YAML extension.
			target, ok := linked(path)
			if !ok {
				return nil
			}
			path = target
		default:
			return nil
		}
		if raw := readRawDAG(path); raw.label != "" || raw.unreadable {
			real, err := filepath.Abs(path)
			if err != nil {
				return err
			}
			if resolved, err := filepath.EvalSymlinks(real); err == nil {
				real = resolved
			}
			labels[real] = raw.label
		}
		return nil
	})
	return labels, err
}

// v2Workspaces returns the names of the v2 workspaces, sorted, and none
// when their directory cannot be read.
func v2Workspaces(ctx context.Context, cfg *config.Config) ([]string, error) {
	if cfg.Paths.WorkspacesDir == "" {
		return nil, nil
	}
	var list []*workspace.Workspace
	store, err := persisfile.NewServerStores(cfg).WorkspaceStore()
	if err == nil {
		list, err = store.List(ctx)
	}
	switch {
	case errors.Is(err, fs.ErrPermission):
		// v2 ran as this user, so it could not read them either.
		logger.Warn(ctx, "Migrating without the v2 workspaces, whose directory cannot be read",
			tag.Dir(cfg.Paths.WorkspacesDir), tag.Error(err))
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read the workspaces: %w", err)
	}
	names := make([]string, 0, len(list))
	for _, ws := range list {
		// A record without an ID is no workspace, as the check of the
		// data directory's origin also reads it.
		if ws.ID != "" {
			names = append(names, ws.Name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// foldPath returns path in lower case and composed Unicode form, which
// every spelling of it shares where the file system ignores case or form.
func foldPath(path string) string {
	return strings.ToLower(norm.NFC.String(filepath.Clean(path)))
}

// scanDAGs returns the DAG files in paths.dags_dir, each with the workspace
// of workspaces whose label its first document carries. A file that fails
// to load is placed by its label read as YAML alone.
func scanDAGs(ctx context.Context, cfg *config.Config, workspaces []string) ([]scannedDAG, error) {
	if cfg.Paths.DAGsDir == "" {
		return nil, nil
	}
	scan, err := filedag.Discover(cfg.Paths.DAGsDir, filedag.DiscoveryOptions{
		Recursive:       cfg.DAGDiscovery.Recursive,
		Symlinks:        cfg.DAGDiscovery.Symlinks,
		SkipDirs:        cfg.DAGDiscovery.SkipDirs,
		SkipRoots:       cfg.DiscoverySkipRoots(),
		ConfineSymlinks: true,
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find the DAGs of the workspaces: %w", err)
	}
	var dags []scannedDAG
	for _, file := range scan.Files {
		path, err := filepath.Abs(file.ResolvedPath)
		if err != nil {
			return nil, err
		}
		if real, err := filepath.EvalSymlinks(path); err == nil {
			path = real
		}
		fileName := fileutil.TrimYAMLFileExtension(filepath.Base(filepath.FromSlash(file.RelPath)))
		dag, err := spec.Load(ctx, file.ResolvedPath,
			spec.OnlyMetadata(), spec.WithoutEval(), spec.SkipSchemaValidation())
		if err != nil {
			// A file that does not build still goes where its label
			// placed it on v2, so fixing it shows it to no one v2 hid it
			// from: a workspace's file runs in place as its namespace's,
			// and any other label is recorded, as is a file that could
			// not be read. Its name's runs go by their own labels; see
			// planWorkspaceMoves.
			raw := readRawDAG(file.ResolvedPath)
			// A name the loader rejects, as one with a path separator,
			// keys no state; the file's name does, as when it has none.
			name := raw.name
			if ir.ValidateDAGName(name) != nil {
				name = ""
			}
			scanned := scannedDAG{
				name: cmp.Or(name, fileName), fileName: fileName, path: path,
				queue: raw.queue, label: raw.label, broken: true, unreadable: raw.unreadable,
			}
			// As the loader does, only a valid label value names a
			// workspace.
			if ws := strings.TrimPrefix(raw.label, workspaceLabel+"="); workspace.ValidateName(ws) == nil {
				scanned.workspace = workspaceOfLabel(workspaces, ws)
			}
			dags = append(dags, scanned)
			continue
		}
		scanned := scannedDAG{
			name:     dag.Name,
			fileName: fileName,
			path:     path,
			queue:    dag.Queue,
		}
		if values := dag.Labels.Get(workspaceLabel); len(values) > 0 {
			scanned.label = workspaceLabel + "=" + strings.Join(values, ",")
		}
		if ws, ok := workspace.WorkspaceNameFromLabels(dag.Labels); ok {
			scanned.workspace = workspaceOfLabel(workspaces, ws)
		}
		dags = append(dags, scanned)
	}
	slices.SortFunc(dags, func(a, b scannedDAG) int { return strings.Compare(a.path, b.path) })
	return dags, nil
}

// rawDAG is what the first document of a DAG file that does not build
// says, read as YAML alone.
type rawDAG struct {
	// label is the workspace label, such as "workspace=ops", or "".
	label string
	// name and queue are the document's name and queue, or "".
	name  string
	queue string
	// unreadable reports a file that could not be read or whose first
	// document does not parse, which says nothing of its label.
	unreadable bool
}

// readRawDAG reads the first document of the DAG file at path as YAML
// alone, as the loader finds it.
func readRawDAG(path string) rawDAG {
	data, err := fileutil.ReadFile(path)
	if err != nil {
		return rawDAG{unreadable: true}
	}
	docs, err := spec.Documents(data)
	if err != nil {
		// A later document that does not parse leaves the first one
		// readable on its own.
		doc, ok := leadingDocument(data)
		if !ok {
			return rawDAG{unreadable: true}
		}
		docs = []map[string]any{doc}
	}
	if len(docs) == 0 {
		return rawDAG{}
	}
	doc := docs[0]
	name, _ := doc["name"].(string)
	queue, _ := doc["queue"].(string)
	return rawDAG{label: rawWorkspaceLabel(doc), name: strings.TrimSpace(name), queue: strings.TrimSpace(queue)}
}

// documentMarker matches the marker that starts a YAML document at the
// start of a line, which ends any block scalar before it.
var documentMarker = regexp.MustCompile(`(?m)^---(?:[ \t\r]+|$)`)

// leadingDocument returns the first document of data that holds a value,
// decoded apart from the documents after it, or nil when none does. It
// returns false when that document does not parse.
func leadingDocument(data []byte) (map[string]any, bool) {
	for _, part := range documentMarker.Split(string(yamlutil.TrimByteOrderMark(data)), -1) {
		var doc map[string]any
		if yaml.Unmarshal([]byte(part), &doc) != nil {
			return nil, false
		}
		if len(doc) > 0 {
			return doc, true
		}
	}
	return nil, true
}

// rawWorkspaceLabel returns the workspace label of doc, such as
// "workspace=ops", or "" when it has none. It reads each label on its own,
// so a label the loader rejects hides no other.
func rawWorkspaceLabel(doc map[string]any) string {
	var values []string
	for _, key := range []string{"labels", "tags"} {
		raw := doc[key]
		if raw == nil {
			continue
		}
		for _, label := range rawLabels(raw) {
			if !strings.EqualFold(label[0], workspaceLabel) {
				continue
			}
			// The loader reads values in lower case, and a value repeated
			// names one workspace.
			if value := strings.ToLower(label[1]); !slices.Contains(values, value) {
				values = append(values, value)
			}
		}
		// As the loader does, labels that are set replace the tags.
		break
	}
	if len(values) == 0 {
		return ""
	}
	return workspaceLabel + "=" + strings.Join(values, ",")
}

// rawLabels returns the key and value of each label of a labels or tags
// value, in the forms the loader reads, whether or not each is valid.
func rawLabels(raw any) [][2]string {
	var labels [][2]string
	addText := func(text string) {
		key, value, _ := strings.Cut(text, "=")
		labels = append(labels, [2]string{strings.TrimSpace(key), strings.TrimSpace(value)})
	}
	addMap := func(m map[string]any) {
		for _, key := range slices.Sorted(maps.Keys(m)) {
			labels = append(labels, [2]string{strings.TrimSpace(key), strings.TrimSpace(fmt.Sprint(m[key]))})
		}
	}
	switch v := raw.(type) {
	case string:
		v = strings.TrimSpace(v)
		parts := strings.Split(v, ",")
		if strings.Contains(v, "=") && strings.Contains(v, " ") && !strings.Contains(v, ",") {
			parts = strings.Fields(v)
		}
		for _, part := range parts {
			addText(part)
		}
	case map[string]any:
		addMap(v)
	case []any:
		for _, item := range v {
			switch item := item.(type) {
			case map[string]any:
				addMap(item)
			case string:
				addText(item)
			}
		}
	}
	return labels
}

// registerWorkspaces registers the namespace of plan for each workspace, with
// the records of its DAGs and files, makes its DAG directory where it can, and
// records it in each of its state directories.
func registerWorkspaces(ctx context.Context, cfg *config.Config, plan workspacePlan) error {
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	fileOwner := fileStateOwners(plan.dags)
	for _, ws := range plan.workspaces {
		in := namespace.CreateInput{Name: plan.names[ws], DisplayName: ws, MigratedFrom: ws}
		for _, dag := range plan.dags {
			if dag.workspace != ws {
				continue
			}
			in.InPlaceFiles = append(in.InPlaceFiles, dag.path)
			// v2's webhook URL of the file name reaches the namespace that
			// gets its webhook.
			if fileOwner[planKey(dag.fileName)] == ws && !slices.Contains(in.MigratedDAGs, dag.fileName) {
				in.MigratedDAGs = append(in.MigratedDAGs, dag.fileName)
			}
		}
		p, err := registry.RegisterMigrated(ctx, in)
		if err != nil {
			return fmt.Errorf("register workspace %s as namespace %s: %w", ws, in.Name, err)
		}
		paths, err := cfg.NamespacePaths(p.Name)
		if err != nil {
			return err
		}
		// As a created namespace does, it gets its DAG directory, so DAGs can
		// be added to it and it is not missing without a file in place. Its
		// files run in place without it, so a directory that cannot be made
		// does not stop the upgrade here. A base.yaml that belongs in it does
		// later, in copyBaseConfig.
		if err := fileutil.MkdirAll(paths.DAGsDir, dirPerm); err != nil {
			logger.Warn(ctx, "Could not make the DAG directory of a namespace made from a workspace; "+
				"its files still run in place, and DAGs can be added to it once the directory exists",
				tag.Name(p.Name), tag.Dir(paths.DAGsDir), tag.Error(err))
		}
		for _, dir := range paths.RecordDirs {
			if err := namespacerecord.Write(dir, namespacerecord.Record{ID: p.ID, Name: p.Name}); err != nil {
				return err
			}
		}
	}
	return nil
}

// namespaceNames returns the name of each workspace's namespace: the one an
// earlier attempt registered, else the workspace name when it keeps the name
// rules and is free, else a valid name made from it, with a number added
// while that is taken. Workspaces whose names are valid as they are choose
// first, so a renamed workspace never takes another one's name.
func namespaceNames(cfg *config.Config, workspaces []string, registered []namespace.Namespace) (map[string]string, error) {
	names := make(map[string]string, len(workspaces))
	taken := map[string]bool{namespace.DefaultName: true}
	for _, p := range registered {
		taken[strings.ToLower(p.Name)] = true
		if p.MigratedFrom != "" {
			names[p.MigratedFrom] = p.Name
		}
	}
	free := func(name string) (bool, error) {
		if namespace.ValidateName(name) != nil || taken[strings.ToLower(name)] {
			return false, nil
		}
		// A state directory of the name may record a deleted namespace.
		paths, err := cfg.NamespacePaths(name)
		if err != nil {
			return false, err
		}
		for _, dir := range paths.RecordDirs {
			if _, err := namespacerecord.Read(dir); !errors.Is(err, fs.ErrNotExist) {
				return false, err
			}
		}
		return true, nil
	}
	claim := func(ws, name string) {
		names[ws] = name
		taken[strings.ToLower(name)] = true
	}

	for _, ws := range workspaces {
		if _, ok := names[ws]; ok {
			continue
		}
		ok, err := free(ws)
		if err != nil {
			return nil, err
		}
		if ok {
			claim(ws, ws)
		}
	}
	for _, ws := range workspaces {
		if _, ok := names[ws]; ok {
			continue
		}
		base := nameFrom(ws)
		name := base
		for n := 2; ; n++ {
			ok, err := free(name)
			if err != nil {
				return nil, err
			}
			if ok {
				break
			}
			suffix := "-" + strconv.Itoa(n)
			name = base[:min(len(base), maxNameLength-len(suffix))] + suffix
		}
		claim(ws, name)
	}
	return names, nil
}

// nameFrom makes a namespace name from a workspace name: it drops the
// characters a name cannot start with, turns every other character a name
// cannot hold into '-', and keeps the first maxNameLength characters. The
// result may still be reserved or a Windows device name.
func nameFrom(ws string) string {
	ws = strings.TrimLeftFunc(ws, func(r rune) bool { return !isASCIIAlnum(r) })
	name := strings.Map(func(r rune) rune {
		if isASCIIAlnum(r) || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, ws)
	if name == "" {
		return fallbackName
	}
	return name[:min(len(name), maxNameLength)]
}

func isASCIIAlnum(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}
