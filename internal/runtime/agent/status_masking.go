// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v3/internal/cmn/collections"
	"github.com/dagucloud/dagu/v3/internal/cmn/masking"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

func (a *Agent) maskStatusSecrets(status *ir.DAGRunStatus) {
	// Last, since a cut can leave part of a secret that the mask then misses.
	defer cutWaitReasons(status)
	masker := a.statusSecretMasker()
	if masker == nil {
		return
	}

	for _, node := range status.Nodes {
		maskNodeSecrets(masker, node)
	}
	maskNodeSecrets(masker, status.OnInit)
	maskNodeSecrets(masker, status.OnExit)
	maskNodeSecrets(masker, status.OnSuccess)
	maskNodeSecrets(masker, status.OnFailure)
	maskNodeSecrets(masker, status.OnAbort)
	maskNodeSecrets(masker, status.OnWait)
	status.Error = masker.MaskString(status.Error)
}

// statusSecretMasker returns the masker of the status. It also covers each
// registry secret value that a step fetched when it started (Spec 103).
func (a *Agent) statusSecretMasker() *masking.Masker {
	a.secretMaskerMu.Lock()
	defer a.secretMaskerMu.Unlock()
	if fetched := a.runSecrets.Pairs(); len(fetched) != a.maskedFetched {
		a.secretMasker = newStatusSecretMasker(append(slices.Clone(a.statusSecrets), fetched...))
		a.maskedFetched = len(fetched)
	}
	return a.secretMasker
}

// maskSecrets returns text with each secret of the status masked.
func (a *Agent) maskSecrets(text string) string {
	if masker := a.statusSecretMasker(); masker != nil {
		return masker.MaskString(text)
	}
	return text
}

// maskRunError returns err with each secret of the status masked in its
// text. The result unwraps to err, so errors.Is and errors.As still match.
func (a *Agent) maskRunError(err error) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	masked := a.maskSecrets(text)
	if masked == text {
		return err
	}
	return &maskedError{err: err, text: masked}
}

// maskedError is an error whose text holds each secret only masked.
type maskedError struct {
	err  error
	text string
}

func (e *maskedError) Error() string { return e.text }

func (e *maskedError) Unwrap() error { return e.err }

// inheritedSecrets returns, as NAME=value, the secrets a child run inherits
// from the scope of its parent run.
func inheritedSecrets(entries []cmnvalue.EnvEntry) []string {
	var secrets []string
	for _, entry := range entries {
		if entry.Source == cmnvalue.EnvSourceSecret {
			secrets = append(secrets, entry.Key+"="+entry.Value)
		}
	}
	return secrets
}

// newStatusSecretMasker returns a masker for run status. Stored outputs are
// JSON text, so each secret is also masked in the escaped forms JSON encoding
// gives it.
func newStatusSecretMasker(secretEnvs []string) *masking.Masker {
	if len(secretEnvs) == 0 {
		return nil
	}
	secrets := make([]string, 0, len(secretEnvs))
	for _, env := range secretEnvs {
		secrets = append(secrets, env)
		name, value, ok := strings.Cut(env, "=")
		if !ok || value == "" {
			continue
		}
		for _, escapeHTML := range []bool{true, false} {
			if escaped := jsonStringBody(value, escapeHTML); escaped != value {
				secrets = append(secrets, name+"="+escaped)
			}
		}
	}
	return masking.NewMasker(masking.SourcedEnvVars{Secrets: secrets})
}

// jsonStringBody returns value encoded as a JSON string, without the quotes.
func jsonStringBody(value string, escapeHTML bool) string {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(escapeHTML)
	if err := encoder.Encode(value); err != nil {
		return value
	}
	encoded := strings.TrimSuffix(buf.String(), "\n")
	return encoded[1 : len(encoded)-1]
}

func maskNodeSecrets(masker *masking.Masker, node *ir.Node) {
	if node == nil {
		return
	}
	node.Step = ir.MaskStep(node.Step, masker.MaskString)
	node.Error = masker.MaskString(node.Error)
	node.StatusDetails = maskNodeStatusDetails(masker, node.StatusDetails)
	node.SubRuns = maskSubRuns(masker, node.SubRuns)
	node.SubRunsRepeated = maskSubRuns(masker, node.SubRunsRepeated)
	if replaced := node.ReplacedSubRuns; replaced != nil {
		node.ReplacedSubRuns = &ir.ReplacedSubRuns{
			Iteration: replaced.Iteration, Restarts: replaced.Restarts, SubRuns: maskSubRuns(masker, replaced.SubRuns),
		}
	}
	// A node is masked on every status write, and text masked earlier no
	// longer changes, so the record starts from the earlier one.
	masked := node.MaskedOutputs.Clone()
	if masked == nil {
		masked = &ir.MaskedOutputs{}
	}
	if node.OutputVariables != nil {
		node.OutputVariables = maskOutputVariables(masker, node.OutputVariables, masked)
	}
	outputValue := maskStringPointer(masker, node.OutputValue)
	outputsValue := maskOutputDocument(masker, node.OutputsValue)
	if changed(node.OutputValue, outputValue) || changed(node.OutputsValue, outputsValue) {
		masked.Captured = true
	}
	node.OutputValue = outputValue
	node.OutputsValue = outputsValue
	stepOutputsValue := maskStepOutputs(masker, node)
	names, all := changedOutputNames(node.StepOutputsValue, stepOutputsValue)
	masked.Published = append(masked.Published, names...)
	masked.AllPublished = masked.AllPublished || all
	node.StepOutputsValue = stepOutputsValue
	node.MaskedOutputs = maskedRecord(masked)
	node.AgentSession = ir.MaskAgentSession(node.AgentSession, masker.MaskString)
	node.Sandbox = ir.MaskNodeSandbox(node.Sandbox, masker.MaskString)
	if wait := node.WaitingFor; wait != nil {
		// A copy, since the record of the attempt shares the pointer.
		masked := *wait
		masked.Target = masker.MaskString(wait.Target)
		masked.Reason = masker.MaskString(wait.Reason)
		node.WaitingFor = &masked
	}
}

// waitReasonMaxLen is the most characters that the reason of a wait keeps in
// the status.
const waitReasonMaxLen = 200

// cutWaitReasons cuts each reason of a wait in status that is longer than
// waitReasonMaxLen, and ends it with "…". The cut splits neither a character
// nor a mask.
func cutWaitReasons(status *ir.DAGRunStatus) {
	for _, node := range status.NodesInRunOrder() {
		wait := node.WaitingFor
		if wait == nil || utf8.RuneCountInString(wait.Reason) <= waitReasonMaxLen {
			continue
		}
		end := 0
		for range waitReasonMaxLen - 1 {
			_, size := utf8.DecodeRuneInString(wait.Reason[end:])
			end += size
		}
		// A mask is a run of asterisks, and a cut inside one drops it whole.
		if wait.Reason[end] == '*' {
			end = len(strings.TrimRight(wait.Reason[:end], "*"))
		}
		// A copy, since the record of the attempt shares the pointer.
		cut := *wait
		cut.Reason = wait.Reason[:end] + "…"
		node.WaitingFor = &cut
	}
}

// maskStepOutputs masks the outputs a step published. Human-task outputs are
// kept: they are operator input, stored as entered next to HumanTaskInput, and
// a resumed run reads them back from status.
func maskStepOutputs(masker *masking.Masker, node *ir.Node) *string {
	if node.Step.HumanTask != nil {
		return node.StepOutputsValue
	}
	return maskOutputDocument(masker, node.StepOutputsValue)
}

// maskOutputDocument masks a stored JSON output document, keeping it JSON,
// so a run that reuses it can still read it.
func maskOutputDocument(masker *masking.Masker, value *string) *string {
	if value == nil {
		return nil
	}
	masked := masker.MaskJSON(*value)
	return &masked
}

func maskNodeStatusDetails(masker *masking.Masker, details []ir.NodeStatusDetail) []ir.NodeStatusDetail {
	if len(details) == 0 {
		return details
	}
	masked := append([]ir.NodeStatusDetail(nil), details...)
	for i := range masked {
		masked[i].Label = masker.MaskString(masked[i].Label)
	}
	return masked
}

// maskSubRuns masks what a step passed to its child runs. The status only shows
// these values. A retry takes them from the step or from the child's own status.
func maskSubRuns(masker *masking.Masker, runs []ir.SubDAGRun) []ir.SubDAGRun {
	masked := slices.Clone(runs)
	for i := range masked {
		masked[i].Params = masker.MaskString(masked[i].Params)
		masked[i].ParallelItem = masker.MaskString(masked[i].ParallelItem)
	}
	return masked
}

// maskedRecord returns masked with its names deduplicated, or nil when
// masking changed no output.
func maskedRecord(masked *ir.MaskedOutputs) *ir.MaskedOutputs {
	masked.Variables = uniqueNames(masked.Variables)
	masked.Published = uniqueNames(masked.Published)
	if len(masked.Variables) == 0 && len(masked.Published) == 0 && !masked.AllPublished && !masked.Captured {
		return nil
	}
	return masked
}

func uniqueNames(names []string) []string {
	names = slices.DeleteFunc(names, func(name string) bool { return name == "" })
	slices.Sort(names)
	return slices.Compact(names)
}

func changed(before, after *string) bool {
	return before != nil && after != nil && *before != *after
}

func maskOutputVariables(masker *masking.Masker, values *collections.SyncMap, masked *ir.MaskedOutputs) *collections.SyncMap {
	if values == nil {
		return nil
	}
	result := &collections.SyncMap{}
	values.Range(func(key, value any) bool {
		text, ok := value.(string)
		if !ok {
			result.Store(key, value)
			return true
		}
		maskedText := masker.MaskString(text)
		// The stored text is NAME=value, and a restore reads the value after
		// the first "=", so only a changed value counts.
		_, original, _ := strings.Cut(text, "=")
		if _, restored, ok := strings.Cut(maskedText, "="); !ok || restored != original {
			name, _ := key.(string)
			masked.Variables = append(masked.Variables, name)
		}
		result.Store(key, maskedText)
		return true
	})
	return result
}

// changedOutputNames returns the top-level names of the published outputs whose
// text masking changed, and whether the names cannot be trusted: the document
// is not an object, or masking changed a key or the number of keys.
func changedOutputNames(before, after *string) ([]string, bool) {
	if before == nil || after == nil || *before == *after {
		return nil, false
	}
	var old, now map[string]json.RawMessage
	if json.Unmarshal([]byte(*before), &old) != nil || json.Unmarshal([]byte(*after), &now) != nil || len(old) != len(now) {
		return nil, true
	}
	var names []string
	for name, raw := range old {
		current, ok := now[name]
		if !ok {
			return nil, true
		}
		if !sameJSON(raw, current) {
			names = append(names, name)
		}
	}
	return names, false
}

// sameJSON reports whether two encoded values decode to the same value. The
// masking fallback re-encodes a whole document, which reorders and respaces
// values it did not mask.
func sameJSON(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	decode := func(raw json.RawMessage) (any, bool) {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var value any
		err := decoder.Decode(&value)
		return value, err == nil
	}
	left, okLeft := decode(a)
	right, okRight := decode(b)
	return okLeft && okRight && reflect.DeepEqual(left, right)
}

func maskStringPointer(masker *masking.Masker, value *string) *string {
	if value == nil {
		return nil
	}
	masked := masker.MaskString(*value)
	return &masked
}
