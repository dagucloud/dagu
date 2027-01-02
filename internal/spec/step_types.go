// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	gotemplate "text/template"

	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/templatefuncs"
	"github.com/dagucloud/dagu/v3/internal/executor/registry"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/spec/types"
	"github.com/goccy/go-yaml"
	"github.com/google/jsonschema-go/jsonschema"
)

type customStepTypeSpec struct {
	Type         string         `yaml:"type,omitempty"`
	Description  string         `yaml:"description,omitempty"`
	InputSchema  any            `yaml:"input_schema,omitempty"`
	OutputSchema any            `yaml:"output_schema,omitempty"`
	Template     map[string]any `yaml:"template,omitempty"`
}

type customStepType struct {
	Name         string
	Type         string
	Kind         customStepKind
	Description  string
	InputSchema  *jsonschema.Resolved
	OutputSchema map[string]any
	Template     map[string]any
}

type customStepKind string

const (
	customStepKindStepType customStepKind = "step_type"
	customStepKindAction   customStepKind = "action"
)

type customStepTypeRegistry struct {
	entries map[string]*customStepType
}

func (r *customStepTypeRegistry) Lookup(name string) (*customStepType, bool) {
	if r == nil {
		return nil, false
	}
	def, ok := r.entries[strings.TrimSpace(name)]
	return def, ok
}

var customStepTypeNameRegexp = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

var customActionNameRegexp = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*(\.[A-Za-z][A-Za-z0-9_-]*)*$`)

var customStepRuntimeExpressionRegexp = regexp.MustCompile("`[^`]+`|\\$\\{[^}]+\\}|\\$[A-Za-z_][A-Za-z0-9_]*")

var customStepWholeRuntimeExpressionRegexp = regexp.MustCompile("^\\s*(?:`[^`]+`|\\$\\{[^}]+\\}|\\$[A-Za-z_][A-Za-z0-9_]*)\\s*$")

var builtinStepTypeNames = map[string]struct{}{
	"action":        {},
	"artifact":      {},
	"archive":       {},
	"browser":       {},
	"chat":          {},
	"clickhouse":    {},
	"command":       {},
	"computer":      {},
	"container":     {},
	"dag":           {},
	"data":          {},
	"dag_enqueue":   {},
	"docker":        {},
	"file":          {},
	"foreach":       {},
	"gha":           {},
	"git":           {},
	"github-action": {},
	"github_action": {},
	"harness":       {},
	"http":          {},
	"jq":            {},
	"js":            {},
	"k8s":           {},
	"kubernetes":    {},
	"log":           {},
	"mail":          {},
	"a2a":           {},
	"mcp":           {},
	"noop":          {},
	"outputs":       {},
	"parallel":      {},
	"postgres":      {},
	"redis":         {},
	"router":        {},
	"s3":            {},
	"sftp":          {},
	"shell":         {},
	"sqlite":        {},
	"ssh":           {},
	"state":         {},
	"subworkflow":   {},
	"template":      {},
	"wait":          {},
	"xlsx":          {},
}

// IsValidExecutorTypeName reports whether name is valid for an executor type.
func IsValidExecutorTypeName(name string) bool {
	return customStepTypeNameRegexp.MatchString(strings.TrimSpace(name))
}

func isRegisteredExecutorTypeName(name string) bool {
	name = strings.TrimSpace(name)
	if _, builtin := builtinStepTypeNames[name]; builtin {
		return false
	}
	return registry.IsExecutorRegistered(name)
}

var customStepForbiddenCallSiteFields = map[string]struct{}{
	"call":           {},
	"command":        {},
	"container":      {},
	"exec":           {},
	"llm":            {},
	"messages":       {},
	"parallel":       {},
	"params":         {},
	"routes":         {},
	"script":         {},
	"shell":          {},
	"shell_args":     {},
	"shell_packages": {},
	"value":          {},
	"working_dir":    {},
}

func buildCustomStepActionRegistry(
	baseStepTypes, localStepTypes map[string]customStepTypeSpec,
	baseActions, localActions map[string]customStepTypeSpec,
) (*customStepTypeRegistry, error) {
	if len(baseStepTypes) == 0 && len(localStepTypes) == 0 && len(baseActions) == 0 && len(localActions) == 0 {
		return nil, nil
	}

	registry := &customStepTypeRegistry{
		entries: make(map[string]*customStepType, len(baseStepTypes)+len(localStepTypes)+len(baseActions)+len(localActions)),
	}
	if err := addCustomStepTypeDefinitions(registry, baseStepTypes, "base config"); err != nil {
		return nil, &baseConfigError{err}
	}
	if err := addCustomActionDefinitions(registry, baseActions, "base config"); err != nil {
		return nil, &baseConfigError{err}
	}
	if err := addCustomStepTypeDefinitions(registry, localStepTypes, "DAG"); err != nil {
		return nil, err
	}
	if err := addCustomActionDefinitions(registry, localActions, "DAG"); err != nil {
		return nil, err
	}
	return registry, nil
}

func buildCustomStepTypeRegistry(base, local map[string]customStepTypeSpec) (*customStepTypeRegistry, error) {
	return buildCustomStepActionRegistry(base, local, nil, nil)
}

func addCustomStepTypeDefinitions(registry *customStepTypeRegistry, defs map[string]customStepTypeSpec, scope string) error {
	for name, spec := range defs {
		normalizedName := strings.TrimSpace(name)
		if existing, exists := registry.entries[normalizedName]; exists {
			return duplicateCustomDefinitionError("step_types", normalizedName, existing, scope)
		}
		def, err := validateCustomStepTypeSpec(name, spec)
		if err != nil {
			return err
		}
		registry.entries[normalizedName] = def
	}
	return nil
}

func addCustomActionDefinitions(registry *customStepTypeRegistry, defs map[string]customStepTypeSpec, scope string) error {
	for name, spec := range defs {
		normalizedName := strings.TrimSpace(name)
		if existing, exists := registry.entries[normalizedName]; exists {
			return duplicateCustomDefinitionError("actions", normalizedName, existing, scope)
		}
		def, err := validateCustomActionSpec(name, spec)
		if err != nil {
			return err
		}
		registry.entries[normalizedName] = def
	}
	return nil
}

func duplicateCustomDefinitionError(field, name string, existing *customStepType, scope string) error {
	if existing != nil && existing.Kind == customStepKindAction {
		return ir.NewValidationError(
			fmt.Sprintf("%s.%s", field, name),
			name,
			fmt.Errorf("duplicate custom action %q conflicts with an existing custom action or legacy step_types definition in %s", name, scope),
		)
	}
	return ir.NewValidationError(
		fmt.Sprintf("%s.%s", field, name),
		name,
		duplicateCustomStepTypeError(name, scope),
	)
}

func duplicateCustomStepTypeError(name, scope string) error {
	if scope == "DAG" {
		return fmt.Errorf("duplicate legacy step_types definition %q is defined in both base config and DAG", name)
	}
	return fmt.Errorf("duplicate legacy step_types definition %q is defined in %s", name, scope)
}

func expandedCustomStepExecutorType(targetType string, rendered map[string]any) string {
	targetType = strings.TrimSpace(targetType)
	switch targetType {
	case "":
		return ""
	case "command", "shell":
		// Preserve the implicit command executor for ordinary command/script
		// templates so DAG-level container/ssh/redis/harness inference matches
		// plain command steps. Keep explicit command/shell typing for exec
		// templates because exec is defined as a direct-command form.
		if _, hasExec := rendered["exec"]; !hasExec {
			return ""
		}
		return targetType
	default:
		return targetType
	}
}

func validateCustomStepTypeSpec(name string, spec customStepTypeSpec) (*customStepType, error) {
	name = strings.TrimSpace(name)
	if !customStepTypeNameRegexp.MatchString(name) {
		return nil, ir.NewValidationError(
			fmt.Sprintf("step_types.%s", name),
			name,
			fmt.Errorf("legacy step_types definition names must match %s", customStepTypeNameRegexp.String()),
		)
	}
	if isBuiltinStepTypeName(name) {
		return nil, ir.NewValidationError(
			fmt.Sprintf("step_types.%s", name),
			name,
			fmt.Errorf("legacy step_types definition name %q conflicts with a builtin action", name),
		)
	}

	targetType := strings.TrimSpace(spec.Type)
	if targetType == "" {
		return nil, ir.NewValidationError(
			fmt.Sprintf("step_types.%s.type", name),
			spec.Type,
			fmt.Errorf("type is required"),
		)
	}
	if !isBuiltinStepTypeName(targetType) {
		return nil, ir.NewValidationError(
			fmt.Sprintf("step_types.%s.type", name),
			spec.Type,
			fmt.Errorf("unknown builtin action %q", targetType),
		)
	}
	if spec.InputSchema == nil {
		return nil, ir.NewValidationError(
			fmt.Sprintf("step_types.%s.input_schema", name),
			nil,
			fmt.Errorf("input_schema is required"),
		)
	}
	if len(spec.Template) == 0 {
		return nil, ir.NewValidationError(
			fmt.Sprintf("step_types.%s.template", name),
			spec.Template,
			fmt.Errorf("template is required"),
		)
	}
	if _, exists := spec.Template["type"]; exists {
		return nil, ir.NewValidationError(
			fmt.Sprintf("step_types.%s.template.type", name),
			spec.Template["type"],
			fmt.Errorf("template.type is not allowed; use step_types.%s.type instead", name),
		)
	}

	inputSchema, err := resolveCustomStepTypeInputSchema(name, spec.InputSchema)
	if err != nil {
		return nil, err
	}
	var outputSchema map[string]any
	if spec.OutputSchema != nil {
		outputSchema, err = resolveOutputSchemaDeclaration(fmt.Sprintf("step_types.%s.output_schema", name), spec.OutputSchema)
		if err != nil {
			return nil, err
		}
	}

	return &customStepType{
		Name:         name,
		Type:         targetType,
		Kind:         customStepKindStepType,
		Description:  strings.TrimSpace(spec.Description),
		InputSchema:  inputSchema,
		OutputSchema: outputSchema,
		Template:     cloneMap(spec.Template),
	}, nil
}

func validateCustomActionSpec(name string, spec customStepTypeSpec) (*customStepType, error) {
	name = strings.TrimSpace(name)
	if !customActionNameRegexp.MatchString(name) {
		return nil, ir.NewValidationError(
			fmt.Sprintf("actions.%s", name),
			name,
			fmt.Errorf("custom action names must match %s", customActionNameRegexp.String()),
		)
	}
	if isBuiltinActionName(name) {
		return nil, ir.NewValidationError(
			fmt.Sprintf("actions.%s", name),
			name,
			fmt.Errorf("custom action name %q conflicts with a builtin action", name),
		)
	}
	if strings.TrimSpace(spec.Type) != "" {
		return nil, ir.NewValidationError(
			fmt.Sprintf("actions.%s.type", name),
			spec.Type,
			fmt.Errorf("type is not supported for actions; put run or action in actions.%s.template", name),
		)
	}
	if spec.InputSchema == nil {
		return nil, ir.NewValidationError(
			fmt.Sprintf("actions.%s.input_schema", name),
			nil,
			fmt.Errorf("input_schema is required"),
		)
	}
	if len(spec.Template) == 0 {
		return nil, ir.NewValidationError(
			fmt.Sprintf("actions.%s.template", name),
			spec.Template,
			fmt.Errorf("template is required"),
		)
	}
	_, hasRun := spec.Template["run"]
	_, hasAction := spec.Template["action"]
	if hasRun == hasAction {
		return nil, ir.NewValidationError(
			fmt.Sprintf("actions.%s.template", name),
			spec.Template,
			fmt.Errorf("custom action template must define exactly one of run or action"),
		)
	}
	if invalidKeys := legacyExecutionKeys(spec.Template); len(invalidKeys) > 0 {
		return nil, ir.NewValidationError(
			fmt.Sprintf("actions.%s.template", name),
			spec.Template,
			fmt.Errorf("template contains deprecated execution keys: %v", invalidKeys),
		)
	}

	inputSchema, err := resolveCustomActionInputSchema(name, spec.InputSchema)
	if err != nil {
		return nil, err
	}
	var outputSchema map[string]any
	if spec.OutputSchema != nil {
		outputSchema, err = resolveOutputSchemaDeclaration(fmt.Sprintf("actions.%s.output_schema", name), spec.OutputSchema)
		if err != nil {
			return nil, err
		}
	}

	return &customStepType{
		Name:         name,
		Kind:         customStepKindAction,
		Description:  strings.TrimSpace(spec.Description),
		InputSchema:  inputSchema,
		OutputSchema: outputSchema,
		Template:     cloneMap(spec.Template),
	}, nil
}

func legacyExecutionKeys(raw map[string]any) []string {
	invalidKeys := make([]string, 0)
	for key := range raw {
		if _, ok := v2LegacyExecutionFields[key]; ok {
			invalidKeys = append(invalidKeys, key)
		}
	}
	sort.Strings(invalidKeys)
	return invalidKeys
}

func resolveCustomStepTypeInputSchema(name string, schemaDecl any) (*jsonschema.Resolved, error) {
	return resolveCustomInputSchema(fmt.Sprintf("step_types.%s.input_schema", name), schemaDecl)
}

func resolveCustomActionInputSchema(name string, schemaDecl any) (*jsonschema.Resolved, error) {
	return resolveCustomInputSchema(fmt.Sprintf("actions.%s.input_schema", name), schemaDecl)
}

func resolveCustomInputSchema(field string, schemaDecl any) (*jsonschema.Resolved, error) {
	schemaMap, ok := schemaDecl.(map[string]any)
	if !ok {
		return nil, ir.NewValidationError(
			field,
			schemaDecl,
			fmt.Errorf("input_schema must be an inline JSON Schema object"),
		)
	}
	resolved, err := resolveSchemaDeclaration(schemaMap, "", "")
	if err != nil {
		return nil, ir.NewValidationError(
			field,
			schemaDecl,
			err,
		)
	}
	root := resolved.Schema()
	if root == nil || !schemaDeclaresObject(root) {
		return nil, ir.NewValidationError(
			field,
			schemaDecl,
			fmt.Errorf("input_schema must resolve to an object schema"),
		)
	}
	return resolved, nil
}

func resolveOutputSchemaDeclaration(fieldName string, schemaDecl any) (map[string]any, error) {
	schemaMap, ok := schemaDecl.(map[string]any)
	if !ok {
		return nil, ir.NewValidationError(
			fieldName,
			schemaDecl,
			fmt.Errorf("output_schema must be an inline JSON Schema object"),
		)
	}
	resolved, err := resolveSchemaDeclaration(schemaMap, "", "")
	if err != nil {
		return nil, ir.NewValidationError(fieldName, schemaDecl, err)
	}
	root := resolved.Schema()
	if root == nil || !outputSchemaDeclaresObject(root) {
		return nil, ir.NewValidationError(
			fieldName,
			schemaDecl,
			fmt.Errorf("output_schema must resolve to an object schema"),
		)
	}
	return cloneMap(schemaMap), nil
}

// schemaAllowsString reports whether a schema can accept some string, judged
// by type, enum, const, composition and local references. A keyword it cannot
// judge, such as pattern or if, is left to the check at run time.
func schemaAllowsString(root *jsonschema.Schema) bool {
	return schemaAllowsStringResolved(root, root, map[*jsonschema.Schema]struct{}{})
}

// path holds the schemas on the way from the root, so a cycle stops the walk
// while a schema shared by two branches is still checked in each.
func schemaAllowsStringResolved(root, schema *jsonschema.Schema, path map[*jsonschema.Schema]struct{}) bool {
	if schema == nil {
		return true
	}
	if _, ok := path[schema]; ok {
		return true
	}
	path[schema] = struct{}{}
	defer delete(path, schema)
	allows := func(sub *jsonschema.Schema) bool { return schemaAllowsStringResolved(root, sub, path) }
	if target := customStepRuntimeSchema(root, schema); target != schema && !allows(target) {
		return false
	}
	switch {
	case schema.Type != "" && schema.Type != "string",
		len(schema.Types) > 0 && !slices.Contains(schema.Types, "string"),
		schema.Const != nil && !isStringValue(*schema.Const),
		len(schema.Enum) > 0 && !slices.ContainsFunc(schema.Enum, isStringValue),
		schema.Not != nil && schemaAcceptsEveryString(root, schema.Not, path),
		!allSchemas(schema.AllOf, allows),
		len(schema.AnyOf) > 0 && !slices.ContainsFunc(schema.AnyOf, allows),
		len(schema.OneOf) > 0 && !slices.ContainsFunc(schema.OneOf, allows):
		return false
	}
	return true
}

// schemaAcceptsEveryString reports whether a schema has no keyword other than
// a type that includes string, directly or through a local reference, so that
// its negation rejects every string.
func schemaAcceptsEveryString(root, schema *jsonschema.Schema, path map[*jsonschema.Schema]struct{}) bool {
	if schema.Type != "" && schema.Type != "string" ||
		len(schema.Types) > 0 && !slices.Contains(schema.Types, "string") {
		return false
	}
	if _, ok := path[schema]; ok {
		return false
	}
	path[schema] = struct{}{}
	defer delete(path, schema)
	rest := *schema
	rest.Type, rest.Types, rest.Ref = "", nil, ""
	if target := customStepRuntimeSchema(root, schema); target != schema {
		if target == nil || !schemaAcceptsEveryString(root, target, path) {
			return false
		}
	} else if schema.Ref != "" {
		return false
	}
	// The library marshals a schema with no keywords as true.
	data, err := json.Marshal(&rest)
	return err == nil && string(data) == "true"
}

func isStringValue(value any) bool {
	_, ok := value.(string)
	return ok
}

func allSchemas(schemas []*jsonschema.Schema, ok func(*jsonschema.Schema) bool) bool {
	for _, schema := range schemas {
		if !ok(schema) {
			return false
		}
	}
	return true
}

func schemaDeclaresObject(root *jsonschema.Schema) bool {
	return schemaDeclaresObjectResolved(root, root, map[*jsonschema.Schema]struct{}{}, false)
}

func outputSchemaDeclaresObject(root *jsonschema.Schema) bool {
	return schemaDeclaresObjectResolved(root, root, map[*jsonschema.Schema]struct{}{}, true)
}

func schemaDeclaresObjectResolved(root, schema *jsonschema.Schema, seen map[*jsonschema.Schema]struct{}, allowUnconstrained bool) bool {
	if schema == nil {
		return false
	}
	if _, ok := seen[schema]; ok {
		return false
	}
	seen[schema] = struct{}{}
	if schema.Type == "object" {
		return true
	}
	if len(schema.Types) == 1 && schema.Types[0] == "object" {
		return true
	}
	if schema.Ref != "" {
		return schemaDeclaresObjectResolved(root, customStepRuntimeSchema(root, schema), seen, allowUnconstrained)
	}
	if len(schema.OneOf) > 0 {
		return schemasDeclareObjects(root, schema.OneOf, seen, allowUnconstrained)
	}
	if len(schema.AnyOf) > 0 {
		return schemasDeclareObjects(root, schema.AnyOf, seen, allowUnconstrained)
	}
	if len(schema.AllOf) > 0 {
		return schemasDeclareObjects(root, schema.AllOf, seen, allowUnconstrained)
	}
	return allowUnconstrained && schema.Type == "" && len(schema.Types) == 0
}

func schemasDeclareObjects(root *jsonschema.Schema, schemas []*jsonschema.Schema, seen map[*jsonschema.Schema]struct{}, allowUnconstrained bool) bool {
	if len(schemas) == 0 {
		return false
	}
	for _, schema := range schemas {
		branchSeen := make(map[*jsonschema.Schema]struct{}, len(seen))
		maps.Copy(branchSeen, seen)
		if !schemaDeclaresObjectResolved(root, schema, branchSeen, allowUnconstrained) {
			return false
		}
	}
	return true
}

func isBuiltinStepTypeName(name string) bool {
	name = strings.TrimSpace(name)
	_, ok := builtinStepTypeNames[name]
	return ok || registry.IsExecutorRegistered(name)
}

// validateCustomStepInput returns input with the defaults of schema, or the
// error of input under schema.
func validateCustomStepInput(stepTypeName string, schema *jsonschema.Resolved, input map[string]any) (map[string]any, error) {
	working := make(map[string]any, len(input))
	maps.Copy(working, input)
	if err := schema.ApplyDefaults(&working); err != nil {
		return nil, fmt.Errorf("failed to apply %q input defaults: %w", stepTypeName, err)
	}
	if err := schema.Validate(working); err != nil {
		if runtimeInput, ok := customStepRuntimeValidationInput(schema.Schema(), working); ok {
			if runtimeErr := schema.Validate(runtimeInput); runtimeErr == nil {
				return working, nil
			}
		}
		return nil, suggestInputKey(fmt.Errorf("invalid %q input: %w", stepTypeName, err), schema.Schema(), input)
	}
	return working, nil
}

// suggestInputKey returns err, the error of input under schema, followed by
// the property that a key of input may mean. Only a schema that rejects
// every key it does not define gets a suggestion.
func suggestInputKey(err error, schema *jsonschema.Schema, input map[string]any) error {
	if schema.AdditionalProperties == nil || schemaAdmitsAdditionalProperties(schema) || len(schema.PatternProperties) > 0 {
		return err
	}
	known := sortedKeys(schema.Properties)
	for _, key := range sortedKeys(input) {
		if !slices.Contains(known, key) && stringutil.Closest(key, known) != "" {
			return suggest(err, key, known)
		}
	}
	return err
}

func customStepRuntimeValidationInput(root *jsonschema.Schema, input map[string]any) (map[string]any, bool) {
	value, ok := customStepRuntimeValidationValue(root, root, input)
	if !ok {
		return nil, false
	}
	typed, ok := value.(map[string]any)
	return typed, ok
}

func customStepRuntimeValidationValue(root, schema *jsonschema.Schema, value any) (any, bool) {
	schema = customStepRuntimeSchema(root, schema)
	if schema == nil {
		return nil, false
	}

	switch typed := value.(type) {
	case string:
		return customStepRuntimePlaceholder(schema, typed)
	case map[string]any:
		return customStepRuntimeValidationObject(root, schema, typed)
	case []any:
		return customStepRuntimeValidationArray(root, schema, typed)
	default:
		return nil, false
	}
}

func customStepRuntimeValidationObject(root, schema *jsonschema.Schema, value map[string]any) (map[string]any, bool) {
	var output map[string]any
	for key, item := range value {
		propertySchema := customStepObjectPropertySchema(schema, key)
		next, ok := customStepRuntimeValidationValue(root, propertySchema, item)
		if !ok {
			continue
		}
		if output == nil {
			output = make(map[string]any, len(value))
			maps.Copy(output, value)
		}
		output[key] = next
	}
	return output, output != nil
}

func customStepRuntimeValidationArray(root, schema *jsonschema.Schema, value []any) ([]any, bool) {
	var output []any
	for idx, item := range value {
		itemSchema := customStepArrayItemSchema(schema, idx)
		next, ok := customStepRuntimeValidationValue(root, itemSchema, item)
		if !ok {
			continue
		}
		if output == nil {
			output = append([]any(nil), value...)
		}
		output[idx] = next
	}
	return output, output != nil
}

func customStepObjectPropertySchema(schema *jsonschema.Schema, key string) *jsonschema.Schema {
	if schema == nil {
		return nil
	}
	if propertySchema, ok := schema.Properties[key]; ok {
		return propertySchema
	}
	return schema.AdditionalProperties
}

func customStepArrayItemSchema(schema *jsonschema.Schema, idx int) *jsonschema.Schema {
	if schema == nil {
		return nil
	}
	switch {
	case idx < len(schema.PrefixItems):
		return schema.PrefixItems[idx]
	case idx < len(schema.ItemsArray):
		return schema.ItemsArray[idx]
	case schema.Items != nil:
		return schema.Items
	default:
		return schema.AdditionalItems
	}
}

func customStepRuntimePlaceholder(schema *jsonschema.Schema, value string) (any, bool) {
	if !customStepRuntimeExpressionRegexp.MatchString(value) {
		return nil, false
	}

	schemaType, ok := schemaScalarType(schema)
	if !ok && schema.Const != nil {
		schemaType, ok = inferScalarType(*schema.Const)
	}
	if !ok {
		return nil, false
	}

	wholeExpression := customStepWholeRuntimeExpressionRegexp.MatchString(value)
	if schemaType != ir.ParamDefTypeString || len(schema.Enum) > 0 || schema.Const != nil {
		if !wholeExpression {
			return nil, false
		}
	}

	return customStepPlaceholderForSchema(schema, schemaType)
}

func customStepPlaceholderForSchema(schema *jsonschema.Schema, schemaType string) (any, bool) {
	if schema.Const != nil {
		return cloneAny(*schema.Const), true
	}
	if len(schema.Enum) > 0 {
		return cloneAny(schema.Enum[0]), true
	}

	switch schemaType {
	case ir.ParamDefTypeString:
		return customStepStringPlaceholder(schema), true
	case ir.ParamDefTypeInteger:
		return customStepIntegerPlaceholder(schema), true
	case ir.ParamDefTypeNumber:
		return customStepNumberPlaceholder(schema), true
	case ir.ParamDefTypeBoolean:
		return false, true
	default:
		return nil, false
	}
}

func customStepStringPlaceholder(schema *jsonschema.Schema) string {
	length := 1
	if schema.MaxLength != nil && *schema.MaxLength == 0 {
		length = 0
	}
	if schema.MinLength != nil && *schema.MinLength > length {
		length = *schema.MinLength
	}
	if schema.MaxLength != nil && length > *schema.MaxLength {
		length = *schema.MaxLength
	}
	return strings.Repeat("x", length)
}

func customStepIntegerPlaceholder(schema *jsonschema.Schema) int {
	value := 0
	if schema.Minimum != nil && float64(value) < *schema.Minimum {
		value = ceilInt(*schema.Minimum)
	}
	if schema.ExclusiveMinimum != nil && float64(value) <= *schema.ExclusiveMinimum {
		value = floorInt(*schema.ExclusiveMinimum) + 1
	}
	if schema.Maximum != nil && float64(value) > *schema.Maximum {
		value = floorInt(*schema.Maximum)
	}
	if schema.ExclusiveMaximum != nil && float64(value) >= *schema.ExclusiveMaximum {
		value = ceilInt(*schema.ExclusiveMaximum) - 1
	}
	return value
}

func customStepNumberPlaceholder(schema *jsonschema.Schema) float64 {
	value := 0.0
	if schema.Minimum != nil && value < *schema.Minimum {
		value = *schema.Minimum
	}
	if schema.ExclusiveMinimum != nil && value <= *schema.ExclusiveMinimum {
		value = *schema.ExclusiveMinimum + 1
	}
	if schema.Maximum != nil && value > *schema.Maximum {
		value = *schema.Maximum
	}
	if schema.ExclusiveMaximum != nil && value >= *schema.ExclusiveMaximum {
		value = *schema.ExclusiveMaximum - 1
	}
	return value
}

func customStepRuntimeSchema(root, schema *jsonschema.Schema) *jsonschema.Schema {
	if schema == nil || schema.Ref == "" {
		return schema
	}
	if name, ok := strings.CutPrefix(schema.Ref, "#/$defs/"); ok && root != nil {
		return root.Defs[unescapeJSONPointerSegment(name)]
	}
	if name, ok := strings.CutPrefix(schema.Ref, "#/definitions/"); ok && root != nil {
		return root.Definitions[unescapeJSONPointerSegment(name)]
	}
	return schema
}

func unescapeJSONPointerSegment(segment string) string {
	segment = strings.ReplaceAll(segment, "~1", "/")
	return strings.ReplaceAll(segment, "~0", "~")
}

func ceilInt(value float64) int {
	result := int(value)
	if float64(result) < value {
		result++
	}
	return result
}

func floorInt(value float64) int {
	result := int(value)
	if float64(result) > value {
		result--
	}
	return result
}

func renderCustomStepTemplate(stepTypeName string, template map[string]any, input map[string]any) (map[string]any, error) {
	rendered, err := renderCustomStepTemplateValue(stepTypeName, template, map[string]any{"input": input})
	if err != nil {
		return nil, err
	}
	result, ok := rendered.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("custom step template for %q must render to an object", stepTypeName)
	}
	return result, nil
}

func renderCustomStepTemplateValue(stepTypeName string, value any, data map[string]any) (any, error) {
	switch typed := value.(type) {
	case nil:
		return nil, nil
	case string:
		return renderCustomStepTemplateString(stepTypeName, typed, data)
	case []any:
		rendered := make([]any, 0, len(typed))
		for _, item := range typed {
			v, err := renderCustomStepTemplateValue(stepTypeName, item, data)
			if err != nil {
				return nil, err
			}
			rendered = append(rendered, v)
		}
		return rendered, nil
	case map[string]any:
		if refPath, ok := typed["$input"].(string); ok && len(typed) == 1 {
			resolved, err := resolveCustomStepInputRef(data["input"], refPath)
			if err != nil {
				return nil, fmt.Errorf("failed to resolve %q template input %q: %w", stepTypeName, refPath, err)
			}
			return resolved, nil
		}
		rendered := make(map[string]any, len(typed))
		for key, item := range typed {
			v, err := renderCustomStepTemplateValue(stepTypeName, item, data)
			if err != nil {
				return nil, err
			}
			rendered[key] = v
		}
		return rendered, nil
	default:
		return typed, nil
	}
}

func renderCustomStepTemplateString(stepTypeName string, text string, data map[string]any) (string, error) {
	funcs := templatefuncs.FuncMap()
	funcs["json"] = func(v any) (string, error) {
		raw, err := json.Marshal(v)
		if err != nil {
			return "", err
		}
		return string(raw), nil
	}

	tmpl, err := gotemplate.New(stepTypeName).
		Option("missingkey=error").
		Funcs(funcs).
		Parse(text)
	if err != nil {
		return "", fmt.Errorf("failed to parse template string: %w", err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("failed to execute template string: %w", err)
	}
	return buf.String(), nil
}

func resolveCustomStepInputRef(input any, path string) (any, error) {
	current := input
	for segment := range strings.SplitSeq(strings.TrimSpace(path), ".") {
		if segment == "" {
			return nil, fmt.Errorf("path contains an empty segment")
		}
		switch typed := current.(type) {
		case map[string]any:
			next, ok := typed[segment]
			if !ok {
				return nil, fmt.Errorf("field %q does not exist", segment)
			}
			current = next
		case []any:
			index, err := strconv.Atoi(segment)
			if err != nil {
				return nil, fmt.Errorf("segment %q is not a valid array index", segment)
			}
			if index < 0 || index >= len(typed) {
				return nil, fmt.Errorf("array index %d is out of range", index)
			}
			current = typed[index]
		default:
			return nil, fmt.Errorf("segment %q cannot be resolved from %T", segment, current)
		}
	}
	return current, nil
}

func cloneMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	dst := make(map[string]any, len(src))
	for key, value := range src {
		dst[key] = cloneAny(value)
	}
	return dst
}

// cloneAny deep-copies the composite shapes a decoded manifest can hold.
// Values of any other type are returned as-is.
func cloneAny(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return cloneMap(typed)
	case []any:
		dst := make([]any, len(typed))
		for i, item := range typed {
			dst[i] = cloneAny(item)
		}
		return dst
	case []string:
		return slices.Clone(typed)
	case []map[string]any:
		return cloneMapSlice(typed)
	default:
		return typed
	}
}

func cloneMapSlice(src []map[string]any) []map[string]any {
	if src == nil {
		return nil
	}
	dst := make([]map[string]any, len(src))
	for i, item := range src {
		dst[i] = cloneMap(item)
	}
	return dst
}

func buildCustomStepFromSpec(
	ctx stepBuildContext,
	callSite *step,
	raw map[string]any,
	defs *defaults,
	customType *customStepType,
	forcedName bool,
) (*ir.Step, error) {
	return buildCustomStepFromSpecWithStack(ctx, callSite, raw, defs, customType, forcedName, nil)
}

func buildCustomStepFromSpecWithStack(
	ctx stepBuildContext,
	callSite *step,
	raw map[string]any,
	defs *defaults,
	customType *customStepType,
	forcedName bool,
	stack []string,
) (*ir.Step, error) {
	if customStepStackContains(stack, customType.Name) {
		return nil, ir.NewValidationError(
			"type",
			customType.Name,
			fmt.Errorf("recursive custom action reference: %s -> %s", strings.Join(stack, " -> "), customType.Name),
		)
	}
	stack = append(stack, customType.Name)

	if err := validateCustomStepCallSiteFields(callSite, raw); err != nil {
		return nil, fmt.Errorf("%s: %w", customDefinitionErrorContext(customType), err)
	}

	input := map[string]any{}
	if config := callSite.executorConfig(); config != nil {
		input = cloneMap(config)
	}
	validatedInput, err := validateCustomStepInput(customType.Name, customType.InputSchema, input)
	if err != nil {
		field := callSite.executorConfigFieldName()
		return nil, atLocation(within(ctx.location)(field), field, input, err)
	}

	rendered, err := renderCustomStepTemplate(customType.Name, customType.Template, validatedInput)
	if err != nil {
		return nil, ir.NewValidationError(
			fmt.Sprintf("step_types.%s.template", customType.Name),
			customType.Template,
			err,
		)
	}
	mergedRaw, err := mergeCustomStepRaw(rendered, callSite, raw, customType, forcedName)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", customDefinitionErrorContext(customType), err)
	}
	normalizedRaw, err := normalizeStepExecutionRaw(mergedRaw, ctx.customStepTypes, ctx.location)
	if err != nil {
		return nil, fmt.Errorf("%s: failed to normalize expanded template: %w", customDefinitionErrorContext(customType), err)
	}

	expandedSpec, err := decodeStep(normalizedRaw, ctx.location)
	if err != nil {
		return nil, fmt.Errorf("%s: failed to decode expanded template: %w", customDefinitionErrorContext(customType), err)
	}
	applyDefaults(expandedSpec, defs, normalizedRaw)
	builtStep, err := buildExpandedCustomStep(ctx, expandedSpec, normalizedRaw, defs, stack)
	if err != nil {
		return nil, fmt.Errorf("%s (resolves to %q): %w", customDefinitionErrorContext(customType), customType.Type, err)
	}
	if builtStep.ExecutorConfig.Metadata == nil {
		builtStep.ExecutorConfig.Metadata = make(map[string]any, 1)
	}
	builtStep.ExecutorConfig.Metadata["custom_type"] = customType.Name
	if customType.OutputSchema != nil && builtStep.OutputSchema == nil {
		builtStep.OutputSchema = cloneMap(customType.OutputSchema)
	}
	if customType.Description != "" && builtStep.Description == "" {
		builtStep.Description = customType.Description
	}
	// The definition's output schema arrives after the expanded step was built,
	// so its published names are derived here.
	deriveCapturedStepOutputs(builtStep)
	return builtStep, nil
}

func customDefinitionErrorContext(customType *customStepType) string {
	if customType != nil && customType.Kind == customStepKindAction {
		return fmt.Sprintf("custom action %q", customType.Name)
	}
	if customType == nil {
		return "legacy step_types definition"
	}
	return fmt.Sprintf("legacy step_types definition %q", customType.Name)
}

func customStepStackContains(stack []string, name string) bool {
	return slices.Contains(stack, name)
}

func buildExpandedCustomStep(
	ctx stepBuildContext,
	expandedSpec *step,
	normalizedRaw map[string]any,
	defs *defaults,
	stack []string,
) (*ir.Step, error) {
	if registry := ctx.customStepTypes; registry != nil {
		if nestedType, ok := registry.Lookup(expandedSpec.Type); ok {
			return buildCustomStepFromSpecWithStack(ctx, expandedSpec, normalizedRaw, defs, nestedType, false, stack)
		}
	}
	return buildConcreteStep(ctx, expandedSpec)
}

func mergeCustomStepRaw(
	rendered map[string]any,
	callSite *step,
	raw map[string]any,
	customType *customStepType,
	forcedName bool,
) (map[string]any, error) {
	merged := cloneMap(rendered)
	if expandedType := expandedCustomStepExecutorType(customType.Type, rendered); expandedType != "" {
		merged["type"] = expandedType
	}

	callSiteRaw, err := customStepCallSiteRaw(callSite, raw, forcedName)
	if err != nil {
		return nil, err
	}
	for key, value := range callSiteRaw {
		switch key {
		case "config", "with", "type":
			continue
		case "env":
			combined, err := mergeCustomStepEnvRaw(merged[key], value)
			if err != nil {
				return nil, ir.NewValidationError("env", value, err)
			}
			merged[key] = combined
		case "preconditions":
			if current := merged[key]; current != nil {
				merged[key] = combinePreconditions(current, cloneAny(value))
			} else {
				merged[key] = cloneAny(value)
			}
		default:
			merged[key] = cloneAny(value)
		}
	}

	return merged, nil
}

func customStepCallSiteRaw(callSite *step, raw map[string]any, forcedName bool) (map[string]any, error) {
	if raw != nil {
		cloned := cloneMap(raw)
		if forcedName && callSite != nil {
			cloned["name"] = callSite.Name
		}
		return cloned, nil
	}
	if callSite == nil {
		return nil, nil
	}

	yamlBytes, err := yaml.Marshal(callSite)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal custom step call site: %w", err)
	}

	var decoded map[string]any
	if err := yaml.Unmarshal(yamlBytes, &decoded); err != nil {
		return nil, fmt.Errorf("failed to decode custom step call site: %w", err)
	}
	if forcedName {
		decoded["name"] = callSite.Name
	}
	return decoded, nil
}

func mergeCustomStepEnvRaw(base, override any) (any, error) {
	switch {
	case base == nil:
		return cloneAny(override), nil
	case override == nil:
		return cloneAny(base), nil
	}

	baseEnv, err := decodeViaYAML[types.EnvValue](base)
	if err != nil {
		return nil, fmt.Errorf("invalid template env: %w", err)
	}
	overrideEnv, err := decodeViaYAML[types.EnvValue](override)
	if err != nil {
		return nil, fmt.Errorf("invalid call-site env: %w", err)
	}

	combined := overrideEnv.Prepend(baseEnv)
	return envValueToRaw(combined), nil
}

func envValueToRaw(value types.EnvValue) any {
	entries := value.Entries()
	if len(entries) == 0 {
		return nil
	}

	raw := make([]any, 0, len(entries))
	for _, entry := range entries {
		raw = append(raw, map[string]any{entry.Key: entry.Value})
	}
	return raw
}

func validateCustomStepCallSiteFields(callSite *step, raw map[string]any) error {
	if raw != nil {
		if err := validateStepConfigAliasRaw(raw); err != nil {
			return err
		}
		for key := range raw {
			if key == "config" || key == "with" || key == "type" {
				continue
			}
			if _, ok := customStepForbiddenCallSiteFields[key]; ok {
				return ir.NewValidationError(key, raw[key], fmt.Errorf("field %q is not allowed when using a legacy step_types definition", key))
			}
		}
		return nil
	}

	if callSite == nil {
		return nil
	}
	if err := validateStepConfigAliasStruct(callSite); err != nil {
		return err
	}
	if callSite.WorkingDir != "" {
		return ir.NewValidationError("working_dir", callSite.WorkingDir, fmt.Errorf("field %q is not allowed when using a legacy step_types definition", "working_dir"))
	}
	if callSite.Command != nil {
		return ir.NewValidationError("command", callSite.Command, fmt.Errorf("field %q is not allowed when using a legacy step_types definition", "command"))
	}
	if callSite.Exec != nil {
		return ir.NewValidationError("exec", callSite.Exec, fmt.Errorf("field %q is not allowed when using a legacy step_types definition", "exec"))
	}
	if !callSite.Shell.IsZero() {
		return ir.NewValidationError("shell", callSite.Shell.Value(), fmt.Errorf("field %q is not allowed when using a legacy step_types definition", "shell"))
	}
	if len(callSite.ShellArgs) > 0 {
		return ir.NewValidationError("shell_args", callSite.ShellArgs, fmt.Errorf("field %q is not allowed when using a legacy step_types definition", "shell_args"))
	}
	if len(callSite.ShellPackages) > 0 {
		return ir.NewValidationError("shell_packages", callSite.ShellPackages, fmt.Errorf("field %q is not allowed when using a legacy step_types definition", "shell_packages"))
	}
	if callSite.Script != "" {
		return ir.NewValidationError("script", callSite.Script, fmt.Errorf("field %q is not allowed when using a legacy step_types definition", "script"))
	}
	if callSite.Call != "" {
		return ir.NewValidationError("call", callSite.Call, fmt.Errorf("field %q is not allowed when using a legacy step_types definition", "call"))
	}
	if callSite.Params != nil {
		return ir.NewValidationError("params", callSite.Params, fmt.Errorf("field %q is not allowed when using a legacy step_types definition", "params"))
	}
	if callSite.Parallel != nil {
		return ir.NewValidationError("parallel", callSite.Parallel, fmt.Errorf("field %q is not allowed when using a legacy step_types definition", "parallel"))
	}
	if callSite.Container != nil {
		return ir.NewValidationError("container", callSite.Container, fmt.Errorf("field %q is not allowed when using a legacy step_types definition", "container"))
	}
	if callSite.LLM != nil {
		return ir.NewValidationError("llm", callSite.LLM, fmt.Errorf("field %q is not allowed when using a legacy step_types definition", "llm"))
	}
	if len(callSite.Messages) > 0 {
		return ir.NewValidationError("messages", callSite.Messages, fmt.Errorf("field %q is not allowed when using a legacy step_types definition", "messages"))
	}
	if len(callSite.Routes) > 0 {
		return ir.NewValidationError("routes", callSite.Routes, fmt.Errorf("field %q is not allowed when using a legacy step_types definition", "routes"))
	}
	if strings.TrimSpace(callSite.Value) != "" {
		return ir.NewValidationError("value", callSite.Value, fmt.Errorf("field %q is not allowed when using a legacy step_types definition", "value"))
	}
	return nil
}
