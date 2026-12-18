// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sql

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

type namedParamSpan struct {
	start int
	end   int
	name  string
}

func isParamStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isParamPart(c byte) bool {
	return isParamStart(c) || (c >= '0' && c <= '9')
}

func matchDollarQuoteTag(s string, start int) (string, bool) {
	if start+1 >= len(s) || s[start] != '$' {
		return "", false
	}
	if s[start+1] == '$' {
		return "$$", true
	}
	if !isParamStart(s[start+1]) {
		return "", false
	}
	j := start + 2
	for j < len(s) && isParamPart(s[j]) {
		j++
	}
	if j < len(s) && s[j] == '$' {
		return s[start : j+1], true
	}
	return "", false
}

// scanSQLCode walks query outside SQL string literals ('...', $tag$...$tag$),
// quoted identifiers ("..."), and comments (-- ..., /* ... */), invoking visit
// at each unquoted code position. If visit returns next > i, scanning resumes
// at next; otherwise it advances by one byte.
func scanSQLCode(query string, visit func(i int) int) {
	n := len(query)
	for i := 0; i < n; {
		c := query[i]
		switch {
		case c == '\'' || c == '"':
			quote := c
			i++
			for i < n {
				if query[i] == quote {
					if i+1 < n && query[i+1] == quote {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
		case c == '-' && i+1 < n && query[i+1] == '-':
			i += 2
			for i < n && query[i] != '\n' && query[i] != '\r' {
				i++
			}
		case c == '/' && i+1 < n && query[i+1] == '*':
			depth := 1
			i += 2
			for i < n && depth > 0 {
				if query[i] == '/' && i+1 < n && query[i+1] == '*' {
					depth++
					i += 2
				} else if query[i] == '*' && i+1 < n && query[i+1] == '/' {
					depth--
					i += 2
				} else {
					i++
				}
			}
		case c == '$':
			if tag, ok := matchDollarQuoteTag(query, i); ok {
				i += len(tag)
				if end := strings.Index(query[i:], tag); end >= 0 {
					i += end + len(tag)
				} else {
					i = n
				}
				continue
			}
			if next := visit(i); next > i {
				i = next
			} else {
				i++
			}
		default:
			if next := visit(i); next > i {
				i = next
			} else {
				i++
			}
		}
	}
}

func findNamedParams(query string) []namedParamSpan {
	var spans []namedParamSpan
	scanSQLCode(query, func(i int) int {
		if query[i] != ':' {
			return 0
		}
		if i+1 < len(query) && query[i+1] == ':' {
			// PostgreSQL ::type cast operator.
			return i + 2
		}
		if i+1 < len(query) && isParamStart(query[i+1]) {
			j := i + 2
			for j < len(query) && isParamPart(query[j]) {
				j++
			}
			spans = append(spans, namedParamSpan{
				start: i,
				end:   j,
				name:  query[i+1 : j],
			})
			return j
		}
		return 0
	})
	return spans
}

// ConvertNamedToPositional converts named parameters (:param) to positional parameters ($1, $2, ...).
// Returns the converted query and ordered parameter values.
func ConvertNamedToPositional(query string, params map[string]any, placeholder string) (string, []any, error) {
	if params == nil {
		return query, nil, nil
	}

	// Find all named parameters in the query outside literals, comments, and :: casts
	spans := findNamedParams(query)
	if len(spans) == 0 {
		return query, nil, nil
	}

	// Track parameter positions for deduplication
	paramPositions := make(map[string]int)
	var orderedParams []any
	var result strings.Builder

	lastEnd := 0
	for _, span := range spans {
		paramName := span.name

		// Check if parameter exists in params map
		value, ok := params[paramName]
		if !ok {
			return "", nil, fmt.Errorf("parameter %q not found in params", paramName)
		}

		// Write text before this parameter
		result.WriteString(query[lastEnd:span.start])

		// Get or assign position for this parameter
		pos, exists := paramPositions[paramName]
		if !exists {
			orderedParams = append(orderedParams, value)
			pos = len(orderedParams)
			paramPositions[paramName] = pos
		}

		// Write the positional placeholder
		if placeholder == "?" {
			// For ? placeholder (SQLite), each occurrence needs its own parameter value
			result.WriteString("?")
			if exists {
				// Duplicate the value for repeated parameters
				orderedParams = append(orderedParams, value)
			}
		} else {
			// For $N placeholder (PostgreSQL), reuse the same position
			result.WriteString(placeholder + strconv.Itoa(pos))
		}

		lastEnd = span.end
	}

	// Write remaining text after last parameter
	result.WriteString(query[lastEnd:])

	return result.String(), orderedParams, nil
}

// ConvertPositionalParams validates and returns positional parameters.
// Ensures the query has the correct number of placeholders.
func ConvertPositionalParams(query string, params []any, placeholder string) ([]any, error) {
	if params == nil {
		return nil, nil
	}

	// Count placeholders outside SQL string literals, quoted identifiers, and comments
	var count int
	if placeholder == "?" {
		scanSQLCode(query, func(i int) int {
			if query[i] == '?' {
				count++
			}
			return 0
		})
	} else {
		scanSQLCode(query, func(i int) int {
			if query[i] != '$' || i+1 >= len(query) || query[i+1] < '0' || query[i+1] > '9' {
				return 0
			}
			j := i + 1
			for j < len(query) && query[j] >= '0' && query[j] <= '9' {
				j++
			}
			if n, err := strconv.Atoi(query[i+1 : j]); err == nil && n > count {
				count = n
			}
			return j
		})
	}

	if count != len(params) {
		return nil, fmt.Errorf("parameter count mismatch: query has %d placeholders but %d parameters provided", count, len(params))
	}

	return params, nil
}

// PrepareParams prepares parameters for query execution.
// Handles both named and positional parameters.
func PrepareParams(query string, cfg *Config, driver Driver) (string, []any, error) {
	// Check for named parameters
	if namedParams, ok := cfg.GetNamedParams(); ok {
		return driver.ConvertNamedParams(query, namedParams)
	}

	// Check for positional parameters
	if positionalParams, ok := cfg.GetPositionalParams(); ok {
		params, err := ConvertPositionalParams(query, positionalParams, driver.PlaceholderFormat())
		return query, params, err
	}

	// No parameters
	return query, nil, nil
}

// SanitizeIdentifier sanitizes a SQL identifier (table/column name) to prevent injection.
// Only allows alphanumeric characters, underscores, and dots (for schema.table notation).
func SanitizeIdentifier(identifier string) (string, error) {
	// Check for empty string
	if identifier == "" {
		return "", fmt.Errorf("identifier cannot be empty")
	}

	// Validate characters
	for i, r := range identifier {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') &&
			(r < '0' || r > '9') && r != '_' && r != '.' {
			return "", fmt.Errorf("invalid character %q at position %d in identifier %q", r, i, identifier)
		}
	}

	// First character cannot be a digit
	if identifier[0] >= '0' && identifier[0] <= '9' {
		return "", fmt.Errorf("identifier %q cannot start with a digit", identifier)
	}

	return identifier, nil
}

// ExtractParamNames extracts parameter names from a query with named parameters.
// Returns the names in the order they appear.
func ExtractParamNames(query string) []string {
	spans := findNamedParams(query)
	seen := make(map[string]bool)
	var names []string

	for _, span := range spans {
		if !seen[span.name] {
			seen[span.name] = true
			names = append(names, span.name)
		}
	}

	return names
}

// ValidateParams checks if all required parameters are provided.
func ValidateParams(query string, params map[string]any) error {
	required := ExtractParamNames(query)
	var missing []string

	for _, name := range required {
		if _, ok := params[name]; !ok {
			missing = append(missing, name)
		}
	}

	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("missing required parameters: %s", strings.Join(missing, ", "))
	}

	return nil
}
