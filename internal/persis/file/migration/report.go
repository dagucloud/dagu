// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/dagucloud/dagu/v3/internal/workspace"
)

// Report is what the migration to namespaces makes of a v2 install: the
// namespaces it makes of the workspaces, the paths of the default namespace's
// state that move, and each item that needs an admin's attention.
type Report struct {
	Namespaces []ReportNamespace `json:"namespaces"`
	Moves      []ReportMove      `json:"moves"`
	Attention  []AttentionGroup  `json:"attention"`
}

// UnmarshalJSON also reads the key projects that older versions wrote.
// When both keys are present, namespaces wins.
func (r *Report) UnmarshalJSON(data []byte) error {
	type plain Report
	var decoded struct {
		plain
		LegacyNamespaces []ReportNamespace `json:"projects"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*r = Report(decoded.plain)
	if r.Namespaces == nil {
		r.Namespaces = decoded.LegacyNamespaces
	}
	return nil
}

// ReportNamespace is a namespace made from a v2 workspace.
type ReportNamespace struct {
	Name string `json:"name"`
	// DisplayName is the workspace's name.
	DisplayName string `json:"displayName"`
	// Files are the workspace's DAG files, which run in place as the
	// namespace's.
	Files []string `json:"files"`
	// BaseConfig lists the namespace's base.yaml when it had one before the
	// migration, or else v2's base configs that its base.yaml is made from,
	// each over the one before it.
	BaseConfig []string `json:"baseConfig"`
	// BaseConfigCopied reports that the migration makes the namespace's
	// base.yaml from the files of BaseConfig.
	BaseConfigCopied bool `json:"baseConfigCopied"`
	// Secrets, ProfileDefaults, NotificationRoutes, IncidentPolicies, and
	// Views count the workspace's own settings and saved views that move
	// into the namespace. The global settings the namespace gets a copy of are
	// listed apart.
	Secrets            int `json:"secrets"`
	ProfileDefaults    int `json:"profileDefaults"`
	NotificationRoutes int `json:"notificationRoutes"`
	IncidentPolicies   int `json:"incidentPolicies"`
	Views              int `json:"views"`
	// StateDir holds the namespace's state. RunsDir, LogDir, ArtifactDir, and
	// RunWorkDir hold its runs, their logs, their artifacts, and their
	// working directories; a path set in config.yaml places each of these
	// outside StateDir.
	StateDir    string `json:"stateDir"`
	RunsDir     string `json:"runsDir"`
	LogDir      string `json:"logDir"`
	ArtifactDir string `json:"artifactDir"`
	RunWorkDir  string `json:"runWorkDir"`
}

// ReportMove is a path of v2's state and where it moves in a namespace.
type ReportMove struct {
	From string `json:"from"`
	To   string `json:"to"`
	// Stays lists the directories in From that stay where they are, such as
	// the admin logs in the log directory.
	Stays []string `json:"stays,omitempty"`
	// Note tells what happens to the entries after the move, as when those
	// of a workspace move on to its namespace.
	Note string `json:"note,omitempty"`
}

// AttentionGroup is a kind of item that needs an admin's attention. Kind
// identifies it and does not change between releases; Title and Action
// are text for people.
type AttentionGroup struct {
	Kind   string   `json:"kind"`
	Title  string   `json:"title"`
	Action string   `json:"action"`
	Items  []string `json:"items"`
}

// reportFileName is the file of the journal that holds the report of the
// migration.
const reportFileName = "report.json"

// The kinds of attention groups, in the order a report lists them.
const (
	attentionPathOverlap      = "path-overlap"
	attentionLiveRun          = "live-run"
	attentionCancelledRun     = "cancelled-run"
	attentionRenamed          = "renamed-workspace"
	attentionInPlace          = "file-in-place"
	attentionCopiedBaseConfig = "copied-base-config"
	attentionCopiedSetting    = "copied-global-setting"
	attentionLibraryInDAGsDir = "library-in-dags-dir"
	attentionLinkOut          = "link-out-of-dags-dir"
	attentionLibraryLabel     = "labelled-library-dag"
	attentionUnsettled        = "unsettled-label"
	attentionHidden           = "hidden-label"
	attentionUnsettledRun     = "unsettled-run-label"
	attentionLaterDocument    = "later-document"
	attentionShadowed         = "shadowed-in-place"
	attentionMissingSkill     = "missing-skill"
	// attentionCrossNamespaceCall is a documented, stable kind name.
	attentionCrossNamespaceCall = "cross-project-call"
	attentionVariableCall       = "variable-call-target"
	attentionLibraryCaller      = "library-base-config"
	attentionSharedName         = "shared-dag-name"
	attentionSharedFileName     = "shared-dag-file-name"
	attentionSharedQueue        = "shared-queue"
)

// Preview returns what the first start would do to the
// install of cfg, and changes nothing on disk. liveRuns names the runs whose
// process is live now, which the first start cancels. It fails once a
// migration has made moves, as when one is done or was interrupted.
func Preview(ctx context.Context, cfg *config.Config, liveRuns []string) (*Report, error) {
	if err := refuseStarted(cfg); err != nil {
		return nil, err
	}
	report, err := buildReport(ctx, cfg, AttentionGroup{
		Kind:  attentionLiveRun,
		Title: "Runs that are running now",
		Action: "The first start cancels each run that is still running, as dagu stop does. " +
			"Let these finish before the upgrade, or retry them after it.",
		Items: slices.Clone(liveRuns),
	})
	if err != nil {
		return nil, err
	}
	// A first start that began while the report was built may have moved
	// what it lists.
	if err := refuseStarted(cfg); err != nil {
		return nil, err
	}
	return report, nil
}

// ReadReport returns the report that the migration of the install of cfg
// recorded before its first move, and false when it recorded none, as a
// migration that a release without the report made.
func ReadReport(cfg *config.Config) (*Report, bool, error) {
	var report Report
	found, err := journal{dir: filepath.Join(cfg.Paths.DataDir, dirName)}.readJSON(reportFileName, &report)
	if err != nil || !found {
		return nil, found, err
	}
	return &report, true, nil
}

// recordReport records the report of the migration before its first move,
// so that it describes the install as v2 left it. Each attempt before the
// first move records it again, keeping the runs that earlier attempts
// cancelled; one after the first move keeps the recorded report. A report
// that cannot be built or written is logged and left out, since it does not
// hold up the migration. A stop, or a failure to read the runs, which the
// plan of the workspaces reads too, stops the attempt before the first move
// instead, so the next one builds the report.
func (m *Migrator) recordReport(ctx context.Context, held func() error) error {
	if m.finished >= firstPlanVersion {
		return nil
	}
	_, planned, err := m.journal.readPlan()
	if err != nil || planned {
		return err
	}
	cancelled := slices.Clone(m.cancelled)
	var recorded Report
	if _, err := m.journal.readJSON(reportFileName, &recorded); err != nil {
		logger.Warn(ctx, "Failed to read the report of an earlier migration attempt", tag.Error(err))
	}
	for _, group := range recorded.Attention {
		if group.Kind == attentionCancelledRun {
			cancelled = append(cancelled, group.Items...)
		}
	}
	slices.Sort(cancelled)
	report, err := m.report(ctx, AttentionGroup{
		Kind:   attentionCancelledRun,
		Title:  "Runs that migration cancelled",
		Action: "Retry each run that still needs to complete.",
		Items:  slices.Compact(cancelled),
	})
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, errRunsUnread) {
			return fmt.Errorf("build the report of the migration to namespaces: %w", err)
		}
		logger.Warn(ctx, "Failed to build the report of the migration to namespaces", tag.Error(err))
		return nil
	}
	if err := held(); err != nil {
		return err
	}
	if err := m.journal.writeJSON(reportFileName, report); err != nil {
		logger.Warn(ctx, "Failed to record the report of the migration to namespaces", tag.Error(err))
	}
	return nil
}

// logReport logs the report the migration recorded, for an admin who reads
// the log: each namespace made from a workspace, then each group of items
// that need attention, with what to do.
func (m *Migrator) logReport(ctx context.Context) {
	var report Report
	found, err := m.journal.readJSON(reportFileName, &report)
	if err != nil {
		logger.Warn(ctx, "Failed to read the report of the migration to namespaces", tag.Error(err))
		return
	}
	if !found {
		return
	}
	for _, p := range report.Namespaces {
		logger.Info(ctx, "Made a workspace into a namespace",
			slog.String("workspace", p.DisplayName),
			slog.String("namespace", p.Name),
			slog.Int("files-in-place", len(p.Files)),
			slog.Int("secrets", p.Secrets),
			slog.Int("profile-defaults", p.ProfileDefaults),
			slog.Int("notification-routes", p.NotificationRoutes),
			slog.Int("incident-policies", p.IncidentPolicies),
			slog.Int("views", p.Views))
	}
	for _, group := range report.Attention {
		logger.Warn(ctx, "Needs attention after the migration to namespaces: "+group.Title,
			slog.String("kind", group.Kind),
			slog.Any("items", group.Items),
			slog.String("action", group.Action))
	}
}

// refuseStarted fails when a migration of the install of cfg has made moves
// or may have: it is done, or its plan or a finished step from the first
// planned version on is recorded.
func refuseStarted(cfg *config.Config) error {
	j := journal{dir: filepath.Join(cfg.Paths.DataDir, dirName)}
	// The plan is read first: a migration records a finished version in the
	// status before it removes that version's plan, so one of the two shows
	// it.
	_, planned, err := j.readPlan()
	if err != nil {
		return err
	}
	status, found, err := j.readStatus()
	if err != nil {
		return err
	}
	switch {
	case found && status.done():
		return fmt.Errorf("the state in %s is already migrated to namespaces", cfg.Paths.DataDir)
	case planned || status.Version >= firstPlanVersion:
		return fmt.Errorf("a migration to namespaces started in %s and has not finished; "+
			"the next start finishes it", cfg.Paths.DataDir)
	}
	return nil
}

// buildReport decides what the migration of the install of cfg does, with
// the planning code the migration runs, and changes nothing. runs lists the
// runs that the migration cancels, and is left out when it has no items.
func buildReport(ctx context.Context, cfg *config.Config, runs AttentionGroup) (*Report, error) {
	plan, err := planWorkspaces(ctx, cfg)
	if err != nil {
		return nil, err
	}
	from, err := cfg.NamespacePaths(namespace.DefaultName)
	if err != nil {
		return nil, err
	}
	report := &Report{Attention: []AttentionGroup{}}
	if report.Moves, err = stateMoves(cfg); err != nil {
		return nil, err
	}
	if err := addConnectionMoves(cfg, plan, report); err != nil {
		return nil, err
	}
	if report.Namespaces, err = reportNamespaces(cfg, plan); err != nil {
		return nil, err
	}
	if err := countOwnSettings(ctx, cfg, report.Namespaces); err != nil {
		return nil, err
	}

	add := func(kind, title, action string, items []string) {
		if len(items) > 0 {
			report.Attention = append(report.Attention, AttentionGroup{Kind: kind, Title: title, Action: action, Items: items})
		}
	}
	add(attentionPathOverlap, "Paths that stop v3.0 from starting",
		"Set the first path of each item to a directory of its own, outside paths.data_dir and the state directories, and move the DAG files or DAG folders it holds there, before the upgrade.",
		cfg.PathOverlaps())
	add(runs.Kind, runs.Title, runs.Action, runs.Items)
	add(attentionRenamed, "Workspaces whose names change",
		"Nothing to do. The namespace shows the workspace name as its display name, and workspace_mappings "+
			"that name the workspace keep granting the same access until v3.1.",
		renamedWorkspaces(plan))
	var inPlace []string
	for _, p := range report.Namespaces {
		for _, file := range p.Files {
			inPlace = append(inPlace, fmt.Sprintf("%s (namespace %s)", file, p.Name))
		}
	}
	namespaceDir := namespaceDirPattern(cfg)
	add(attentionInPlace, "Files that run in place", inPlaceAction(cfg), inPlace)
	baseConfigs, err := copiedBaseConfigs(cfg, report.Namespaces)
	if err != nil {
		return nil, err
	}
	add(attentionCopiedBaseConfig, copiedBaseConfigTitle, copiedBaseConfigAction, baseConfigs)
	copied, err := copiedSettings(ctx, cfg, report.Namespaces)
	if err != nil {
		return nil, err
	}
	add(attentionCopiedSetting, "Global settings copied into namespaces",
		"Each namespace made from a workspace now has its own copy of each global setting the workspace used on v2. "+
			"A change to the default namespace's setting no longer reaches the other namespaces. "+
			"Remove each copy that a namespace does not need.",
		copied)
	linked, library, err := v2OnlyFiles(cfg)
	if err != nil {
		return nil, err
	}
	add(attentionLibraryInDAGsDir, "DAGs that become library DAGs",
		"paths.alt_dags_dir lies inside "+cfg.Paths.DAGsDir+", so v2 listed and scheduled these DAGs. They are "+
			"library DAGs now: not listed or scheduled, and every namespace can call them with dag.run. To schedule "+
			"one, move its file into a namespace's DAG directory.",
		library)
	add(attentionLinkOut, "DAGs reached through a link out of the DAG directory",
		"Discovery no longer follows a symbolic link out of "+cfg.Paths.DAGsDir+", so these DAGs are not listed "+
			"or scheduled. To keep one, move its file into a DAG directory.",
		linked)
	labelled, err := labelledLibraryDAGs(cfg)
	if err != nil {
		return nil, err
	}
	add(attentionLibraryLabel, "Library DAGs with a workspace label",
		"On v2 only the users of the labelled workspace saw these DAGs. Every user can read a library DAG's "+
			"definition, so move a file that must stay private into its namespace's DAG directory.",
		labelled)
	settle := "correct the file if it could not be read, then remove the workspace label from its first document, " +
		"or move it into " + namespaceDir
	// A file that could not be read has the label "".
	unsettledItem := func(path, label string) string {
		return fmt.Sprintf("%s (%s)", path, cmp.Or(label, "could not be read"))
	}
	var blocked, hidden []string
	for _, path := range slices.Sorted(maps.Keys(plan.blocked)) {
		blocked = append(blocked, unsettledItem(path, plan.blocked[path]))
	}
	for _, path := range slices.Sorted(maps.Keys(plan.hidden)) {
		if _, ok := plan.blocked[path]; !ok {
			hidden = append(hidden, unsettledItem(path, plan.hidden[path]))
		}
	}
	add(attentionUnsettled, "Files that stop loading",
		"The workspace label of each file names no workspace that becomes a namespace, or the file could not be "+
			"read to find its label, so the file does not load. "+
			"Its past runs go to the default namespace, where users with a role there can read them, but for a run "+
			"whose own workspace label names a workspace, which goes to that workspace's namespace. "+
			"To load it, "+settle+".",
		blocked)
	add(attentionHidden, "Files hidden from users limited to workspaces",
		"As on v2, users whose only role in the default namespace is the viewer role given to users limited to "+
			"workspaces do not see these files. To show one, "+settle+".",
		hidden)
	unsettledRuns, err := unsettledRuns(ctx, cfg, plan)
	if err != nil {
		return nil, err
	}
	add(attentionUnsettledRun, "Runs that users limited to workspaces can read",
		"The workspace label of these runs names no workspace that becomes a namespace, so on v2 only users with "+
			"access to every workspace saw them. They stay in the default namespace, where every user with a role "+
			"there, users limited to workspaces included, can read them with their logs and artifacts. Delete the "+
			"runs that must stay hidden.",
		unsettledRuns)
	add(attentionLaterDocument, "Later documents whose base config changes",
		"A later document of a file runs in the namespace of the file's first document, with that namespace's "+
			"base config, and its own workspace label is an ordinary label. To keep the base config it had, move "+
			"it into a file of its own in the namespace its label names.",
		laterDocuments(plan))
	shadowed, err := shadowedFiles(cfg, plan)
	if err != nil {
		return nil, err
	}
	add(attentionShadowed, "Workspace DAGs that a namespace's own file replaces",
		"The namespace's DAG directory already has a DAG of the same file name or name, which runs in place of "+
			"the workspace's file. Remove or rename one of the two to keep both.",
		shadowed)
	steps := readSteps(ctx, cfg, plan)
	add(attentionMissingSkill, "Skills that a namespace lacks",
		"The skills of "+filepath.Join(cfg.Paths.DAGsDir, spec.SkillsDirName)+" stay the default namespace's, so "+
			"each DAG fails validation until its namespace has the skill. Copy the skill folder to "+
			filepath.Join(namespaceDir, spec.SkillsDirName)+string(filepath.Separator)+".",
		steps.skills)
	libraryDir := cmp.Or(cfg.Paths.AltDAGsDir, "paths.alt_dags_dir")
	add(attentionCrossNamespaceCall, "Calls of a DAG in another namespace",
		"A DAG calls only DAGs of its own namespace and of the library, so each of these steps fails with an "+
			"error that names both namespaces. To keep the call, move the called DAG's file to "+libraryDir+".",
		steps.crossNamespace)
	add(attentionVariableCall, "Calls whose target contains a variable",
		"Migration cannot tell where these calls lead. A target found in neither the caller's namespace nor "+
			"the library fails the step with an error that names both. Check that each target lies in one "+
			"of them.",
		steps.variable)
	add(attentionLibraryCaller, "Library DAGs whose base config changes",
		"On v2 a library DAG read the base config of its own workspace label, or the global one without "+
			"a label. It now reads the base config of the calling DAG's namespace. Check that each listed "+
			"namespace's base config suits the DAG.",
		steps.library)
	var sharedNames, sharedFileNames []string
	for _, item := range sharedNameItems(plan.dags, plan.names, from) {
		line := fmt.Sprintf("%s (namespaces %s)", item.DAG, strings.Join(item.Namespaces, ", "))
		if item.Kind == attentionSharedName {
			sharedNames = append(sharedNames, line)
		} else {
			sharedFileNames = append(sharedFileNames, line)
		}
	}
	add(attentionSharedName, "DAG names that several namespaces share",
		"Each run of the name moves to the namespace of the workspace its labels name, or stays in the default "+
			"namespace. The rest of the name's state, such as its queue and DAG state, stays in the default namespace. "+
			"Rename the DAGs so that each name belongs to one namespace.",
		sharedNames)
	add(attentionSharedFileName, "DAG file names that several namespaces share",
		"The suspend flag, DAG settings, and webhook of the file name stay in the default namespace when it has "+
			"such a file, else go to the namespace of the file whose path sorts first. A suspended DAG stays "+
			"suspended in each namespace. Rename the files so that each name belongs to one namespace.",
		sharedFileNames)
	add(attentionSharedQueue, "Queues that DAGs of several namespaces share",
		"A queue not defined in config.yaml limits the runs of each namespace on its own. "+
			"Define the queue in config.yaml to keep one limit for every namespace.",
		sharedQueues(cfg, plan))
	return report, nil
}

// errRunsUnread marks a report that could not read the runs of the default
// namespace.
var errRunsUnread = errors.New("read the runs of the default namespace")

// unsettledRuns describes, by DAG name, the runs with a workspace label that
// the migration of plan leaves in the default namespace. Without workspaces
// it places no run.
func unsettledRuns(ctx context.Context, cfg *config.Config, plan workspacePlan) ([]string, error) {
	if len(plan.workspaces) == 0 {
		return nil, nil
	}
	paths := make(map[string]config.NamespacePaths, len(plan.names))
	for ws, name := range plan.names {
		p, err := cfg.NamespacePaths(name)
		if err != nil {
			return nil, err
		}
		paths[ws] = p
	}
	// The report describes the install as v2 left it, with its runs in v2's
	// directory.
	runsDir := cfg.Paths.DAGRunsDir
	placement, err := placeRuns(ctx, runsDir, paths, runOwners(plan.dags, runsDir))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errRunsUnread, err)
	}
	var items []string
	for _, name := range slices.Sorted(maps.Keys(placement.unsettled)) {
		runs := "runs"
		if placement.unsettled[name] == 1 {
			runs = "run"
		}
		items = append(items, fmt.Sprintf("%s (%d %s)", name, placement.unsettled[name], runs))
	}
	return items, nil
}

// workspaceEntriesNote notes on the move of a store of settings that the
// entries of each workspace then move to its namespace, as many as the report
// counts with the namespace; the routes and policies v2 never applied are
// dropped.
const workspaceEntriesNote = "Each workspace's own entries then move on to its namespace, as counted with the namespace."

// stateMoves returns each path of v2's state of the default namespace that
// exists, with where it moves and, as the moves of its entries one by one
// leave them, the directories in it that stay.
func stateMoves(cfg *config.Config) ([]ReportMove, error) {
	moves := []ReportMove{}
	dirs := persisfile.DefaultNamespaceV2StateDirs(cfg)
	to, err := cfg.NamespacePaths(namespace.DefaultName)
	if err != nil {
		return nil, err
	}
	// The stores whose workspace entries move on, each in the directory of
	// its collection's name.
	settings := make(map[string]bool)
	for _, name := range []string{
		persis.CollectionSecrets, persis.CollectionProfiles,
		persis.CollectionNotifications, persis.CollectionIncidents,
	} {
		settings[filepath.Join(to.SettingsDir, name)] = true
	}
	settings[filepath.Clean(to.ViewsDir)] = true
	for i, dir := range dirs {
		info, err := os.Lstat(dir.V2)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			return nil, err
		}
		mv := ReportMove{From: dir.V2, To: dir.Dir}
		if settings[filepath.Clean(dir.Dir)] {
			mv.Note = workspaceEntriesNote
		}
		kept := keptPaths(cfg, dirs, i)
		if !info.Mode().IsRegular() && (dir.Holds != nil || holdsAny(dir.V2, kept)) {
			entries, err := os.ReadDir(dir.V2)
			if err != nil {
				return nil, err
			}
			for _, entry := range entries {
				path := filepath.Join(dir.V2, entry.Name())
				// A file that stays is a lock file or moves on its own, and a
				// lock directory holds no state. The namespace's own directory
				// in a path set apart is where the state goes.
				if entry.IsDir() && !isLockDir(entry.Name()) &&
					stays(dir, kept, path, entry) && !isOrHolds(path, []string{dir.Dir}) {
					mv.Stays = append(mv.Stays, path)
				}
			}
		}
		moves = append(moves, mv)
	}
	return moves, nil
}

// isLockDir reports whether name names a directory that locks a file beside
// it, as a monitor's state file has, or a store's lock metadata.
func isLockDir(name string) bool {
	return strings.HasSuffix(name, ".lock") || dirlock.IsLockDirectoryName(name)
}

// reportNamespaces returns the namespace of each workspace of plan, by name.
func reportNamespaces(cfg *config.Config, plan workspacePlan) ([]ReportNamespace, error) {
	namespaces := make([]ReportNamespace, 0, len(plan.workspaces))
	for _, ws := range plan.workspaces {
		name := plan.names[ws]
		paths, err := cfg.NamespacePaths(name)
		if err != nil {
			return nil, err
		}
		p := ReportNamespace{
			Name: name, DisplayName: ws, Files: []string{},
			StateDir: paths.StateDir, RunsDir: paths.DAGRunsDir, LogDir: paths.LogDir,
			ArtifactDir: paths.ArtifactDir, RunWorkDir: paths.DAGRunWorkDir,
		}
		for _, dag := range plan.dags {
			if dag.workspace == ws {
				p.Files = append(p.Files, dag.path)
			}
		}
		if p.BaseConfig, p.BaseConfigCopied, err = namespaceBaseConfig(cfg, name, ws); err != nil {
			return nil, err
		}
		namespaces = append(namespaces, p)
	}
	slices.SortFunc(namespaces, func(a, b ReportNamespace) int { return strings.Compare(a.Name, b.Name) })
	return namespaces, nil
}

// namespaceBaseConfig returns the base.yaml of the namespace called name when
// it exists, or else v2's base configs of workspace ws that exist, in the
// order v2 applied them, and whether the migration makes the namespace's
// base.yaml from them. It returns no file when those set nothing.
func namespaceBaseConfig(cfg *config.Config, name, ws string) ([]string, bool, error) {
	own, err := cfg.NamespaceBaseConfig(name)
	if err != nil {
		return nil, false, err
	}
	found, err := exists(own)
	if err != nil || found {
		return []string{own}, false, err
	}
	files := []string{}
	global, workspaceOwn := v2BaseConfigFiles(cfg, ws)
	for _, file := range []string{global, workspaceOwn} {
		if file == "" {
			continue
		}
		found, err := exists(file)
		if err != nil {
			return nil, false, err
		}
		if found {
			files = append(files, file)
		}
	}
	// Files that set nothing make no base.yaml. An error is left to the
	// migration, which reports it.
	if content, err := spec.MergeBaseConfigFiles(global, workspaceOwn); err == nil && content == nil {
		return []string{}, false, nil
	}
	return files, true, nil
}

const (
	copiedBaseConfigTitle  = "Base configs copied into namespaces"
	copiedBaseConfigAction = "Each namespace made from a workspace now has a base.yaml of its own, with the settings and " +
		"credentials that the workspace's DAGs got from the base configs of v2. A change to those files no longer " +
		"reaches the namespace. Change its base.yaml instead, in the file or on the Base Config page."
)

// namespaceDirPattern is the DAG directory of any namespace but the default
// one, as a report names it.
func namespaceDirPattern(cfg *config.Config) string {
	return filepath.Join(cfg.Paths.NamespacesDir, "<namespace>") + string(filepath.Separator)
}

func inPlaceAction(cfg *config.Config) string {
	return "Each file keeps running where it is, as its namespace's DAG, with the base config listed with the namespace. " +
		"To move one, move it to " + namespaceDirPattern(cfg) +
		" by hand or in git; a DAG that sets no working_dir then runs in its new directory."
}

// reportBaseConfigs adds the base.yaml of each namespace in sources, which
// maps it to the files its base.yaml is made from, to the recorded report. A
// release that let these namespaces read v2's files recorded a report that
// says so. A report that cannot be read or written is logged and left as it
// is, since it does not hold up the migration.
func reportBaseConfigs(ctx context.Context, cfg *config.Config, sources map[string][]string, held func() error) error {
	report, found, err := ReadReport(cfg)
	if err != nil {
		logger.Warn(ctx, "Failed to read the report of the migration to namespaces", tag.Error(err))
		return nil
	}
	if !found {
		return nil
	}
	for i := range report.Namespaces {
		p := &report.Namespaces[i]
		if files, ok := sources[p.Name]; ok {
			p.BaseConfig, p.BaseConfigCopied = files, true
		}
	}
	items, err := copiedBaseConfigs(cfg, report.Namespaces)
	if err != nil {
		return err
	}
	// The groups that a report lists before this one.
	earlier := []string{attentionPathOverlap, attentionCancelledRun, attentionRenamed, attentionInPlace}
	groups := slices.DeleteFunc(report.Attention, func(g AttentionGroup) bool { return g.Kind == attentionCopiedBaseConfig })
	at := 0
	for i := range groups {
		if groups[i].Kind == attentionInPlace {
			groups[i].Action = inPlaceAction(cfg)
		}
		if slices.Contains(earlier, groups[i].Kind) {
			at = i + 1
		}
	}
	if len(items) > 0 {
		groups = slices.Insert(groups, at, AttentionGroup{
			Kind: attentionCopiedBaseConfig, Title: copiedBaseConfigTitle, Action: copiedBaseConfigAction, Items: items,
		})
	}
	report.Attention = groups
	if err := held(); err != nil {
		return err
	}
	if err := (journal{dir: filepath.Join(cfg.Paths.DataDir, dirName)}).writeJSON(reportFileName, report); err != nil {
		logger.Warn(ctx, "Failed to record the report of the migration to namespaces", tag.Error(err))
	}
	return nil
}

// copiedBaseConfigs describes the base.yaml that the migration makes for each
// of namespaces, and the files it is made from.
func copiedBaseConfigs(cfg *config.Config, namespaces []ReportNamespace) ([]string, error) {
	var copied []string
	for _, p := range namespaces {
		if !p.BaseConfigCopied {
			continue
		}
		path, err := cfg.NamespaceBaseConfig(p.Name)
		if err != nil {
			return nil, err
		}
		copied = append(copied, fmt.Sprintf("%s (from %s)", path, strings.Join(p.BaseConfig, ", then ")))
	}
	return copied, nil
}

// renamedWorkspaces describes each workspace of plan whose namespace gets
// another name.
func renamedWorkspaces(plan workspacePlan) []string {
	var renamed []string
	for _, ws := range plan.workspaces {
		name := plan.names[ws]
		if name == ws {
			continue
		}
		reason := "its name is taken"
		if namespace.ValidateName(ws) != nil {
			reason = fmt.Sprintf("%q is not a valid namespace name", ws)
		}
		renamed = append(renamed, fmt.Sprintf("workspace %q becomes namespace %q, since %s", ws, name, reason))
	}
	return renamed
}

// sharedQueues describes each queue that config.yaml does not define and
// that DAGs of more than one namespace of plan wait in. A DAG without a queue
// waits in the queue of its name.
func sharedQueues(cfg *config.Config, plan workspacePlan) []string {
	if !cfg.Queues.Enabled {
		return nil
	}
	inherited := inheritedQueues(cfg, plan.workspaces)
	owners := make(map[string][]string)
	for _, dag := range plan.dags {
		queue := cmp.Or(dag.queue, inherited[dag.workspace], dag.name)
		if queue == "" || slices.ContainsFunc(cfg.Queues.Config, func(q config.QueueConfig) bool { return q.Name == queue }) {
			continue
		}
		owner := namespace.DefaultName
		if dag.workspace != "" {
			owner = plan.names[dag.workspace]
		}
		if !slices.Contains(owners[queue], owner) {
			owners[queue] = append(owners[queue], owner)
		}
	}
	var shared []string
	for _, queue := range slices.Sorted(maps.Keys(owners)) {
		if namespaces := owners[queue]; len(namespaces) > 1 {
			slices.Sort(namespaces)
			shared = append(shared, fmt.Sprintf("%s (namespaces %s)", queue, strings.Join(namespaces, ", ")))
		}
	}
	return shared
}

// inheritedQueues returns the queue that v2's base config gives a DAG that
// sets none, by workspace, "" for the DAGs of no workspace. A workspace's
// base config overrides the global one.
func inheritedQueues(cfg *config.Config, workspaces []string) map[string]string {
	global := baseQueue(cfg.Paths.BaseConfig)
	queues := map[string]string{"": global}
	for _, ws := range workspaces {
		queues[ws] = cmp.Or(baseQueue(workspace.BaseConfigPath(cfg.Paths.DAGsDir, ws)), global)
	}
	return queues
}

// baseQueue returns the queue the base config at path sets, or "".
func baseQueue(path string) string {
	if path == "" {
		return ""
	}
	return readRawDAG(path).queue
}
