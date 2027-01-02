// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

// AgentSessionState describes the lifecycle of a managed coding-agent session.
type AgentSessionState string

const (
	AgentSessionStarting    AgentSessionState = "starting"
	AgentSessionRunning     AgentSessionState = "running"
	AgentSessionWaiting     AgentSessionState = "waiting"
	AgentSessionSucceeded   AgentSessionState = "succeeded"
	AgentSessionFailed      AgentSessionState = "failed"
	AgentSessionAborted     AgentSessionState = "aborted"
	AgentSessionUnavailable AgentSessionState = "unavailable"
)

// AgentInteractionKind identifies input requested by a managed agent.
type AgentInteractionKind string

const (
	AgentInteractionPermission AgentInteractionKind = "permission"
	AgentInteractionQuestion   AgentInteractionKind = "question"
)

// AgentInteractionStatus describes whether requested input can still be answered.
type AgentInteractionStatus string

const (
	AgentInteractionPending  AgentInteractionStatus = "pending"
	AgentInteractionAnswered AgentInteractionStatus = "answered"
	AgentInteractionRejected AgentInteractionStatus = "rejected"
)

// AgentPermissionBrowserWrite is the permission a browser step asks for
// before an operation that sends a write. Besides once, session, and
// reject, its answer may be AgentDecisionSkip.
const AgentPermissionBrowserWrite = "browser.write"

// AgentPermissionComputerScreen is the permission a computer step asks for
// before it takes the pointer, the keyboard, and the window in front.
const AgentPermissionComputerScreen = "computer.screen"

// AgentDecisionSkip answers a browser write permission: neither the
// operation nor any after it runs, so nothing further is sent, and the
// step ends without failing.
const AgentDecisionSkip = "skip"

// AgentQuestion is one question in a managed agent interaction.
type AgentQuestion struct {
	Header   string                `json:"header"`
	Question string                `json:"question"`
	Options  []AgentQuestionOption `json:"options,omitempty"`
	Multiple bool                  `json:"multiple,omitempty"`
	Custom   bool                  `json:"custom,omitempty"`
}

// AgentQuestionOption is a selectable answer offered by an agent.
type AgentQuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// AgentInteraction records an agent request and its durable response.
type AgentInteraction struct {
	ID string `json:"id"`
	// SessionID is the provider session that owns the request; empty means the root session.
	SessionID               string                 `json:"sessionId,omitempty"`
	Kind                    AgentInteractionKind   `json:"kind"`
	Status                  AgentInteractionStatus `json:"status"`
	Permission              string                 `json:"permission,omitempty"`
	Patterns                []string               `json:"patterns,omitempty"`
	AllowForSessionPatterns []string               `json:"allowForSessionPatterns,omitempty"`
	Questions               []AgentQuestion        `json:"questions,omitempty"`
	Decision                string                 `json:"decision,omitempty"`
	Answers                 [][]string             `json:"answers,omitempty"`
	Applied                 bool                   `json:"applied,omitempty"`
	CreatedAt               string                 `json:"createdAt,omitempty"`
	ExpiresAt               string                 `json:"expiresAt,omitempty"`
	RespondedAt             string                 `json:"respondedAt,omitempty"`
	RespondedBy             string                 `json:"respondedBy,omitempty"`
	RespondedByID           string                 `json:"respondedById,omitempty"`
}

// AgentPermissionGrant is a permission scope approved for one Dagu session generation.
type AgentPermissionGrant struct {
	Permission  string   `json:"permission"`
	Patterns    []string `json:"patterns"`
	GrantedAt   string   `json:"grantedAt,omitempty"`
	GrantedBy   string   `json:"grantedBy,omitempty"`
	GrantedByID string   `json:"grantedById,omitempty"`
}

// AgentSessionEvent is one normalized item in a managed agent session timeline.
type AgentSessionEvent struct {
	Sequence  int64    `json:"sequence"`
	ID        string   `json:"id"`
	Type      string   `json:"type"`
	Timestamp string   `json:"timestamp,omitempty"`
	Role      string   `json:"role,omitempty"`
	Content   string   `json:"content,omitempty"`
	Name      string   `json:"name,omitempty"`
	Status    string   `json:"status,omitempty"`
	Files     []string `json:"files,omitempty"`
	// Position is the operation's place in with.do, from 1, as the run
	// log counts; 0 for an event that is not one operation.
	Position int `json:"position,omitempty"`
	// Via is how an operation ran: "element" when a recording was replayed
	// by the window's elements, "screen" when it was replayed by the
	// pixels of the screen, "model", or "exact" for a check that read the
	// window's elements without a model.
	Via string `json:"via,omitempty"`
	// DurationMs and Tokens are what the operation took.
	DurationMs int64 `json:"durationMs,omitempty"`
	Tokens     int64 `json:"tokens,omitempty"`
}

// AgentUsage contains aggregate model usage for a managed session.
type AgentUsage struct {
	InputTokens     int64   `json:"inputTokens,omitempty"`
	OutputTokens    int64   `json:"outputTokens,omitempty"`
	ReasoningTokens int64   `json:"reasoningTokens,omitempty"`
	TotalTokens     int64   `json:"totalTokens,omitempty"`
	Cost            float64 `json:"cost,omitempty"`
}

// AgentSessionResource identifies a Dagu-owned provider session retained by a DAG run.
type AgentSessionResource struct {
	Provider      string `json:"provider"`
	SessionID     string `json:"sessionId"`
	Directory     string `json:"directory,omitempty"`
	OwnerWorkerID string `json:"ownerWorkerId,omitempty"`
	StepName      string `json:"stepName,omitempty"`
	Generation    int    `json:"generation,omitempty"`
}

// AgentSession contains durable state required to display and resume a managed session.
type AgentSession struct {
	Provider           string                 `json:"provider"`
	ProviderVersion    string                 `json:"providerVersion,omitempty"`
	SessionID          string                 `json:"sessionId,omitempty"`
	Generation         int                    `json:"generation,omitempty"`
	Agent              string                 `json:"agent,omitempty"`
	Model              string                 `json:"model,omitempty"`
	Variant            string                 `json:"variant,omitempty"`
	OwnerWorkerID      string                 `json:"ownerWorkerId,omitempty"`
	HostInstanceID     string                 `json:"hostInstanceId,omitempty"`
	Directory          string                 `json:"directory,omitempty"`
	State              AgentSessionState      `json:"state"`
	LastError          string                 `json:"lastError,omitempty"`
	PromptSent         bool                   `json:"promptSent,omitempty"`
	PromptMessageID    string                 `json:"promptMessageId,omitempty"`
	RestartPending     bool                   `json:"restartPending,omitempty"`
	SessionOwned       bool                   `json:"sessionOwned,omitempty"`
	DiscardedSessionID string                 `json:"discardedSessionId,omitempty"`
	DiscardedOwned     bool                   `json:"discardedOwned,omitempty"`
	PermissionGrants   []AgentPermissionGrant `json:"permissionGrants,omitempty"`
	Usage              AgentUsage             `json:"usage,omitzero"`
	Interactions       []AgentInteraction     `json:"interactions,omitempty"`
	Events             []AgentSessionEvent    `json:"events,omitempty"`
}

// LastExpiry returns the deadline of the most recent interaction, if any.
func (s *AgentSession) LastExpiry() string {
	if s == nil || len(s.Interactions) == 0 {
		return ""
	}
	return s.Interactions[len(s.Interactions)-1].ExpiresAt
}

// StartNewGeneration prepares the session to submit its prompt in a new provider session.
func (s *AgentSession) StartNewGeneration() {
	if s.Generation < 1 {
		s.Generation = 1
	}
	s.DiscardedSessionID = s.SessionID
	s.DiscardedOwned = s.SessionOwned
	s.Generation++
	s.SessionID = ""
	s.SessionOwned = false
	s.OwnerWorkerID = ""
	s.HostInstanceID = ""
	s.State = AgentSessionStarting
	s.LastError = ""
	s.PromptSent = false
	s.PromptMessageID = ""
	s.RestartPending = true
	s.PermissionGrants = nil
	s.Interactions = nil
	s.Usage = AgentUsage{}
}

// CloneAgentSession returns a detached copy safe for runtime handoff.
func CloneAgentSession(session *AgentSession) *AgentSession {
	if session == nil {
		return nil
	}
	clone := *session
	clone.Interactions = make([]AgentInteraction, len(session.Interactions))
	for i := range session.Interactions {
		clone.Interactions[i] = session.Interactions[i]
		clone.Interactions[i].Patterns = append([]string(nil), session.Interactions[i].Patterns...)
		clone.Interactions[i].AllowForSessionPatterns = append([]string(nil), session.Interactions[i].AllowForSessionPatterns...)
		clone.Interactions[i].Questions = append([]AgentQuestion(nil), session.Interactions[i].Questions...)
		for j := range clone.Interactions[i].Questions {
			clone.Interactions[i].Questions[j].Options = append([]AgentQuestionOption(nil), session.Interactions[i].Questions[j].Options...)
		}
		clone.Interactions[i].Answers = make([][]string, len(session.Interactions[i].Answers))
		for j := range session.Interactions[i].Answers {
			clone.Interactions[i].Answers[j] = append([]string(nil), session.Interactions[i].Answers[j]...)
		}
	}
	clone.PermissionGrants = make([]AgentPermissionGrant, len(session.PermissionGrants))
	for i := range session.PermissionGrants {
		clone.PermissionGrants[i] = session.PermissionGrants[i]
		clone.PermissionGrants[i].Patterns = append([]string(nil), session.PermissionGrants[i].Patterns...)
	}
	clone.Events = make([]AgentSessionEvent, len(session.Events))
	for i := range session.Events {
		clone.Events[i] = session.Events[i]
		clone.Events[i].Files = append([]string(nil), session.Events[i].Files...)
	}
	return &clone
}

// MaskAgentSession returns a detached copy of session with mask applied to
// its displayed text. Interaction answers are kept as given, since a resumed
// step reads them back from status.
func MaskAgentSession(session *AgentSession, mask func(string) string) *AgentSession {
	if session == nil {
		return nil
	}
	masked := CloneAgentSession(session)
	masked.LastError = mask(masked.LastError)
	for i := range masked.Events {
		masked.Events[i].Content = mask(masked.Events[i].Content)
	}
	return masked
}

// MergeAgentSessionResources retains every Dagu-owned provider session observed by a DAG run.
func MergeAgentSessionResources(resources []AgentSessionResource, nodes []*Node) []AgentSessionResource {
	result := make([]AgentSessionResource, 0, len(resources))
	indexes := make(map[string]int, len(resources))
	for _, resource := range resources {
		result, indexes = mergeAgentSessionResource(result, indexes, resource)
	}
	for _, node := range nodes {
		if node == nil || node.AgentSession == nil {
			continue
		}
		session := node.AgentSession
		if session.SessionOwned {
			result, indexes = mergeAgentSessionResource(result, indexes, AgentSessionResource{
				Provider: session.Provider, SessionID: session.SessionID, Directory: session.Directory,
				OwnerWorkerID: session.OwnerWorkerID, StepName: node.Step.Name, Generation: session.Generation,
			})
		}
		if session.DiscardedOwned {
			result, indexes = mergeAgentSessionResource(result, indexes, AgentSessionResource{
				Provider: session.Provider, SessionID: session.DiscardedSessionID, Directory: session.Directory,
				OwnerWorkerID: session.OwnerWorkerID, StepName: node.Step.Name, Generation: session.Generation - 1,
			})
		}
	}
	return result
}

func mergeAgentSessionResource(
	resources []AgentSessionResource,
	indexes map[string]int,
	resource AgentSessionResource,
) ([]AgentSessionResource, map[string]int) {
	if resource.Provider == "" || resource.SessionID == "" {
		return resources, indexes
	}
	key := agentSessionResourceKey(resource)
	if index, ok := indexes[key]; ok {
		resources[index] = resource
		return resources, indexes
	}
	indexes[key] = len(resources)
	return append(resources, resource), indexes
}

func agentSessionResourceKey(resource AgentSessionResource) string {
	return resource.Provider + "\x00" + resource.OwnerWorkerID + "\x00" + resource.SessionID
}

// RetryAgentOwnerWorkerID returns the worker that holds the agent sessions a
// retry resumes. An empty step names a retry of the run, which resumes the
// steps that did not finish. Otherwise the retry resumes step, every
// not-started step it reaches through not-started steps, and, with
// includeDownstream, every step that depends on it. It returns "" when no
// worker or more than one worker holds those sessions; the retry then has no
// target, and a session the chosen worker does not hold cannot resume there.
//
// A step retry also runs other not-started steps whose upstream already
// finished, and it does not run a dependant that a failed step outside the
// retry blocks. The first are not counted and the second are.
func RetryAgentOwnerWorkerID(status *DAGRunStatus, step string, includeDownstream bool) string {
	return soleOwner(addRetryOwners(nil, status, step, includeDownstream))
}

// addRetryOwners adds to owners the workers that hold the sessions a retry of
// status resumes, as RetryAgentOwnerWorkerID selects them.
func addRetryOwners(owners map[string]struct{}, status *DAGRunStatus, step string, includeDownstream bool) map[string]struct{} {
	if status == nil {
		return owners
	}
	resumes := resumedByRunRetry
	if step != "" {
		selected := stepRetrySelection(status.Nodes, step, includeDownstream)
		resumes = func(node *Node) bool {
			_, ok := selected[node.Step.Name]
			return ok
		}
	}
	for _, node := range status.Nodes {
		if node == nil || node.AgentSession == nil || !resumes(node) {
			continue
		}
		session := node.AgentSession
		if session.RestartPending || session.OwnerWorkerID == "" {
			continue
		}
		if owners == nil {
			owners = make(map[string]struct{}, 1)
		}
		owners[session.OwnerWorkerID] = struct{}{}
	}
	return owners
}

// soleOwner returns the only worker in owners, or "" when there is none or
// more than one.
func soleOwner(owners map[string]struct{}) string {
	if len(owners) != 1 {
		return ""
	}
	for owner := range owners {
		return owner
	}
	return ""
}

// resumedByRunRetry reports whether a retry of the run counts node's session.
// A running node is one whose process died before the run's status was
// repaired, so its session resumes.
func resumedByRunRetry(node *Node) bool {
	switch node.Status {
	case NodeFailed, NodeRetrying, NodeRunning, NodeAborted, NodeRejected, NodeNotStarted, NodeWaiting, NodeOnHold:
		return true
	case NodeSucceeded, NodeSkipped, NodePartiallySucceeded:
		fallthrough
	default:
		return false
	}
}

// stepRetrySelection returns the names of the steps a retry of step runs:
// step, the not-started steps it reaches through not-started steps, which the
// runner starts once their upstream finishes, and, with includeDownstream,
// every step reachable from it. Reachability follows explicit and inferred
// dependencies.
func stepRetrySelection(nodes []*Node, step string, includeDownstream bool) map[string]struct{} {
	dependants := make(map[string][]*Node, len(nodes))
	for _, node := range nodes {
		if node == nil {
			continue
		}
		for _, dep := range node.Step.AllDepends() {
			dependants[dep] = append(dependants[dep], node)
		}
	}
	selected := map[string]struct{}{step: {}}
	queue := []string{step}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, dependant := range dependants[current] {
			name := dependant.Step.Name
			if _, ok := selected[name]; ok {
				continue
			}
			if !includeDownstream && dependant.Status != NodeNotStarted {
				continue
			}
			selected[name] = struct{}{}
			queue = append(queue, name)
		}
	}
	return selected
}

// RetryPathAgentOwnerWorkerID returns the worker that holds the agent sessions
// a retry along a retry path resumes. The root run, status, reruns rootStep;
// the last sub-run on the path, sub, reruns step, as RetryAgentOwnerWorkerID
// selects for each. A sub-run runs in its root's process unless it is
// dispatched on its own, so sub counts only when its status carries the claim
// of the root's attempt, which a sub-run in that process reports under. A nil
// sub counts no sessions.
func RetryPathAgentOwnerWorkerID(status *DAGRunStatus, rootStep string, sub *DAGRunStatus, step string, includeDownstream bool) string {
	owners := addRetryOwners(nil, status, rootStep, false)
	if status != nil && sub != nil && sub.ClaimKey != "" && sub.ClaimKey == status.ClaimKey {
		owners = addRetryOwners(owners, sub, step, includeDownstream)
	}
	return soleOwner(owners)
}
