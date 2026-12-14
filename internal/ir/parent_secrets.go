// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import "strings"

// SecretSpanField names the stored input of a run that a SecretSpan points
// into.
type SecretSpanField string

const (
	SecretSpanParams       SecretSpanField = "params"
	SecretSpanParamsList   SecretSpanField = "paramsList"
	SecretSpanParallelItem SecretSpanField = "parallelItem"
)

// SecretSpan is the byte range [Start, End) of a secret value as written in
// one stored input of a run. Index names the entry of ParamsList.
type SecretSpan struct {
	Field SecretSpanField `json:"field"`
	Index int             `json:"index,omitempty"`
	Start int             `json:"start"`
	End   int             `json:"end"`
}

// SetParentSecrets sets ParentSecretSpans to where each of values occurs as
// written in the params or the parallel item of s. A value that occurs in
// none of them is not recorded.
func (s *DAGRunStatus) SetParentSecrets(values []string) {
	s.ParentSecretSpans = nil
	for _, value := range values {
		if span, ok := s.locateSecret(value); ok {
			s.ParentSecretSpans = append(s.ParentSecretSpans, span)
		}
	}
}

// ParentSecrets returns the values that ParentSecretSpans locate in s. A span
// outside its input is skipped.
func (s *DAGRunStatus) ParentSecrets() []string {
	var values []string
	for _, span := range s.ParentSecretSpans {
		text, ok := s.spanInput(span)
		if !ok || span.Start < 0 || span.Start >= span.End || span.End > len(text) {
			continue
		}
		values = append(values, text[span.Start:span.End])
	}
	return values
}

func (s *DAGRunStatus) locateSecret(value string) (SecretSpan, bool) {
	if value == "" {
		return SecretSpan{}, false
	}
	for i, param := range s.ParamsList {
		if at := strings.Index(param, value); at >= 0 {
			return SecretSpan{Field: SecretSpanParamsList, Index: i, Start: at, End: at + len(value)}, true
		}
	}
	for _, field := range []SecretSpanField{SecretSpanParams, SecretSpanParallelItem} {
		text, _ := s.spanInput(SecretSpan{Field: field})
		if at := strings.Index(text, value); at >= 0 {
			return SecretSpan{Field: field, Start: at, End: at + len(value)}, true
		}
	}
	return SecretSpan{}, false
}

func (s *DAGRunStatus) spanInput(span SecretSpan) (string, bool) {
	switch span.Field {
	case SecretSpanParams:
		return s.Params, true
	case SecretSpanParamsList:
		if span.Index < 0 || span.Index >= len(s.ParamsList) {
			return "", false
		}
		return s.ParamsList[span.Index], true
	case SecretSpanParallelItem:
		return s.ParallelItem, true
	}
	return "", false
}
