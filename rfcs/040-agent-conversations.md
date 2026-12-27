# RFC 040: Agent Conversations

- **Status:** Accepted
- **Date:** 2026-12-19
- **Exact behavior:** [Spec 114](../specs/114-agent-conversations.md)

## Summary

A Dagu workflow is a series of steps that run on their own. This RFC lets a
step be a chat. An AI agent does some work and replies, a person answers, and
the agent carries on with everything said so far in mind. When the person is
satisfied, they end the chat, and the workflow continues with the agent's last
reply.

## Problem

Good work with an agent takes a few rounds. Someone asks for a plan, corrects
it, and only then wants it carried out. Ordinary workflow steps do not allow
for that:

- An agent step takes one prompt and ends. Nobody can answer it.
- A person can review a step's result and send it back with comments, but the
  agent then starts over and remembers nothing of its first attempt.
- Two agent steps share only their results. The step that carries out a plan
  does not know what was discussed while making it.

## Example

```yaml
steps:
  - id: plan
    action: agent.run
    with:
      provider: claude
      prompt: Propose a fix for the failing login test.
      tools:
        builtin: { read: true, search: true }
      chat: true
      conversation: login-fix

  - id: implement
    action: agent.run
    depends: [plan]
    with:
      provider: claude
      prompt: Implement the plan that we agreed on.
      tools:
        builtin: { read: true, search: true, edit: true }
      conversation: login-fix
```

1. The agent proposes a plan, and the workflow waits.
2. The person writes "Use the smaller fix", and the agent revises the plan.
   They repeat this as often as they like.
3. The person ends the chat. The last reply becomes the result of `plan`.
4. `implement` starts. It names the same conversation, so its agent knows the
   whole discussion. It is not a chat, so it runs once and ends.

## Turns

A chat is made of turns. One turn is a message to the agent, the work that the
agent does on it, and its reply.

```text
prompt ─▶ agent works ─▶ reply ─▶ waiting ─┬─ message ─▶ agent works ─▶ ...
                                           └─ end ─────▶ next step
```

- **The agent runs only during a turn.** A person may answer in a minute or in
  a week. The agent's process ends with its reply, so a waiting chat occupies
  no machine.
- **One turn at a time.** Dagu does not queue a message that is sent while the
  agent works, since it would answer a reply that its sender has not read yet.
- **A step's time limit applies to each turn**, not to the whole chat.
- **A person ends the chat** by accepting the last successful reply. Until
  there is one, the chat has no result to pass on and cannot be ended, only
  cancelled together with the workflow.

A person can take part in the web interface or in a terminal.

### Agent-led conversations

Some tasks need a person only now and then. For these, a step can give the
agent a way to ask questions. The step then waits only after a question, and
ends when the agent finishes a turn without asking one.

### Approval after a chat

Ending a chat means "we are done talking", not "I approve". A step that needs
both can ask for approval once the chat has ended. Sending the result back for
changes at that point reopens the same chat.

## Who keeps the conversation

The agent's process ends after each turn, so its memory has to be stored
somewhere. Where depends on the agent:

| Agent | Who keeps the conversation | Where the next turn can run |
| --- | --- | --- |
| A model that Dagu calls directly | Dagu keeps the messages | On any machine that runs steps for Dagu |
| Claude Code and Codex | Dagu keeps the agent's own session files | On any machine that runs steps for Dagu |
| An agent that speaks ACP, such as OpenCode | The agent keeps its session | Only where the agent keeps it |

ACP, the Agent Client Protocol, is an open protocol for driving coding agents
from another program. For such an agent, Dagu keeps a reference to the session
and a copy of the messages for people to read.

For Claude Code and Codex, Dagu puts the session files in place before a turn
and removes them afterwards. Each session has an ID, by which Dagu tells it from
the user's own sessions in the same folder.

The same limits hold for every agent:

- A conversation belongs to one run of a workflow. Other runs cannot see it,
  and Dagu deletes its copy together with the run.
- Steps that share a conversation run one after another. Coding agents cannot
  read each other's sessions, so such steps also use the same agent.
- A conversation holds what was said and done, not the files that the agent
  changed. Dagu does not carry these to another machine. When later turns need
  them, the workflow keeps its turns on one machine with a fixed project folder,
  or the agent pushes its work.

## While the agent works

A turn can take many minutes. In that time, a person can:

- **Follow it.** The reply appears as the agent writes it, together with the
  commands that it runs and the files that it edits, as far as the agent
  reports them.
- **Stop it.** This ends the turn, but neither the chat nor the workflow. The
  person can then send a correction.
- **Decide on risky actions.** Some agents ask before they run a command or
  change a file. The request appears in the chat with the exact command or
  change. The person allows it once or rejects it, and the agent goes on.

A request for permission is the only time an agent waits for a person in the
middle of a turn, since ACP offers no way to answer it later. The wait is
limited to about ten minutes. After that, the turn stops and the chat waits as
usual. Dagu does not count silence as a rejection, because a rejected agent may
look for another way to do the same thing.

There is no "always allow", not even for a single chat. Each agent decides for
itself what that covers, and it could still apply after the workflow has ended.
The same command can also do something else once the agent has changed a script.
Where requests come too often, a [sandbox](#chats-in-a-sandbox) makes them
unnecessary.

Claude Code and Codex do not ask in the chat. The step's settings decide
beforehand what they may do. An author who wants a person to decide during a
turn can run either of them through ACP.

## When a turn fails

**A failed turn does not end the chat.** When the agent cannot answer a
person's message, the step shows what went wrong and waits again. The earlier
turns stay. Since the run waits instead of failing, it sends no failure alert.
The first turn is different: no person has joined yet, so its failure normally
fails the step, as for any other step.

What happens to the message depends on who keeps the conversation:

- **Dagu keeps it.** If the turn was cut short, the conversation returns to
  where it was before. The agent does not remember the message, and the person
  can edit it and send it again. If the workflow's author has set up automatic
  retries, Dagu sends it again first.
- **The agent keeps it.** The agent remembers the turn up to the point where it
  broke off. If Dagu lost contact with it, nobody can tell what was finished:
  the agent may already have pushed a branch. Dagu therefore never sends such a
  message again on its own, not even in an automatic retry. The chat waits, also
  after a first turn, and the person can ask the agent what it finished or
  decide to send the message again. A step that is not a chat fails, and only a
  person can run it again.

To know which messages an agent may have seen, Dagu records each one before it
sends it to an ACP agent. After a crash, a message without that record is safe
to send.

In every case, files that the agent changed stay changed.

## Limits of agents that keep their own session

An ACP agent can continue a session only where it stored it. This brings rules
that the other agents do not need:

- **Same agent, same place.** A chat continues with the same agent, on the same
  machine or at the same address, in the same directory, and in the same sandbox
  if it has one. Otherwise the step fails and says why. An agent that is told to
  continue in another directory may keep working in the old one.
- **A fixed project folder on other machines.** Away from the server, a step
  without a fixed folder works in a temporary one, which is deleted when the run
  waits. The agent would remember edits that are gone, so Dagu refuses such a
  chat before its first message.
- **The agent must be able to continue a session.** Dagu checks this before the
  first message, so that nobody puts work into a chat that cannot go on. An
  agent counts as supported once it has continued a session in a new process
  after a finished turn, a stopped turn, and a killed process.
- **Access tokens may change.** They often expire while a person thinks, so a
  new one does not break the chat. Who may open a session is for the agent to
  decide.
- **Dagu asks the agent to stop before it ends it.** The agent gets the
  workflow's cleanup time, five seconds unless the author sets another, to end
  its own work. This holds for a stop by a person and for a turn that exceeds
  its time limit. An agent that is ended at once can leave a command that it
  started running.
- **A session can get lost.** The agent decides how long it keeps one. When it
  is gone, the messages stay readable, and the person can start over. Dagu does
  not do that on its own, since a new session knows nothing of the discussion.
- **The agent cannot lead the conversation.** Only a person ends these chats.

## Chats in a sandbox

A step can run its coding agent in a [sandbox](039-sandboxed-steps.md). The agent
then sees the project folder, but not the rest of the machine. With this
protection, it works without asking for permission, unless the workflow's author
wants it to ask.

For Claude Code and Codex, a chat in a sandbox works as it does outside, since
Dagu keeps their sessions. An ACP agent keeps its session in the sandbox itself,
so the sandbox has to last as long as the chat:

- **The sandbox needs a name.** One without a name is deleted when the run
  waits, and the session with it. Dagu refuses such a chat before its first
  message.
- **Dagu keeps the sandbox while a chat waits in it.** At other times, it may
  delete a sandbox that was not used for long, or to free space.
- **A crash can make the agent forget its latest turns.** The sandbox comes back
  with the files that were last saved. The project folder and the messages on
  the screen still show the lost turns, and the agent continues without an
  error. The chat therefore says when this may have happened.

ACP also lets an agent ask the program that drives it to change files or run
commands. Dagu does not offer this, because that work would happen outside the
sandbox.

A sandbox holds only an agent that Dagu starts. An agent that Dagu reaches at an
address needs its protection where it runs.

## Access and trust

- Taking part in a chat needs the same permission as starting the workflow,
  since a message can make the agent do anything that the step allows. Reading
  a chat needs only access to the workflow's logs.
- A chat does not restrict the agent. The step's settings do, a sandbox, or a
  person who answers its requests for permission. An agent with none of these can
  do whatever the user that runs Dagu can do on that machine.
- A request for permission shows what the agent says it will do. Dagu cannot
  check that it is true.
- People see the conversation with secrets hidden. The session files that Dagu
  keeps are not changed in this way, because an agent cannot continue from an
  altered session. Dagu never shows them.

## Not covered

- Conversations that go on from one run of a workflow to the next.
- Messages to an agent that no step is waiting for.
- Steps that control a browser or a desktop. They have their own way to ask a
  person.

## Alternatives considered

- **Send results back for changes instead of chatting.** Every round starts an
  agent without memory and repeats the later steps.
- **Keep the agent running while the person thinks.** The agent would need no
  stored memory, but a waiting chat would hold a machine for days, and a restart
  would lose it.
- **Store only the messages, and replay them to every agent.** One mechanism
  would serve all agents. But a coding agent also remembers the files that it
  read and the commands that it ran, which the messages do not contain.
- **End the chat when Dagu cannot tell what the agent did.** This prevents
  repeated work, but so does asking the person, and one dropped connection would
  cost the whole discussion.
