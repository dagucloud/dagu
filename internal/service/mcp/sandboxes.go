// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	daguapi "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	readTargetSandboxes = "sandboxes"

	executeActionStopSandbox   = "stop_sandbox"
	executeActionDeleteSandbox = "delete_sandbox"

	executeFieldHost = "host"

	// sandboxHostReadTimeout bounds the read of one host. A worker can take
	// a call and then stall, and nothing else ends such a call.
	sandboxHostReadTimeout = 15 * time.Second
)

// sandboxHostView is what dagu_read shows of a host of named sandboxes.
type sandboxHostView struct {
	Name string `json:"name"`
	// ID is the host field of an action on a sandbox of the host. The host
	// of the server has none, since an action without host is on it.
	ID        string   `json:"id,omitempty"`
	Server    bool     `json:"server"`
	Connected bool     `json:"connected"`
	Workers   []string `json:"workers"`
	// CanRun tells whether the host can run a sandbox, and Missing what it
	// lacks. Both are nil when the host did not say.
	CanRun  *bool                     `json:"canRun,omitempty"`
	Missing []daguapi.SandboxHostNeed `json:"missing,omitzero"`
	// Settings are the limits of the host and the defaults of a new
	// sandbox, nil when the host did not say or never starts a sandbox.
	Settings *daguapi.SandboxHostSettings `json:"settings,omitempty"`
	// Sandboxes is nil when the host did not list them, and Error then says
	// why.
	Sandboxes []daguapi.Sandbox `json:"sandboxes,omitzero"`
	Error     string            `json:"error,omitempty"`
}

// listSandboxes returns the named sandboxes of the host of the server and of
// the hosts of its workers, as the Sandboxes page shows them. A host that
// does not answer has an error and does not fail the read.
func (svc *Service) listSandboxes(ctx context.Context) (map[string]any, error) {
	resp, err := svc.api.ListSandboxHosts(ctx, daguapi.ListSandboxHostsRequestObject{})
	if err != nil {
		return nil, err
	}
	list, ok := resp.(daguapi.ListSandboxHosts200JSONResponse)
	if !ok {
		return nil, fmt.Errorf("unexpected sandbox host list response %T", resp)
	}
	hosts := make([]sandboxHostView, len(list.Hosts))
	var wg sync.WaitGroup
	for i, host := range list.Hosts {
		wg.Go(func() {
			hostCtx, cancel := context.WithTimeout(ctx, sandboxHostReadTimeout)
			defer cancel()
			hosts[i] = svc.readSandboxHost(hostCtx, host)
		})
	}
	wg.Wait()
	data := map[string]any{"hosts": hosts}
	if list.WorkersError != nil {
		data["workersError"] = *list.WorkersError
	}
	return data, nil
}

// readSandboxHost reads the sandboxes of host, and its settings unless Dagu
// never starts a sandbox there. It checks what the host lacks unless one of
// its workers already found that it can run a sandbox.
func (svc *Service) readSandboxHost(ctx context.Context, host daguapi.SandboxHost) sandboxHostView {
	view := sandboxHostView{Name: host.Name, Server: host.Server, Connected: host.Connected, Workers: host.Workers}
	var id *string
	if !host.Server {
		view.ID, id = host.Id, &host.Id
	}
	if !host.Connected {
		view.Error = "No worker of the host is connected."
		return view
	}

	var listErr, checkErr, settingsErr error
	view.Sandboxes, listErr = svc.sandboxesOf(ctx, id)
	// A host that one of its workers found ready lacks nothing.
	check := daguapi.SandboxHostCheck{Supported: true, Missing: []daguapi.SandboxHostNeed{}}
	if host.Ready == nil || !*host.Ready {
		check, checkErr = svc.checkSandboxHost(ctx, id)
	}
	if checkErr == nil {
		view.CanRun, view.Missing = new(check.Supported && len(check.Missing) == 0), check.Missing
		if check.Supported {
			view.Settings, settingsErr = svc.sandboxSettingsOf(ctx, id)
		}
	}
	if err := cmp.Or(listErr, checkErr, settingsErr); err != nil {
		view.Error = classifyReadToolError(readInput{Target: readTargetSandboxes}, err).Message
	}
	return view
}

// sandboxesOf returns the sandboxes of the host called id, or of the host of
// the server when id is nil.
func (svc *Service) sandboxesOf(ctx context.Context, id *string) ([]daguapi.Sandbox, error) {
	resp, err := svc.api.ListSandboxes(ctx, daguapi.ListSandboxesRequestObject{Params: daguapi.ListSandboxesParams{Host: id}})
	if err != nil {
		return nil, err
	}
	list, ok := resp.(daguapi.ListSandboxes200JSONResponse)
	if !ok {
		return nil, fmt.Errorf("unexpected sandbox list response %T", resp)
	}
	return list.Sandboxes, nil
}

// checkSandboxHost returns whether Dagu starts sandboxes on the host called
// id at all, or on the host of the server when id is nil, and what the host
// lacks to run one.
func (svc *Service) checkSandboxHost(ctx context.Context, id *string) (daguapi.SandboxHostCheck, error) {
	resp, err := svc.api.CheckSandboxHost(ctx, daguapi.CheckSandboxHostRequestObject{Params: daguapi.CheckSandboxHostParams{Host: id}})
	if err != nil {
		return daguapi.SandboxHostCheck{}, err
	}
	check, ok := resp.(daguapi.CheckSandboxHost200JSONResponse)
	if !ok {
		return daguapi.SandboxHostCheck{}, fmt.Errorf("unexpected sandbox host check response %T", resp)
	}
	return daguapi.SandboxHostCheck(check), nil
}

// sandboxSettingsOf returns the settings of the host called id, or of the
// host of the server when id is nil.
func (svc *Service) sandboxSettingsOf(ctx context.Context, id *string) (*daguapi.SandboxHostSettings, error) {
	resp, err := svc.api.GetSandboxSettings(ctx, daguapi.GetSandboxSettingsRequestObject{Params: daguapi.GetSandboxSettingsParams{Host: id}})
	if err != nil {
		return nil, err
	}
	settings, ok := resp.(daguapi.GetSandboxSettings200JSONResponse)
	if !ok {
		return nil, fmt.Errorf("unexpected sandbox settings response %T", resp)
	}
	return new(daguapi.SandboxHostSettings(settings)), nil
}

// isSandboxAction reports whether action acts on a named sandbox.
func isSandboxAction(action string) bool {
	return action == executeActionStopSandbox || action == executeActionDeleteSandbox
}

func validateSandboxInput(input *executeInput, provided map[string]bool) *executeToolError {
	for _, field := range slices.Sorted(maps.Keys(provided)) {
		switch field {
		case executeFieldAction, executeFieldName, executeFieldHost, fieldNamespace, fieldLibrary:
			// validateExecuteNamespace refuses library.
		default:
			return executeInputError(fmt.Sprintf("The %s field is not valid for %s.", field, input.Action), field)
		}
	}
	if input.Name == "" {
		return executeInputError("The name field is required.", executeFieldName)
	}
	return nil
}

// actOnSandbox stops or deletes a named sandbox.
func (svc *Service) actOnSandbox(ctx context.Context, input executeInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	// The API takes the ID of a namespace that the server does not hold in
	// place of a name, so it resolves the namespace itself.
	ns := cmp.Or(input.Namespace, namespace.DefaultName)
	var host *string
	if input.Host != "" {
		host = &input.Host
	}

	var message string
	ended := true
	if input.Action == executeActionStopSandbox {
		resp, err := svc.api.StopSandbox(ctx, daguapi.StopSandboxRequestObject{
			Namespace: ns, Name: input.Name, Params: daguapi.StopSandboxParams{Host: host},
		})
		if err != nil {
			return nil, nil, err
		}
		message = "The sandbox is stopped and keeps its files."
		if _, ok := resp.(daguapi.StopSandbox202Response); ok {
			ended = false
			message = "Dagu agreed to stop the sandbox but did not see it stop: it saves its files first, and the stop may go on after this call. Read dagu_read target=sandboxes later to see whether it stopped, and unsaved if its save failed."
		}
	} else {
		resp, err := svc.api.DeleteSandbox(ctx, daguapi.DeleteSandboxRequestObject{
			Namespace: ns, Name: input.Name, Params: daguapi.DeleteSandboxParams{Host: host},
		})
		if err != nil {
			return nil, nil, err
		}
		message = "The sandbox is deleted. The next step that names it makes it anew."
		if _, ok := resp.(daguapi.DeleteSandbox202Response); ok {
			ended = false
			message = "Dagu agreed to delete the sandbox but did not see the deletion end, which may go on after this call. The sandbox leaves dagu_read target=sandboxes once Dagu removed its record, also if the removal of its files fails after that, which only the log of the server, or of the worker, shows. The next step that names it makes it anew."
		}
	}
	output := map[string]any{
		"action":     input.Action,
		"name":       input.Name,
		"ended":      ended,
		"references": defaultReferenceURIs(),
	}
	if input.Host != "" {
		output["host"] = input.Host
	}
	if input.Namespace != "" {
		output[fieldNamespace] = input.Namespace
	}
	return resultWithLinks(message), output, nil
}

func sandboxAuditMetadata(input executeInput) toolAuditMetadata {
	attrs := map[string]any{"action": input.Action, "sandbox": input.Name}
	if input.Host != "" {
		attrs["host"] = input.Host
	}
	if input.Namespace != "" {
		attrs["namespace"] = input.Namespace
	}
	return toolAuditMetadata{Action: input.Action, ResourceType: "sandbox", ResourceID: input.Name, Attributes: attrs}
}
