// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package value

import (
	"context"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
)

// referenceKind classifies a placeholder found in a value string.
type referenceKind string

const (
	referenceStrict  referenceKind = "strict"
	referenceEval    referenceKind = "eval"
	referenceInvalid referenceKind = "invalid"
)

type reference struct {
	Raw        string
	Expr       string
	Namespace  string
	Segments   []string
	Kind       referenceKind
	Braced     bool
	Start      int
	End        int
	Err        error
	StepOutput *StepOutputReference
}

// StepOutputReference describes a step output reference in eval syntax.
type StepOutputReference struct {
	Expression string
	StepName   string
	Path       []string
}

// StepTextReference is a reference that inserts text a step produced, as opposed
// to metadata such as its exit code or the path of its log.
type StepTextReference struct {
	// Expression is the reference as written.
	Expression string
	// StepName is the step the reference reads.
	StepName string
	// Field is the top-level output field read. It is empty for the whole output.
	Field string
}

// JSONPathReference is a braced ${name.field...} reference whose field is not
// a step property such as output or stdout. No step lookup resolves it, so it
// reads only a JSON value bound to name.
type JSONPathReference struct {
	// Expression is the reference as written.
	Expression string
	// Name is the name the path is read from.
	Name string
	// Field is the first field of the path.
	Field string
	// Path is the text after Name, starting with a dot.
	Path string
}

// StepPropertyReference is a braced ${id.property...} reference, the short form
// that reads a property of a step such as its captured output or exit code.
type StepPropertyReference struct {
	// Expression is the reference as written.
	Expression string
	// StepID is the name the property is read from.
	StepID string
	// Property is the step property, such as "output" or "exit_code".
	Property string
	// Field is the first field of a path below the property. It is empty when
	// the reference reads the whole property or an element of it by index.
	Field string
	// Path is the text after StepID, starting with a dot.
	Path string
}

// scanReferences classifies strict references and eval refs. When escapes is
// set, a reference whose dollar carries a backslash escape is skipped.
func scanReferences(raw string, escapes bool) []reference {
	if raw == "" {
		return nil
	}

	refs := make([]reference, 0)
	for _, loc := range bindingRefPattern.FindAllStringSubmatchIndex(raw, -1) {
		if escapes && isEscapedDollar(raw, loc[0]) {
			continue
		}
		expr := strings.TrimSpace(raw[loc[2]:loc[3]])
		refs = append(refs, classifyBracedReference(raw[loc[0]:loc[1]], expr, loc[0], loc[1]))
	}
	for _, loc := range referencePattern.FindAllStringSubmatchIndex(raw, -1) {
		if escapes && isEscapedDollar(raw, loc[0]) {
			continue
		}
		if loc[0]+1 < len(raw) && raw[loc[0]+1] == '{' {
			continue
		}
		rawRef := raw[loc[0]:loc[1]]
		namespace := raw[loc[6]:loc[7]]
		expr := namespace + raw[loc[8]:loc[9]]
		ref := reference{
			Raw:       rawRef,
			Expr:      expr,
			Namespace: namespace,
			Segments:  strings.Split(expr, "."),
			Kind:      referenceEval,
			Start:     loc[0],
			End:       loc[1],
		}
		refs = append(refs, ref)
	}

	sort.SliceStable(refs, func(i, j int) bool {
		return refs[i].Start < refs[j].Start
	})
	return refs
}

// HasValueReference reports whether raw contains a supported value-reference form.
func HasValueReference(raw string) bool {
	return Field{}.HasValueReference(raw)
}

// HasValueReference reports whether raw, read as a value of the field,
// contains a supported value-reference form.
func (f Field) HasValueReference(raw string) bool {
	for _, ref := range scanReferences(raw, f.escapesDollar()) {
		if ref.Kind == referenceStrict || ref.Kind == referenceEval {
			return true
		}
	}
	return false
}

// HasAnyReference reports whether raw contains an unescaped ${...}, $NAME, or
// $N reference anywhere in the text, in any form value resolution may expand.
func HasAnyReference(raw string) bool {
	for _, loc := range reVarSubstitution.FindAllStringIndex(raw, -1) {
		if !isEscapedDollar(raw, loc[0]) {
			return true
		}
	}
	return false
}

// References returns each unescaped ${...}, $NAME, and $N reference in raw as
// written, in order: the forms that HasAnyReference finds.
func References(raw string) []string {
	var refs []string
	for _, loc := range reVarSubstitution.FindAllStringIndex(raw, -1) {
		if !isEscapedDollar(raw, loc[0]) {
			refs = append(refs, raw[loc[0]:loc[1]])
		}
	}
	return refs
}

// WithoutReferences returns raw without its unescaped ${...}, $NAME, and $N
// references, the forms that HasAnyReference finds.
func WithoutReferences(raw string) string {
	var text strings.Builder
	last := 0
	for _, loc := range reVarSubstitution.FindAllStringIndex(raw, -1) {
		if isEscapedDollar(raw, loc[0]) {
			continue
		}
		text.WriteString(raw[last:loc[0]])
		last = loc[1]
	}
	text.WriteString(raw[last:])
	return text.String()
}

// EnvReferenceNames returns the environment names that raw refers to with
// ${NAME}, $NAME, ${NAME:-word}, ${#NAME} or ${env.NAME}, including those in
// the word, in order and without duplicates. An escaped dollar is not a
// reference. A quoted reference counts, because the text can reach a shell
// that expands it.
func EnvReferenceNames(raw string) []string {
	var names []string
	seen := make(map[string]struct{})
	add := func(name string) {
		if name == "" {
			return
		}
		if _, ok := seen[name]; ok {
			return
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	for _, loc := range reVarSubstitution.FindAllStringSubmatchIndex(raw, -1) {
		if isEscapedDollar(raw, loc[0]) {
			continue
		}
		switch {
		case loc[2] >= 0:
			addBracedEnvNames(raw[loc[2]:loc[3]], add)
		case loc[4] >= 0:
			add(raw[loc[4]:loc[5]])
		}
	}
	return names
}

// ParamReferenceNames returns the param names that raw refers to with
// ${params.NAME} or a path below it, such as ${params.NAME.key}, in order and
// without duplicates. An escaped dollar and the unbraced $params.NAME are not
// references.
func ParamReferenceNames(raw string) []string {
	var names []string
	for _, ref := range scanReferences(raw, true) {
		if !ref.Braced || (ref.Kind != referenceStrict && ref.Kind != referenceEval) {
			continue
		}
		if ref.Namespace != "params" || len(ref.Segments) < 2 {
			continue
		}
		name := leadingEnvName(ref.Segments[1])
		if name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// ReferenceScopes returns the scope of each scoped reference in raw, such as
// params in ${params.NAME} or steps in ${steps.ID.outputs.NAME}, in order and
// without duplicates. An escaped dollar is not a reference.
func ReferenceScopes(raw string) []string {
	return referenceNames(raw, referenceStrict)
}

// PathReferenceNames returns the name of each ${NAME.path} or $NAME.path in
// raw that is not a scoped reference, in order and without duplicates. Such a
// reference reads a property of the step NAME, such as ${build.stdout}, or
// else the variable NAME, with the path into its JSON value. An escaped
// dollar is not a reference.
func PathReferenceNames(raw string) []string {
	return referenceNames(raw, referenceEval)
}

// referenceNames returns the first segment of each reference of kind in raw,
// in order and without duplicates.
func referenceNames(raw string, kind referenceKind) []string {
	var names []string
	for _, ref := range scanReferences(raw, true) {
		if ref.Kind == kind && !slices.Contains(names, ref.Namespace) {
			names = append(names, ref.Namespace)
		}
	}
	return names
}

// addBracedEnvNames adds the names that the expression of a braced reference
// refers to: its leading name, and the names in its word, such as B in
// ${A:-$B}. The expression stops at the first closing brace, so a nested
// braced reference in it, such as ${B in ${A:-${B}}, has no closing brace.
func addBracedEnvNames(expr string, add func(string)) {
	expr = strings.TrimSpace(expr)
	// ${#NAME} is the length of NAME, so it refers to NAME.
	expr = strings.TrimPrefix(expr, "#")
	if after, ok := strings.CutPrefix(expr, "env."); ok {
		expr = after
	}
	name := leadingEnvName(expr)
	// A dotted expression other than env.NAME names another scope.
	if name != "" && (len(name) == len(expr) || expr[len(name)] != '.') {
		add(name)
	}
	word := expr[len(name):]
	nested := len(word)
	for i := 0; i+1 < len(word); i++ {
		if word[i] == '$' && word[i+1] == '{' && !isEscapedDollar(word, i) {
			nested = i
			break
		}
	}
	for _, n := range EnvReferenceNames(word[:nested]) {
		add(n)
	}
	if nested < len(word) {
		addBracedEnvNames(word[nested+2:], add)
	}
}

// leadingEnvName returns the longest prefix of expr that is an environment
// name.
func leadingEnvName(expr string) string {
	for i, r := range expr {
		if r == '_' || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (i > 0 && r >= '0' && r <= '9') {
			continue
		}
		return expr[:i]
	}
	return expr
}

// HasReferenceToNamespace reports whether raw references one of the named scopes.
func HasReferenceToNamespace(raw string, namespaces ...string) bool {
	for _, ref := range scanReferences(raw, true) {
		if ref.Kind != referenceStrict && ref.Kind != referenceEval {
			continue
		}
		if slices.Contains(namespaces, ref.Namespace) {
			return true
		}
	}
	return false
}

// HasReferenceToPath reports whether raw references one of the named values,
// such as context.run.scheduled_at, by its path or a legacy alias.
func HasReferenceToPath(raw string, paths ...string) bool {
	for _, ref := range scanReferences(raw, true) {
		if ref.Kind != referenceStrict && ref.Kind != referenceEval {
			continue
		}
		path := strings.TrimRightFunc(ref.Expr, isPathTerminator)
		if canonical, ok := legacyBuiltinContextAliases[path]; ok {
			path = canonical
		}
		if slices.Contains(paths, path) {
			return true
		}
	}
	return false
}

// isPathTerminator reports whether r ends an unbraced reference's path,
// such as a quote or a comma that follows it.
func isPathTerminator(r rune) bool {
	return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
}

// plainReferenceName matches an unqualified environment name.
var plainReferenceName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// IsWholeReference reports whether text is exactly one value reference and
// nothing else.
//
// It accepts the canonical scoped forms IsExactRef accepts, and the unqualified
// environment forms ${NAME} and $NAME, which resolve wherever a field expands
// environment values.
func IsWholeReference(text string) bool {
	if IsExactRef(text) {
		return true
	}
	if inner, ok := strings.CutPrefix(text, "${"); ok {
		name, closed := strings.CutSuffix(inner, "}")
		return closed && plainReferenceName.MatchString(name)
	}
	if name, ok := strings.CutPrefix(text, "$"); ok {
		return plainReferenceName.MatchString(name)
	}
	return false
}

// IsExactRef reports whether token is an exact canonical scoped reference.
func IsExactRef(token string) bool {
	_, ok := parseExactRef(token)
	return ok
}

func parseExactRef(token string) (reference, bool) {
	refs := scanReferences(token, true)
	if len(refs) != 1 {
		return reference{}, false
	}
	ref := refs[0]
	if ref.Kind != referenceStrict || !ref.Braced || ref.Start != 0 || ref.End != len(token) {
		return reference{}, false
	}
	if ref.Raw != "${"+ref.Expr+"}" {
		return reference{}, false
	}

	switch ref.Namespace {
	case "consts", "env", "steps", "foreach", "inputs", "outputs", "context", "dates", "node":
		return ref, true
	case "params":
		// The aggregate ${params} form is JSON data, not a named value reference.
		return ref, len(ref.Segments) == 2
	default:
		return reference{}, false
	}
}

func classifyBracedReference(rawRef, expr string, start, end int) reference {
	segments := strings.Split(expr, ".")
	ref := reference{
		Raw:       rawRef,
		Expr:      expr,
		Namespace: segments[0],
		Segments:  segments,
		Braced:    true,
		Start:     start,
		End:       end,
	}
	if supportedStrictBinding(segments) {
		ref.Kind = referenceStrict
		if stepOutput, ok := parseStepOutputReference(ref); ok {
			ref.StepOutput = &stepOutput
		}
		return ref
	}
	if strings.Contains(expr, ".") {
		ref.Kind = referenceEval
	}
	return ref
}

func parseStepOutputReference(ref reference) (StepOutputReference, bool) {
	if !ref.Braced {
		return StepOutputReference{}, false
	}

	if len(ref.Segments) != 4 || ref.Segments[0] != "steps" || ref.Segments[2] != "outputs" {
		return StepOutputReference{}, false
	}

	stepName := ref.Segments[1]
	if !validStepOutputStepName(stepName) {
		return StepOutputReference{}, false
	}
	outputName := ref.Segments[3]
	if !validOutputPathSegment(outputName) {
		return StepOutputReference{}, false
	}
	return StepOutputReference{
		Expression: ref.Raw,
		StepName:   stepName,
		Path:       []string{outputName},
	}, true
}

// IsStepOutputReferenceToken reports whether token is an exact Spec 007 reference.
func IsStepOutputReferenceToken(token string) bool {
	_, ok := ParseStepOutputReferenceToken(token)
	return ok
}

// HasStepRuntimeOutputReference reports whether raw reads an attempt result from stepID.
func HasStepRuntimeOutputReference(raw, stepID string) bool {
	return Field{}.HasStepRuntimeOutputReference(raw, stepID)
}

// HasStepRuntimeOutputReference reports whether raw, read as a value of the
// field, reads an attempt result from stepID.
func (f Field) HasStepRuntimeOutputReference(raw, stepID string) bool {
	for _, ref := range scanReferences(raw, f.escapesDollar()) {
		if ref.Kind != referenceEval {
			continue
		}
		name, path, ok := referenceParts(ref.Raw)
		if !ok || name != stepID || !isStepRuntimeOutputPath(path) {
			continue
		}
		return true
	}
	return false
}

// StepDependencyReference identifies a reference that may require an upstream
// producer. An empty RuntimePath denotes a canonical declared-output reference;
// a nonempty path denotes a legacy attempt-output or JSON environment reference.
type StepDependencyReference struct {
	StepName    string
	RuntimePath string
}

// StepDependencyReferences collects canonical and legacy dependency references
// in one scan, respecting the field's dollar-escape policy.
func (f Field) StepDependencyReferences(raw string) []StepDependencyReference {
	var out []StepDependencyReference
	for _, ref := range scanReferences(raw, f.escapesDollar()) {
		if ref.StepOutput != nil {
			out = append(out, StepDependencyReference{StepName: ref.StepOutput.StepName})
			continue
		}
		if ref.Kind != referenceEval {
			continue
		}
		name, path, ok := referenceParts(ref.Raw)
		if ok && isStepRuntimeOutputPath(path) {
			out = append(out, StepDependencyReference{StepName: name, RuntimePath: path})
		}
	}
	return out
}

// ResolvesLegacyStepReference checks a collected legacy reference with the
// field's normal lookup, including its JSON environment fallback. It does not
// evaluate command substitutions or the rest of the prompt.
func (r Resolver) ResolvesLegacyStepReference(ctx context.Context, field Field, ref StepDependencyReference) bool {
	ctx = r.withRuntimeEnv(ctx)
	lookup := newResolver(ctx, buildOptions(r.optionsFor(policyForField(field))))
	_, ok := lookup.resolveReference(ctx, ref.StepName, ref.RuntimePath)
	return ok
}

// StepTextReferences returns the references in raw, read as a value of the
// field, that insert text a step produced.
func (f Field) StepTextReferences(raw string) []StepTextReference {
	var out []StepTextReference
	for _, ref := range scanReferences(raw, f.escapesDollar()) {
		if ref.StepOutput != nil {
			out = append(out, StepTextReference{
				Expression: ref.Raw,
				StepName:   ref.StepOutput.StepName,
				Field:      ref.StepOutput.Path[0],
			})
			continue
		}
		if ref.Kind != referenceEval {
			continue
		}
		name, path, ok := referenceParts(ref.Raw)
		if !ok {
			continue
		}
		if field, ok := stepTextPathField(path); ok {
			out = append(out, StepTextReference{Expression: ref.Raw, StepName: name, Field: field})
		}
	}
	return out
}

// stepTextPathField reports whether a step reference path reads produced text,
// and returns its top-level field, if it names one.
func stepTextPathField(path string) (string, bool) {
	for _, prefix := range []string{".outputs", ".output"} {
		rest, ok := strings.CutPrefix(path, prefix)
		if !ok {
			continue
		}
		switch {
		case rest == "" || rest[0] == ':' || rest[0] == '[':
			return "", true
		case rest[0] == '.':
			field, _, _ := strings.Cut(rest[1:], ".")
			field, _, _ = strings.Cut(field, "[")
			return field, true
		}
	}
	return "", false
}

// JSONPathReferences returns the JSON path references in raw, read as a value
// of the field.
func (f Field) JSONPathReferences(raw string) []JSONPathReference {
	var out []JSONPathReference
	for _, ref := range scanReferences(raw, f.escapesDollar()) {
		if !ref.Braced || ref.Kind != referenceEval {
			continue
		}
		name, path, ok := referenceParts(ref.Raw)
		if !ok {
			continue
		}
		field := path[1:]
		if end := strings.IndexAny(field, ".[:"); end >= 0 {
			field = field[:end]
		}
		if !validOutputPathSegment(field) || isStepRuntimeOutputPath("."+field) {
			continue
		}
		out = append(out, JSONPathReference{Expression: ref.Raw, Name: name, Field: field, Path: path})
	}
	return out
}

// StepPropertyReferences returns the short step references in raw, read as a
// value of the field.
func (f Field) StepPropertyReferences(raw string) []StepPropertyReference {
	var out []StepPropertyReference
	for _, ref := range scanReferences(raw, f.escapesDollar()) {
		if !ref.Braced || ref.Kind != referenceEval {
			continue
		}
		name, path, ok := referenceParts(ref.Raw)
		if !ok || !isStepRuntimeOutputPath(path) {
			continue
		}
		property, rest := path[1:], ""
		if end := strings.IndexAny(property, ".[:"); end >= 0 {
			property, rest = property[:end], property[end:]
		}
		field := ""
		if after, ok := strings.CutPrefix(rest, "."); ok {
			field = after
			if end := strings.IndexAny(field, ".[:"); end >= 0 {
				field = field[:end]
			}
		}
		if !validOutputPathSegment(field) {
			field = ""
		}
		out = append(out, StepPropertyReference{Expression: ref.Raw, StepID: name, Property: property, Field: field, Path: path})
	}
	return out
}

// unqualifiedItemFieldReferences returns each unescaped ${alias.field} token in
// raw: a foreach item field written without the foreach namespace. Only fields
// that ${foreach.alias.field} accepts unquoted are reported.
func unqualifiedItemFieldReferences(raw, alias string, escapes bool) []string {
	var tokens []string
	for _, ref := range scanReferences(raw, escapes) {
		if ref.Kind != referenceEval || !ref.Braced || ref.Raw != "${"+ref.Expr+"}" {
			continue
		}
		if len(ref.Segments) == 2 && ref.Segments[0] == alias && validItemFieldSegment(ref.Segments[1]) {
			tokens = append(tokens, ref.Raw)
		}
	}
	return tokens
}

func isStepRuntimeOutputPath(path string) bool {
	if strings.HasPrefix(path, ".output.") || strings.HasPrefix(path, ".output[") ||
		strings.HasPrefix(path, ".outputs.") || strings.HasPrefix(path, ".outputs[") {
		return true
	}
	property, _, err := parseStepReference(path)
	if err != nil {
		return false
	}
	switch property {
	case ".stdout", ".stderr", ".exitCode", ".exit_code", ".output", ".outputs":
		return true
	default:
		return false
	}
}

// ParseStepOutputReferenceToken parses an exact Spec 007 reference token.
func ParseStepOutputReferenceToken(token string) (StepOutputReference, bool) {
	if !strings.HasPrefix(token, "${") || !strings.HasSuffix(token, "}") {
		return StepOutputReference{}, false
	}
	expr := strings.TrimSpace(token[2 : len(token)-1])
	return parseStepOutputReference(classifyBracedReference(token, expr, 0, len(token)))
}

func validStepOutputStepName(name string) bool {
	return bindingNamePattern.MatchString(name)
}

func validOutputPathSegment(segment string) bool {
	if segment == "" {
		return false
	}
	for i, r := range segment {
		if i == 0 {
			if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || r == '_' {
				continue
			}
			return false
		}
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			continue
		}
		return false
	}
	return true
}

// validItemFieldSegment reports whether segment names a foreach item field
// without quoting: a letter or underscore followed by letters, marks, digits,
// or underscores, in any script.
func validItemFieldSegment(segment string) bool {
	if segment == "" {
		return false
	}
	for i, r := range segment {
		switch {
		case unicode.IsLetter(r) || r == '_':
		case i > 0 && (unicode.IsMark(r) || unicode.IsDigit(r)):
		default:
			return false
		}
	}
	return true
}
