// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package browser

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/browserhost/writegate"
	cmnconfig "github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agentstep"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/google/jsonschema-go/jsonschema"
)

const executorType = ir.ExecutorTypeBrowser

// Operation kinds accepted in with.do.
const (
	opGoto       = "goto"
	opAct        = "act"
	opUpload     = "upload"
	opExtract    = "extract"
	opExpect     = "expect"
	opWait       = "wait"
	opScreenshot = "screenshot"
	opAsk        = "ask"
)

// Automatic screenshot policies.
const (
	// screenshotsOnFailure captures the page only when the step fails.
	screenshotsOnFailure = "on_failure"
	// screenshotsFinal also captures the page when the step succeeds.
	screenshotsFinal = "final"
	// screenshotsEach also captures the page after every operation.
	screenshotsEach  = "each"
	screenshotsNever = "never"
)

// How much AI decides for an act or an upload: the model every run, the
// model only when a replay misses, or never.
const (
	aiEveryRun = "every_run"
	aiOnMiss   = "on_miss"
	aiNever    = "never"
)

// What a confirm dialog gets: OK, cancel, or cancel and a failed operation.
const (
	onConfirmAccept  = "accept"
	onConfirmDismiss = "dismiss"
	onConfirmFail    = "fail"
)

const (
	defaultOperationTimeout = 2 * time.Minute
	defaultAskTimeout       = time.Hour
	// defaultMaxPages and maxPages bound the pages an extract reads,
	// the first included.
	defaultMaxPages = 20
	maxPages        = 100
	// defaultPageWait is how long a page gets to change after pages.next.
	defaultPageWait = 10 * time.Second
)

func init() {
	registry.RegisterExecutorConfigSchema(executorType, configSchema)
	executor.RegisterExecutor(executorType, newExecutor, validateStep, registry.ExecutorCapabilities{
		LLM:                    true,
		ConfigWarnings:         configWarnings,
		ActionPublishesOutputs: func(ir.Step) bool { return true },
	})
}

// config is the resolved with block of a browser step.
type config struct {
	URL       string            `json:"url,omitempty"`
	Browser   browserOptions    `json:"browser"`
	Variables map[string]string `json:"variables,omitempty"`
	AI        string            `json:"ai,omitempty"`
	Cache     *bool             `json:"cache,omitempty"`
	Do        []operation       `json:"do"`
}

// browserOptions configures the browser a step launches.
type browserOptions struct {
	Headless       *bool     `json:"headless,omitempty"`
	Executable     string    `json:"executable,omitempty"`
	Viewport       *viewport `json:"viewport,omitempty"`
	Proxy          string    `json:"proxy,omitempty"`
	AllowedDomains []string  `json:"allowed_domains,omitempty"`
	Screenshots    string    `json:"screenshots,omitempty"`
	// OnConfirm is what a confirm dialog gets: accept (the default),
	// dismiss, or fail, which dismisses it and fails the operation.
	OnConfirm string `json:"on_confirm,omitempty"`
	Profile   string `json:"profile,omitempty"`
	// Share names a browser the steps of a run that give the same name
	// use one after another, each starting on the page the one before left.
	Share string `json:"share,omitempty"`
	// ShareScope is who shares it: the steps of the run (the default), or
	// those of one lane of a foreach step, so that items running at the same
	// time each have a browser and items running in turn share it.
	ShareScope string `json:"share_scope,omitempty"`
	// ClientCertificates are presented to the hosts they name, before
	// those configured for the host.
	ClientCertificates []cmnconfig.BrowserClientCertificate `json:"client_certificates,omitempty"`
	// WriteGate is the write gate mode the step asks for; the browser runs
	// in the stricter of it and the host's browser.write_gate.
	WriteGate string `json:"write_gate,omitempty"`
}

type viewport struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

// operation is one item of with.do. Exactly one operation field is set.
type operation struct {
	Goto       string       `json:"goto,omitempty"`
	Act        *actSpec     `json:"act,omitempty"`
	Upload     *uploadSpec  `json:"upload,omitempty"`
	Extract    *extractSpec `json:"extract,omitempty"`
	Expect     *condition   `json:"expect,omitempty"`
	Wait       *waitSpec    `json:"wait,omitempty"`
	Screenshot string       `json:"screenshot,omitempty"`
	Ask        *askSpec     `json:"ask,omitempty"`
	When       *condition   `json:"when,omitempty"`
	Timeout    string       `json:"timeout,omitempty"`
}

type actSpec struct {
	Instruction string `json:"instruction"`
	AI          string `json:"ai,omitempty"`
	Cache       *bool  `json:"cache,omitempty"`
}

// uploadSpec gives files to a file input of the page.
type uploadSpec struct {
	Files uploadFiles `json:"files"`
	// Into describes the file input, or the button or area that opens the
	// file picker; empty means the page's only file input.
	Into  string `json:"into,omitempty"`
	AI    string `json:"ai,omitempty"`
	Cache *bool  `json:"cache,omitempty"`
}

// uploadFiles are the entries of upload.files, each naming one file or
// several.
type uploadFiles []string

// UnmarshalJSON accepts one entry or a list of them.
func (f *uploadFiles) UnmarshalJSON(data []byte) error {
	var entry string
	if err := json.Unmarshal(data, &entry); err == nil {
		*f = uploadFiles{entry}
		return nil
	}
	var entries []string
	if err := json.Unmarshal(data, &entries); err != nil {
		return err
	}
	*f = entries
	return nil
}

// MarshalJSON writes a single entry as a string, the form it is usually
// written in.
func (f uploadFiles) MarshalJSON() ([]byte, error) {
	if len(f) == 1 {
		return json.Marshal(f[0])
	}
	return json.Marshal([]string(f))
}

type extractSpec struct {
	Instruction string         `json:"instruction"`
	Schema      map[string]any `json:"schema"`
	// Pages reads a list across the pages a button turns.
	Pages *pagesSpec `json:"pages,omitempty"`
}

// pagesSpec turns the pages of a list an extract reads.
type pagesSpec struct {
	// Next is the act that turns to the next page.
	Next string `json:"next"`
	// Max is the most pages read, the first included.
	Max int `json:"max,omitempty"`
	// Within is how long a page gets to change after Next.
	Within string `json:"within,omitempty"`
}

func (p pagesSpec) limit() int {
	if p.Max > 0 {
		return p.Max
	}
	return defaultMaxPages
}

func (p pagesSpec) window() time.Duration {
	if d, err := time.ParseDuration(p.Within); err == nil && d > 0 {
		return d
	}
	return defaultPageWait
}

// arrayProperties returns the top-level properties of an extract schema
// whose type is array, which a read across pages collects.
func arrayProperties(schema map[string]any) []string {
	properties, _ := schema["properties"].(map[string]any)
	var names []string
	for name, property := range properties {
		if definition, ok := property.(map[string]any); ok && definition["type"] == "array" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

type waitSpec struct {
	Selector string `json:"selector,omitempty"`
	Duration string `json:"duration,omitempty"`
}

type askSpec struct {
	Prompt  string `json:"prompt"`
	As      string `json:"as"`
	Timeout string `json:"timeout,omitempty"`
}

// UnmarshalJSON accepts an instruction string or an object.
func (a *actSpec) UnmarshalJSON(data []byte) error {
	var instruction string
	if err := json.Unmarshal(data, &instruction); err == nil {
		a.Instruction = instruction
		return nil
	}
	type plain actSpec
	return json.Unmarshal(data, (*plain)(a))
}

// MarshalJSON writes an act that sets nothing but its instruction as the
// instruction string, the form it is usually written in.
func (a actSpec) MarshalJSON() ([]byte, error) {
	if a.AI == "" && a.Cache == nil {
		return json.Marshal(a.Instruction)
	}
	type plain actSpec
	return json.Marshal(plain(a))
}

// kind returns the operation name.
func (o operation) kind() string {
	switch {
	case o.Goto != "":
		return opGoto
	case o.Act != nil:
		return opAct
	case o.Upload != nil:
		return opUpload
	case o.Extract != nil:
		return opExtract
	case o.Expect != nil:
		return opExpect
	case o.Wait != nil:
		return opWait
	case o.Screenshot != "":
		return opScreenshot
	case o.Ask != nil:
		return opAsk
	default:
		return ""
	}
}

// operationTexts returns the text of each operation that reaches the model.
func (c config) operationTexts() []agentstep.OperationTexts {
	texts := make([]agentstep.OperationTexts, 0, len(c.Do))
	for _, op := range c.Do {
		texts = append(texts, agentstep.OperationTexts{Kind: op.kind(), Texts: op.promptTexts()})
	}
	return texts
}

// promptTexts returns the operation texts that reach the model.
func (o operation) promptTexts() []string {
	texts := make([]string, 0, 2)
	if o.When != nil && o.When.judged() {
		texts = append(texts, o.When.Statement)
	}
	switch {
	case o.Act != nil:
		texts = append(texts, o.Act.Instruction)
	case o.Upload != nil && o.Upload.Into != "":
		texts = append(texts, o.Upload.Into)
	case o.Extract != nil:
		texts = append(texts, o.Extract.Instruction)
		if o.Extract.Pages != nil {
			texts = append(texts, o.Extract.Pages.Next)
		}
	case o.Expect != nil && o.Expect.judged():
		texts = append(texts, o.Expect.Statement)
	case o.Ask != nil:
		texts = append(texts, o.Ask.Prompt)
	}
	return texts
}

func (o operation) timeout() time.Duration {
	if d, err := time.ParseDuration(o.Timeout); err == nil && d > 0 {
		return d
	}
	return defaultOperationTimeout
}

func (a askSpec) timeout() time.Duration {
	if d, err := time.ParseDuration(a.Timeout); err == nil && d > 0 {
		return d
	}
	return defaultAskTimeout
}

func (c config) headless() bool {
	return c.Browser.Headless == nil || *c.Browser.Headless
}

// launchSettings returns the settings a browser takes when it starts,
// which the steps sharing a browser give alike.
func (c config) launchSettings() string {
	data, _ := json.Marshal(struct {
		Headless           bool                                 `json:"headless"`
		Executable         string                               `json:"executable"`
		Viewport           *viewport                            `json:"viewport"`
		Proxy              string                               `json:"proxy"`
		Profile            string                               `json:"profile"`
		ClientCertificates []cmnconfig.BrowserClientCertificate `json:"client_certificates"`
		WriteGate          string                               `json:"write_gate"`
	}{c.headless(), c.Browser.Executable, c.Browser.Viewport, c.Browser.Proxy, c.Browser.Profile, c.Browser.ClientCertificates, c.Browser.WriteGate})
	return string(data)
}

// choice returns the step's choice of how much AI decides. cache: false,
// from before the choice existed, means every run.
func (c config) choice() string {
	switch {
	case c.AI != "":
		return c.AI
	case c.Cache != nil && !*c.Cache:
		return aiEveryRun
	default:
		return aiOnMiss
	}
}

// operationChoice returns how much AI decides for an act or an upload with
// the given settings: its own, or the step's.
func (c config) operationChoice(ai string, cache *bool) string {
	switch {
	case ai != "":
		return ai
	case cache != nil && !*cache:
		return aiEveryRun
	default:
		return c.choice()
	}
}

// modelOperation returns the first operation that can call the model under
// its choice, which is what makes the step need one.
func (c config) modelOperation() (index int, kind string, found bool) {
	for i, op := range c.Do {
		switch {
		case op.When != nil && op.When.judged():
			return i, "when", true
		case op.Expect != nil && op.Expect.judged():
			return i, opExpect, true
		case op.Extract != nil:
			return i, opExtract, true
		case op.Act != nil && c.operationChoice(op.Act.AI, op.Act.Cache) != aiNever:
			return i, opAct, true
		case op.Upload != nil && op.Upload.Into != "" && c.operationChoice(op.Upload.AI, op.Upload.Cache) != aiNever:
			return i, opUpload, true
		}
	}
	return 0, "", false
}

func (c config) screenshotPolicy() string {
	if c.Browser.Screenshots == "" {
		return screenshotsOnFailure
	}
	return c.Browser.Screenshots
}

// onConfirm returns what the step gives a confirm dialog.
func (c config) onConfirm() string {
	if c.Browser.OnConfirm == "" {
		return onConfirmAccept
	}
	return c.Browser.OnConfirm
}

// dismissesConfirm reports whether the browser answers a confirm with
// cancel, which both dismiss and fail do.
func (c config) dismissesConfirm() bool {
	return c.onConfirm() != onConfirmAccept
}

// capturesFinalScreenshot reports whether a successful step saves a
// screenshot of the page it ends on.
func (c config) capturesFinalScreenshot() bool {
	policy := c.screenshotPolicy()
	return policy == screenshotsFinal || policy == screenshotsEach
}

func parseConfig(raw map[string]any) (config, error) {
	var cfg config
	if err := registry.ValidateExecutorConfig(executorType, raw); err != nil {
		return cfg, err
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return cfg, fmt.Errorf("browser configuration: %w", err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("browser configuration: %w", err)
	}
	return cfg, nil
}

func validateStep(step ir.Step) error {
	_, err := checkStep(step)
	return err
}

// checkStep parses and validates a step's configuration. A model is
// required only when some operation can call one.
func checkStep(step ir.Step) (config, error) {
	cfg, err := parseConfig(step.ExecutorConfig.Config)
	if err != nil {
		return cfg, err
	}
	if err := cfg.validate(); err != nil {
		return cfg, err
	}
	if step.LLM == nil {
		if index, kind, found := cfg.modelOperation(); found {
			return cfg, fmt.Errorf("browser actions need a model for do[%d] %s: set llm at the DAG level or with.llm on the step", index, kind)
		}
	}
	return cfg, nil
}

func (c config) validate() error {
	if len(c.Do) == 0 {
		return errors.New("browser: with.do must list at least one operation")
	}
	if c.AI != "" && c.Cache != nil {
		return errors.New("browser: set ai or cache, not both; cache: false means ai: every_run")
	}
	for name := range c.Variables {
		if !agentstep.IdentifierPattern.MatchString(name) {
			return fmt.Errorf("browser: variable name %q must match %s", name, agentstep.IdentifierPattern)
		}
	}
	for _, pattern := range c.Browser.AllowedDomains {
		// References resolve at run time, where the resolved value is checked.
		if strings.Contains(pattern, "$") {
			continue
		}
		if err := validateDomainPattern(pattern); err != nil {
			return fmt.Errorf("browser: %w", err)
		}
	}
	for i, certificate := range c.Browser.ClientCertificates {
		if err := certificate.Validate(); err != nil {
			return fmt.Errorf("browser: client_certificates[%d]: %w", i, err)
		}
	}
	if profile := c.Browser.Profile; profile != "" && !agentstep.FileNamePattern.MatchString(profile) {
		return fmt.Errorf("browser: profile %q must match %s", profile, agentstep.FileNamePattern)
	}
	if share := c.Browser.Share; share != "" && !agentstep.FileNamePattern.MatchString(share) {
		return fmt.Errorf("browser: share %q must match %s", share, agentstep.FileNamePattern)
	}
	switch c.Browser.ShareScope {
	case "", shareScopeRun:
	case ir.BrowserShareScopeLane:
		if c.Browser.Share == "" {
			return errors.New("browser: share_scope needs share, the name of the browser")
		}
		if c.Browser.Profile != "" {
			return errors.New("browser: share_scope: lane opens several browsers, and a profile is open in one at a time; drop profile and sign in within the foreach body")
		}
	default:
		return fmt.Errorf("browser: share_scope %q must be %s or %s", c.Browser.ShareScope, shareScopeRun, ir.BrowserShareScopeLane)
	}
	if _, err := writegate.ParseMode(c.Browser.WriteGate); err != nil {
		return fmt.Errorf("browser: write_gate: %w", err)
	}
	outputs := make(map[string]int)
	asks := make(map[string]int)
	for i, op := range c.Do {
		if err := op.validate(); err != nil {
			return fmt.Errorf("browser: do[%d]: %w", i, err)
		}
		if err := c.validateChoice(op); err != nil {
			return fmt.Errorf("browser: do[%d]: %w", i, err)
		}
		if op.Act != nil {
			for _, name := range agentstep.VariableReferences(op.Act.Instruction) {
				_, isVariable := c.Variables[name]
				_, isEarlierAsk := asks[name]
				if !isVariable && !isEarlierAsk {
					return fmt.Errorf("browser: do[%d]: act references %%%s%%, which is not in with.variables or an earlier ask", i, name)
				}
			}
		}
		if op.Extract != nil && op.Extract.Pages != nil {
			for _, name := range agentstep.VariableReferences(op.Extract.Pages.Next) {
				if _, isVariable := c.Variables[name]; !isVariable {
					return fmt.Errorf("browser: do[%d]: extract.pages.next references %%%s%%, which is not in with.variables", i, name)
				}
			}
		}
		if op.Extract != nil {
			properties, _ := op.Extract.Schema["properties"].(map[string]any)
			for name := range properties {
				if name == ir.BrowserOutputDownloads {
					return fmt.Errorf("browser: do[%d]: output %q is reserved for the files the step downloads", i, name)
				}
				if first, exists := outputs[name]; exists {
					return fmt.Errorf("browser: do[%d]: output %q is already extracted by do[%d]", i, name, first)
				}
				outputs[name] = i
			}
		}
		if op.Ask != nil {
			if _, exists := c.Variables[op.Ask.As]; exists {
				return fmt.Errorf("browser: do[%d]: ask.as %q collides with a variable", i, op.Ask.As)
			}
			if first, exists := asks[op.Ask.As]; exists {
				return fmt.Errorf("browser: do[%d]: ask.as %q is already used by do[%d]", i, op.Ask.As, first)
			}
			asks[op.Ask.As] = i
		}
	}
	return nil
}

// validateChoice rejects an operation that cannot run under its choice of
// how much AI decides. A statement is a judgment only the model can make,
// and an extract reads the page only through the model.
func (c config) validateChoice(o operation) error {
	if c.choice() == aiNever {
		if o.When != nil && o.When.judged() {
			return errors.New("when is judged by AI, which ai: never on the step does not allow; use an exact check: {text}, {selector}, or {url}")
		}
		if o.Expect != nil && o.Expect.judged() {
			return errors.New("expect is judged by AI, which ai: never on the step does not allow; use an exact check: {text}, {selector}, or {url}")
		}
		if o.Extract != nil {
			return errors.New("extract reads the page with AI, which ai: never on the step does not allow")
		}
	}
	switch {
	case o.Act != nil && o.Act.AI != "" && o.Act.Cache != nil:
		return errors.New("act: set ai or cache, not both; cache: false means ai: every_run")
	case o.Upload != nil && o.Upload.AI != "" && o.Upload.Cache != nil:
		return errors.New("upload: set ai or cache, not both; cache: false means ai: every_run")
	}
	return nil
}

func (o operation) validate() error {
	if o.kind() == "" {
		return errors.New("operation must set one of goto, act, upload, extract, expect, wait, screenshot, or ask")
	}
	if err := agentstep.ValidateDuration("timeout", o.Timeout); err != nil {
		return err
	}
	if o.When != nil {
		if err := o.When.validate(); err != nil {
			return fmt.Errorf("when: %w", err)
		}
	}
	switch {
	case o.Expect != nil:
		if err := o.Expect.validate(); err != nil {
			return fmt.Errorf("expect: %w", err)
		}
	case o.Act != nil:
		if strings.TrimSpace(o.Act.Instruction) == "" {
			return errors.New("act instruction must not be empty")
		}
	case o.Upload != nil:
		if len(o.Upload.Files) == 0 {
			return errors.New("upload must name at least one file")
		}
		for _, entry := range o.Upload.Files {
			if strings.TrimSpace(entry) == "" {
				return errors.New("upload files must not be empty")
			}
		}
		if o.Upload.Into != "" && strings.TrimSpace(o.Upload.Into) == "" {
			return errors.New("upload into must not be blank")
		}
	case o.Extract != nil:
		if strings.TrimSpace(o.Extract.Instruction) == "" {
			return errors.New("extract instruction must not be empty")
		}
		if o.Extract.Schema["type"] != "object" {
			return errors.New(`extract schema must have type: object`)
		}
		if pages := o.Extract.Pages; pages != nil {
			if strings.TrimSpace(pages.Next) == "" {
				return errors.New("extract pages.next must not be empty")
			}
			if pages.Max != 0 && (pages.Max < 2 || pages.Max > maxPages) {
				return fmt.Errorf("extract pages.max must be from 2 to %d", maxPages)
			}
			if err := agentstep.ValidateDuration("pages.within", pages.Within); err != nil {
				return err
			}
			if len(arrayProperties(o.Extract.Schema)) == 0 {
				return errors.New("extract pages collects the items of the schema's top-level array properties, and the schema lists none")
			}
		}
	case o.Wait != nil:
		if (o.Wait.Selector == "") == (o.Wait.Duration == "") {
			return errors.New("wait must set exactly one of selector or duration")
		}
		if err := agentstep.ValidateDuration("wait.duration", o.Wait.Duration); err != nil {
			return err
		}
	case o.Screenshot != "":
		if !agentstep.ScreenshotNamePattern.MatchString(o.Screenshot) {
			return fmt.Errorf("screenshot name %q must match %s", o.Screenshot, agentstep.ScreenshotNamePattern)
		}
	case o.Ask != nil:
		if strings.TrimSpace(o.Ask.Prompt) == "" {
			return errors.New("ask prompt must not be empty")
		}
		if !agentstep.IdentifierPattern.MatchString(o.Ask.As) {
			return fmt.Errorf("ask.as %q must match %s", o.Ask.As, agentstep.IdentifierPattern)
		}
		if err := agentstep.ValidateDuration("ask.timeout", o.Ask.Timeout); err != nil {
			return err
		}
	}
	return nil
}

// aiSchema accepts a choice of how much AI decides.
func aiSchema() *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string", Enum: []any{aiEveryRun, aiOnMiss, aiNever}}
}

// conditionSchema accepts a statement or an object with exactly one fixed
// check.
func conditionSchema() *jsonschema.Schema {
	return &jsonschema.Schema{AnyOf: []*jsonschema.Schema{
		agentstep.NonEmptyString(),
		{
			Type:                 "object",
			AdditionalProperties: agentstep.NoExtraProperties(),
			Properties: map[string]*jsonschema.Schema{
				"text":     agentstep.NonEmptyString(),
				"selector": agentstep.NonEmptyString(),
				"url":      agentstep.NonEmptyString(),
				"within":   agentstep.StringSchema(),
			},
			OneOf: []*jsonschema.Schema{
				{Required: []string{"text"}},
				{Required: []string{"selector"}},
				{Required: []string{"url"}},
			},
		},
	}}
}

var operationSchema = &jsonschema.Schema{
	Type:                 "object",
	AdditionalProperties: agentstep.NoExtraProperties(),
	Properties: map[string]*jsonschema.Schema{
		opGoto: agentstep.NonEmptyString(),
		opAct: {
			Types:                []string{"string", "object"},
			MinLength:            new(1),
			AdditionalProperties: agentstep.NoExtraProperties(),
			Required:             []string{"instruction"},
			Properties: map[string]*jsonschema.Schema{
				"instruction": agentstep.NonEmptyString(),
				"ai":          aiSchema(),
				"cache":       {Type: "boolean"},
			},
		},
		opUpload: {
			Type:                 "object",
			AdditionalProperties: agentstep.NoExtraProperties(),
			Required:             []string{"files"},
			Properties: map[string]*jsonschema.Schema{
				"files": {AnyOf: []*jsonschema.Schema{
					agentstep.NonEmptyString(),
					{Type: "array", MinItems: new(1), Items: agentstep.NonEmptyString()},
				}},
				"into":  agentstep.NonEmptyString(),
				"ai":    aiSchema(),
				"cache": {Type: "boolean"},
			},
		},
		opExtract: {
			Type:                 "object",
			AdditionalProperties: agentstep.NoExtraProperties(),
			Required:             []string{"instruction", "schema"},
			Properties: map[string]*jsonschema.Schema{
				"instruction": agentstep.NonEmptyString(),
				"schema":      {Type: "object"},
				"pages": {
					Type:                 "object",
					AdditionalProperties: agentstep.NoExtraProperties(),
					Required:             []string{"next"},
					Properties: map[string]*jsonschema.Schema{
						"next":   agentstep.NonEmptyString(),
						"max":    {Type: "integer", Minimum: new(2.0), Maximum: new(float64(maxPages))},
						"within": agentstep.StringSchema(),
					},
				},
			},
		},
		opExpect: conditionSchema(),
		opWait: {
			Type:                 "object",
			AdditionalProperties: agentstep.NoExtraProperties(),
			Properties: map[string]*jsonschema.Schema{
				"selector": agentstep.NonEmptyString(),
				"duration": agentstep.NonEmptyString(),
			},
		},
		opScreenshot: agentstep.NonEmptyString(),
		opAsk: {
			Type:                 "object",
			AdditionalProperties: agentstep.NoExtraProperties(),
			Required:             []string{"prompt", "as"},
			Properties: map[string]*jsonschema.Schema{
				"prompt":  agentstep.NonEmptyString(),
				"as":      agentstep.NonEmptyString(),
				"timeout": agentstep.StringSchema(),
			},
		},
		"when":    conditionSchema(),
		"timeout": agentstep.StringSchema(),
	},
	OneOf: []*jsonschema.Schema{
		{Required: []string{opGoto}},
		{Required: []string{opAct}},
		{Required: []string{opUpload}},
		{Required: []string{opExtract}},
		{Required: []string{opExpect}},
		{Required: []string{opWait}},
		{Required: []string{opScreenshot}},
		{Required: []string{opAsk}},
	},
}

var configSchema = &jsonschema.Schema{
	Type:                 "object",
	AdditionalProperties: agentstep.NoExtraProperties(),
	Required:             []string{"do"},
	Properties: map[string]*jsonschema.Schema{
		"url": agentstep.NonEmptyString(),
		"browser": {
			Type:                 "object",
			AdditionalProperties: agentstep.NoExtraProperties(),
			Properties: map[string]*jsonschema.Schema{
				"headless":   {Type: "boolean"},
				"executable": agentstep.NonEmptyString(),
				"viewport": {
					Type:                 "object",
					AdditionalProperties: agentstep.NoExtraProperties(),
					Required:             []string{"width", "height"},
					Properties: map[string]*jsonschema.Schema{
						"width":  {Type: "integer", Minimum: new(1.0)},
						"height": {Type: "integer", Minimum: new(1.0)},
					},
				},
				"proxy":           agentstep.NonEmptyString(),
				"allowed_domains": {Type: "array", Items: agentstep.NonEmptyString()},
				"screenshots":     {Type: "string", Enum: []any{screenshotsOnFailure, screenshotsFinal, screenshotsEach, screenshotsNever}},
				"on_confirm":      {Type: "string", Enum: []any{onConfirmAccept, onConfirmDismiss, onConfirmFail}},
				"profile":         agentstep.NonEmptyString(),
				"share":           agentstep.NonEmptyString(),
				"share_scope":     {Type: "string", Enum: []any{shareScopeRun, ir.BrowserShareScopeLane}},
				"write_gate":      {Type: "string", Enum: []any{writegate.ModeOff, writegate.ModeRecord, writegate.ModeAsk, writegate.ModeRehearse}},
				"client_certificates": {
					Type: "array",
					Items: &jsonschema.Schema{
						Type:                 "object",
						AdditionalProperties: agentstep.NoExtraProperties(),
						Required:             []string{"hosts"},
						Properties: map[string]*jsonschema.Schema{
							"hosts":           {Type: "array", MinItems: new(1), Items: agentstep.NonEmptyString()},
							"pfx_file":        agentstep.NonEmptyString(),
							"cert_file":       agentstep.NonEmptyString(),
							"key_file":        agentstep.NonEmptyString(),
							"ca_file":         agentstep.NonEmptyString(),
							"passphrase":      agentstep.StringSchema(),
							"passphrase_file": agentstep.NonEmptyString(),
						},
					},
				},
			},
		},
		"variables": {Type: "object", AdditionalProperties: agentstep.StringSchema()},
		"ai":        aiSchema(),
		"cache":     {Type: "boolean"},
		"do":        {Type: "array", MinItems: new(1), Items: operationSchema},
	},
}
