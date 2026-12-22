// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	llmpkg "github.com/dagucloud/dagu/v2/internal/llm"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
)

// NewLLMProvider builds an LLM provider from a resolved DAG or step LLM config.
// The API key and base URL are evaluated against the current runtime env. A
// config with a provider order is refused unless its provider is openrouter.
//
// A key variable without a key fails the provider's requests before they are
// sent, with an error that names the variable. A server that may need no key
// gets the request without one instead: the local provider, and a base URL on
// another host than the provider's own when the config names no key variable.
func NewLLMProvider(ctx context.Context, cfg *ir.LLMConfig) (llmpkg.Provider, error) {
	providerType, err := llmpkg.ParseProviderType(cfg.Provider)
	if err != nil {
		// ParseProviderType already reports an invalid provider by name.
		return nil, err
	}
	if len(cfg.ProviderOrder) > 0 && providerType != llmpkg.ProviderOpenRouter {
		return nil, fmt.Errorf("provider_order is only supported by the openrouter provider, not %q", cfg.Provider)
	}

	var apiKey string
	var missingKey error
	if name := apiKeyName(cfg, providerType); name != "" {
		apiKey, err = ResolveString(ctx, NormalizeEnvVarExpr(name), cmnvalue.WorkflowField("api_key"))
		if err != nil {
			return nil, fmt.Errorf("failed to evaluate API key: %w", err)
		}
		if missingKey = CheckAPIKey(ctx, name, apiKey); missingKey != nil {
			apiKey = ""
		}
	}

	baseURL := cfg.BaseURL
	if baseURL != "" {
		baseURL, err = ResolveString(ctx, baseURL, cmnvalue.WorkflowField("base_url"))
		if err != nil {
			return nil, fmt.Errorf("failed to evaluate baseURL: %w", err)
		}
	}
	defaultBaseURL := llmpkg.DefaultBaseURL(providerType)
	if baseURL == "" {
		baseURL = defaultBaseURL
	}

	// Any local server, and one that is not the provider's own, may need no
	// key. Naming the variable of a key says that the latter needs one.
	local := providerType == llmpkg.ProviderLocal
	otherServer := !local && !sameHost(baseURL, defaultBaseURL)
	if missingKey != nil && otherServer && cfg.APIKeyName != "" {
		missingKey = fmt.Errorf("%w; if the server needs no key, remove api_key_name", missingKey)
	}

	clientCfg := llmClientConfig(apiKey, baseURL)
	clientCfg.MissingKey = missingKey
	clientCfg.KeyOptional = local || (otherServer && cfg.APIKeyName == "")
	clientCfg.ProviderOrder = cfg.ProviderOrder
	provider, err := llmpkg.NewProvider(providerType, clientCfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create LLM provider: %w", err)
	}

	return provider, nil
}

// The base URL and the key of a provider client whose requests go through
// the model gateway. The gateway sends each request to the connection's own
// base URL with its key, so the client holds neither.
const (
	gatewayBaseURL = "http://model-gateway.invalid"
	gatewayKey     = "dagu-model-gateway"
)

// NewGatewayLLMProvider builds an LLM provider of providerType whose requests
// go through transport, a model gateway that adds the key of a model
// connection. The provider holds neither the key nor the base URL, and the
// gateway's limits bound each request.
func NewGatewayLLMProvider(providerType llmpkg.ProviderType, transport http.RoundTripper) (llmpkg.Provider, error) {
	clientCfg := llmClientConfig(gatewayKey, gatewayBaseURL)
	clientCfg.Transport = transport
	// The gateway's timeouts bound the request, not a shorter one of the
	// client.
	clientCfg.DisableRequestTimeout = true
	provider, err := llmpkg.NewProvider(providerType, clientCfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create LLM provider: %w", err)
	}
	return provider, nil
}

// llmClientConfig returns the client settings of a step's LLM provider.
func llmClientConfig(apiKey, baseURL string) llmpkg.Config {
	return llmpkg.Config{
		APIKey:          apiKey,
		BaseURL:         baseURL,
		Timeout:         5 * time.Minute,
		MaxRetries:      3,
		InitialInterval: 1 * time.Second,
		MaxInterval:     30 * time.Second,
		Multiplier:      2.0,
	}
}

// apiKeyName returns the variable that holds the API key of cfg: api_key_name,
// or else the default variable of the provider.
func apiKeyName(cfg *ir.LLMConfig, providerType llmpkg.ProviderType) string {
	if cfg.APIKeyName != "" {
		return cfg.APIKeyName
	}
	return llmpkg.DefaultAPIKeyEnvVar(providerType)
}

// sameHost reports whether two URLs name the same host, whatever their port
// and path.
func sameHost(a, b string) bool {
	first, err := url.Parse(a)
	if err != nil {
		return false
	}
	second, err := url.Parse(b)
	return err == nil && strings.EqualFold(first.Hostname(), second.Hostname())
}

// CheckAPIKey returns an error when value, which the variable that ref names
// holds for the step, is not a model API key: it is empty, or a reference that
// nothing resolved. ref is an api_key_name: NAME, $NAME, or ${NAME}. The error
// wraps llm.ErrNoAPIKey and says how to give the key to the step.
func CheckAPIKey(ctx context.Context, ref, value string) error {
	if value != "" && !isBareReference(value) {
		return nil
	}
	name := strings.TrimSuffix(strings.TrimPrefix(NormalizeEnvVarExpr(ref), "${"), "}")
	name = strings.TrimPrefix(name, "env.")
	if !cmnvalue.ValidEnvName(name) {
		return fmt.Errorf("%w: api_key_name must be the name of an environment variable, not a key", llmpkg.ErrNoAPIKey)
	}

	env := GetEnv(ctx)
	declared := env.DAG != nil && slices.ContainsFunc(env.DAG.Secrets, func(secret secretref.Ref) bool { return secret.Name == name })
	if declared && !holdsOwnEntry(env.Scope, name) {
		return fmt.Errorf("%w: this step does not get the secret %s; add it to the secrets of the step", llmpkg.ErrNoAPIKey, name)
	}
	// A key pasted in place of the name can be a valid name too, so only a
	// name that no key looks like is shown.
	variable := "the variable named by api_key_name"
	if declared || conventionalName.MatchString(name) {
		variable = "the variable " + name
	}
	// An interactive browser session has no DAG and reads the process's own
	// variables.
	if declared || env.DAG == nil {
		return fmt.Errorf("%w: %s is unset or empty", llmpkg.ErrNoAPIKey, variable)
	}
	return fmt.Errorf("%w: %s is unset or empty for this step; declare it under secrets in the DAG, "+
		"since exporting it for the Dagu process is not enough", llmpkg.ErrNoAPIKey, variable)
}

// conventionalName matches a variable name in capitals, with digits only
// if the name also has an underscore, such as K8S_KEY.
var conventionalName = regexp.MustCompile(`^([A-Z]+|[A-Z0-9]*_[A-Z0-9_]*)$`)

// isBareReference reports whether the whole of value is one ${...} or $NAME.
// Resolution keeps a reference to an unset variable as written.
func isBareReference(value string) bool {
	name, ok := strings.CutPrefix(value, "$")
	return ok && (cmnvalue.ValidEnvName(name) || (strings.HasPrefix(name, "{") && strings.HasSuffix(name, "}")))
}

// holdsOwnEntry reports whether scope holds name from a source other than the
// environment of the Dagu process.
func holdsOwnEntry(scope *cmnvalue.EnvScope, name string) bool {
	entry, ok := scope.GetEntry(name)
	return ok && entry.Source != cmnvalue.EnvSourceOS
}

// ResolveModels evaluates variable substitution in the provider and model name of
// each entry. An entry with a model connection needs no provider. base_url is resolved later, when the provider is built, once shared
// config has been merged in; api_key_name is not value-resolved at all, since it
// names an environment variable the provider construction reads.
func ResolveModels(ctx context.Context, models []ir.ModelEntry) ([]ir.ModelEntry, error) {
	resolved := make([]ir.ModelEntry, len(models))
	for i, model := range models {
		provider, err := ResolveString(ctx, model.Provider, cmnvalue.WorkflowField("llm.provider"))
		if err != nil {
			return nil, fmt.Errorf("failed to evaluate provider: %w", err)
		}
		if provider == "" && model.Connection == "" {
			return nil, emptyAfterResolution("provider", model.Provider)
		}
		name, err := ResolveString(ctx, model.Name, cmnvalue.WorkflowField("llm.model"))
		if err != nil {
			return nil, fmt.Errorf("failed to evaluate model: %w", err)
		}
		if name == "" {
			return nil, emptyAfterResolution("model", model.Name)
		}
		resolved[i] = model
		resolved[i].Provider = provider
		resolved[i].Name = name
	}
	return resolved, nil
}

// emptyAfterResolution reports a required LLM field that has no value, naming the
// reference that produced nothing when the field carried one.
func emptyAfterResolution(field, raw string) error {
	if raw == "" {
		return fmt.Errorf("llm %s is required", field)
	}
	return fmt.Errorf("llm %s %q resolved to an empty value", field, raw)
}

// EffectiveLLMConfig folds one model entry into the shared LLM config, so the
// entry's own provider, name, and overrides win where it sets them.
func EffectiveLLMConfig(cfg *ir.LLMConfig, model ir.ModelEntry) *ir.LLMConfig {
	return &ir.LLMConfig{
		Provider:              model.Provider,
		Model:                 model.Name,
		System:                cfg.System,
		Stream:                cfg.Stream,
		Thinking:              cfg.Thinking,
		ToolEntries:           cfg.ToolEntries,
		Skills:                cfg.Skills,
		MaxTools:              cfg.MaxTools,
		ToolResultMaxBytes:    cfg.ToolResultMaxBytes,
		MaxToolIterations:     cfg.MaxToolIterations,
		MaxContextTokens:      cfg.MaxContextTokens,
		ObservationMaxBytes:   cfg.ObservationMaxBytes,
		ObservationKeepRecent: cfg.ObservationKeepRecent,
		WebSearch:             cfg.WebSearch,
		Files:                 cfg.Files,
		MaxFileChars:          cfg.MaxFileChars,
		Temperature:           coalescePtr(model.Temperature, cfg.Temperature),
		MaxTokens:             coalescePtr(model.MaxTokens, cfg.MaxTokens),
		TopP:                  coalescePtr(model.TopP, cfg.TopP),
		BaseURL:               coalesceStr(model.BaseURL, cfg.BaseURL),
		APIKeyName:            coalesceStr(model.APIKeyName, cfg.APIKeyName),
		ProviderOrder:         coalesceSlice(model.ProviderOrder, cfg.ProviderOrder),
	}
}

func coalescePtr[T any](override, fallback *T) *T {
	if override != nil {
		return override
	}
	return fallback
}

func coalesceStr(override, fallback string) string {
	if override != "" {
		return override
	}
	return fallback
}

func coalesceSlice[T any](override, fallback []T) []T {
	if len(override) > 0 {
		return override
	}
	return fallback
}

// MaskSecretsForProvider replaces secret values in messages with a mask before
// they leave for an external model. Fields such as an LLM system prompt are
// resolved against the runtime scope, so a reference to a secret becomes the
// secret itself. The transcript that the run saves is masked separately.
func MaskSecretsForProvider(ctx context.Context, msgs []ir.LLMMessage) []ir.LLMMessage {
	rCtx := GetDAGContext(ctx)
	if rCtx.EnvScope == nil {
		return msgs
	}
	secrets := rCtx.EnvScope.AllSecrets()
	if len(secrets) == 0 {
		return msgs
	}

	envPairs := make([]string, 0, len(secrets))
	for key, value := range secrets {
		envPairs = append(envPairs, key+"="+value)
	}
	masker := masking.NewMasker(masking.SourcedEnvVars{Secrets: envPairs})

	result := make([]ir.LLMMessage, len(msgs))
	for i, msg := range msgs {
		result[i] = ir.LLMMessage{
			Role:       msg.Role,
			Content:    masker.MaskString(msg.Content),
			ToolCallID: msg.ToolCallID,
			ToolCalls:  msg.ToolCalls, // IDs and names carry no secrets
			Metadata:   msg.Metadata,
			Images:     msg.Images, // pixels carry no secrets
		}
	}
	return result
}

// NormalizeEnvVarExpr converts an environment variable reference to ${VAR} form,
// accepting VAR, $VAR, and ${VAR}.
func NormalizeEnvVarExpr(expr string) string {
	if expr == "" {
		return ""
	}
	if strings.HasPrefix(expr, "${") {
		return expr
	}
	if after, ok := strings.CutPrefix(expr, "$"); ok {
		return "${" + after + "}"
	}
	return "${" + expr + "}"
}
