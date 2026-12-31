// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"dario.cat/mergo"
	"github.com/dagucloud/dagu/v2/internal/cmn/buildenv"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/cmn/yamlutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec/types"
	"github.com/dagucloud/dagu/v2/internal/workspace"
	"github.com/go-viper/mapstructure/v2"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/parser"
)

// Errors for loading DAGs
var (
	ErrNameOrPathRequired = errors.New("name or path is required")
)

// LoadResult contains a loaded DAG and transient value-reference notices produced by that load operation.
type LoadResult struct {
	DAG                   *ir.DAG
	ValueReferenceNotices []cmnvalue.ValueReferenceNotice
}

// LoadOption is a function type for setting load options.
type LoadOption func(*buildOpts)

// WithBaseConfig sets the base ir.DAG configuration file.
func WithBaseConfig(baseDAG string) LoadOption {
	return func(o *buildOpts) {
		o.Base = baseDAG
	}
}

// WithBaseConfigFallback sets the base config files that apply, each over
// the one before it, while the file of WithBaseConfig does not exist. A
// fallback file that does not exist is skipped.
func WithBaseConfigFallback(files ...string) LoadOption {
	return func(o *buildOpts) {
		o.BaseFallback = files
	}
}

// WithBaseConfigContent sets the raw base config YAML content directly.
// This is used in distributed mode where workers may not have local base config files.
// When set, this takes precedence over the base config file path.
func WithBaseConfigContent(content []byte) LoadOption {
	return func(o *buildOpts) {
		o.BaseConfigContent = content
	}
}

// WithWorkspaceBaseConfigDir sets the directory containing workspace base configs.
// Named workspace DAGs inherit <dir>/<workspace>/base.yaml after the global base config.
func WithWorkspaceBaseConfigDir(dir string) LoadOption {
	return func(o *buildOpts) {
		o.WorkspaceBaseConfigDir = dir
	}
}

// WithCalendars sets the source of the calendar files that schedules name.
// Without one, a schedule naming a calendar file stays unbound and never
// fires; built-in calendars bind either way.
func WithCalendars(source *CalendarSource) LoadOption {
	return func(o *buildOpts) {
		o.Calendars = source
	}
}

// WithCalendarsDir reads the calendar files that schedules name from dir,
// without reusing calendars across loads. An empty dir sets no source.
func WithCalendarsDir(dir string) LoadOption {
	return func(o *buildOpts) {
		o.Calendars = nil
		if dir != "" {
			o.Calendars = NewCalendarSource(dir)
		}
	}
}

// WithParams sets the parameters for the DAG.
func WithParams(params any) LoadOption {
	return func(o *buildOpts) {
		o.Flags |= buildFlagValidateRuntimeParams
		switch params := params.(type) {
		case string:
			o.Parameters = params
		case []string:
			o.ParametersList = params
		default:
			panic(fmt.Sprintf("invalid type %T for params", params))
		}
	}
}

// WithoutEval disables the evaluation of dynamic fields.
func WithoutEval() LoadOption {
	return func(o *buildOpts) {
		o.Flags |= buildFlagNoEval
	}
}

// WithRunValues makes the load evaluate every param's eval, with the run's
// dates and context. Only the run itself loads its DAG so: see
// ir.DAG.DeferredParams.
func WithRunValues(dates []ir.DateValue, runContext cmnvalue.BuiltinContext) LoadOption {
	return func(o *buildOpts) {
		o.Flags |= buildFlagRunValues
		o.RunDates = ir.DateTexts(dates)
		o.RunContext = runContext
	}
}

// DeferAllParamEvals makes every param's eval wait for the run, also when a
// map-form worker_selector or queue reads a value. Those fields then stay as
// written.
func DeferAllParamEvals() LoadOption {
	return func(o *buildOpts) {
		o.Flags |= buildFlagDeferWorkerSelector | buildFlagDeferQueue
	}
}

// DeferQueue leaves a queue that reads values as written, for a load that
// lacks the run's values or of a run that already holds its queue. The other
// fields resolve as usual.
func DeferQueue() LoadOption {
	return func(o *buildOpts) {
		o.Flags |= buildFlagDeferQueue
	}
}

// KeepActionWith makes each step written with action keep its with object
// as written in ir.Step.ActionWith.
func KeepActionWith() LoadOption {
	return func(o *buildOpts) {
		o.Flags |= buildFlagKeepActionWith
	}
}

// OnlyMetadata sets the flag to load only metadata.
func OnlyMetadata() LoadOption {
	return func(o *buildOpts) {
		o.Flags |= buildFlagOnlyMetadata
	}
}

// WithName sets the name of the DAG.
func WithName(name string) LoadOption {
	return func(o *buildOpts) {
		o.Name = name
	}
}

// WithQueue makes queue the run's queue in place of the DAG's queue field,
// which then is not resolved. An empty queue keeps the field.
func WithQueue(queue string) LoadOption {
	return func(o *buildOpts) {
		o.QueueOverride = strings.TrimSpace(queue)
	}
}

// WithDefaultName sets the entrypoint DAG name when the manifest omits it.
func WithDefaultName(name string) LoadOption {
	return func(o *buildOpts) {
		o.DefaultName = strings.TrimSpace(name)
	}
}

// WithDAGsDir sets the directory containing the ir.DAG files.
// This directory is used as the base path for resolving relative ir.DAG file paths.
// When a ir.DAG is loaded by name rather than absolute path, the system will look
// for the ir.DAG file in this directory. If not specified, the current working
// directory is used as the default.
func WithDAGsDir(dagsDir string) LoadOption {
	return func(o *buildOpts) {
		o.DAGsDir = dagsDir
	}
}

// WithAllowBuildErrors allows build errors to be ignored during ir.DAG loading.
// This is required for loading DAGs that may have errors in their definitions,
// such as missing steps or invalid configurations. When this option is set,
// the loader will return a ir.DAG with the errors included in the DAG's `BuildErrors` field,
// and will not fail the loading process.
func WithAllowBuildErrors() LoadOption {
	return func(o *buildOpts) {
		o.Flags |= buildFlagAllowBuildErrors
	}
}

// SkipSchemaValidation disables schema resolution/validation during build.
func SkipSchemaValidation() LoadOption {
	return func(o *buildOpts) {
		o.Flags |= buildFlagSkipSchemaValidation
	}
}

// WithoutSchemaFetch leaves unread a params schema that a path or a URL
// names, so the load reads no file and makes no request for it. Such params
// then take no value from the DAG, as when the schema declares none. It
// serves a load that reads only what the steps declare.
func WithoutSchemaFetch() LoadOption {
	return func(o *buildOpts) {
		o.Flags |= buildFlagNoSchemaFetch
	}
}

// SkipSkillRead keeps the names of a skills list and reads no skill folder:
// each skill holds its name only. It serves a load whose skills come from the
// DAG of a stored run, or that never runs the steps.
func SkipSkillRead() LoadOption {
	return func(o *buildOpts) {
		o.Flags |= buildFlagSkipSkillRead
	}
}

// WithSkills gives the skills that a run received, such as those that a
// dispatch carries. A skills list takes each skill it names from skills and
// reads no skill folder. A name that skills does not hold is a validation
// error. SkipSkillRead takes precedence.
func WithSkills(skills []ir.SkillEntry) LoadOption {
	return func(o *buildOpts) {
		o.Flags |= buildFlagGivenSkills
		o.Skills = skills
	}
}

// WithSkipBaseHandlers skips merging handlerOn from base config.
// This is used for sub-DAG runs to prevent handler inheritance from base config.
// Sub-DAGs should have their own handlers defined explicitly if needed.
func WithSkipBaseHandlers() LoadOption {
	return func(o *buildOpts) {
		o.Flags |= buildFlagSkipBaseHandlers
	}
}

// WithDefaultWorkingDir sets the default working directory for DAGs without explicit workingDir.
func WithDefaultWorkingDir(defaultWorkingDir string) LoadOption {
	return func(o *buildOpts) {
		dir := strings.TrimSpace(defaultWorkingDir)
		if dir == "" {
			return
		}
		o.DefaultWorkingDir = filepath.Clean(dir)
	}
}

// WithSourceFile sets the path the DAG was authored at. A definition executed
// from a temporary copy, such as a sub-workflow or a task dispatched to a
// worker, resolves its relative paths against this rather than against the
// copy.
func WithSourceFile(sourceFile string) LoadOption {
	return func(o *buildOpts) {
		o.SourceFile = strings.TrimSpace(sourceFile)
	}
}

// WithEntryFile sets the path that the loaded file has in its DAG directory,
// for a file that is loaded from where its symbolic links lead. It names the
// DAG in its workload identities while the links lead to the loaded file, and
// changes nothing else.
func WithEntryFile(entryFile string) LoadOption {
	return func(o *buildOpts) {
		o.EntryFile = entryFile
	}
}

// WithBuildEnvSnapshot provides transported build values and their resolution state.
func WithBuildEnvSnapshot(snapshot buildenv.Snapshot) LoadOption {
	return func(o *buildOpts) {
		o.BuildEnv = snapshot.Env
		o.RuntimeResolved = snapshot.RuntimeResolved
	}
}

// Load loads a Directed Acyclic Graph (ir.DAG) from a file path or name with the given options.
//
// The function handles different input formats:
//
// 1. Absolute paths:
//   - YAML files (.yaml/.yml): Processed with dynamic evaluation, including base configs,
//     parameters, and environment variables
//
// 2. Relative paths or filenames:
//   - Resolved against the DAGsDir specified in options
//   - If DAGsDir is not provided, the current working directory is used
//   - For YAML files, the extension is optional
//   - A name that resolves to a test file fails with ErrTestFile
//
// A test file given by path loads as a DAG, and when that fails, the error
// also wraps ErrTestFile.
//
// This approach provides a flexible way to load ir.DAG definitions from multiple sources
// while supporting customization through the LoadOptions.
func Load(ctx context.Context, nameOrPath string, opts ...LoadOption) (*ir.DAG, error) {
	if nameOrPath == "" {
		return nil, ErrNameOrPathRequired
	}
	bc := loadBuildContext(ctx, opts...)
	return loadDAG(bc, nameOrPath)
}

// LoadWithResult loads a DAG and returns transient value-reference notices produced by that load operation.
func LoadWithResult(ctx context.Context, nameOrPath string, opts ...LoadOption) (*LoadResult, error) {
	if nameOrPath == "" {
		return nil, ErrNameOrPathRequired
	}
	var collector cmnvalue.ValueReferenceNoticeCollector
	bc := loadBuildContext(ctx, opts...)
	bc.valueReferenceNotices = &collector
	dag, err := loadDAG(bc, nameOrPath)
	if err != nil {
		return nil, err
	}
	ReportValueReferenceNotices(dag, &collector)
	return &LoadResult{DAG: dag, ValueReferenceNotices: collector.Notices()}, nil
}

// LoadRunMetadata loads the current metadata of the DAG of a run whose saved
// DAG is snapshot: the DAG of the file the run came from, or that file's
// document of the local DAG the run ran. opts give the base configs and the
// DAG directory. It fails with ErrNameOrPathRequired when the run records no
// file.
func LoadRunMetadata(ctx context.Context, snapshot *ir.DAG, opts ...LoadOption) (*ir.DAG, error) {
	current, err := Load(ctx, snapshot.SourceFile, slices.Concat(opts, []LoadOption{OnlyMetadata(), WithoutEval(), SkipSchemaValidation()})...)
	if err != nil {
		return nil, err
	}
	if local, ok := current.LocalDAGs[snapshot.Name]; ok {
		return local, nil
	}
	return current, nil
}

func loadBuildContext(ctx context.Context, opts ...LoadOption) buildContext {
	return buildContext{
		ctx:  ctx,
		opts: newBuildOpts(opts...),
	}
}

// LoadYAML loads the ir.DAG from the given YAML data with the specified options.
func LoadYAML(ctx context.Context, data []byte, opts ...LoadOption) (*ir.DAG, error) {
	return loadYAMLWithOptsAndNotices(ctx, data, newBuildOpts(opts...), nil)
}

// LoadYAMLAt loads YAML content as authored at sourcePath, preserving
// file-relative loading semantics.
func LoadYAMLAt(ctx context.Context, data []byte, sourcePath string, opts ...LoadOption) (*ir.DAG, error) {
	if sourcePath == "" {
		return nil, ErrNameOrPathRequired
	}
	return loadDAGData(loadBuildContext(ctx, opts...).WithFile(sourcePath), data, sourcePath)
}

// LoadYAMLWithResult loads a DAG from YAML and returns transient value-reference notices produced by that load operation.
func LoadYAMLWithResult(ctx context.Context, data []byte, opts ...LoadOption) (*LoadResult, error) {
	var collector cmnvalue.ValueReferenceNoticeCollector
	dag, err := loadYAMLWithOptsAndNotices(ctx, data, newBuildOpts(opts...), &collector)
	if err != nil {
		return nil, err
	}
	ReportValueReferenceNotices(dag, &collector)
	return &LoadResult{DAG: dag, ValueReferenceNotices: collector.Notices()}, nil
}

func newBuildOpts(opts ...LoadOption) buildOpts {
	var options buildOpts
	for _, opt := range opts {
		opt(&options)
	}
	return options
}

func loadYAMLWithOptsAndNotices(
	ctx context.Context,
	data []byte,
	opts buildOpts,
	valueReferenceNotices *cmnvalue.ValueReferenceNoticeCollector,
) (*ir.DAG, error) {
	base, err := loadBaseDefinition(opts)
	if err != nil {
		return loadYAMLFailure(opts, err)
	}

	bc := buildContext{ctx: ctx, opts: opts}
	if valueReferenceNotices != nil {
		bc.valueReferenceNotices = valueReferenceNotices
	}
	dags, err := loadDAGsFromData(bc, data, "", base)
	if err != nil {
		return loadYAMLFailure(opts, err)
	}

	mainDAG, err := assembleLoadedDAGs(dags, fmt.Errorf("no DAGs found in YAML data"))
	if err != nil {
		return loadYAMLFailure(opts, err)
	}

	mainDAG.YamlData = data
	markConfiguredWorkingDirsExplicit(mainDAG)
	if err := validateBuildPathBase(mainDAG); err != nil {
		return loadYAMLFailure(opts, err)
	}

	return mainDAG, nil
}

func validateBuildPathBase(dag *ir.DAG) error {
	return validateBuildPathBaseFrom(dag, "")
}

func validateBuildPathBaseFrom(dag *ir.DAG, inheritedWorkingDir string) error {
	if dag == nil {
		return nil
	}
	effectiveWorkingDir := dag.WorkingDir
	if effectiveWorkingDir == "" {
		effectiveWorkingDir = inheritedWorkingDir
	}
	if dag.Type == ir.TypeBuild && hasRelativeBuildPath(dag) {
		if effectiveWorkingDir == "" {
			return ir.NewValidationError("working_dir", dag.WorkingDir,
				fmt.Errorf("relative build paths require an authored or caller-supplied working_dir"))
		}
		if dag.WorkingDir == "" {
			dag.WorkingDir = effectiveWorkingDir
		}
	}
	for _, localDAG := range dag.LocalDAGs {
		if err := validateBuildPathBaseFrom(localDAG, effectiveWorkingDir); err != nil {
			return err
		}
	}
	return nil
}

func hasRelativeBuildPath(dag *ir.DAG) bool {
	var visit func(ir.Step) bool
	visit = func(step ir.Step) bool {
		for _, input := range step.Inputs {
			if !filepath.IsAbs(input.Path) {
				return true
			}
		}
		for _, output := range step.Outputs {
			if output.Path != "" && !filepath.IsAbs(output.Path) {
				return true
			}
		}
		if step.Foreach != nil {
			if slices.ContainsFunc(step.Foreach.Steps, visit) {
				return true
			}
		}
		return false
	}
	if slices.ContainsFunc(dag.Steps, visit) {
		return true
	}
	for _, handler := range []*ir.Step{
		dag.HandlerOn.Init,
		dag.HandlerOn.Failure,
		dag.HandlerOn.Success,
		dag.HandlerOn.Abort,
		dag.HandlerOn.Exit,
		dag.HandlerOn.Wait,
	} {
		if handler != nil && visit(*handler) {
			return true
		}
	}
	return false
}

// loadYAMLFailure returns a placeholder DAG when YAML loading is allowed to fail.
func loadYAMLFailure(opts buildOpts, err error) (*ir.DAG, error) {
	if dag := buildLoadErrorDAG(opts, "", err); dag != nil {
		return dag, nil
	}
	return nil, ir.ErrorList{err}
}

// buildLoadErrorDAG creates a placeholder DAG when build errors are allowed.
func buildLoadErrorDAG(opts buildOpts, filePath string, err error) *ir.DAG {
	if !opts.Has(buildFlagAllowBuildErrors) {
		return nil
	}

	name := opts.Name
	if name == "" {
		name = opts.DefaultName
	}
	if name == "" {
		name = defaultName(filePath)
	}

	return &ir.DAG{
		Name:        name,
		Location:    filePath,
		SourceFile:  filePath,
		BuildErrors: []error{err},
	}
}

// loadDAG loads the ir.DAG from the given file.
func loadDAG(ctx buildContext, nameOrPath string) (*ir.DAG, error) {
	filePath, err := resolveYamlFilePath(ctx, nameOrPath)
	if err != nil {
		return nil, err
	}

	ctx = ctx.WithFile(filePath)
	data, err := fileutil.ReadFile(filePath)
	if err != nil {
		return loadDAGFailure(ctx, filePath, fmt.Errorf("failed to read file %q: %w", filePath, err))
	}
	dag, err := loadDAGData(ctx, data, filePath)
	// An explicit path loads as given, so a test file can reach here. When it
	// fails to load as a DAG, the error points at the command that runs it.
	if err != nil && IsTestFile(filePath) {
		return nil, fmt.Errorf("%s: %w: %w", filePath, ErrTestFile, err)
	}
	return dag, err
}

func loadDAGData(ctx buildContext, data []byte, filePath string) (*ir.DAG, error) {
	base, err := loadBaseDefinition(ctx.opts)
	if err != nil {
		return loadDAGFailure(ctx, filePath, err)
	}

	dags, err := loadDAGsFromData(ctx, data, filePath, base)
	if err != nil {
		return loadDAGFailure(ctx, filePath, err)
	}

	mainDAG, err := assembleLoadedDAGs(dags, fmt.Errorf("no DAGs found in file %q", filePath))
	if err != nil {
		return loadDAGFailure(ctx, filePath, err)
	}

	ir.InitializeDefaults(mainDAG)
	applyWorkingDirFallback(mainDAG, filePath)

	return mainDAG, nil
}

// loadDAGFailure returns a placeholder DAG when file loading is allowed to fail.
func loadDAGFailure(ctx buildContext, filePath string, err error) (*ir.DAG, error) {
	if dag := buildLoadErrorDAG(ctx.opts, filePath, err); dag != nil {
		return dag, nil
	}
	return nil, err
}

// assembleLoadedDAGs returns the first DAG and attaches later documents as locals.
func assembleLoadedDAGs(dags []*ir.DAG, emptyErr error) (*ir.DAG, error) {
	if len(dags) == 0 {
		return nil, emptyErr
	}

	mainDAG := dags[0]
	if err := attachLocalDAGs(mainDAG, dags[1:]); err != nil {
		return nil, err
	}
	// Warnings about the shared base config are identical in every document.
	for _, localDAG := range dags[1:] {
		for _, warning := range localDAG.BuildWarnings {
			if !slices.Contains(mainDAG.BuildWarnings, warning) {
				mainDAG.BuildWarnings = append(mainDAG.BuildWarnings, warning)
			}
		}
	}

	return mainDAG, nil
}

// attachLocalDAGs registers secondary documents as named local DAGs. A local
// DAG runs only within a run of the main DAG, which disabled: true already
// refuses, so a local DAG is never disabled by itself, whatever the base
// config gave it.
func attachLocalDAGs(mainDAG *ir.DAG, localDAGs []*ir.DAG) error {
	if len(localDAGs) == 0 {
		return nil
	}

	mainDAG.LocalDAGs = make(map[string]*ir.DAG, len(localDAGs))
	for i, dag := range localDAGs {
		index := i + 1
		if dag.Name == "" {
			return fmt.Errorf("child ir.DAG at index %d must have a name", index)
		}
		dag.Disabled = false
		mainDAG.LocalDAGs[dag.Name] = dag
	}
	return nil
}

// applyWorkingDirFallback marks configured working directories as explicit,
// then defaults the DAG working directory to the manifest's directory when the
// manifest omits one. filePath must be non-empty.
func applyWorkingDirFallback(dag *ir.DAG, filePath string) {
	markConfiguredWorkingDirsExplicit(dag)

	if dag.WorkingDir != "" {
		return
	}

	dag.WorkingDir = filepath.Dir(filePath)
}

// markConfiguredWorkingDirsExplicit preserves configured working directories
// without synthesizing fallback values for YAML-only loads.
func markConfiguredWorkingDirsExplicit(dag *ir.DAG) {
	if dag == nil {
		return
	}
	if dag.WorkingDir != "" {
		dag.WorkingDirExplicit = true
	}
	for _, localDAG := range dag.LocalDAGs {
		markConfiguredWorkingDirsExplicit(localDAG)
	}
}

type dagDocument struct {
	index int
	data  map[string]any
}

// loadDAGsFromData builds DAGs from every non-empty YAML document in the input.
func loadDAGsFromData(ctx buildContext, data []byte, filePath string, base *baseDefinition) ([]*ir.DAG, error) {
	docs, err := decodeDocuments(data)
	if err != nil {
		return nil, err
	}

	fileBase := base
	fileWorkspace := ""
	if len(docs) > 0 {
		fileWorkspace = workspaceNameFromDocument(docs[0].data)
		fileBase, err = loadEffectiveBaseDefinition(ctx.opts, docs[0].data, base)
		if err != nil {
			return nil, documentError(docs, docs[0].index, err)
		}
	}

	ctx.skillLoads = &skillLoads{}
	// The files of the local DAGs go to the worker with those of the first.
	ctx.sendsFiles = fileBase != nil && sendsFiles(fileBase.source.values) ||
		slices.ContainsFunc(docs, func(doc dagDocument) bool { return sendsFiles(doc.data) })
	dags := make([]*ir.DAG, 0, len(docs))
	for _, doc := range docs {
		docBase := fileBase
		baseWorkspace := fileWorkspace
		if name := workspaceNameFromDocument(doc.data); doc.index != 0 && name != "" {
			baseWorkspace = name
			docBase, err = loadEffectiveBaseDefinition(ctx.opts, doc.data, base)
			if err != nil {
				return nil, documentError(docs, doc.index, err)
			}
		}

		dag, err := processDAGDocument(buildDocumentContext(ctx, doc.index), doc.data, docBase, filePath, data)
		if err == nil && ctx.opts.Has(buildFlagGivenSkills) && !ctx.opts.Has(buildFlagSkipSkillRead) {
			err = checkGivenSkills(dag, ctx.opts.Skills)
		}
		if err != nil {
			return nil, documentError(docs, doc.index, err)
		}
		dag.BaseConfigWorkspace = &baseWorkspace
		dags = append(dags, dag)
	}
	if err := validateUniqueNames(dags); err != nil {
		return nil, err
	}
	setIdentityWorkspace(dags)
	setIdentityFile(ctx, dags, filePath)
	for _, dag := range dags {
		dag.BuildWarnings = append(dag.BuildWarnings, ctx.skillLoads.warningList()...)
	}
	return dags, nil
}

// documentError returns the error of the document at index. In a file of
// several documents it names the document; in a file of one it is err.
func documentError(docs []dagDocument, index int, err error) error {
	if len(docs) == 1 {
		return err
	}
	return fmt.Errorf("failed to process document %d: %w", index, err)
}

// decodeDocuments splits a YAML stream into non-empty manifest documents.
func decodeDocuments(data []byte) ([]dagDocument, error) {
	data = yamlutil.ClearEmptyDocumentSeparators(yamlutil.TrimByteOrderMark(data))
	file, err := parser.ParseBytes(data, 0)
	if err != nil {
		return nil, err
	}
	if file == nil {
		return nil, nil
	}

	decoder := newManifestDecoder()
	docs := make([]dagDocument, 0, 1)
	if len(file.Docs) == 1 {
		doc, err := decoder.Unmarshal(data)
		if err != nil {
			return nil, fmt.Errorf("failed to decode document 0: %w", err)
		}
		if len(doc) == 0 {
			return docs, nil
		}
		return append(docs, dagDocument{index: 0, data: doc}), nil
	}

	for index, docNode := range file.Docs {
		if docNode == nil || docNode.Body == nil {
			continue
		}
		docData, err := docNode.MarshalYAML()
		if err != nil {
			return nil, fmt.Errorf("failed to marshal document %d: %w", index, err)
		}
		doc, err := decoder.Unmarshal(docData)
		if err != nil {
			return nil, fmt.Errorf("failed to decode document %d: %w", index, err)
		}
		if len(doc) == 0 {
			continue
		}
		docs = append(docs, dagDocument{index: len(docs), data: doc})
	}
	return docs, nil
}

// Documents returns the non-empty documents of a DAG file as values, in
// order: the DAG, then the local sub-DAGs that the file defines.
func Documents(data []byte) ([]map[string]any, error) {
	docs, err := decodeDocuments(data)
	if err != nil {
		return nil, err
	}
	values := make([]map[string]any, 0, len(docs))
	for _, doc := range docs {
		values = append(values, doc.data)
	}
	return values, nil
}

// loadBaseDefinition loads and decodes the optional base manifest.
func loadBaseDefinition(opts buildOpts) (*baseDefinition, error) {
	source, description, err := readBaseDefinitionData(opts)
	if err != nil {
		return nil, &baseConfigError{err}
	}
	base, err := source.decode(description)
	if err != nil {
		return nil, &baseConfigError{err}
	}
	return base, nil
}

// readBaseDefinitionData returns the source and label for the base manifest.
func readBaseDefinitionData(opts buildOpts) (*baseConfigSource, string, error) {
	if len(opts.BaseConfigContent) > 0 {
		return parseBaseConfig(opts.BaseConfigContent), "embedded base config", nil
	}
	if opts.Base != "" {
		source, err := baseConfigFiles.load(opts.Base, fileutil.ReadFile)
		switch {
		case err == nil:
			return source, "base config", nil
		case !errors.Is(err, os.ErrNotExist):
			return nil, "", fmt.Errorf("failed to read base config: %w", err)
		}
	}
	return readBaseFallback(opts.BaseFallback)
}

// readBaseFallback returns the base config that files make, each merged
// over the one before it, or nil when none exists.
func readBaseFallback(files []string) (*baseConfigSource, string, error) {
	var merged *baseConfigSource
	for _, file := range files {
		source, err := baseConfigFiles.load(file, fileutil.ReadFile)
		switch {
		case errors.Is(err, os.ErrNotExist):
			continue
		case err != nil:
			return nil, "", fmt.Errorf("failed to read base config %s: %w", file, err)
		case source.err != nil:
			return nil, "", fmt.Errorf("failed to unmarshal base config %s: %w", file, source.err)
		case merged == nil:
			merged = source
			continue
		}
		values, err := mergeDefinitionMaps(merged.values, source.values)
		if err != nil {
			return nil, "", err
		}
		raw, err := marshalDefinitionYAML(values)
		if err != nil {
			return nil, "", fmt.Errorf("failed to marshal merged base config: %w", err)
		}
		merged = &baseConfigSource{raw: raw, values: values}
	}
	if merged == nil {
		return nil, "", nil
	}
	return merged, "base config", nil
}

// processDAGDocument processes a single DAG document from the YAML file.
func processDAGDocument(
	ctx buildContext,
	doc map[string]any,
	base *baseDefinition,
	filePath string,
	fullData []byte,
) (*ir.DAG, error) {
	spec, err := decode(doc)
	if err != nil {
		return nil, err
	}

	var baseDef *dag
	if base != nil {
		baseDef = base.definition
	}
	docCtx, _, err := prepareDocumentContext(ctx, baseDef, spec)
	if err != nil {
		return nil, err
	}

	if shouldInheritType(doc, baseDef, spec) {
		spec.Type = baseDef.Type
	}

	dag, err := spec.build(docCtx)
	if err != nil {
		return nil, err
	}
	if base != nil {
		dag.BaseConfigData = slices.Clone(base.source.raw)
	}
	applyHistoryRetentionOverride(dag, spec.HistRetentionDays != nil, spec.HistRetentionRuns != nil)

	dag.Location = filePath
	dag.SourceFile = filePath
	dag.YamlData, err = documentYAML(ctx.index, doc, fullData)
	if err != nil {
		return nil, err
	}
	return dag, nil
}

// loadEffectiveBaseDefinition returns the base definition that applies to a document.
// Embedded base configs are already effective for distributed workers, so local
// workspace config files are only considered when loading from filesystem state.
func loadEffectiveBaseDefinition(opts buildOpts, doc map[string]any, base *baseDefinition) (*baseDefinition, error) {
	override, err := readWorkspaceBaseDefinitionData(opts, doc)
	if err != nil {
		return nil, &baseConfigError{err}
	}
	if override == nil || len(override.raw) == 0 {
		return base, nil
	}
	merged, err := mergeBaseDefinitionData(base, override)
	if err != nil {
		return nil, &baseConfigError{err}
	}
	return merged, nil
}

// readWorkspaceBaseDefinitionData returns the base source for a named workspace DAG.
func readWorkspaceBaseDefinitionData(opts buildOpts, doc map[string]any) (*baseConfigSource, error) {
	if opts.WorkspaceBaseConfigDir == "" || len(opts.BaseConfigContent) > 0 {
		return nil, nil
	}

	workspaceName := workspaceNameFromDocument(doc)
	if workspaceName == "" {
		return nil, nil
	}

	source, err := baseConfigFiles.load(filepath.Join(opts.WorkspaceBaseConfigDir, workspaceName, workspace.BaseConfigFileName), fileutil.ReadFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to read workspace base config %q: %w", workspaceName, err)
	}
	return source, nil
}

func workspaceNameFromDocument(doc map[string]any) string {
	for _, key := range []string{"labels", "tags"} {
		labels, ok := labelsValueFromRaw(doc[key])
		if !ok {
			continue
		}

		var workspaceName string
		for _, entry := range labels.Entries() {
			labelKey := strings.ToLower(strings.TrimSpace(entry.Key()))
			if labelKey != "workspace" {
				continue
			}

			value := strings.TrimSpace(entry.Value())
			if err := workspace.ValidateName(value); err != nil {
				return ""
			}
			if workspaceName != "" && !strings.EqualFold(workspaceName, value) {
				return ""
			}
			workspaceName = value
		}
		if workspaceName != "" {
			return workspaceName
		}
	}
	return ""
}

func labelsValueFromRaw(raw any) (types.LabelsValue, bool) {
	if raw == nil {
		return types.LabelsValue{}, false
	}

	data, err := marshalDefinitionYAML(raw)
	if err != nil {
		return types.LabelsValue{}, false
	}

	var labels types.LabelsValue
	if err := yaml.Unmarshal(data, &labels); err != nil {
		return types.LabelsValue{}, false
	}
	if labels.IsZero() {
		return types.LabelsValue{}, false
	}
	return labels, true
}

func mergeBaseDefinitionData(base *baseDefinition, override *baseConfigSource) (*baseDefinition, error) {
	if base == nil {
		return override.decode("workspace base config")
	}
	if override.err != nil {
		return nil, fmt.Errorf("failed to unmarshal workspace base config: %w", override.err)
	}

	mergedMap, err := mergeDefinitionMaps(base.source.values, override.values)
	if err != nil {
		return nil, err
	}
	def, err := decode(mergedMap)
	if err != nil {
		return nil, fmt.Errorf("failed to decode merged base config: %w", err)
	}
	mergedRaw, err := marshalDefinitionYAML(mergedMap)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal merged base config: %w", err)
	}
	return &baseDefinition{
		definition: def,
		source:     &baseConfigSource{raw: mergedRaw, values: mergedMap},
	}, nil
}

// mergeDefinitionMaps merges the raw base config override over base. Maps
// merge key by key, but for the few keys whose values belong together.
func mergeDefinitionMaps(base, override map[string]any) (map[string]any, error) {
	merged, err := mergeDefinitionValues(base, override)
	if err != nil {
		return nil, err
	}
	replaceMergedIdentities(merged, override)
	return merged, nil
}

func mergeDefinitionValues(base, override map[string]any) (map[string]any, error) {
	merged := cloneMap(base)
	if merged == nil {
		merged = make(map[string]any, len(override))
	}
	for key, overrideValue := range override {
		baseValue, ok := merged[key]
		if key == "env" {
			mergedEnv, err := mergeBaseEnvRaw(baseValue, overrideValue)
			if err != nil {
				return nil, err
			}
			merged[key] = mergedEnv
			continue
		}

		baseMap, baseIsMap := baseValue.(map[string]any)
		overrideMap, overrideIsMap := overrideValue.(map[string]any)
		if key == "smtp" && ok && baseIsMap && overrideIsMap &&
			(smtpMapUsesToken(baseMap) || smtpMapUsesToken(overrideMap)) {
			merged[key] = cloneAny(overrideValue)
			continue
		}
		if key == "mail_accounts" && ok && baseIsMap && overrideIsMap {
			merged[key] = mergeMailAccountMaps(baseMap, overrideMap)
			continue
		}
		if key == "ssh" && ok && baseIsMap && overrideIsMap {
			merged[key] = mergeSSHMaps(baseMap, overrideMap)
			continue
		}
		if ok && baseIsMap && overrideIsMap {
			mergedNested, err := mergeDefinitionValues(baseMap, overrideMap)
			if err != nil {
				return nil, err
			}
			merged[key] = mergedNested
			continue
		}
		merged[key] = cloneAny(overrideValue)
	}
	return merged, nil
}

// mergeMailAccountMaps replaces each base account whose address matches an
// override entry, comparing addresses case-insensitively.
func mergeMailAccountMaps(base, override map[string]any) map[string]any {
	merged := cloneMap(base)
	for overrideKey, account := range override {
		for baseKey := range merged {
			if mailAccountKey(baseKey) == mailAccountKey(overrideKey) {
				delete(merged, baseKey)
			}
		}
		merged[overrideKey] = cloneAny(account)
	}
	return merged
}

func mailAccountKey(address string) string {
	return strings.ToLower(strings.TrimSpace(address))
}

// smtpMapUsesToken reports whether an smtp map signs in with an OAuth
// token, from an oauth block or a connection.
func smtpMapUsesToken(value map[string]any) bool {
	oauth, ok := value["oauth"]
	connection, named := value["connection"]
	return (ok && oauth != nil) || (named && connection != nil)
}

func mergeBaseEnvRaw(base, override any) (any, error) {
	switch {
	case base == nil:
		return cloneAny(override), nil
	case override == nil:
		return cloneAny(base), nil
	}

	baseEnv, err := decodeViaYAML[types.EnvValue](base)
	if err != nil {
		return nil, fmt.Errorf("invalid base config env: %w", err)
	}
	overrideEnv, err := decodeViaYAML[types.EnvValue](override)
	if err != nil {
		return nil, fmt.Errorf("invalid workspace base config env: %w", err)
	}

	combined := overrideEnv.Prepend(baseEnv)
	return envValueToRaw(combined), nil
}

// buildDocumentContext applies per-document overrides for multi-DAG files.
func buildDocumentContext(ctx buildContext, index int) buildContext {
	ctx.index = index
	if index == 0 {
		return ctx
	}

	// The caller's params and the run's values belong to the first document,
	// the DAG the run starts.
	opts := ctx.opts
	opts.Parameters = ""
	opts.ParametersList = nil
	opts.Flags &^= buildFlagValidateRuntimeParams | buildFlagRunValues
	opts.RunDates = nil
	opts.RunContext = cmnvalue.BuiltinContext{}
	return ctx.WithOpts(opts)
}

// prepareDocumentContext builds the inherited context and destination DAG.
func prepareDocumentContext(ctx buildContext, baseDef, spec *dag) (buildContext, *ir.DAG, error) {
	customStepTypes, err := buildCustomStepActionRegistry(
		stepTypesOf(baseDef),
		stepTypesOf(spec),
		actionsOf(baseDef),
		actionsOf(spec),
	)
	if err != nil {
		return ctx, nil, err
	}
	ctx = ctx.WithCustomStepTypes(customStepTypes)
	if ctx.index == 0 && placementReadsValues(ctx, spec, baseDef) {
		opts := ctx.opts
		opts.Flags |= buildFlagEvalPlacement
		ctx = ctx.WithOpts(opts)
	}

	if baseDef == nil {
		return ctx, new(ir.DAG), nil
	}

	baseDAG, baseDefaults, err := buildDocumentBase(ctx, baseDef)
	if err != nil {
		return ctx, nil, &baseConfigError{err}
	}
	ctx.baseDAG = baseDAG
	ctx.baseEnv = baseDef.Env
	ctx.baseDefaults = baseDefaults
	return ctx, baseDAG, nil
}

// buildDocumentBase builds the reusable base DAG and decoded defaults.
func buildDocumentBase(ctx buildContext, baseDef *dag) (*ir.DAG, *defaults, error) {
	baseDAG, err := buildBaseDAG(ctx, baseDef)
	if err != nil {
		return nil, nil, err
	}
	if ctx.opts.Has(buildFlagOnlyMetadata) {
		return baseDAG, nil, nil
	}

	baseDefaults, err := decodeDefaults(baseDef.Defaults)
	if err != nil {
		return nil, nil, err
	}

	return baseDAG, baseDefaults, nil
}

// documentYAML returns the YAML payload stored for a specific document.
func documentYAML(index int, doc map[string]any, fullData []byte) ([]byte, error) {
	if index == 0 {
		return fullData, nil
	}
	return marshalDefinitionYAML(doc)
}

// buildBaseDAG builds a new base DAG from the base definition.
func buildBaseDAG(ctx buildContext, baseDef *dag) (*ir.DAG, error) {
	if err := validateBaseRestartPolicy(baseDef); err != nil {
		return nil, fmt.Errorf("failed to build base ir.DAG: %w", err)
	}

	buildOpts := ctx.opts
	buildOpts.Parameters = ""
	buildOpts.ParametersList = nil
	buildOpts.QueueOverride = ""
	buildOpts.Flags |= buildFlagDeferWorkerSelector | buildFlagDeferQueue | buildFlagBaseDefinition

	customStepTypes, err := buildCustomStepActionRegistry(stepTypesOf(baseDef), nil, actionsOf(baseDef), nil)
	if err != nil {
		return nil, err
	}

	baseDAG, err := baseDef.build(ctx.WithOpts(buildOpts).WithCustomStepTypes(customStepTypes))
	if err != nil {
		return nil, fmt.Errorf("failed to build base ir.DAG: %w", err)
	}

	// Skip handlers from base config for sub-DAG runs to prevent inheritance.
	// Sub-DAGs should define their own handlers explicitly if needed.
	if ctx.opts.Has(buildFlagSkipBaseHandlers) {
		baseDAG.HandlerOn = ir.HandlerOn{}
	}

	return baseDAG, nil
}

// stepTypesOf returns the deprecated legacy step_types declarations for a manifest.
func stepTypesOf(d *dag) map[string]customStepTypeSpec {
	if d == nil {
		return nil
	}
	return d.StepTypes
}

// actionsOf returns the custom action declarations for a manifest.
func actionsOf(d *dag) map[string]customStepTypeSpec {
	if d == nil {
		return nil
	}
	return d.Actions
}

// shouldInheritType reports whether a document should reuse the base DAG type.
func shouldInheritType(doc map[string]any, baseDef, spec *dag) bool {
	if baseDef == nil || spec == nil {
		return false
	}
	if _, exists := doc["type"]; exists {
		return false
	}
	return strings.TrimSpace(baseDef.Type) != ""
}

// validateUniqueNames ensures all DAGs in a multi-DAG file have unique names.
func validateUniqueNames(dags []*ir.DAG) error {
	if len(dags) < 2 {
		return nil
	}

	names := make(map[string]struct{}, len(dags))
	if dags[0].Name != "" {
		names[dags[0].Name] = struct{}{}
	}
	for i, dag := range dags[1:] {
		index := i + 1
		if dag.Name == "" {
			return fmt.Errorf("DAG at index %d must have a name in multi-DAG file", index)
		}
		if _, exists := names[dag.Name]; exists {
			return fmt.Errorf("duplicate DAG name %q found", dag.Name)
		}
		names[dag.Name] = struct{}{}
	}
	return nil
}

// defaultName returns the default name for the given file.
// The default name is the filename without the extension.
func defaultName(file string) string {
	if file == "" {
		return ""
	}
	return strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
}

// resolveYamlFilePath resolves the YAML file path.
// If the file name does not have an extension, it appends ".yaml".
func resolveYamlFilePath(ctx buildContext, file string) (string, error) {
	return ResolveDAGFile(file, ctx.opts.DAGsDir)
}

// ResolveDAGFile returns the absolute path of the file that Load reads for
// file, a DAG file path or name, with dagsDir as its DAGs directory.
func ResolveDAGFile(file, dagsDir string) (string, error) {
	file = strings.TrimSpace(file)
	if file == "" {
		return "", errors.New("file path is required")
	}

	file, err := expandHomeDir(file)
	if err != nil {
		return "", err
	}

	if filepath.IsAbs(file) {
		return file, nil
	}

	if absFile, err := filepath.Abs(file); err == nil && fileutil.FileExists(absFile) {
		return absFile, nil
	}

	if dagsDir != "" {
		file = filepath.Join(dagsDir, file)
	}

	file = fileutil.EnsureYAMLExtension(file)
	// A name lookup never yields a test file, even one written as a DAG.
	if IsTestFile(file) {
		return "", fmt.Errorf("%s: %w", file, ErrTestFile)
	}

	return filepath.Abs(file)
}

// expandHomeDir expands a leading tilde when the caller used a home-relative path.
// It reports an error when the home directory cannot be determined, so that a
// home-relative path is never silently resolved against another directory.
func expandHomeDir(file string) (string, error) {
	if file != "~" && !strings.HasPrefix(file, "~/") && !strings.HasPrefix(file, `~\`) {
		return file, nil
	}

	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to expand %q: %w", file, err)
	}
	return strings.Replace(file, "~", homeDir, 1), nil
}

type mergeTransformer struct{}

var _ mergo.Transformers = (*mergeTransformer)(nil)

// Transformer customizes merge behavior for fields that need non-default semantics.
func (*mergeTransformer) Transformer(
	typ reflect.Type,
) func(dst, src reflect.Value) error {
	// mergo does not override a value with zero value for a pointer.
	if typ == reflect.TypeFor[ir.MailOn]() {
		// We need to explicitly override the value for a pointer with a zero
		// value.
		return func(dst, src reflect.Value) error {
			if dst.CanSet() {
				dst.Set(src)
			}

			return nil
		}
	}

	if typ == reflect.TypeFor[ir.DAGRetryPolicy]() {
		// DAG retry policies are configured as a single root object. Replace the
		// inherited policy wholesale so limit: 0 can intentionally disable retries.
		return func(dst, src reflect.Value) error {
			if dst.CanSet() {
				dst.Set(src)
			}

			return nil
		}
	}

	if typ == reflect.TypeFor[ir.WebhookConfig]() {
		// Webhook forwarding config is a single DAG-level object. Replace the
		// inherited object wholesale so child DAGs can override or clear the
		// header allowlist deterministically.
		return func(dst, src reflect.Value) error {
			if dst.CanSet() {
				dst.Set(src)
			}

			return nil
		}
	}

	if typ == reflect.TypeFor[ir.KubernetesConfig]() {
		return func(dst, src reflect.Value) error {
			if !dst.CanSet() || !src.IsValid() || src.IsNil() {
				return nil
			}

			srcCfg := src.Interface().(ir.KubernetesConfig)
			if len(srcCfg) == 0 {
				dst.Set(reflect.ValueOf(ir.KubernetesConfig{}))
				return nil
			}

			var dstCfg map[string]any
			if !dst.IsNil() {
				dstCfg = map[string]any(dst.Interface().(ir.KubernetesConfig))
			}

			merged := mergeKubernetesConfigMaps(dstCfg, map[string]any(srcCfg))
			dst.Set(reflect.ValueOf(ir.KubernetesConfig(merged)))
			return nil
		}
	}

	if typ == reflect.TypeFor[ir.MailAccounts]() {
		return func(dst, src reflect.Value) error {
			if !dst.CanSet() || !src.IsValid() || src.IsNil() {
				return nil
			}
			merged := ir.MailAccounts{}
			if !dst.IsNil() {
				merged = dst.Interface().(ir.MailAccounts).Clone()
			}
			for address, account := range src.Interface().(ir.MailAccounts) {
				merged[address] = account.Clone()
			}
			dst.Set(reflect.ValueOf(merged))
			return nil
		}
	}

	if typ == reflect.TypeFor[ir.HarnessDefinitions]() {
		return func(dst, src reflect.Value) error {
			if !dst.CanSet() || !src.IsValid() || src.IsNil() {
				return nil
			}

			srcDefs := src.Interface().(ir.HarnessDefinitions)
			if len(srcDefs) == 0 {
				return nil
			}

			cloneDef := ir.CloneHarnessDefinition

			cloneDefs := func(defs ir.HarnessDefinitions) ir.HarnessDefinitions {
				if defs == nil {
					return nil
				}
				cloned := make(ir.HarnessDefinitions, len(defs))
				for name, def := range defs {
					cloned[name] = cloneDef(def)
				}
				return cloned
			}

			var merged ir.HarnessDefinitions
			if !dst.IsNil() {
				merged = cloneDefs(dst.Interface().(ir.HarnessDefinitions))
			} else {
				merged = make(ir.HarnessDefinitions)
			}

			for name, def := range srcDefs {
				if def == nil {
					delete(merged, name)
					continue
				}
				merged[name] = cloneDef(def)
			}

			if len(merged) == 0 {
				dst.Set(reflect.Zero(typ))
				return nil
			}

			dst.Set(reflect.ValueOf(merged))
			return nil
		}
	}

	// Handle []string fields (like Env) by appending instead of replacing
	if typ == reflect.TypeFor[[]string]() {
		return func(dst, src reflect.Value) error {
			if !dst.CanSet() || src.Len() == 0 {
				return nil
			}

			// Append src values to dst
			result := reflect.AppendSlice(dst, src)
			dst.Set(result)

			return nil
		}
	}

	return nil
}

// unmarshalData unmarshals the data into a map.
func unmarshalData(data []byte) (map[string]any, error) {
	return newManifestDecoder().Unmarshal(data)
}

// decode decodes the configuration map into a manifest.
func decode(cm map[string]any) (*dag, error) {
	return newManifestDecoder().Decode(cm)
}

// extractRawHandlerOn copies raw handler definitions for later processing.
func extractRawHandlerOn(cm map[string]any) map[string]map[string]any {
	rawHandlers, ok := cm["handler_on"].(map[string]any)
	if !ok || len(rawHandlers) == 0 {
		return nil
	}

	cloned := make(map[string]map[string]any, len(rawHandlers))
	for key, value := range rawHandlers {
		rawStep, ok := value.(map[string]any)
		if !ok {
			continue
		}
		cloned[key] = cloneMap(rawStep)
	}
	if len(cloned) == 0 {
		return nil
	}
	return cloned
}

// extractRawDefaults copies raw defaults from the decoded manifest map.
func extractRawDefaults(cm map[string]any) map[string]any {
	rawDefaults, ok := cm["defaults"].(map[string]any)
	if !ok || len(rawDefaults) == 0 {
		return nil
	}
	return cloneMap(rawDefaults)
}

// typedUnionDecodeHook returns a decode hook for the package typed union
// types. It converts raw map[string]any values to the appropriate typed values.
func typedUnionDecodeHook() mapstructure.DecodeHookFunc {
	return func(_ reflect.Type, to reflect.Type, data any) (any, error) {
		if to == reflect.TypeFor[toolsConfig]() {
			return decodeViaYAML[toolsConfig](data)
		}
		if to == reflect.TypeFor[*toolsConfig]() {
			if data == nil {
				return nil, nil
			}
			result, err := decodeViaYAML[toolsConfig](data)
			if err != nil {
				return nil, err
			}
			return &result, nil
		}
		if to == reflect.TypeFor[toolPackage]() {
			return decodeViaYAML[toolPackage](data)
		}
		// Handle types.ShellValue
		if to == reflect.TypeFor[types.ShellValue]() {
			return decodeViaYAML[types.ShellValue](data)
		}
		// Handle types.StringOrArray
		if to == reflect.TypeFor[types.StringOrArray]() {
			return decodeViaYAML[types.StringOrArray](data)
		}
		// Handle types.ScheduleValue
		if to == reflect.TypeFor[types.ScheduleValue]() {
			return decodeViaYAML[types.ScheduleValue](data)
		}
		// Handle types.EnvValue
		if to == reflect.TypeFor[types.EnvValue]() {
			return decodeViaYAML[types.EnvValue](data)
		}
		// Handle types.ContinueOnValue
		if to == reflect.TypeFor[types.ContinueOnValue]() {
			return decodeViaYAML[types.ContinueOnValue](data)
		}
		// Handle types.FailOnValue
		if to == reflect.TypeFor[types.FailOnValue]() {
			return decodeViaYAML[types.FailOnValue](data)
		}
		// Handle types.PortValue
		if to == reflect.TypeFor[types.PortValue]() {
			return decodeViaYAML[types.PortValue](data)
		}
		// Handle types.LogOutputValue
		if to == reflect.TypeFor[types.LogOutputValue]() {
			return decodeViaYAML[types.LogOutputValue](data)
		}
		// Handle types.ModelValue
		if to == reflect.TypeFor[types.ModelValue]() {
			return decodeViaYAML[types.ModelValue](data)
		}
		// Handle types.LabelsValue
		if to == reflect.TypeFor[types.LabelsValue]() {
			return decodeViaYAML[types.LabelsValue](data)
		}
		// Handle types.RepeatMode
		if to == reflect.TypeFor[types.RepeatMode]() {
			return decodeViaYAML[types.RepeatMode](data)
		}
		// Handle types.IntOrDynamic
		if to == reflect.TypeFor[types.IntOrDynamic]() {
			return decodeViaYAML[types.IntOrDynamic](data)
		}
		// Handle types.BackoffValue
		if to == reflect.TypeFor[types.BackoffValue]() {
			return decodeViaYAML[types.BackoffValue](data)
		}
		// Handle types.PassEnvValue
		if to == reflect.TypeFor[types.PassEnvValue]() {
			return decodeViaYAML[types.PassEnvValue](data)
		}
		return data, nil
	}
}

// decodeViaYAML converts data to YAML and unmarshals it to the target type.
// This allows the custom UnmarshalYAML methods to be used.
func decodeViaYAML[T any](data any) (T, error) {
	var result T
	if data == nil {
		return result, nil
	}
	// Convert the data to YAML bytes
	yamlBytes, err := marshalDefinitionYAML(data)
	if err != nil {
		return result, fmt.Errorf("failed to marshal to YAML: %w", err)
	}
	// Unmarshal using the custom UnmarshalYAML method
	if err := yaml.Unmarshal(yamlBytes, &result); err != nil {
		return result, fmt.Errorf("failed to unmarshal from YAML: %w", err)
	}
	return result, nil
}

// marshalDefinitionYAML encodes definition values that are decoded again later.
// The default encoder writes some floats with an exponent and no decimal point
// (1e-05), which the decoder reads back as a string, so floats are written in
// decimal form. It also loses characters of some strings, which are written in
// double quotes.
func marshalDefinitionYAML(value any) ([]byte, error) {
	return yaml.MarshalWithOptions(quoteFragileStrings(value), yaml.CustomMarshaler(func(v float64) ([]byte, error) {
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return yaml.Marshal(v)
		}
		text := strconv.FormatFloat(v, 'f', -1, 64)
		if !strings.Contains(text, ".") {
			text += ".0" // keep it a float
		}
		return []byte(text), nil
	}), yaml.CustomMarshaler(func(v quotedString) ([]byte, error) {
		return []byte(strconv.Quote(string(v))), nil
	}))
}

// quotedString is a string to write in double quotes, with its special
// characters escaped.
type quotedString string

// quoteFragileStrings returns value, a tree of maps and lists, with each
// string that the YAML library writes in a form it reads back as another
// string, such as one with a tab, made a quotedString.
func quoteFragileStrings(value any) any {
	switch v := value.(type) {
	case map[string]any:
		if len(v) == 0 {
			return value
		}
		quoted := make(map[string]any, len(v))
		for key, item := range v {
			quoted[key] = quoteFragileStrings(item)
		}
		return quoted
	case []any:
		if len(v) == 0 {
			return value
		}
		quoted := make([]any, len(v))
		for i, item := range v {
			quoted[i] = quoteFragileStrings(item)
		}
		return quoted
	case string:
		if isFragileString(v) {
			return quotedString(v)
		}
	}
	return value
}

func isFragileString(s string) bool {
	if strings.HasPrefix(s, "? ") {
		return true
	}
	block := strings.Contains(s, "\n")
	if block {
		// A block takes its indent from its first line, and loses the blanks
		// of a last line that holds nothing else.
		_, lastLines, _ := strings.Cut(s[len(strings.TrimRight(s, " \t\n")):], "\n")
		if strings.ContainsAny(s[:1], " \t\n") || strings.ContainsAny(lastLines, " \t") {
			return true
		}
	}
	return strings.ContainsFunc(s, func(r rune) bool {
		switch r {
		case '\n', ' ':
			return false
		case '\t':
			return !block
		default:
			return unicode.IsControl(r) || unicode.IsSpace(r)
		}
	})
}

// merge merges the source ir.DAG into the destination DAG.
func merge(dst, src *ir.DAG) error {
	return mergo.Merge(dst, src, mergo.WithOverride,
		mergo.WithTransformers(&mergeTransformer{}))
}
