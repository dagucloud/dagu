// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"unicode"

	"github.com/spf13/cobra"

	api "github.com/dagucloud/dagu/v2/api/v1"
)

var (
	connectionServerFlag = commandLineFlag{
		name:  "server",
		usage: "List only the tools of this service, such as gmail",
	}
	connectionJSONFlag = commandLineFlag{
		name:   "json",
		usage:  "Print the tools with their input schemas as JSON",
		isBool: true,
	}
)

func connectionProvidersCommand() *cobra.Command {
	return connectionCommand(&cobra.Command{
		Use:   "providers",
		Short: "List the providers, their services, and the redirect modes the server offers",
		Long: `List the providers that the server connects, with their services and
setup pages or their presets, and the redirect modes the server offers, each with the
client type it needs and the redirect URI to register in the client.`,
		Args: cobra.NoArgs,
	}, nil, func(ctx *Context, c *connectionCLI, _ []string) error {
		return c.providers(ctx)
	})
}

// providers prints the server's providers and redirect modes.
func (c *connectionCLI) providers(ctx context.Context) error {
	resp, err := c.client.connectionProviders(ctx)
	if err != nil {
		return err
	}
	out := c.term.out
	publicURL := derefString(resp.PublicUrl)
	if publicURL == "" {
		publicURL = "none; set public_url for the server callback"
	}
	_, _ = fmt.Fprintf(out, "Public URL: %s\n\nRedirect modes, in the order they are picked:\n", publicURL)
	w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "  MODE\tCLIENT TYPE\tREDIRECT URI TO REGISTER")
	for _, r := range resp.Redirects {
		uri := derefString(r.RedirectUri)
		if r.Mode == api.ConnectionRedirectModeLoopback {
			uri = "http://127.0.0.1 on a port the CLI picks"
		}
		_, _ = fmt.Fprintf(w, "  %s\t%s\t%s\n", r.Mode, r.ClientType, uri)
	}
	_ = w.Flush()
	for _, p := range resp.Providers {
		// An older server sends no available flag and lists only the
		// providers it connects.
		if p.Available != nil && !*p.Available {
			continue
		}
		_, _ = fmt.Fprintf(out, "\nProvider %s\n", p.Name)
		if p.ModelPresets != nil {
			printModelPresets(out, *p.ModelPresets)
			continue
		}
		if p.IdentityFields != nil {
			printIdentityFields(out, *p.IdentityFields)
			continue
		}
		w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
		_, _ = fmt.Fprintln(w, "  SERVICE\tMCP\tAPIS")
		for _, s := range p.Services {
			mcp := "no"
			if s.McpUrl != nil {
				mcp = "yes"
			}
			if s.Preview {
				mcp += " (developer preview)"
			}
			_, _ = fmt.Fprintf(w, "  %s\t%s\t%s\n", s.Name, mcp, strings.Join(s.Apis, ", "))
		}
		_ = w.Flush()
		if links := p.SetupLinks; links != nil {
			printLabeled(out, "  ", []labeledValue{
				{"Clients", derefString(links.Clients)},
				{"Consent screen", derefString(links.ConsentScreen)},
				{"Admin trust", derefString(links.AdminTrust)},
			})
		}
	}
	return nil
}

// printModelPresets prints each protocol of each model preset with its
// defaults, "-" where a person sets the value, and whether a read of the
// preset's models uses it.
func printModelPresets(out io.Writer, presets []api.ModelPreset) {
	w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "  PRESET\tPROTOCOL\tBASE URL\tAUTH\tMODELS")
	for _, p := range presets {
		for _, row := range p.Protocols {
			baseURL, auth, models := cmp.Or(derefString(row.BaseUrl), "-"), "-", "no"
			if row.Auth != nil {
				auth = string(*row.Auth)
			}
			if row.HasModelsUrl {
				models = "yes"
			}
			_, _ = fmt.Fprintf(w, "  %s\t%s\t%s\t%s\t%s\n", p.Name, row.Protocol, baseURL, auth, models)
		}
	}
	_ = w.Flush()
}

// printIdentityFields prints the settings that an identity connection of one
// provider takes.
func printIdentityFields(out io.Writer, fields []api.ConnectionIdentityField) {
	w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "  SETTING\tREQUIRED\tDEFAULT")
	for _, field := range fields {
		required := "no"
		if field.Required {
			required = "yes"
		}
		_, _ = fmt.Fprintf(w, "  %s\t%s\t%s\n", field.Name, required, orDash(derefString(field.Default)))
	}
	_ = w.Flush()
}

func connectionListCommand() *cobra.Command {
	return connectionCommand(&cobra.Command{
		Use:   "list",
		Short: "List the connections of a workspace with their account and status",
		Args:  cobra.NoArgs,
	}, []commandLineFlag{connectionWorkspaceFlag}, func(ctx *Context, c *connectionCLI, _ []string) error {
		return c.list(ctx)
	})
}

// list prints the connections of this CLI's owner.
func (c *connectionCLI) list(ctx context.Context) error {
	conns, err := c.client.connections(ctx, c.owner)
	if err != nil {
		return err
	}
	if len(conns) == 0 {
		c.term.printf("No connections in %s. Add one with '%s'.\n", c.owner.label(), c.command("add", "google"))
		return nil
	}
	// Model and identity connections have no account or services, so each
	// kind gets a table of its own after the others.
	signIns, models, identities := partitionConnections(conns)
	if len(signIns) > 0 {
		w := tabwriter.NewWriter(c.term.out, 0, 2, 2, ' ', 0)
		_, _ = fmt.Fprintln(w, "NAME\tPROVIDER\tACCOUNT\tSTATUS\tSERVICES")
		for _, conn := range signIns {
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", conn.Name, conn.Provider, orDash(printable(derefString(conn.Account))),
				conn.Status, orDash(serviceList(conn.Services)))
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
	if len(models) > 0 {
		if len(signIns) > 0 {
			c.term.printf("\n")
		}
		w := tabwriter.NewWriter(c.term.out, 0, 2, 2, ' ', 0)
		_, _ = fmt.Fprintln(w, "NAME\tPRESET\tSTATUS\tPROTOCOLS\tALLOWED MODELS\tKEY")
		for _, conn := range models {
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", conn.Name, derefString(conn.Preset), conn.Status,
				printable(protocolList(conn)), printable(allowedModelsBrief(&conn)), modelKeyState(&conn))
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
	if len(identities) == 0 {
		return nil
	}
	if len(signIns)+len(models) > 0 {
		c.term.printf("\n")
	}
	w := tabwriter.NewWriter(c.term.out, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "NAME\tPROVIDER\tSETTINGS")
	for _, conn := range identities {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", conn.Name, conn.Provider, orDash(printable(identityBrief(&conn))))
	}
	return w.Flush()
}

// partitionConnections splits conns into the sign-in, the model, and the
// identity connections, each in its order.
func partitionConnections(conns []api.Connection) (signIns, models, identities []api.Connection) {
	for _, conn := range conns {
		switch {
		case conn.Provider == api.ConnectionProviderNameModel:
			models = append(models, conn)
		case conn.Grant == api.ConnectionGrantWorkloadIdentity:
			identities = append(identities, conn)
		default:
			signIns = append(signIns, conn)
		}
	}
	return signIns, models, identities
}

// listedModels is how many allowed model IDs a list row names before it
// counts the rest.
const listedModels = 3

// allowedModelsBrief lists the first allowed model IDs of conn and counts
// the rest, which can number a thousand.
func allowedModelsBrief(conn *api.Connection) string {
	if conn.AllowedModels == nil || len(*conn.AllowedModels) <= listedModels {
		return allowedModels(conn)
	}
	ids := *conn.AllowedModels
	return fmt.Sprintf("%s +%d more", strings.Join(ids[:listedModels], ", "), len(ids)-listedModels)
}

// protocolList lists a model connection's protocols as PROTOCOL=ORIGIN,
// sorted.
func protocolList(conn api.Connection) string {
	if conn.Protocols == nil {
		return ""
	}
	var out []string
	for _, name := range slices.Sorted(maps.Keys(*conn.Protocols)) {
		out = append(out, name+"="+(*conn.Protocols)[name].Origin)
	}
	return strings.Join(out, ",")
}

func connectionShowCommand() *cobra.Command {
	return connectionCommand(&cobra.Command{
		Use:   "show <name>",
		Short: "Show a connection's status, account, services, and scopes",
		Args:  cobra.ExactArgs(1),
	}, []commandLineFlag{connectionWorkspaceFlag}, func(ctx *Context, c *connectionCLI, args []string) error {
		return c.show(ctx, args[0])
	})
}

// show prints one connection, and how to grant the scopes its services
// lack.
func (c *connectionCLI) show(ctx context.Context, name string) error {
	conn, err := c.client.connection(ctx, c.owner, name)
	if err != nil {
		return err
	}
	status := string(conn.Status)
	if reason := derefString(conn.StatusReason); reason != "" {
		status += ": " + reason
	}
	if conn.Provider == api.ConnectionProviderNameModel {
		c.showModel(conn, status)
		return nil
	}
	if conn.Grant == api.ConnectionGrantWorkloadIdentity {
		// It has no app, account, or scopes, and only a test tells whether the
		// provider trusts the server.
		printLabeled(c.term.out, "", append([]labeledValue{
			{"Name", conn.Name},
			c.ownerRow(conn),
			{"Provider", string(conn.Provider)},
		}, identityRows(conn.Provider, conn.Identity)...))
		return nil
	}
	// A viewer may read a connection but not the apps, so the app's ID
	// stands in for its name. Any other failure is shown beside the ID.
	app := conn.App
	a, err := c.client.oauthApp(ctx, conn.App)
	switch {
	case err == nil:
		app = fmt.Sprintf("%s (%s)", a.Name, a.Id)
	case !isRemoteStatus(err, http.StatusForbidden):
		app = fmt.Sprintf("%s (not read: %v)", conn.App, err)
	}
	printLabeled(c.term.out, "", []labeledValue{
		{"Name", conn.Name},
		c.ownerRow(conn),
		{"Provider", string(conn.Provider)},
		{"App", app},
		{"Status", status},
		{"Account", derefString(conn.Account)},
		{"Services", serviceList(conn.Services)},
		{"Scopes", strings.Join(conn.Scopes, ", ")},
		{"Bound hosts", strings.Join(conn.BoundHosts, ", ")},
		{"Granted scopes", strings.Join(conn.GrantedScopes, ", ")},
		{"Refreshed", formatConnectionTime(conn.RefreshedAt)},
		{"Refresh token expires", formatConnectionTime(conn.RefreshTokenExpiresAt)},
		{"Token export", strconv.FormatBool(conn.AllowTokenExport)},
	})
	for _, svc := range conn.Services {
		if len(svc.MissingScopes) > 0 {
			c.term.printf("Service %s lacks %s. Run '%s' to grant it.\n",
				svc.Name, strings.Join(svc.MissingScopes, ", "), c.command("reconnect", conn.Name))
		}
	}
	return nil
}

// ownerRow labels the owner of conn: the namespace this CLI acts in, or the
// workspace that holds conn.
func (c *connectionCLI) ownerRow(conn *api.Connection) labeledValue {
	if c.owner.namespace != "" {
		return labeledValue{"Namespace", c.owner.namespace}
	}
	return labeledValue{"Workspace", conn.Workspace}
}

// showModel prints a model connection, which has no app, account, or
// scopes, and says how to replace a rejected key.
func (c *connectionCLI) showModel(conn *api.Connection, status string) {
	printLabeled(c.term.out, "", append([]labeledValue{
		{"Name", conn.Name},
		c.ownerRow(conn),
		{"Provider", string(conn.Provider)},
		{"Status", status},
	}, modelRows(conn)...))
	if conn.Status == api.ConnectionStatusNeedsReconnect {
		c.term.printf("The provider rejected the key. Run '%s' to replace it.\n", c.command("rotate", conn.Name))
	}
}

func connectionToolsCommand() *cobra.Command {
	return connectionCommand(&cobra.Command{
		Use:   "tools <name>",
		Short: "List the MCP tools of a connection's services",
		Long: `List the MCP tools of a connection's services, read from the tool
catalog that the server keeps. A catalog older than 10 minutes is listed
again. Fails when a service's tools could not be listed.`,
		Args: cobra.ExactArgs(1),
	}, []commandLineFlag{connectionWorkspaceFlag, connectionServerFlag, connectionJSONFlag}, func(ctx *Context, c *connectionCLI, args []string) error {
		server, err := ctx.StringParam(connectionServerFlag.name)
		if err != nil {
			return err
		}
		asJSON, err := ctx.Command.Flags().GetBool(connectionJSONFlag.name)
		if err != nil {
			return err
		}
		return c.tools(ctx, args[0], server, asJSON)
	})
}

// tools prints the MCP tools of the connection's services, or of server
// alone when it is set, as a table or as JSON.
func (c *connectionCLI) tools(ctx context.Context, name, server string, asJSON bool) error {
	resp, raw, err := c.client.connectionTools(ctx, c.owner, name, server)
	if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
		// The server goes on listing a stale catalog after the request
		// ends, so a later request reads the new listing.
		return fmt.Errorf("%w\nThe server may still be listing the tools. Run '%s' again shortly", err, c.command("tools", name))
	}
	if err != nil {
		return err
	}
	if asJSON {
		// The body is printed as the server sent it, so that the input
		// schemas keep their numbers exact.
		var indented bytes.Buffer
		if err := json.Indent(&indented, raw, "", "  "); err != nil {
			return err
		}
		indented.WriteByte('\n')
		if _, err := indented.WriteTo(c.term.out); err != nil {
			return err
		}
		return toolErrors(resp)
	}
	out := c.term.out
	for i, s := range resp.Servers {
		if i > 0 {
			_, _ = fmt.Fprintln(out)
		}
		if msg := derefString(s.Error); msg != "" {
			_, _ = fmt.Fprintf(out, "%s: %s\n", s.Server, printable(msg))
			continue
		}
		_, _ = fmt.Fprintf(out, "%s: %d tools, listed %s\n", s.Server, len(s.Tools), formatConnectionTime(s.ListedAt))
		w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
		for _, tool := range s.Tools {
			access := "writes"
			if readOnly, _ := derefMap(tool.Annotations)["readOnlyHint"].(bool); readOnly {
				access = "read-only"
			}
			_, _ = fmt.Fprintf(w, "  %s\t%s\t%s\n", printable(tool.Name), access, printable(firstLine(derefString(tool.Description))))
		}
		_ = w.Flush()
	}
	return toolErrors(resp)
}

// toolErrors fails when a service's tools could not be listed.
func toolErrors(resp *api.ConnectionToolsResponse) error {
	var failed []string
	for _, s := range resp.Servers {
		if s.Error != nil {
			failed = append(failed, s.Server)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("the tools of %s could not be listed", strings.Join(failed, ", "))
	}
	return nil
}

func connectionAppsCommand() *cobra.Command {
	cmd := newCommandGroup(&cobra.Command{
		Use:   "apps",
		Short: "List and remove the OAuth apps that connections use",
	})
	cmd.AddCommand(connectionCommand(&cobra.Command{
		Use:   "list",
		Short: "List the OAuth apps, without secrets",
		Args:  cobra.NoArgs,
	}, nil, func(ctx *Context, c *connectionCLI, _ []string) error {
		return c.listApps(ctx)
	}))
	cmd.AddCommand(connectionCommand(&cobra.Command{
		Use:   "remove <app>",
		Short: "Remove an OAuth app that no connection uses",
		Long:  "Remove an OAuth app, named by its ID or name. An app that a connection uses is refused, naming the connections. Needs admin.",
		Args:  cobra.ExactArgs(1),
	}, nil, func(ctx *Context, c *connectionCLI, args []string) error {
		return c.removeApp(ctx, args[0])
	}))
	return cmd
}

// listApps prints the OAuth apps, which hold no secret.
func (c *connectionCLI) listApps(ctx context.Context) error {
	apps, err := c.client.oauthApps(ctx)
	if err != nil {
		return err
	}
	if len(apps) == 0 {
		c.term.printf("No OAuth apps are registered. An admin registers one with '%s --client-file FILE'.\n", c.command("add", "google"))
		return nil
	}
	w := tabwriter.NewWriter(c.term.out, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "ID\tNAME\tPROVIDER\tCLIENT TYPE\tAGENT\tSTATUS\tCLIENT ID")
	for _, app := range apps {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%t\t%s\t%s\n", app.Id, app.Name, app.Provider, cmp.Or(string(clientTypeOf(&app)), "-"), app.Agent, app.Status, cmp.Or(derefString(app.ClientId), "-"))
	}
	return w.Flush()
}

// removeApp removes the app whose ID or name is ref.
func (c *connectionCLI) removeApp(ctx context.Context, ref string) error {
	app, err := c.findApp(ctx, ref)
	if err != nil {
		return err
	}
	if err := c.client.deleteOAuthApp(ctx, app.Id); err != nil {
		return err
	}
	c.term.printf("OAuth app %s (%s) was removed.\n", app.Name, app.Id)
	return nil
}

type labeledValue struct{ label, value string }

// printLabeled prints each row with a value, with the values aligned.
func printLabeled(out io.Writer, indent string, rows []labeledValue) {
	w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	for _, row := range rows {
		if row.value != "" {
			_, _ = fmt.Fprintf(w, "%s%s:\t%s\n", indent, row.label, printable(row.value))
		}
	}
	_ = w.Flush()
}

// printable drops the control characters of text that a provider or an
// MCP server wrote, so that it cannot move the cursor or recolor the
// terminal. A tab or line break becomes a space, which keeps words apart
// on the one line the text gets.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case !unicode.IsControl(r):
			return r
		case unicode.IsSpace(r):
			return ' '
		default:
			return -1
		}
	}, s)
}

// label names o in a message: its namespace, else its workspace, global
// when --workspace names none.
func (o connectionOwner) label() string {
	switch {
	case o.namespace != "":
		return "namespace " + o.namespace
	case o.workspace == "":
		return "workspace global"
	default:
		return "workspace " + o.workspace
	}
}

// serviceList prints services as --services takes them.
func serviceList(services []api.ConnectionService) string {
	names := make([]string, len(services))
	for i, svc := range services {
		names[i] = svc.Name
		if svc.Access == api.ConnectionAccessWrite {
			names[i] += ":" + string(api.ConnectionAccessWrite)
		}
	}
	return strings.Join(names, ",")
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}
