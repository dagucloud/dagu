// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package stringutil

import (
	cryptorand "crypto/rand"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	legacyTimeFormat = "2006-01-02 15:04:05"

	// TimestampLayout is the layout of the run and step timestamps that
	// FormatTime writes. It always has three fractional digits, so values keep
	// a stable length and sort as plain strings when they share a zone.
	TimestampLayout = "2006-01-02T15:04:05.000Z07:00"
)

// FormatTime returns the time with millisecond precision in TimestampLayout.
// A zero time gives an empty string.
func FormatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}

	return t.Format(TimestampLayout)
}

// FormatTimeSeconds returns the time with second precision in RFC 3339. A zero
// time gives an empty string. Use it for a time that is not a run or step
// timestamp, such as a license date or a time shown to the user.
func FormatTimeSeconds(t time.Time) string {
	if t.IsZero() {
		return ""
	}

	return t.Format(time.RFC3339)
}

// ParseTime parses a time string. It accepts TimestampLayout, RFC 3339 values
// with or without a fraction (the format of older status files), and the
// legacy layout. An empty string and "-" give the zero time.
func ParseTime(val string) (time.Time, error) {
	if val == "" || val == "-" {
		return time.Time{}, nil
	}
	// The RFC3339 layout also accepts a fractional second, so it reads both
	// second-precision and millisecond-precision values.
	if t, err := time.ParseInLocation(time.RFC3339, val, time.Local); err == nil {
		return t, nil
	}
	return time.ParseInLocation(legacyTimeFormat, val, time.Local)
}

// TruncString returns truncated string.
func TruncString(val string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(val) > max {
		return val[:max]
	}
	return val
}

// TruncUTF8Bytes returns at most max bytes without splitting a UTF-8 codepoint.
func TruncUTF8Bytes(val string, max int) string {
	if max <= 0 {
		return ""
	}
	val = strings.ToValidUTF8(val, "\uFFFD")
	if len(val) <= max {
		return val
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(val[cut]) {
		cut--
	}
	return val[:cut]
}

// ParseBool parses a boolean value from the given input.
func ParseBool(value any) (bool, error) {
	switch v := value.(type) {
	case string:
		return strconv.ParseBool(v)
	case bool:
		return v, nil
	default:
		return false, fmt.Errorf("unsupported type %T for bool (value: %+v)", value, value)
	}
}

// RemoveQuotes removes leading and trailing double quotes from a string if present,
// and unescapes the content using strconv.Unquote.
func RemoveQuotes(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		unquoted, err := strconv.Unquote(s)
		if err == nil {
			return unquoted
		}
		// If unquoting fails (e.g., malformed string literal),
		// fall back to returning the original string.
	}
	return s
}

// ScreamingSnakeToCamel converts a SCREAMING_SNAKE_CASE string to camelCase.
// Example: TOTAL_COUNT -> totalCount, MY_VAR -> myVar, FOO -> foo
func ScreamingSnakeToCamel(s string) string {
	parts := strings.Split(s, "_")
	if len(parts) == 0 {
		return ""
	}

	var result strings.Builder
	isFirst := true
	for _, part := range parts {
		if part == "" {
			continue
		}
		lower := strings.ToLower(part)
		if isFirst {
			result.WriteString(lower)
			isFirst = false
		} else {
			result.WriteString(UpperFirst(lower))
		}
	}

	return result.String()
}

// KebabToCamel converts a kebab-case string to camelCase.
func KebabToCamel(s string) string {
	parts := strings.Split(s, "-")
	if len(parts) == 0 {
		return ""
	}

	var result strings.Builder
	isFirst := true
	for _, part := range parts {
		if part == "" {
			continue
		}
		if isFirst {
			result.WriteString(part)
			isFirst = false
		} else {
			result.WriteString(UpperFirst(part))
		}
	}

	return result.String()
}

// UpperFirst returns s with its first rune converted to title case.
// An empty string is returned unchanged.
func UpperFirst(s string) string {
	if s == "" {
		return s
	}
	r, size := utf8.DecodeRuneInString(s)
	return string(unicode.ToTitle(r)) + s[size:]
}

const letterBytes = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
const (
	letterIdxBits = 6                    // 6 bits to represent a letter index
	letterIdxMask = 1<<letterIdxBits - 1 // All 1-bits, as many as letterIdxBits
)

// IsMultiLine checks if the given string contains multiple lines.
// Returns true if the string contains line separators (\n, \r\n, or \r).
func IsMultiLine(s string) bool {
	return strings.ContainsAny(s, "\n\r")
}

// IsJSON checks if the given string is valid JSON.
// Returns true if the string can be parsed as JSON, false otherwise.
func IsJSON(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	return json.Valid([]byte(s))
}

// SeparatorType represents different types of separators for parsing text
type SeparatorType int

const (
	SeparatorTypeJSON SeparatorType = iota
	SeparatorTypeNewline
	SeparatorTypeComma
	SeparatorTypeSemicolon
	SeparatorTypePipe
	SeparatorTypeTab
	SeparatorTypeQuoted
	SeparatorTypeSpace
)

// DetectSeparatorType analyzes a string to determine the most likely separator type
func DetectSeparatorType(s string) SeparatorType {
	s = strings.TrimSpace(s)
	if s == "" {
		return SeparatorTypeSpace
	}

	isValidJSON := IsJSON(s)

	// Check for JSON first (both arrays and objects)
	if isValidJSON && (strings.HasPrefix(s, "[") || strings.HasPrefix(s, "{")) {
		return SeparatorTypeJSON
	}

	// Check for multiline (newline-separated)
	if IsMultiLine(s) {
		return SeparatorTypeNewline
	}

	// Count different separators to determine the most likely one
	commaCount := strings.Count(s, ",")
	semicolonCount := strings.Count(s, ";")
	pipeCount := strings.Count(s, "|")
	tabCount := strings.Count(s, "\t")
	quoteCount := strings.Count(s, `"`)

	// Check for quoted strings pattern
	// If we have quotes and the string starts or ends with a quote, or has quote-space patterns
	if quoteCount >= 2 && (strings.HasPrefix(s, `"`) || strings.HasSuffix(s, `"`) ||
		strings.Contains(s, `" `) || strings.Contains(s, ` "`)) {
		return SeparatorTypeQuoted
	}

	// Determine the most frequent separator (excluding spaces)
	maxCount := 0
	separatorType := SeparatorTypeSpace

	if tabCount > maxCount && tabCount > 0 {
		maxCount = tabCount
		separatorType = SeparatorTypeTab
	}
	if pipeCount > maxCount && pipeCount > 0 {
		maxCount = pipeCount
		separatorType = SeparatorTypePipe
	}
	if semicolonCount > maxCount && semicolonCount > 0 {
		maxCount = semicolonCount
		separatorType = SeparatorTypeSemicolon
	}
	if commaCount > maxCount && commaCount > 0 {
		separatorType = SeparatorTypeComma
	}

	return separatorType
}

// ParseSeparatorName maps a user-facing separator name to its SeparatorType.
// Names are exact lowercase tokens. JSON and quoted-string detection have no
// name because they are only reachable through automatic detection.
func ParseSeparatorName(name string) (SeparatorType, bool) {
	switch name {
	case "newline":
		return SeparatorTypeNewline, true
	case "comma":
		return SeparatorTypeComma, true
	case "semicolon":
		return SeparatorTypeSemicolon, true
	case "pipe":
		return SeparatorTypePipe, true
	case "tab":
		return SeparatorTypeTab, true
	case "space":
		return SeparatorTypeSpace, true
	default:
		return 0, false
	}
}

// SeparatorNames lists the names accepted by ParseSeparatorName.
func SeparatorNames() []string {
	return []string{"newline", "comma", "semicolon", "pipe", "tab", "space"}
}

// SplitBySeparator splits s on exactly the given separator, trims each token
// and drops empty tokens. Unlike ParseSeparatedValues it never inspects the
// content to guess a separator, so a token may contain any other delimiter
// character, and JSON text is split like any other text.
func SplitBySeparator(s string, separator SeparatorType) []string {
	switch separator {
	case SeparatorTypeNewline:
		return parseNewlineSeparated(s)
	case SeparatorTypeComma:
		return parseDelimited(s, ",")
	case SeparatorTypeSemicolon:
		return parseDelimited(s, ";")
	case SeparatorTypePipe:
		return parseDelimited(s, "|")
	case SeparatorTypeTab:
		return parseDelimited(s, "\t")
	case SeparatorTypeSpace, SeparatorTypeJSON, SeparatorTypeQuoted:
		// JSON and quoted detection have no explicit splitting form; whitespace
		// is the only non-guessing behavior left for them.
		return parseSpaceSeparated(s)
	default:
		return parseSpaceSeparated(s)
	}
}

// ParseSeparatedValues intelligently parses a string into separate values
// based on detected separator patterns. Handles JSON arrays, various delimiters,
// quoted strings, and space-separated values.
func ParseSeparatedValues(s string) ([]string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}

	separatorType := DetectSeparatorType(s)

	switch separatorType {
	case SeparatorTypeJSON:
		// Array or object
		if strings.HasPrefix(s, "[") {
			var items []any
			// Retain float64 range validation, including numbers overwritten by
			// duplicate object keys, before decoding again without integer rounding.
			if err := json.Unmarshal([]byte(s), &items); err != nil {
				return nil, fmt.Errorf("failed to parse JSON array: %w", err)
			}
			decoder := json.NewDecoder(strings.NewReader(s))
			decoder.UseNumber()
			if err := decoder.Decode(&items); err != nil {
				return nil, fmt.Errorf("failed to parse JSON array: %w", err)
			}

			// Successfully parsed as array
			var result []string
			for _, item := range items {
				switch v := item.(type) {
				case string:
					result = append(result, v)
				case nil:
					result = append(result, "null")
				default:
					// Keep large integer digits without changing ordinary number formatting.
					normalized, err := normalizeSeparatedJSONNumbers(v)
					if err != nil {
						return nil, fmt.Errorf("failed to parse JSON array: %w", err)
					}
					jsonBytes, err := json.Marshal(normalized)
					if err != nil {
						result = append(result, fmt.Sprintf("%v", v))
					} else {
						result = append(result, string(jsonBytes))
					}
				}
			}
			return result, nil
		}

		// Single JSON object - return as is
		return []string{s}, nil

	case SeparatorTypeNewline:
		return parseNewlineSeparated(s), nil

	case SeparatorTypeComma:
		return parseDelimited(s, ","), nil

	case SeparatorTypeSemicolon:
		return parseDelimited(s, ";"), nil

	case SeparatorTypePipe:
		return parseDelimited(s, "|"), nil

	case SeparatorTypeTab:
		return parseDelimited(s, "\t"), nil

	case SeparatorTypeQuoted:
		return parseQuotedStrings(s), nil

	case SeparatorTypeSpace:
		// Check if the entire string is a valid JSON object before space-splitting
		// This handles the case where a single JSON object (not array) is output
		// e.g., {"file": "params.txt", "config": "env"}
		if IsJSON(s) {
			return []string{s}, nil
		}
		return parseSpaceSeparated(s), nil

	default:
		// Fallback to space separation, but check for JSON object first
		if IsJSON(s) {
			return []string{s}, nil
		}
		return parseSpaceSeparated(s), nil
	}
}

// normalizeSeparatedJSONNumbers preserves integer literals beyond the exact
// float64 range. Other numbers keep their previous float64 formatting, since
// the resulting strings also determine parallel child run identities.
func normalizeSeparatedJSONNumbers(v any) (any, error) {
	switch v := v.(type) {
	case json.Number:
		if !strings.ContainsAny(v.String(), ".eE") {
			const maxExactInt = 1 << 53
			i, err := v.Int64()
			if err != nil || i > maxExactInt || i < -maxExactInt {
				return v, nil
			}
		}
		return v.Float64()
	case map[string]any:
		for key, value := range v {
			normalized, err := normalizeSeparatedJSONNumbers(value)
			if err != nil {
				return nil, err
			}
			v[key] = normalized
		}
	case []any:
		for i, value := range v {
			normalized, err := normalizeSeparatedJSONNumbers(value)
			if err != nil {
				return nil, err
			}
			v[i] = normalized
		}
	}
	return v, nil
}

// parseNewlineSeparated splits a string by newlines and cleans up each line
func parseNewlineSeparated(s string) []string {
	lines := strings.FieldsFunc(s, func(r rune) bool {
		return r == '\n' || r == '\r'
	})

	var result []string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" {
			result = append(result, line)
		}
	}
	return result
}

// parseDelimited splits a string by the given delimiter and trims whitespace
func parseDelimited(s, delimiter string) []string {
	parts := strings.Split(s, delimiter)
	var result []string
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			result = append(result, part)
		}
	}
	return result
}

// isSpaceByte reports whether c is an ASCII whitespace byte. UTF-8
// continuation bytes may coincide with Unicode whitespace code points when
// interpreted as runes, so splitting on unicode.IsSpace(rune(b)) corrupts them.
func isSpaceByte(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\v', '\f', '\r':
		return true
	}
	return false
}

// isQuotedTokenSeparator reports whether c separates tokens outside quotes:
// whitespace or one of the delimiters ',', ';', and '|'.
func isQuotedTokenSeparator(c byte) bool {
	return isSpaceByte(c) || c == ',' || c == ';' || c == '|'
}

// parseQuotedStrings splits s into tokens. A double-quoted group is one token
// with its content kept verbatim; outside quotes, whitespace, ',', ';', and
// '|' separate tokens.
func parseQuotedStrings(s string) []string {
	var result []string
	var current strings.Builder
	inQuotes := false
	i := 0

	for i < len(s) {
		c := s[i]

		if c == '"' {
			if inQuotes {
				// End of quoted string
				result = append(result, current.String())
				current.Reset()
				inQuotes = false
			} else {
				// Start of quoted string
				inQuotes = true
			}
		} else if inQuotes {
			// Inside quotes, collect everything
			current.WriteByte(c)
		} else if !isQuotedTokenSeparator(c) {
			// Outside quotes, collect characters up to a separator as unquoted value
			for i < len(s) && !isQuotedTokenSeparator(s[i]) && s[i] != '"' {
				current.WriteByte(s[i])
				i++
			}
			if current.Len() > 0 {
				result = append(result, current.String())
				current.Reset()
			}
			continue // Skip the increment at the end since we already advanced i
		}

		i++
	}

	// Handle case where string ends while in quotes
	if current.Len() > 0 {
		result = append(result, current.String())
	}

	return result
}

// parseSpaceSeparated uses strings.Fields as fallback for space-separated values
func parseSpaceSeparated(s string) []string {
	return strings.Fields(s)
}

// ExtractEmailDomain extracts the domain part from an email address.
// Returns an empty string if the email format is invalid.
func ExtractEmailDomain(email string) string {
	parts := strings.Split(email, "@")
	if len(parts) != 2 {
		return ""
	}
	return parts[1]
}

// RandomString generates a random string of length n using letters from letterBytes.
func RandomString(n int) string {
	if n <= 0 {
		return ""
	}
	b := make([]byte, n)
	randomByte := make([]byte, 1)
	for i := 0; i < n; {
		if _, err := cryptorand.Read(randomByte); err != nil {
			panic(fmt.Sprintf("stringutil.RandomString: %v", err))
		}
		idx := int(randomByte[0] & letterIdxMask)
		if idx >= len(letterBytes) {
			continue
		}
		b[i] = letterBytes[idx]
		i++
	}

	return string(b)
}
