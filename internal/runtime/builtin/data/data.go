// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package data

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/dagucloud/dagu/v2/internal/cmn/datapath"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/jsonutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/textenc"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"gopkg.in/yaml.v3"
)

const (
	executorType = "data"

	opConvert = "convert"
	opPick    = "pick"
	opFilter  = "filter"

	formatJSON = "json"
	formatYAML = "yaml"
	formatCSV  = "csv"
	formatTSV  = "tsv"
	formatText = "text"
)

var (
	errConfig      = errors.New("data: configuration error")
	errUnsupported = errors.New("data: unsupported operation")
)

var _ executor.Executor = (*executorImpl)(nil)

type executorImpl struct {
	mu      sync.Mutex
	stdout  io.Writer
	stderr  io.Writer
	cfg     config
	op      string
	workDir string
}

func init() {
	executor.RegisterExecutor(executorType, newExecutor, validateStep, registry.ExecutorCapabilities{
		Command:    true,
		PathInputs: []string{"input"},
	})
}

func newExecutor(ctx context.Context, step ir.Step) (executor.Executor, error) {
	var cfg config
	if err := decodeConfig(step.ExecutorConfig.Config, &cfg); err != nil {
		return nil, err
	}

	op := stepOperation(step)
	if err := validateConfig(op, cfg); err != nil {
		return nil, err
	}

	env := runtime.GetEnv(ctx)
	return &executorImpl{
		stdout:  os.Stdout,
		stderr:  os.Stderr,
		cfg:     cfg,
		op:      op,
		workDir: env.WorkingDir,
	}, nil
}

func validateStep(step ir.Step) error {
	if step.ExecutorConfig.Type != executorType {
		return nil
	}
	var cfg config
	if err := decodeConfig(step.ExecutorConfig.Config, &cfg); err != nil {
		return err
	}
	return validateConfig(stepOperation(step), cfg)
}

func stepOperation(step ir.Step) string {
	if len(step.Commands) == 0 {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(step.Commands[0].Command))
}

func (e *executorImpl) SetStdout(out io.Writer) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stdout = out
}

func (e *executorImpl) SetStderr(out io.Writer) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stderr = out
}

func (*executorImpl) Kill(_ os.Signal) error { return nil }

func (e *executorImpl) Run(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	switch e.op {
	case opConvert:
		return e.runConvert()
	case opPick:
		return e.runPick(ctx)
	case opFilter:
		return e.runFilter(ctx)
	default:
		return fmt.Errorf("%w: %q", errUnsupported, e.op)
	}
}

func (e *executorImpl) runConvert() error {
	value, err := e.readValue()
	if err != nil {
		return err
	}

	parsed, err := parseValue(e.cfg, value)
	if err != nil {
		return err
	}

	return writeValue(e.stdout, e.cfg, parsed)
}

func (e *executorImpl) runPick(ctx context.Context) error {
	value, err := e.readValue()
	if err != nil {
		return err
	}

	parsed, err := parseValue(e.cfg, value)
	if err != nil {
		return err
	}

	selected, ok := datapath.Select(ctx, "data.pick", parsed, e.cfg.Select)
	if !ok {
		return fmt.Errorf("data pick: failed to resolve select path %q", e.cfg.Select)
	}

	if e.cfg.Raw {
		return writeRawValue(e.stdout, selected)
	}

	outCfg := e.cfg
	if strings.TrimSpace(outCfg.To) == "" {
		outCfg.To = formatJSON
	}
	return writeValue(e.stdout, outCfg, selected)
}

func (e *executorImpl) readValue() (any, error) {
	if e.cfg.hasData {
		return e.cfg.Data, nil
	}

	inputPath := e.cfg.Input
	if !filepath.IsAbs(inputPath) {
		inputPath = filepath.Join(e.workDir, inputPath)
	}
	inputPath = filepath.Clean(inputPath)

	data, err := fileutil.ReadFile(inputPath)
	if err != nil {
		return nil, fmt.Errorf("data: reading input file %q: %w", inputPath, err)
	}
	return string(data), nil
}

func parseValue(cfg config, value any) (any, error) {
	format := strings.ToLower(cfg.From)
	switch format {
	case formatJSON:
		return parseJSON(value)
	case formatYAML:
		// YAML output can hold a timestamp; every other output is text.
		keepTimestamps := strings.EqualFold(cfg.To, formatYAML) && !cfg.Raw
		return parseYAML(value, keepTimestamps)
	case formatCSV, formatTSV:
		raw, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("data: %s input must be a string or input file", format)
		}
		return parseDelimited(raw, cfg)
	case formatText:
		return stringifyText(value), nil
	default:
		return nil, fmt.Errorf("%w: unsupported from format %q", errConfig, cfg.From)
	}
}

func parseJSON(value any) (any, error) {
	raw, ok := value.(string)
	if !ok {
		return value, nil
	}
	decoded, err := cmnvalue.DecodeJSON([]byte(raw))
	if err != nil {
		return nil, fmt.Errorf("data: failed to decode JSON: %w", err)
	}
	return decoded, nil
}

func parseYAML(value any, keepTimestamps bool) (any, error) {
	raw, ok := value.(string)
	if !ok {
		return value, nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		return nil, fmt.Errorf("data: failed to decode YAML: %w", err)
	}
	timestampsAsText(&doc, keepTimestamps)
	// Random, so that no text of the input can start with it.
	bigIntMark := rand.Text()
	markBigInts(&doc, bigIntMark)
	var decoded any
	if err := doc.Decode(&decoded); err != nil {
		return nil, fmt.Errorf("data: failed to decode YAML: %w", err)
	}
	return normalizeYAMLValue(decoded, bigIntMark), nil
}

// timestampsAsText makes timestamps decode to the text they are written as,
// because a time.Time loses it. Map keys are always text; keepValues leaves
// the other timestamps as they are.
func timestampsAsText(node *yaml.Node, keepValues bool) {
	for i, child := range node.Content {
		switch {
		case !keepValues:
			if isTimestamp(child) {
				child.Tag = "!!str"
			}
		case node.Kind == yaml.MappingNode && i%2 == 0:
			// The key gets a node of its own, since an alias used as a value
			// can share the node the key is written as.
			key := child
			if key.Kind == yaml.AliasNode {
				key = key.Alias
			}
			if isTimestamp(key) {
				node.Content[i] = &yaml.Node{
					Kind: yaml.ScalarNode, Tag: "!!str", Value: key.Value,
					Line: child.Line, Column: child.Column,
				}
			}
		}
		timestampsAsText(child, keepValues)
	}
}

// isTimestamp reports a scalar that decodes as a timestamp. Text tagged
// !!timestamp that is no timestamp keeps its tag, so decoding rejects it.
func isTimestamp(node *yaml.Node) bool {
	var t time.Time
	return node.Kind == yaml.ScalarNode && node.ShortTag() == "!!timestamp" && node.Decode(&t) == nil
}

// markBigInts makes integers that do not fit in 64 bits decode to text, mark
// followed by the digits, because YAML would round them to a float64.
// normalizeYAMLValue turns that text into a json.Number. Map keys are always
// text and need no mark.
func markBigInts(node *yaml.Node, mark string) {
	for i, child := range node.Content {
		// An alias shares the node of its anchor, which can be a map key.
		scalar := child
		if scalar.Kind == yaml.AliasNode {
			scalar = scalar.Alias
		}
		digits, ok := strings.CutPrefix(scalar.Value, mark)
		if !ok {
			digits, ok = bigIntDigits(scalar)
		}
		switch {
		case !ok:
		case node.Kind == yaml.MappingNode && i%2 == 0:
			node.Content[i] = &yaml.Node{
				Kind: yaml.ScalarNode, Tag: "!!str", Value: digits,
				Line: child.Line, Column: child.Column,
			}
		default:
			scalar.Tag, scalar.Value = "!!str", mark+digits
		}
		markBigInts(child, mark)
	}
}

// bigIntDigits returns the decimal digits of a scalar written as an integer
// that YAML decodes as a float64. A number tagged !!float is no integer.
func bigIntDigits(node *yaml.Node) (string, bool) {
	if node.Kind != yaml.ScalarNode || node.Style&yaml.TaggedStyle != 0 || node.ShortTag() != "!!float" {
		return "", false
	}
	n, ok := new(big.Int).SetString(strings.ReplaceAll(node.Value, "_", ""), 10)
	if !ok {
		return "", false
	}
	return n.String(), true
}

func parseDelimited(raw string, cfg config) (any, error) {
	reader := csv.NewReader(strings.NewReader(strings.TrimPrefix(raw, textenc.UTF8BOM)))
	reader.Comma = delimiterFor(cfg)
	reader.LazyQuotes = true
	// With a tab as the delimiter, trimming would also drop empty fields.
	reader.TrimLeadingSpace = !unicode.IsSpace(reader.Comma)

	records, err := reader.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("data: failed to decode %s: %w", cfg.From, err)
	}
	if len(records) == 0 {
		return []any{}, nil
	}

	hasHeader := true
	if cfg.HasHeader != nil {
		hasHeader = *cfg.HasHeader
	}

	var columns []string
	var rows [][]string
	switch {
	case hasHeader:
		columns = records[0]
		rows = records[1:]
	case len(cfg.Columns) > 0:
		columns = cfg.Columns
		rows = records
	default:
		result := make([]any, len(records))
		for i, record := range records {
			row := make([]any, len(record))
			for j, field := range record {
				row[j] = field
			}
			result[i] = row
		}
		return result, nil
	}

	result := make([]any, len(rows))
	for i, record := range rows {
		row := make(map[string]any, len(columns))
		for colIdx, column := range columns {
			value := ""
			if colIdx < len(record) {
				value = record[colIdx]
			}
			row[column] = value
		}
		result[i] = row
	}
	return result, nil
}

func writeValue(w io.Writer, cfg config, value any) error {
	switch strings.ToLower(cfg.To) {
	case formatJSON:
		data, err := jsonutil.MarshalUnescaped(value)
		if err != nil {
			return fmt.Errorf("data: failed to encode JSON: %w", err)
		}
		var indented bytes.Buffer
		if err := json.Indent(&indented, data, "", "  "); err != nil {
			return fmt.Errorf("data: failed to encode JSON: %w", err)
		}
		data = indented.Bytes()
		_, err = fmt.Fprintln(w, string(data))
		return err
	case formatYAML:
		data, err := yaml.Marshal(yamlNumbers(value))
		if err != nil {
			return fmt.Errorf("data: failed to encode YAML: %w", err)
		}
		_, err = w.Write(data)
		return err
	case formatCSV, formatTSV:
		return writeDelimited(w, cfg, value)
	case formatText:
		_, err := fmt.Fprint(w, stringifyText(value))
		return err
	default:
		return fmt.Errorf("%w: unsupported to format %q", errConfig, cfg.To)
	}
}

// yamlNumbers returns value with each json.Number and big.Int, which a select
// expression can compute, as a plain YAML scalar. YAML would otherwise quote
// them as strings.
func yamlNumbers(value any) any {
	switch typed := value.(type) {
	case json.Number:
		return &yaml.Node{Kind: yaml.ScalarNode, Value: typed.String()}
	case *big.Int:
		return &yaml.Node{Kind: yaml.ScalarNode, Value: typed.String()}
	case map[string]any:
		result := make(map[string]any, len(typed))
		for key, val := range typed {
			result[key] = yamlNumbers(val)
		}
		return result
	case []any:
		result := make([]any, len(typed))
		for i, val := range typed {
			result[i] = yamlNumbers(val)
		}
		return result
	default:
		return value
	}
}

func writeDelimited(w io.Writer, cfg config, value any) error {
	writer := csv.NewWriter(w)
	writer.Comma = delimiterFor(config{To: cfg.To, Delimiter: cfg.Delimiter})

	rows, columns, err := tabularRows(value, cfg.Columns)
	if err != nil {
		return err
	}

	headers := true
	if cfg.Headers != nil {
		headers = *cfg.Headers
	}
	if headers && len(columns) > 0 {
		if err := writer.Write(columns); err != nil {
			return err
		}
	}
	for _, row := range rows {
		if err := writer.Write(row); err != nil {
			return err
		}
	}
	writer.Flush()
	return writer.Error()
}

func tabularRows(value any, preferredColumns []string) ([][]string, []string, error) {
	items, ok := asSlice(value)
	if !ok {
		return nil, nil, fmt.Errorf("data: %s output requires an array input", formatCSV)
	}
	if len(items) == 0 {
		return nil, preferredColumns, nil
	}

	if _, ok := asMap(items[0]); ok {
		columns := preferredColumns
		if len(columns) == 0 {
			columns = collectColumns(items)
		}
		rows := make([][]string, 0, len(items))
		for _, item := range items {
			rowMap, ok := asMap(item)
			if !ok {
				return nil, nil, fmt.Errorf("data: cannot mix object and array rows in delimited output")
			}
			row := make([]string, len(columns))
			for i, column := range columns {
				row[i] = cellString(rowMap[column])
			}
			rows = append(rows, row)
		}
		return rows, columns, nil
	}

	rows := make([][]string, 0, len(items))
	for _, item := range items {
		fields, ok := asSlice(item)
		if !ok {
			return nil, nil, fmt.Errorf("data: delimited output rows must be objects or arrays")
		}
		row := make([]string, len(fields))
		for i, field := range fields {
			row[i] = cellString(field)
		}
		rows = append(rows, row)
	}
	return rows, preferredColumns, nil
}

func collectColumns(items []any) []string {
	seen := make(map[string]struct{})
	for _, item := range items {
		rowMap, ok := asMap(item)
		if !ok {
			continue
		}
		for key := range rowMap {
			seen[key] = struct{}{}
		}
	}
	columns := make([]string, 0, len(seen))
	for key := range seen {
		columns = append(columns, key)
	}
	sort.Strings(columns)
	return columns
}

func asMap(value any) (map[string]any, bool) {
	switch typed := value.(type) {
	case map[string]any:
		return typed, true
	case map[any]any:
		result := make(map[string]any, len(typed))
		for key, val := range typed {
			result[fmt.Sprint(key)] = val
		}
		return result, true
	default:
		return nil, false
	}
}

func asSlice(value any) ([]any, bool) {
	switch typed := value.(type) {
	case []any:
		return typed, true
	case []map[string]any:
		result := make([]any, len(typed))
		for i, val := range typed {
			result[i] = val
		}
		return result, true
	case [][]any:
		result := make([]any, len(typed))
		for i, val := range typed {
			result[i] = val
		}
		return result, true
	default:
		return nil, false
	}
}

func delimiterFor(cfg config) rune {
	if cfg.Delimiter != "" {
		return []rune(cfg.Delimiter)[0]
	}
	switch strings.ToLower(firstNonEmpty(cfg.From, cfg.To)) {
	case formatTSV:
		return '\t'
	default:
		return ','
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func stringifyText(value any) string {
	if value == nil {
		return ""
	}
	if str, ok := value.(string); ok {
		return str
	}
	data, err := jsonutil.MarshalUnescaped(value)
	if err == nil {
		return string(data)
	}
	return fmt.Sprint(value)
}

func cellString(value any) string {
	if value == nil {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return typed
	case []byte:
		return string(typed)
	case float64:
		return floatString(typed)
	case map[string]any, []any:
		data, err := jsonutil.MarshalUnescaped(typed)
		if err == nil {
			return string(data)
		}
	}
	return fmt.Sprint(value)
}

// floatString writes a number as JSON does, so a whole number decoded from
// JSON, such as 12345678, is not written as 1.2345678e+07. A value JSON
// cannot hold, such as a YAML .nan, is written as Go formats it.
func floatString(value float64) string {
	if data, err := json.Marshal(value); err == nil {
		return string(data)
	}
	return fmt.Sprint(value)
}

func writeRawValue(w io.Writer, value any) error {
	switch typed := value.(type) {
	case nil:
		_, err := fmt.Fprintln(w)
		return err
	case string:
		_, err := fmt.Fprintln(w, typed)
		return err
	case bool:
		_, err := fmt.Fprintln(w, typed)
		return err
	case float64:
		_, err := fmt.Fprintln(w, floatString(typed))
		return err
	case float32, int, int64, int32, uint, uint64, uint32:
		_, err := fmt.Fprintln(w, typed)
		return err
	default:
		data, err := jsonutil.MarshalUnescaped(typed)
		if err != nil {
			return fmt.Errorf("data pick: failed to encode raw value: %w", err)
		}
		_, err = fmt.Fprintln(w, string(data))
		return err
	}
}

func normalizeYAMLValue(value any, bigIntMark string) any {
	switch typed := value.(type) {
	case map[string]any:
		result := make(map[string]any, len(typed))
		for key, val := range typed {
			result[key] = normalizeYAMLValue(val, bigIntMark)
		}
		return result
	case map[any]any:
		result := make(map[string]any, len(typed))
		for key, val := range typed {
			result[fmt.Sprint(key)] = normalizeYAMLValue(val, bigIntMark)
		}
		return result
	case []any:
		result := make([]any, len(typed))
		for i, val := range typed {
			result[i] = normalizeYAMLValue(val, bigIntMark)
		}
		return result
	case string:
		if digits, ok := strings.CutPrefix(typed, bigIntMark); ok {
			return json.Number(digits)
		}
		return typed
	default:
		return typed
	}
}
