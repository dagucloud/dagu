// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package serviceregistry

import (
	"context"
	"time"
)

// ServiceRegistry is responsible for registering and persisting
// running service information.
type ServiceRegistry interface {
	// Register registers services for the given service name and host info.
	// It returns an error if the registry failed to start heartbeat.
	Register(ctx context.Context, serviceName ServiceName, hostInfo HostInfo) error

	// Unregister un-registers current service.
	Unregister(ctx context.Context)

	// GetServiceMembers returns the list of active hosts for the given service.
	// This method combines service resolution and member lookup.
	GetServiceMembers(ctx context.Context, serviceName ServiceName) ([]HostInfo, error)

	// UpdateStatus updates the status of the current registered instance
	UpdateStatus(ctx context.Context, serviceName ServiceName, status ServiceStatus) error
}

// Running reports whether an instance of the service name in registry is
// active, and whether that can be told at all. A member in an unknown state
// may be active, so it leaves the answer unknown unless another member is.
func Running(ctx context.Context, registry ServiceRegistry, name ServiceName) (running, known bool, err error) {
	members, err := registry.GetServiceMembers(ctx, name)
	if err != nil {
		return false, false, err
	}
	known = true
	for _, member := range members {
		switch member.Status {
		case ServiceStatusActive:
			return true, true, nil
		case ServiceStatusUnknown:
			known = false
		case ServiceStatusInactive:
		}
	}
	return false, known, nil
}

// ServiceName represents the name of a service in the service registry system
type ServiceName string

const (
	// ServiceNameCoordinator is the name of the coordinator service
	ServiceNameCoordinator ServiceName = "coordinator"
	// ServiceNameScheduler is the name of the scheduler service
	ServiceNameScheduler ServiceName = "scheduler"
	// ServiceNameServer is the name of the web server, which registers
	// while namespaces are on so that a namespace delete waits for it to
	// release the namespace.
	ServiceNameServer ServiceName = "server"
)

// ServiceStatus represents the operational status of a service instance
type ServiceStatus int

const (
	// ServiceStatusUnknown indicates unknown status
	ServiceStatusUnknown ServiceStatus = iota
	// ServiceStatusActive indicates the service is active (e.g., scheduler holds lock)
	ServiceStatusActive
	// ServiceStatusInactive indicates the service is inactive (e.g., scheduler waiting for lock)
	ServiceStatusInactive
)

// String returns the string representation of the service status
func (s ServiceStatus) String() string {
	switch s {
	case ServiceStatusActive:
		return "active"
	case ServiceStatusInactive:
		return "inactive"
	case ServiceStatusUnknown:
		return "unknown"
	default:
		return "unknown"
	}
}

// HostInfo contains information about a host in the service registry system
type HostInfo struct {
	// ID is a unique identifier for the host
	ID string
	// Host is the hostname or IP address
	Host string
	// Port is the port number (0 if not applicable)
	Port int
	// Status is the operational status of the service instance
	Status ServiceStatus
	// StartedAt is when the service instance was started
	StartedAt time.Time
	// ReleasedNamespaces lists the delete marks (namespace.Namespace.DeleteMark)
	// of the namespaces whose stores the instance has released.
	ReleasedNamespaces []string
	// TLS is TLSBuiltin for a coordinator that serves built-in TLS, and empty
	// otherwise.
	TLS string
}

// TLSBuiltin is the TLS of a coordinator that serves built-in TLS.
const TLSBuiltin = "builtin"

// RefreshObserver calls a function each time a process refreshes an entry
// it registers.
type RefreshObserver interface {
	// OnRefresh calls fn each time this process refreshes the entry it
	// registers for serviceName. A later call replaces fn.
	OnRefresh(serviceName ServiceName, fn func(context.Context))
}

// NamespaceReleaseRecorder records which namespaces' stores a process has
// released.
type NamespaceReleaseRecorder interface {
	// SetReleasedNamespaces records marks, the delete marks of the namespaces
	// whose stores this process has released, in the entry of each service
	// it registers, now or later. Each call replaces the marks the last one
	// recorded.
	SetReleasedNamespaces(ctx context.Context, marks []string) error
}
