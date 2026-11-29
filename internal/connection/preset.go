// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"net/url"
	"slices"
)

// Preset is one service of a provider that a connection can use, such as
// gmail. Presets are compiled into the binary.
type Preset struct {
	Provider Provider
	Name     string
	// MCPURL is the service's MCP server, or empty when it has none.
	MCPURL    string
	RESTHosts []string
	// ReadScopes are asked for with AccessRead and AccessWrite.
	ReadScopes []string
	// WriteScopes are asked for with AccessWrite, beyond ReadScopes.
	WriteScopes []string
	// APIs are the Google API IDs to enable in the app's project.
	APIs []string
	// Preview marks a service that works only for members of the
	// provider's developer preview program.
	Preview bool
}

const googleScopePrefix = "https://www.googleapis.com/auth/"

// microsoftGraph is the resource of a Microsoft scope that names none,
// such as Mail.Read.
const microsoftGraph = "https://graph.microsoft.com"

// microsoftOIDCScopes name no resource. Microsoft takes them beside the
// scopes of any one resource.
var microsoftOIDCScopes = []string{"openid", "profile", "email", "offline_access"}

// presets follow each product's MCP setup guide. A guide lists every scope
// its tools use; those that allow no change form ReadScopes and the rest
// form WriteScopes.
var presets = []Preset{
	{
		Provider:    ProviderGoogle,
		Name:        "gmail",
		MCPURL:      "https://gmailmcp.googleapis.com/mcp/v1",
		RESTHosts:   []string{"gmail.googleapis.com"},
		ReadScopes:  googleScopes("gmail.readonly"),
		WriteScopes: googleScopes("gmail.compose", "gmail.modify"),
		APIs:        []string{"gmail.googleapis.com", "gmailmcp.googleapis.com"},
	},
	{
		Provider:  ProviderGoogle,
		Name:      "calendar",
		MCPURL:    "https://calendarmcp.googleapis.com/mcp/v1",
		RESTHosts: []string{"www.googleapis.com"},
		ReadScopes: googleScopes(
			"calendar.calendarlist.readonly",
			"calendar.events.freebusy",
			"calendar.events.readonly",
		),
		WriteScopes: googleScopes("calendar.events"),
		APIs:        []string{"calendar-json.googleapis.com", "calendarmcp.googleapis.com"},
	},
	{
		Provider:    ProviderGoogle,
		Name:        "drive",
		MCPURL:      "https://drivemcp.googleapis.com/mcp/v1",
		RESTHosts:   []string{"www.googleapis.com"},
		ReadScopes:  googleScopes("drive.readonly"),
		WriteScopes: googleScopes("drive.file"),
		APIs:        []string{"drive.googleapis.com", "drivemcp.googleapis.com"},
	},
	{
		Provider:    ProviderGoogle,
		Name:        "docs",
		MCPURL:      "https://docsmcp.googleapis.com/mcp/v1",
		RESTHosts:   []string{"docs.googleapis.com"},
		ReadScopes:  googleScopes("drive.readonly", "documents.readonly"),
		WriteScopes: googleScopes("drive.file", "documents"),
		APIs:        []string{"docs.googleapis.com", "docsmcp.googleapis.com"},
	},
	{
		Provider:    ProviderGoogle,
		Name:        "sheets",
		MCPURL:      "https://sheetsmcp.googleapis.com/mcp/v1",
		RESTHosts:   []string{"sheets.googleapis.com"},
		ReadScopes:  googleScopes("drive.readonly", "spreadsheets.readonly"),
		WriteScopes: googleScopes("drive.file", "spreadsheets"),
		APIs:        []string{"sheets.googleapis.com", "sheetsmcp.googleapis.com"},
	},
	{
		Provider:    ProviderGoogle,
		Name:        "slides",
		MCPURL:      "https://slidesmcp.googleapis.com/mcp/v1",
		RESTHosts:   []string{"slides.googleapis.com"},
		ReadScopes:  googleScopes("drive.readonly", "presentations.readonly"),
		WriteScopes: googleScopes("drive.file", "presentations"),
		APIs:        []string{"slides.googleapis.com", "slidesmcp.googleapis.com"},
	},
	{
		Provider:  ProviderGoogle,
		Name:      "chat",
		MCPURL:    "https://chatmcp.googleapis.com/mcp/v1",
		RESTHosts: []string{"chat.googleapis.com"},
		ReadScopes: googleScopes(
			"chat.spaces.readonly",
			"chat.memberships.readonly",
			"chat.messages.readonly",
		),
		WriteScopes: googleScopes(
			"chat.messages.create",
			"chat.users.readstate",
			"chat.users.spacesettings",
		),
		APIs: []string{"chat.googleapis.com", "chatmcp.googleapis.com"},
	},
	{
		Provider:  ProviderGoogle,
		Name:      "people",
		MCPURL:    "https://people.googleapis.com/mcp/v1",
		RESTHosts: []string{"people.googleapis.com"},
		ReadScopes: googleScopes(
			"directory.readonly",
			"userinfo.profile",
			"contacts.readonly",
		),
		APIs:    []string{"people.googleapis.com"},
		Preview: true,
	},
	{
		Provider: ProviderGoogle,
		Name:     "search",
		MCPURL:   "https://workspacemcp.googleapis.com/mcp/v1",
		ReadScopes: googleScopes(
			"gmail.readonly",
			"drive.readonly",
			"calendar.readonly",
			"chat.messages.readonly",
			"chat.spaces.readonly",
			"chat.memberships.readonly",
		),
		APIs:    []string{"workspacemcp.googleapis.com"},
		Preview: true,
	},
	// Microsoft presets call Graph. Their shared scopes reach the
	// mailboxes and calendars that the account may open, such as a shared
	// mailbox. No scope below needs an admin's consent.
	{
		Provider:    ProviderMicrosoft,
		Name:        "mail",
		RESTHosts:   []string{"graph.microsoft.com"},
		ReadScopes:  []string{"Mail.Read", "Mail.Read.Shared"},
		WriteScopes: []string{"Mail.ReadWrite", "Mail.ReadWrite.Shared", "Mail.Send", "Mail.Send.Shared"},
	},
	{
		Provider:    ProviderMicrosoft,
		Name:        "calendar",
		RESTHosts:   []string{"graph.microsoft.com"},
		ReadScopes:  []string{"Calendars.Read", "Calendars.Read.Shared"},
		WriteScopes: []string{"Calendars.ReadWrite", "Calendars.ReadWrite.Shared"},
	},
	{
		Provider:    ProviderMicrosoft,
		Name:        "files",
		RESTHosts:   []string{"graph.microsoft.com"},
		ReadScopes:  []string{"Files.Read.All"},
		WriteScopes: []string{"Files.ReadWrite.All"},
	},
}

// userScopes are asked for by every connection of a provider that signs in
// a user, whatever its services. Google's let Dagu show the account. A
// service account connection takes its account from its subject instead,
// and domain-wide delegation fails a token request for a scope the admin
// did not authorize. Microsoft's keep the grant refreshable, and put the
// account's tenant, object ID, and name in the ID token.
var userScopes = map[Provider][]string{
	ProviderGoogle:    {"openid", "email"},
	ProviderMicrosoft: {"offline_access", "openid", "profile", "User.Read"},
}

// LookupPreset returns a copy of the preset of provider named service.
func LookupPreset(provider Provider, service string) (Preset, bool) {
	for _, p := range presets {
		if p.Provider == provider && p.Name == service {
			return p.clone(), true
		}
	}
	return Preset{}, false
}

// Presets returns copies of the presets of provider.
func Presets(provider Provider) []Preset {
	var out []Preset
	for _, p := range presets {
		if p.Provider == provider {
			out = append(out, p.clone())
		}
	}
	return out
}

// UserScopes returns the scopes that every connection of provider that
// signs in a user asks for, whatever its services.
func UserScopes(provider Provider) []string {
	return slices.Clone(userScopes[provider])
}

func (p *Preset) clone() Preset {
	c := *p
	c.RESTHosts = slices.Clone(p.RESTHosts)
	c.ReadScopes = slices.Clone(p.ReadScopes)
	c.WriteScopes = slices.Clone(p.WriteScopes)
	c.APIs = slices.Clone(p.APIs)
	return c
}

// Scopes returns the scopes p asks for with access.
func (p *Preset) Scopes(access Access) []string {
	if access == AccessWrite {
		return slices.Concat(p.ReadScopes, p.WriteScopes)
	}
	return slices.Clone(p.ReadScopes)
}

// Hosts returns the hosts that may receive a token for p: its MCP URL's
// host and its REST hosts.
func (p *Preset) Hosts() []string {
	var hosts []string
	if host := urlHost(p.MCPURL); host != "" {
		hosts = append(hosts, host)
	}
	return appendUnique(hosts, p.RESTHosts...)
}

// RequestedScopes returns the scopes c asks for: those every connection of
// its provider with a user asks for, when its grant signs in a user; those
// of each service's preset for its access; and its Scopes, each once.
func (c *Connection) RequestedScopes() []string {
	var scopes []string
	if c.Grant.signsInUser() {
		scopes = appendUnique(scopes, userScopes[c.Provider]...)
	}
	for _, svc := range c.Services {
		if p, ok := LookupPreset(c.Provider, svc.Name); ok {
			scopes = appendUnique(scopes, p.Scopes(svc.Access)...)
		}
	}
	return appendUnique(scopes, c.Scopes...)
}

// AllBoundHosts returns the hosts that may receive c's access tokens: the
// hosts of its services' presets, its BoundHosts, and the host of its
// Resource, as host:port when the URL names a port, each once.
func (c *Connection) AllBoundHosts() []string {
	var hosts []string
	for _, svc := range c.Services {
		if p, ok := LookupPreset(c.Provider, svc.Name); ok {
			hosts = appendUnique(hosts, p.Hosts()...)
		}
	}
	hosts = appendUnique(hosts, c.BoundHosts...)
	if host := urlHost(c.Resource); host != "" {
		hosts = appendUnique(hosts, host)
	}
	return hosts
}

// MissingScopes returns the scopes of svc's preset, for its access, that
// granted lacks. A service without a preset misses none.
func (c *Connection) MissingScopes(svc Service, granted []string) []string {
	p, ok := LookupPreset(c.Provider, svc.Name)
	if !ok {
		return nil
	}
	var missing []string
	for _, scope := range p.Scopes(svc.Access) {
		if !slices.Contains(granted, scope) {
			missing = append(missing, scope)
		}
	}
	return missing
}

// Resources returns the resources that accept c's access tokens, each
// once, in the order of the scopes that c requests. It is empty for a
// provider whose connections have one resource. A Microsoft access token
// serves one resource, so the broker keeps one per resource.
func (c *Connection) Resources() []string {
	var resources []string
	for _, scope := range c.RequestedScopes() {
		if r := scopeResource(c.Provider, scope); r != "" {
			resources = appendUnique(resources, r)
		}
	}
	return resources
}

// ServiceResource returns the resource whose access tokens c's service
// takes, or empty for a provider whose connections have one resource.
func (c *Connection) ServiceResource(service string) string {
	p, ok := LookupPreset(c.Provider, service)
	if !ok || len(p.ReadScopes) == 0 {
		return ""
	}
	return scopeResource(c.Provider, p.ReadScopes[0])
}

// ResourceScopes returns the scopes of granted that a token for resource
// is refreshed with: those of resource and those that name no resource.
func (c *Connection) ResourceScopes(resource string, granted []string) []string {
	var scopes []string
	for _, scope := range granted {
		if r := scopeResource(c.Provider, scope); r == "" || r == resource {
			scopes = append(scopes, scope)
		}
	}
	return scopes
}

// scopeResource returns the resource of a scope of provider: for
// Microsoft, the scheme and host that start the scope, or Graph for a
// scope that names none. Other providers' scopes name no resource.
func scopeResource(provider Provider, scope string) string {
	if provider != ProviderMicrosoft || slices.Contains(microsoftOIDCScopes, scope) {
		return ""
	}
	if u, err := url.Parse(scope); err == nil && u.Scheme != "" && u.Host != "" {
		return u.Scheme + "://" + u.Host
	}
	return microsoftGraph
}

func googleScopes(names ...string) []string {
	scopes := make([]string, len(names))
	for i, name := range names {
		scopes[i] = googleScopePrefix + name
	}
	return scopes
}

func urlHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}

func appendUnique(list []string, items ...string) []string {
	for _, item := range items {
		if !slices.Contains(list, item) {
			list = append(list, item)
		}
	}
	return list
}
