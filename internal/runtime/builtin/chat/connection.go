// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package chat

import (
	"context"
	"errors"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	llmpkg "github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

// errNoModelGateway refuses a model connection in a run without the model
// gateway, such as a run on a worker, so the step never falls back to
// another credential.
var errNoModelGateway = errors.New("this run has no model gateway, which a model connection needs")

// refuseWithoutGateway fails a step whose models name a model connection in
// a run without a model gateway, such as a run on a worker, before any
// request. No model of the step then runs, so no entry of the list sends a
// request with another credential in place of the connection.
func refuseWithoutGateway(ctx context.Context, step ir.Step) error {
	if rCtx, ok := runtime.LookupDAGContext(ctx); ok && rCtx.ModelGateway != nil {
		return nil
	}
	for _, model := range step.LLM.GetModels() {
		if model.Connection != "" {
			return fmt.Errorf("step %q: connection %q: %w", step.Name, model.Connection, errNoModelGateway)
		}
	}
	return nil
}

// connectionProvider returns a provider client of the model connection
// named name, and the transport of its requests. The requests go through the
// run's model gateway in the protocol that chat.completion chooses on the
// connection (Spec 093 "Choosing the Protocol"), so the client never holds
// the key or the base URL.
func (e *Executor) connectionProvider(ctx context.Context, name string) (llmpkg.Provider, runtime.ModelTransport, error) {
	rCtx := runtime.GetDAGContext(ctx)
	if rCtx.ModelGateway == nil || rCtx.Connections == nil {
		return nil, nil, fmt.Errorf("connection %q: %w", name, errNoModelGateway)
	}
	conn, err := rCtx.Connections.Connection(ctx, name)
	if err != nil {
		return nil, nil, err
	}
	protocol, err := conn.ProtocolFor(connection.ChatCompletion)
	if err != nil {
		return nil, nil, err
	}
	providerType, err := gatewayProviderType(name, protocol)
	if err != nil {
		return nil, nil, err
	}
	transport := rCtx.ModelGateway.Transport(e.step.Name, conn, protocol, e.stderr)
	provider, err := runtime.NewGatewayLLMProvider(providerType, transport)
	if err != nil {
		return nil, nil, fmt.Errorf("connection %q: %w", name, err)
	}
	return provider, transport, nil
}

// gatewayProviderType returns the provider client that speaks protocol.
func gatewayProviderType(name string, protocol connection.Protocol) (llmpkg.ProviderType, error) {
	switch protocol {
	case connection.ProtocolAnthropicMessages:
		return llmpkg.ProviderAnthropic, nil
	case connection.ProtocolOpenAIChat:
		return llmpkg.ProviderOpenAI, nil
	case connection.ProtocolOpenAIResponses, connection.ProtocolGeminiGenerateContent:
	}
	return "", fmt.Errorf("connection %q: %w: chat.completion does not speak %s", name, connection.ErrProtocolMismatch, protocol)
}

// connectionError names the connection and the reason that the gateway gave
// the latest request in err, the failure of a model on the connection.
func connectionError(name string, transport runtime.ModelTransport, err error) error {
	if err == nil {
		return nil
	}
	if reason := transport.Failure(); reason != nil {
		return fmt.Errorf("connection %q: %w: %w", name, reason, err)
	}
	return fmt.Errorf("connection %q: %w", name, err)
}
