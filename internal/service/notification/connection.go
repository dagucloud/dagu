// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package notification

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/eventstore"
	notificationmodel "github.com/dagucloud/dagu/v2/internal/notification"
	"github.com/dagucloud/dagu/v2/internal/service/chatbridge"
)

// connectionsPagePath is the UI page that lists connections. A
// connection's page is below it, with its workspace as a query parameter.
const connectionsPagePath = "/connections"

// notificationsPagePath is the UI page of the notification settings, which
// manages the notification connection.
const notificationsPagePath = "/notifications"

// notificationScope is the routing scope of the notification connection.
// It is no workspace name, so no workspace shares it.
const notificationScope = ".notification"

// connectionRoute is a route destination of a connection event, its
// channel, and the scopes whose routes reach that channel: workspace
// names, or notificationScope.
type connectionRoute struct {
	destination string
	channelID   string
	scopes      []string
}

// connectionRoutes returns the routes of a connection event: the routes of
// each workspace the event names, and the global routes for the
// notification connection, with at most one route per channel, so that
// each channel gets one message. Scopes are visited in name order, so a
// channel keeps the same route from one call to the next.
func (s *Service) connectionRoutes(event chatbridge.NotificationEvent) []connectionRoute {
	if event.Connection == nil || !s.reusableChannelsAllowed() {
		return nil
	}
	ctx := context.Background()
	byChannel := map[string]int{}
	var routes []connectionRoute
	for _, scope := range connectionScopes(event.Connection) {
		workspaceName := scope
		if scope == notificationScope {
			workspaceName = ""
		}
		routeSet := s.effectiveRouteSet(ctx, workspaceName)
		for _, destination := range s.routeSetDestinationsForEvent(routeSet, event, map[string]struct{}{}) {
			route, _ := findRoute(routeSet, parseRouteDestinationID(destination).RouteID)
			// Email signs in through the notification connection, so it
			// cannot report that connection's failure.
			if scope == notificationScope && s.emailChannel(ctx, route.ChannelID) {
				continue
			}
			if i, ok := byChannel[route.ChannelID]; ok {
				routes[i].scopes = append(routes[i].scopes, scope)
				continue
			}
			byChannel[route.ChannelID] = len(routes)
			routes = append(routes, connectionRoute{destination: destination, channelID: route.ChannelID, scopes: []string{scope}})
		}
	}
	return routes
}

// emailChannel reports whether the channel with id sends email.
func (s *Service) emailChannel(ctx context.Context, id string) bool {
	channel, err := s.GetChannel(ctx, id)
	return err == nil && channel.Type == notificationmodel.ProviderEmail
}

// connectionCauseChannels returns the channels that send no failure
// message for event's run: for a run whose recorded cause is a broken
// connection, each channel that receives connection.needs_attention
// through the routes of the run's workspace, which the cause's connection
// events also go through (Spec 107 §Events). The decision reads only the
// run's record, so a run read after a reconnect is decided the same way.
func (s *Service) connectionCauseChannels(ctx context.Context, event chatbridge.NotificationEvent) map[string]struct{} {
	channelIDs := map[string]struct{}{}
	if event.Type != eventstore.TypeDAGRunFailed || len(event.Status.ConnectionCause()) == 0 || !s.reusableChannelsAllowed() {
		return channelIDs
	}
	routeSet := s.effectiveRouteSetForEvent(ctx, event)
	if routeSet == nil || !routeSet.Enabled {
		return channelIDs
	}
	for _, route := range routeSet.Routes {
		if notificationmodel.IsRouteEventEnabled(routeSet, route, eventstore.TypeConnectionNeedsAttention) {
			channelIDs[route.ChannelID] = struct{}{}
		}
	}
	return channelIDs
}

// connectionDestinations returns the destinations of connectionRoutes.
func (s *Service) connectionDestinations(event chatbridge.NotificationEvent) []string {
	routes := s.connectionRoutes(event)
	destinations := make([]string, 0, len(routes))
	for _, route := range routes {
		destinations = append(destinations, route.destination)
	}
	return destinations
}

// connectionEventFor returns event as destination receives it on
// channelID, naming only the connections of the scopes whose routes reach
// that channel, so that no channel learns another workspace's
// connections. A destination whose route now names another channel
// receives nothing.
func (s *Service) connectionEventFor(event chatbridge.NotificationEvent, destination, channelID string) (chatbridge.NotificationEvent, bool) {
	for _, route := range s.connectionRoutes(event) {
		if route.destination != destination || route.channelID != channelID {
			continue
		}
		change := *event.Connection
		change.Connections = make([]eventstore.ConnectionName, 0, len(event.Connection.Connections))
		for _, conn := range event.Connection.Connections {
			if slices.Contains(route.scopes, connectionScope(conn)) {
				change.Connections = append(change.Connections, conn)
			}
		}
		event.Connection = &change
		return event, true
	}
	return event, false
}

// sortOldestFirst orders connection events as they happened, so that a
// channel's last message tells a connection's current status.
func sortOldestFirst(events []chatbridge.NotificationEvent) {
	slices.SortStableFunc(events, func(a, b chatbridge.NotificationEvent) int {
		if c := a.ObservedAt.Compare(b.ObservedAt); c != 0 {
			return c
		}
		return strings.Compare(a.Key, b.Key)
	})
}

// connectionWorkspaces returns the workspaces of change's connections,
// sorted and without repeats, leaving out the notification connection.
func connectionWorkspaces(change *eventstore.ConnectionChange) []string {
	workspaces := make([]string, 0, len(change.Connections))
	for _, conn := range change.Connections {
		if !conn.Notification {
			workspaces = append(workspaces, conn.Workspace)
		}
	}
	slices.Sort(workspaces)
	return slices.Compact(workspaces)
}

// connectionScopes returns the routing scopes of change's connections,
// sorted and without repeats.
func connectionScopes(change *eventstore.ConnectionChange) []string {
	scopes := make([]string, 0, len(change.Connections))
	for _, conn := range change.Connections {
		scopes = append(scopes, connectionScope(conn))
	}
	slices.Sort(scopes)
	return slices.Compact(scopes)
}

// connectionScope returns the routing scope of conn: its workspace, or
// notificationScope for the notification connection.
func connectionScope(conn eventstore.ConnectionName) string {
	if conn.Notification {
		return notificationScope
	}
	return conn.Workspace
}

// plainTextTarget returns target without its message templates, so that a
// connection event is sent as the same plain text on every channel.
func plainTextTarget(target notificationmodel.Target) notificationmodel.Target {
	if target.Email != nil {
		email := *target.Email
		email.SubjectTemplate, email.BodyTemplate, email.AttachLogs = "", "", false
		target.Email = &email
	}
	if target.Webhook != nil {
		webhook := *target.Webhook
		webhook.MessageTemplate, webhook.BodyTemplate = "", ""
		target.Webhook = &webhook
	}
	if target.Slack != nil {
		slack := *target.Slack
		slack.MessageTemplate = ""
		target.Slack = &slack
	}
	if target.Telegram != nil {
		telegram := *target.Telegram
		telegram.MessageTemplate = ""
		target.Telegram = &telegram
	}
	if target.Teams != nil {
		teams := *target.Teams
		teams.MessageTemplate = ""
		target.Teams = &teams
	}
	return target
}

// connectionTitle is the subject of a connection event's message.
func connectionTitle(event chatbridge.NotificationEvent) string {
	change := event.Connection
	subject := "Connection " + connectionNames(change.Connections)
	switch {
	case change.SharedKey:
		subject = "Shared key " + change.AppName
	case change.AppID != "":
		subject = "OAuth app " + change.AppName
	}
	if event.Type == eventstore.TypeConnectionRestored {
		return subject + " restored"
	}
	return subject + " needs attention"
}

// connectionText is the plain-text message of a connection event.
func connectionText(event chatbridge.NotificationEvent, links runLinks) string {
	change := event.Connection
	restored := event.Type == eventstore.TypeConnectionRestored
	var b strings.Builder
	switch {
	case change.SharedKey && restored:
		fmt.Fprintf(&b, "Shared key %q has a new key. Its connections send it from their next request: %s.", change.AppName, connectionNames(change.Connections))
	case change.SharedKey:
		fmt.Fprintf(&b, "Shared key %q: Key rejected. The model steps of its connections fail until an admin rotates the key: %s.", change.AppName, connectionNames(change.Connections))
	case change.AppID != "" && restored:
		fmt.Fprintf(&b, "OAuth app %q has a new client ID or secret. Its connections try it on their next token request: %s.", change.AppName, connectionNames(change.Connections))
	case change.AppID != "":
		fmt.Fprintf(&b, "OAuth app %q was refused by its provider. Until an admin changes its client ID or secret, its connections cannot get tokens: %s.", change.AppName, connectionNames(change.Connections))
	case restored:
		fmt.Fprintf(&b, "Connection %s is connected again.", connectionNames(change.Connections))
	case change.KeyRejected:
		fmt.Fprintf(&b, "Connection %s: Key rejected. Its model steps fail until a manager rotates the key.", connectionNames(change.Connections))
	case change.CredentialRejected:
		fmt.Fprintf(&b, "Connection %s: Credential rejected. Its MCP steps fail until a manager rotates the credentials.", connectionNames(change.Connections))
	default:
		fmt.Fprintf(&b, "Connection %s needs to be reconnected.", connectionNames(change.Connections))
	}
	if restored {
		return b.String()
	}
	if change.Reason != "" {
		fmt.Fprintf(&b, "\nReason: %s", change.Reason)
	}
	b.WriteString("\n")
	b.WriteString(connectionAction(change, links))
	return b.String()
}

// connectionAction says where to fix a connection or app that needs
// attention: its page under a usable public URL, or else the Connections
// page and the CLI command. A rejected model key, own or shared, is rotated,
// not reconnected.
func connectionAction(change *eventstore.ConnectionChange, links runLinks) string {
	base := normalizeNotificationPublicURL(links.publicURL)
	if change.SharedKey {
		if base == "" {
			return "Rotate the key on the Connections page."
		}
		return "Rotate the key: " + base + connectionsPagePath
	}
	if change.AppID != "" || len(change.Connections) != 1 {
		if base == "" {
			return "Fix it on the Connections page."
		}
		return "Fix it: " + base + connectionsPagePath
	}
	conn := change.Connections[0]
	if change.KeyRejected {
		if base == "" {
			return "Rotate the key on the Connections page."
		}
		return "Rotate the key: " + connectionURL(base, conn, links.namespaces)
	}
	if change.CredentialRejected {
		if base == "" {
			return "Rotate the credentials on the Connections page."
		}
		return "Rotate the credentials: " + connectionURL(base, conn, links.namespaces)
	}
	if conn.Notification && base == "" {
		return "Reconnect it on the notification settings page."
	}
	if base == "" {
		command := "dagu connection reconnect " + conn.Name
		if conn.Workspace != "" {
			command += " --" + ownerParam(links.namespaces) + " " + conn.Workspace
		}
		return "Reconnect it on the Connections page, or run: " + command
	}
	return "Reconnect: " + connectionURL(base, conn, links.namespaces)
}

// connectionURL returns the page of conn under base: the notification
// settings for the notification connection. While namespaces are on, the
// owner that a connection event names is a namespace.
func connectionURL(base string, conn eventstore.ConnectionName, namespaces bool) string {
	if conn.Notification {
		return base + notificationsPagePath
	}
	link := base + connectionsPagePath + "/" + url.PathEscape(conn.Name)
	if conn.Workspace != "" {
		param := "workspace"
		if namespaces {
			param = namespacePageParam
		}
		link += "?" + url.Values{param: {conn.Workspace}}.Encode()
	}
	return link
}

// ownerParam is the CLI flag that names the owner of a connection: its
// namespace while namespaces are on.
func ownerParam(namespaces bool) string {
	if namespaces {
		return "namespace"
	}
	return "workspace"
}

// connectionNames lists connections as name, or name (workspace).
func connectionNames(conns []eventstore.ConnectionName) string {
	names := make([]string, 0, len(conns))
	for _, conn := range conns {
		if conn.Notification {
			names = append(names, conn.Name+" (notification settings)")
			continue
		}
		if conn.Workspace == "" {
			names = append(names, conn.Name)
			continue
		}
		names = append(names, conn.Name+" ("+conn.Workspace+")")
	}
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// connectionWebhookItem is a connection event's entry in a webhook payload.
func connectionWebhookItem(event chatbridge.NotificationEvent, links runLinks) map[string]any {
	change := event.Connection
	conns := make([]map[string]any, 0, len(change.Connections))
	for _, conn := range change.Connections {
		item := map[string]any{"workspace": conn.Workspace, "name": conn.Name}
		if conn.Notification {
			item["notification"] = true
		}
		conns = append(conns, item)
	}
	item := map[string]any{
		"eventType":   string(event.Type),
		"status":      change.Status,
		"connections": conns,
		"observedAt":  event.ObservedAt.Format(time.RFC3339Nano),
	}
	if change.AppID != "" {
		item["app"] = map[string]string{"id": change.AppID, "name": change.AppName}
	}
	if change.Reason != "" {
		item["reason"] = change.Reason
	}
	if base := normalizeNotificationPublicURL(links.publicURL); base != "" && change.AppID == "" && len(change.Connections) == 1 {
		item["connectionUrl"] = connectionURL(base, change.Connections[0], links.namespaces)
	}
	return item
}

// connectionTemplateValues are the values a command channel receives for
// a connection event. STATUS and ERROR carry the new status and the
// provider's reason.
func connectionTemplateValues(event chatbridge.NotificationEvent, values map[string]string) {
	change := event.Connection
	values["run.status"] = change.Status
	values["status"] = change.Status
	values["run.error"] = change.Reason
	values["error"] = change.Reason
	if workspaces := connectionWorkspaces(change); len(workspaces) == 1 {
		values["workspace"] = workspaces[0]
	}
}
