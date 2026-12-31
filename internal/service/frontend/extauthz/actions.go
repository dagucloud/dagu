// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package extauthz

// Action is an AuthZEN action name sent to the PDP.
type Action string

// Action names sent to the PDP. The names, and the resources each one is
// asked on, are part of the public contract of the hook: a PDP policy is
// written against them. A request is asked as one or more actions, each of
// which the PDP must allow. An API operation without an action of its own
// here is asked as "<area>.read" or "<area>.write", where area is the first
// segment of its path with "-" as "_". Dagu still applies its own checks afterwards,
// such as permissions.write_dags, so the PDP cannot allow what Dagu denies.
const (
	// ActionWorkflowsList lists the workflows of a namespace with each one's
	// schedule, labels and latest run, and lists their labels, tags,
	// activity and webhooks.
	ActionWorkflowsList Action = "workflows.list"
	// ActionWorkflowsSearch searches the definitions of every workflow of a
	// namespace, or of every namespace when asked on the server: it reads the
	// matching lines of any of them.
	ActionWorkflowsSearch Action = "workflows.search"
	// ActionWorkflowsRead reads one workflow: its definition, settings,
	// webhook, notifications, incident policy and schedule slots. A read of a
	// workflow that its namespace lacks names no namespace that has one.
	ActionWorkflowsRead Action = "workflows.read"
	// ActionWorkflowsWrite creates, edits, renames, deletes or pins one
	// workflow, validates a definition for it, or changes its settings,
	// webhook, notifications or incident policy. Asked on a library workflow,
	// it changes the definition that every namespace runs.
	//
	// It sets the commands the workflow runs, on its schedule too, and the
	// name its runs are recorded under. Those commands run with Dagu's
	// access to every workflow and run on their host, so the action does
	// not keep its subject within one workflow: grant it only to subjects
	// trusted with that access.
	ActionWorkflowsWrite Action = "workflows.write"

	// ActionRunsList lists the runs, run activity, artifacts and backfills
	// of every workflow of a namespace.
	ActionRunsList Action = "runs.list"
	// ActionRunsRead reads the runs of one workflow: history, details,
	// specs, outputs, artifacts, step events and sub-runs.
	ActionRunsRead Action = "runs.read"
	// ActionRunsStart starts, enqueues or backfills runs of one workflow,
	// suspends or resumes its schedule, dismisses its missed schedule slots
	// and clears the browser state its runs keep. A start that records its
	// run under another workflow's name is asked on that workflow too.
	// Asked on a namespace, it resumes a backfill of any of its workflows.
	ActionRunsStart Action = "runs.start"
	// ActionRunsStartSpec runs a workflow spec sent with the request. It
	// executes any command the spec holds on the hosts that run it.
	ActionRunsStartSpec Action = "runs.start_spec"
	// ActionRunsStop stops or dequeues runs of one workflow. Asked on a
	// namespace, it cancels a backfill of any of its workflows.
	ActionRunsStop Action = "runs.stop"
	// ActionRunsRetry retries, reschedules or resumes a run. A retry that
	// records its run under another workflow's name, given by dagName or by
	// an edited spec, is asked on that workflow too, and a retry with an
	// edited spec also needs ActionWorkflowsWrite on each workflow it is
	// asked on.
	ActionRunsRetry Action = "runs.retry"
	// ActionRunsUpdate approves, rejects, pushes back or changes a step of a
	// run, completes its human tasks and answers its agents.
	ActionRunsUpdate Action = "runs.update"
	// ActionRunsDelete deletes a run record.
	ActionRunsDelete Action = "runs.delete"
	// ActionLogsRead reads and downloads the logs of a run and its steps.
	ActionLogsRead Action = "logs.read"
	// ActionQueuesRead reads the queues of a namespace and the runs they hold.
	// A queue that namespaces share counts the runs of the others without
	// naming them.
	ActionQueuesRead Action = "queues.read"

	// ActionStreamRead opens the server-sent event stream of a namespace. The
	// stream carries live data of every workflow and run of the namespace, so
	// this action reads all of them. It is asked again at each heartbeat of
	// an open stream, which closes once the PDP denies it or gives no
	// decision. Asked on the server, it reads the notices of the runs of
	// every namespace, when a stream subscribes to them and again at each
	// heartbeat; once the PDP denies it, those notices end and the stream
	// stays open.
	ActionStreamRead Action = "stream.read"
	// ActionMCPUse uses the MCP endpoint. Its tools call the API directly,
	// so this action grants what they do on every namespace: reading, editing
	// and running workflows, reading their runs and logs, and reading and
	// changing the files of the DAG directory. It also grants adding
	// workers. Upgrading the server needs ActionServerUpgrade as well.
	ActionMCPUse Action = "mcp.use"
	// ActionRemoteNodesUse forwards a request to a remote node. The node
	// serves the request without asking the PDP, so this action grants
	// every operation on that node.
	ActionRemoteNodesUse Action = "remote_nodes.use"
	// ActionRemoteNodesRead reads the configured remote nodes.
	ActionRemoteNodesRead Action = "remote_nodes.read"
	// ActionRemoteNodesWrite adds, changes, tests or removes remote nodes.
	ActionRemoteNodesWrite Action = "remote_nodes.write"

	// ActionUsersRead reads user accounts.
	ActionUsersRead Action = "users.read"
	// ActionUsersWrite creates, changes or deletes user accounts and their
	// passwords.
	ActionUsersWrite Action = "users.write"
	// ActionAPIKeysRead reads API keys, without their secrets.
	ActionAPIKeysRead Action = "api_keys.read" // #nosec G101 -- an action name, not a credential.
	// ActionAPIKeysWrite creates, changes or deletes API keys.
	ActionAPIKeysWrite Action = "api_keys.write"
	// ActionAuditRead reads the audit log.
	ActionAuditRead Action = "audit.read"
	// ActionEventsRead reads the event log.
	ActionEventsRead Action = "events.read"

	// ActionSecretsRead reads secrets.
	ActionSecretsRead Action = "secrets.read"
	// ActionSecretsWrite creates, changes, versions, disables or deletes
	// secrets.
	ActionSecretsWrite Action = "secrets.write"
	// ActionProfilesRead reads runtime profiles and their defaults.
	ActionProfilesRead Action = "profiles.read"
	// ActionProfilesWrite changes runtime profiles, their variables and
	// their secrets.
	ActionProfilesWrite Action = "profiles.write"
	// ActionConnectionsRead reads connections, their providers, templates,
	// tools and authorization state, and OAuth apps.
	ActionConnectionsRead Action = "connections.read"
	// ActionConnectionsWrite creates, changes, authorizes, reconnects,
	// imports, tests or deletes connections and OAuth apps.
	ActionConnectionsWrite Action = "connections.write"
	// ActionConnectionsUse calls the tools of a connection with its stored
	// credentials and answers their confirmations.
	ActionConnectionsUse Action = "connections.use"
	// ActionNotificationsRead reads notification channels, routes and
	// settings.
	ActionNotificationsRead Action = "notifications.read"
	// ActionNotificationsWrite changes, tests or connects notification
	// channels, routes and settings.
	ActionNotificationsWrite Action = "notifications.write"
	// ActionIncidentsRead reads incident policies and providers.
	ActionIncidentsRead Action = "incidents.read"
	// ActionIncidentsWrite changes incident policies and providers.
	ActionIncidentsWrite Action = "incidents.write"
	// ActionBaseConfigRead reads the base configuration of workflows.
	ActionBaseConfigRead Action = "base_config.read"
	// ActionBaseConfigWrite changes the base configuration, which every
	// workflow it applies to inherits when it runs.
	ActionBaseConfigWrite Action = "base_config.write"
	// ActionSyncRead reads the git sync configuration, status and diffs.
	ActionSyncRead Action = "sync.read"
	// ActionSyncWrite changes the git sync configuration, pulls, publishes
	// and discards changes. A pull changes workflow definitions.
	ActionSyncWrite Action = "sync.write"
	// ActionWikiRead reads and searches wiki pages and their attachments.
	ActionWikiRead Action = "wiki.read"
	// ActionWikiWrite changes wiki pages and their attachments.
	ActionWikiWrite Action = "wiki.write"
	// ActionViewsRead reads saved views.
	ActionViewsRead Action = "views.read"
	// ActionViewsWrite changes saved views.
	ActionViewsWrite Action = "views.write"
	// ActionSkillsRead reads and downloads agent skills.
	ActionSkillsRead Action = "skills.read"
	// ActionSkillsWrite changes agent skills and their files.
	ActionSkillsWrite Action = "skills.write"
	// ActionInventoriesRead reads node inventories and their nodes.
	ActionInventoriesRead Action = "inventories.read"
	// ActionInventoriesWrite changes node inventories, tests and trusts
	// their nodes, and forgets worker nodes.
	ActionInventoriesWrite Action = "inventories.write"
	// ActionCalendarsRead reads and previews calendars.
	ActionCalendarsRead Action = "calendars.read"
	// ActionCalendarsWrite changes calendars.
	ActionCalendarsWrite Action = "calendars.write"
	// ActionNamespacesRead reads namespaces and the namespaces migration report.
	ActionNamespacesRead Action = "namespaces.read"
	// ActionNamespacesWrite creates, changes, deletes or restores namespaces.
	ActionNamespacesWrite Action = "namespaces.write"
	// ActionLicenseRead reads the license and its connections.
	ActionLicenseRead Action = "license.read"
	// ActionLicenseWrite activates, refreshes, connects or deactivates the
	// license and changes its settings.
	ActionLicenseWrite Action = "license.write"

	// ActionServerRead reads the server: its OpenAPI document, its built-in
	// CLIs, and the status of its services and of upgrades.
	ActionServerRead Action = "server.read"
	// ActionServerUpgrade upgrades the server binary.
	ActionServerUpgrade Action = "server.upgrade"
	// ActionMetricsRead reads metrics and resource history.
	ActionMetricsRead Action = "metrics.read"
	// ActionSchedulerWrite pauses or resumes the scheduler.
	ActionSchedulerWrite Action = "scheduler.write"
	// ActionWorkersRead reads workers and worker invites.
	ActionWorkersRead Action = "workers.read"
	// ActionWorkersWatch watches the live screens of workers, which show what
	// the runs of every namespace display.
	ActionWorkersWatch Action = "workers.watch"
	// ActionWorkersWrite invites and removes workers.
	ActionWorkersWrite Action = "workers.write"
)

// Resource types sent to the PDP.
const (
	// ResourceTypeServer identifies the Dagu server itself.
	ResourceTypeServer = "server"
	// ResourceTypeNamespace identifies one namespace by name.
	ResourceTypeNamespace = "namespace"
	// ResourceTypeWorkflow identifies one workflow of a namespace. Its id is
	// "<namespace>/<name>".
	ResourceTypeWorkflow = "workflow"
	// ResourceTypeLibraryWorkflow identifies the definition of one library
	// workflow, which every namespace shares, by name.
	ResourceTypeLibraryWorkflow = "library_workflow"
	// ResourceTypeRemoteNode identifies a configured remote node by name.
	ResourceTypeRemoteNode = "remote_node"

	// ServerResourceID is the resource id of ResourceTypeServer.
	ServerResourceID = "dagu"
)

// SubjectTypeUser is the AuthZEN subject type sent for token subjects.
const SubjectTypeUser = "user"

// Workflow names one workflow, or one of its runs, in a namespace.
type Workflow struct {
	// Namespace is the name of the namespace the request addresses.
	Namespace string
	// Name is the name the request gives the workflow: its file name on
	// workflow operations, and the name its runs are recorded under on run
	// operations. The two differ only when the workflow sets another name.
	Name string
	// Library tells that the request addresses a library workflow that runs
	// in Namespace.
	Library bool
	// RunID, when set, names one run of the workflow.
	RunID string
}

// WorkflowResource returns the resource of w. Its id is "<namespace>/<name>",
// and its properties repeat the namespace and name, flag a library workflow
// with "library", and carry a run ID as "run_id".
func WorkflowResource(w Workflow) Resource {
	props := map[string]any{"namespace": w.Namespace, "name": w.Name}
	if w.Library {
		props["library"] = true
	}
	if w.RunID != "" {
		props["run_id"] = w.RunID
	}
	return Resource{Type: ResourceTypeWorkflow, ID: w.Namespace + "/" + w.Name, Properties: props}
}

// LibraryWorkflowResource returns the resource of the definition of the
// library workflow called name.
func LibraryWorkflowResource(name string) Resource {
	return Resource{Type: ResourceTypeLibraryWorkflow, ID: name}
}

// NamespaceResource returns the resource of the namespace called name.
func NamespaceResource(name string) Resource {
	return Resource{Type: ResourceTypeNamespace, ID: name}
}

// ServerResource returns the resource of the Dagu server.
func ServerResource() Resource {
	return Resource{Type: ResourceTypeServer, ID: ServerResourceID}
}

// RemoteNodeResource returns the resource of a remote node.
func RemoteNodeResource(name string) Resource {
	return Resource{Type: ResourceTypeRemoteNode, ID: name}
}
