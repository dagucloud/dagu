// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { ArrowLeft, CircleCheck, ExternalLink } from 'lucide-react';
import React, { useEffect, useId, useState } from 'react';
import { Link } from 'react-router-dom';
import {
  CreateAPIKeyRequestAllowedSurfaces,
  CreateAPIKeyRequestAttributionClass,
  UserRole,
} from '@/api/v1/schema';
import { CommandBlock, Step } from '@/components/SetupSteps';
import { defaultWorkspaceAccess } from '@/components/WorkspaceAccessEditor';
import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import RelativeTime from '@/components/ui/relative-time';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select';
import { Spinner } from '@/components/ui/spinner';
import { useAuth } from '@/contexts/AuthContext';
import { useConfig } from '@/contexts/ConfigContext';
import { useClient, useQuery } from '@/hooks/api';
import { usePageVisible } from '@/hooks/usePageVisible';
import { useI18n } from '@/i18n/I18nProvider';
import { desktopBridge, type DesktopMCPClient } from '@/lib/desktopSession';
import { getQueryErrorMessage } from '@/lib/queryErrors';
import { cn } from '@/lib/utils';
import { buildMCPServerURL } from './mcpSetupPrompt';
import {
  MCP_CLIENTS,
  OTHER_CLIENT,
  setupOf,
  type MCPClient,
  type SetupPart,
} from './clients';
import {
  statusOf,
  otherKeyName,
  webKeyName,
  type APIKey,
  type ClientStatus,
} from './keys';

/** The node whose MCP endpoint the dialog connects: this server's own. */
const LOCAL_NODE = 'local';

/** How often the key list is read while the dialog waits for a first call. */
const WAIT_REFRESH_MS = 3_000;

/** The roles a key may take, from the least access to the most. */
const ROLES: { role: UserRole; label: string; description: string }[] = [
  { role: UserRole.viewer, label: 'Viewer', description: 'Read-only access' },
  {
    role: UserRole.operator,
    label: 'Operator',
    description: 'DAG execution only',
  },
  {
    role: UserRole.developer,
    label: 'Developer',
    description: 'DAG create/edit/delete and execution',
  },
  {
    role: UserRole.manager,
    label: 'Manager',
    description: 'DAG create/edit/delete, execution, and audit logs',
  },
  {
    role: UserRole.admin,
    label: 'Admin',
    description: 'Full access including user management',
  },
];

/** Requests that a connected agent answers with the tools of Dagu MCP. */
const TRY_PROMPTS = [
  'List my Dagu workflows and when each last ran.',
  'Why did the last failed Dagu run fail?',
  'Turn my crontab into Dagu workflows.',
];

/** The client's name, which the catalog translates for the other client only. */
function labelOf(client: MCPClient, ts: (source: string) => string): string {
  return client.id === OTHER_CLIENT.id ? ts(client.name) : client.name;
}

/**
 * How a client was connected, with the name of the key it calls with.
 * staleKeyId is the client's key before the setup: the list may still hold
 * it, and its last call says nothing of the new key.
 */
type Result =
  /** A new key, whose secret the setup shows once. */
  | { kind: 'key'; name: string; secret: string; staleKeyId?: string }
  /** Dagu Desktop wrote the client's configuration and said so in message. */
  | { kind: 'desktop'; name: string; message: string; staleKeyId?: string };

/**
 * Connects an AI agent to this server's MCP endpoint, with an API key of
 * its own. In a browser it creates the key and shows the setup that the
 * agent's client takes: a command, a file, or a link. In Dagu Desktop the
 * app writes the client's configuration, so the key never reaches the page.
 * Then it waits for the agent's first call. The server issues API keys, so
 * the dialog opens only under built-in authentication.
 */
export function ConnectAgentDialog({
  onClose,
  canUseCloud = false,
}: {
  onClose: () => void;
  /** Whether to point web apps such as ChatGPT to Dagu Cloud's remote MCP. */
  canUseCloud?: boolean;
}) {
  const config = useConfig();
  const { ts } = useI18n();
  const { user } = useAuth();
  const api = useClient();
  const visible = usePageVisible();
  const bridge = desktopBridge();
  const readDesktopClients = bridge?.mcpClients;
  const setUpDesktopClient = bridge?.setUpMCPClient;
  const inDesktop = !!bridge;
  // Dagu Desktop on Windows, or one older than native setup, sets up none.
  const desktopSetsUp = !!readDesktopClients && !!setUpDesktopClient;

  const [desktopClients, setDesktopClients] = useState<
    DesktopMCPClient[] | null
  >(null);
  const [chosen, setChosen] = useState<MCPClient | null>(null);
  const [role, setRole] = useState<UserRole>(UserRole.developer);
  const [result, setResult] = useState<Result | null>(null);
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);
  const [focused, setFocused] = useState(0);

  // The window regains focus when the user comes back from running a client
  // for the first time, which the app then finds.
  useEffect(() => {
    if (!readDesktopClients) return;
    const onFocus = () => setFocused((count) => count + 1);
    window.addEventListener('focus', onFocus);
    return () => window.removeEventListener('focus', onFocus);
  }, [readDesktopClients]);

  // Read again on focus, on a choice, and after a setup, which changes what
  // the app reports.
  useEffect(() => {
    if (!readDesktopClients) return;
    let live = true;
    readDesktopClients().then(
      (clients) => live && setDesktopClients(clients),
      // A failed read keeps the last list, whose key names status follows.
      () => live && setDesktopClients((clients) => clients ?? [])
    );
    return () => {
      live = false;
    };
  }, [readDesktopClients, result, chosen, focused]);

  const desktopOf = (client: MCPClient) =>
    desktopClients?.find(
      (entry) => entry.id === (client.desktopId ?? client.id)
    );
  // The name of the client's key, which its status follows. A client the
  // list lacks has none, since it gets a new key each time.
  const keyName = (client: MCPClient): string | undefined => {
    if (client.id === OTHER_CLIENT.id) return undefined;
    if (desktopSetsUp) return desktopOf(client)?.keyName;
    return webKeyName(client.name, user?.username ?? '');
  };

  const statusAfter = (list: APIKey[] | undefined, after: Result) =>
    statusOf(
      list?.filter((key) => key.id !== after.staleKeyId),
      after.name
    );
  // The key list is read again until the agent's first call.
  const awaited = result && visible ? result : null;
  const {
    data: keyList,
    error: keyListError,
    mutate,
  } = useQuery(
    '/api-keys',
    { params: { query: { remoteNode: LOCAL_NODE } } },
    {
      revalidateOnFocus: false,
      refreshInterval: (latest?: { apiKeys: APIKey[] }) =>
        awaited && statusAfter(latest?.apiKeys, awaited).state !== 'connected'
          ? WAIT_REFRESH_MS
          : 0,
    }
  );
  const keys = keyList?.apiKeys;
  const statusOfClient = (client: MCPClient): ClientStatus => {
    const name = keyName(client);
    return name ? statusOf(keys, name) : { state: 'none' };
  };

  const connect = async (client: MCPClient) => {
    setBusy(true);
    setProblem(null);
    try {
      // Connecting a second unlisted client leaves the first connected.
      const name = keyName(client) ?? otherKeyName(user?.username ?? '');
      const previous = statusOfClient(client);
      const staleKeyId =
        previous.state === 'none' ? undefined : previous.key.id;
      if (setUpDesktopClient) {
        const message = await setUpDesktopClient(
          client.desktopId ?? client.id,
          role
        );
        setResult({ kind: 'desktop', name, message, staleKeyId });
      } else {
        // Key names are unique, so the client's new key replaces its last,
        // which a try that failed after deleting it left absent.
        if (staleKeyId) {
          const { error, response } = await api.DELETE('/api-keys/{keyId}', {
            params: { path: { keyId: staleKeyId } },
          });
          if (error && response.status !== 404) throw new Error(error.message);
        }
        const { data, error } = await api.POST('/api-keys', {
          body: {
            name,
            description: `Connects ${client.name} to Dagu over MCP`,
            // The role holds in every workspace and namespace.
            role,
            workspaceAccess: defaultWorkspaceAccess(),
            allowedSurfaces: [CreateAPIKeyRequestAllowedSurfaces.mcp],
            attributionClass: CreateAPIKeyRequestAttributionClass.user_owned,
            ownerUserId: user?.id,
          },
        });
        if (error) throw new Error(error.message);
        setResult({
          kind: 'key',
          name,
          secret: data.key,
          staleKeyId,
        });
      }
    } catch (err) {
      setProblem(
        err instanceof Error && err.message
          ? err.message
          : ts('Could not connect {client}.', { client: labelOf(client, ts) })
      );
    } finally {
      // Also after a failure, which may follow the deletion of the last key.
      void mutate();
      setBusy(false);
    }
  };

  let body: React.ReactNode;
  if (inDesktop && !desktopSetsUp) {
    // The page's own origin reaches no client, and a key goes to no TCP
    // port from Dagu Desktop (RFC 033), so a browser sets clients up.
    body = (
      <p className="text-sm text-muted-foreground">
        {ts(
          'Open Dagu in a browser to connect an agent. Settings in Dagu Desktop shows its web address.'
        )}
      </p>
    );
  } else if (chosen) {
    body = (
      <ClientSetup
        client={chosen}
        before={statusOfClient(chosen)}
        after={result ? statusAfter(keys, result) : null}
        found={desktopSetsUp ? desktopOf(chosen)?.found : undefined}
        role={role}
        onRole={setRole}
        result={result}
        busy={busy}
        // A connection waits for the key list, which names the key it
        // replaces.
        ready={keys !== undefined}
        problem={
          problem ??
          (keyListError && !keys
            ? getQueryErrorMessage(
                keyListError,
                ts('The server did not respond.')
              )
            : null)
        }
        url={buildMCPServerURL(config.basePath)}
        onConnect={() => void connect(chosen)}
        onBack={() => {
          setChosen(null);
          setResult(null);
          setProblem(null);
        }}
      />
    );
  } else {
    body = (
      <ClientPicker
        clients={
          desktopSetsUp
            ? MCP_CLIENTS.filter((client) => desktopOf(client))
            : MCP_CLIENTS
        }
        loading={desktopSetsUp && desktopClients === null}
        statusOf={statusOfClient}
        foundOf={
          desktopSetsUp ? (client) => desktopOf(client)?.found : undefined
        }
        canUseCloud={canUseCloud}
        onChoose={(client) => {
          setChosen(client);
          setProblem(null);
        }}
      />
    );
  }

  return (
    <Dialog open onOpenChange={(open) => !open && !busy && onClose()}>
      <DialogContent className="flex max-h-[90dvh] max-w-2xl flex-col gap-5 overflow-y-auto">
        <DialogHeader>
          <DialogTitle>{ts('Connect an AI agent')}</DialogTitle>
          <DialogDescription>
            {ts(
              'Your agent gets the Dagu MCP tools: it reads, writes, and runs workflows, and explains failed runs.'
            )}
          </DialogDescription>
        </DialogHeader>
        {body}
      </DialogContent>
    </Dialog>
  );
}

/** The clients to connect, each with what is known of its connection. */
function ClientPicker({
  clients,
  loading,
  statusOf: status,
  foundOf,
  canUseCloud,
  onChoose,
}: {
  clients: MCPClient[];
  loading: boolean;
  statusOf: (client: MCPClient) => ClientStatus;
  /** Whether Dagu Desktop found a client; absent where it sets up none. */
  foundOf?: (client: MCPClient) => boolean | undefined;
  canUseCloud: boolean;
  onChoose: (client: MCPClient) => void;
}) {
  const { ts } = useI18n();
  if (loading) return <Spinner label={ts('Loading...')} />;
  const groups: [string, MCPClient[]][] = [
    ['Coding agents', clients.filter((client) => client.group === 'agent')],
    ['Editors and apps', clients.filter((client) => client.group === 'app')],
  ];
  return (
    <div className="space-y-4">
      {groups.map(
        ([title, members]) =>
          members.length > 0 && (
            <section key={title} aria-label={ts(title)} className="space-y-2">
              <h3 className="text-xs font-medium text-muted-foreground">
                {ts(title)}
              </h3>
              <div className="grid grid-cols-2 gap-2 md:grid-cols-3">
                {members.map((client) => (
                  <ClientTile
                    key={client.id}
                    client={client}
                    status={status(client)}
                    found={foundOf?.(client)}
                    onChoose={onChoose}
                  />
                ))}
              </div>
            </section>
          )
      )}
      {foundOf ? (
        <p className="text-xs text-muted-foreground">
          {ts(
            'For another client, open Dagu in a browser. Settings in Dagu Desktop shows its web address.'
          )}
        </p>
      ) : (
        <div className="grid grid-cols-2 gap-2 md:grid-cols-3">
          <ClientTile
            client={OTHER_CLIENT}
            status={{ state: 'none' }}
            onChoose={onChoose}
          />
        </div>
      )}
      {canUseCloud && (
        <p className="text-xs text-muted-foreground">
          {ts(
            'ChatGPT, Claude, and other apps on the web connect through Dagu Cloud.'
          )}{' '}
          <Link
            to="/settings#remote-access"
            className="underline underline-offset-2 hover:text-foreground"
          >
            {ts('Set up remote MCP')}
          </Link>
        </p>
      )}
    </div>
  );
}

function ClientTile({
  client,
  status,
  found,
  onChoose,
}: {
  client: MCPClient;
  status: ClientStatus;
  /** Whether Dagu Desktop found the client; undefined where it sets up none. */
  found?: boolean;
  onChoose: (client: MCPClient) => void;
}) {
  const { ts } = useI18n();
  let note: string | null = null;
  if (status.state === 'connected') note = ts('Connected');
  else if (status.state === 'unused') note = ts('Not used yet');
  else if (status.state === 'expired') note = ts('Key expired');
  else if (found === true) note = ts('On this computer');
  return (
    <button
      type="button"
      onClick={() => onChoose(client)}
      className={cn(
        // The note sits under the name, so that no name is cut short.
        'flex min-h-10 flex-col items-start justify-center gap-0.5 rounded-md border border-border bg-card px-3 py-2 text-left text-sm transition-colors hover:bg-muted focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring',
        found === false && 'text-muted-foreground'
      )}
    >
      <span className="min-w-0 break-words font-medium">
        {labelOf(client, ts)}
      </span>
      {note && (
        <span
          className={cn(
            'flex items-center gap-1 text-xs',
            status.state === 'connected'
              ? 'text-success'
              : 'text-muted-foreground'
          )}
        >
          {status.state === 'connected' && (
            <CircleCheck className="h-3.5 w-3.5" aria-hidden="true" />
          )}
          {note}
        </span>
      )}
    </button>
  );
}

/**
 * The setup of one client: the access of its key, its configuration, and
 * its first call. before is the client's status when it was chosen, after
 * that of the key that the setup made.
 */
function ClientSetup({
  client,
  before,
  after,
  found,
  role,
  onRole,
  result,
  busy,
  ready,
  problem,
  url,
  onConnect,
  onBack,
}: {
  client: MCPClient;
  before: ClientStatus;
  after: ClientStatus | null;
  /** Whether Dagu Desktop found the client; undefined where it sets up none. */
  found?: boolean;
  role: UserRole;
  onRole: (role: UserRole) => void;
  result: Result | null;
  busy: boolean;
  /** Whether the key list is read, without which no connection starts. */
  ready: boolean;
  problem: string | null;
  url: string;
  onConnect: () => void;
  onBack: () => void;
}) {
  const { ts } = useI18n();
  const roleId = useId();
  const inDesktop = found !== undefined;
  const other = client.id === OTHER_CLIENT.id;
  const subject = other ? ts('your MCP client') : client.name;
  const parts: SetupPart[] =
    result?.kind === 'key' ? setupOf(client, { url, key: result.secret }) : [];
  const described = ROLES.find((entry) => entry.role === role);
  const connected = after?.state === 'connected' ? after : null;

  return (
    <div className="space-y-5">
      <div className="flex items-center gap-2">
        <Button
          variant="ghost"
          size="icon"
          className="h-7 w-7"
          aria-label={ts('Back')}
          onClick={onBack}
          disabled={busy}
        >
          <ArrowLeft className="h-4 w-4" />
        </Button>
        <h3 className="text-base font-medium">{labelOf(client, ts)}</h3>
      </div>

      <Step
        number={1}
        title="Choose what the agent may do"
        state={result ? 'Done' : undefined}
      >
        {result ? null : found === false ? (
          <p className="text-sm text-muted-foreground">
            {ts('Run {client} once on this computer, then connect it.', {
              client: subject,
            })}
          </p>
        ) : (
          <>
            <div className="flex flex-wrap items-center gap-2">
              <label htmlFor={roleId} className="text-sm">
                {ts('Role')}
              </label>
              <Select
                value={role}
                onValueChange={(value) => onRole(value as UserRole)}
                disabled={busy}
              >
                <SelectTrigger id={roleId} className="h-7 w-36">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {ROLES.map((entry) => (
                    <SelectItem key={entry.role} value={entry.role}>
                      {ts(entry.label)}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              {described && (
                <span className="text-xs text-muted-foreground">
                  {ts(described.description)}
                </span>
              )}
            </div>
            {before.state !== 'none' && (
              <p className="text-xs text-muted-foreground">
                {ts(
                  '{client} has a key already. A new key replaces it, and the old one stops working.',
                  { client: subject }
                )}
              </p>
            )}
            {problem && (
              <p role="alert" className="text-sm text-destructive">
                {problem}{' '}
                {!inDesktop && (
                  <Link to="/api-keys" className="underline underline-offset-2">
                    {ts('Open API keys')}
                  </Link>
                )}
              </p>
            )}
            <Button
              size="sm"
              variant="primary"
              className="h-8"
              onClick={onConnect}
              disabled={busy || !ready}
            >
              {busy && <Spinner className="h-3.5 w-3.5" />}
              {ts(
                inDesktop
                  ? 'Connect'
                  : before.state === 'none'
                    ? 'Create key'
                    : 'Replace key'
              )}
            </Button>
          </>
        )}
      </Step>

      {result && (
        <Step
          number={2}
          title="Add Dagu to the agent"
          state={result.kind === 'desktop' ? 'Done' : undefined}
        >
          {result.kind === 'desktop' ? (
            <p className="text-sm">{result.message}</p>
          ) : (
            <>
              {parts.map((part, index) => (
                <SetupPartView key={index} part={part} />
              ))}
              <p className="text-xs text-muted-foreground">
                {ts(
                  'The key shows only now. It acts on this server with its role, so keep it out of shared files.'
                )}
              </p>
              {client.restart && (
                <p className="text-xs text-muted-foreground">
                  {ts('Restart {client} if it is open.', { client: subject })}
                </p>
              )}
            </>
          )}
        </Step>
      )}

      {result && (
        <Step
          number={3}
          title="Ask the agent"
          state={connected ? 'Connected' : 'Waiting for the first call'}
          live
        >
          {connected ? (
            <p className="flex items-center gap-1.5 text-sm text-success">
              <CircleCheck className="h-4 w-4" aria-hidden="true" />
              <span>
                {ts('{client} called Dagu', { client: subject })}{' '}
                <RelativeTime timestamp={connected.lastUsedAt} ago />
              </span>
            </p>
          ) : (
            <p className="flex items-center gap-1.5 text-sm text-muted-foreground">
              <Spinner className="h-3.5 w-3.5" />
              {ts('Ask {client} something, such as:', { client: subject })}
            </p>
          )}
          <div className="space-y-1.5">
            {TRY_PROMPTS.map((prompt) => (
              <CommandBlock
                key={prompt}
                text={ts(prompt)}
                label="Copy prompt"
              />
            ))}
          </div>
        </Step>
      )}
    </div>
  );
}

/** One part of a setup: a command, a file's text, a link, or a prompt. */
function SetupPartView({ part }: { part: SetupPart }) {
  const { ts } = useI18n();
  switch (part.kind) {
    case 'command':
      return (
        <div className="space-y-1.5">
          <p className="text-sm">{ts('Run this in a terminal:')}</p>
          <CommandBlock text={part.text} label="Copy command" />
        </div>
      );
    case 'file':
      return (
        <div className="space-y-1.5">
          <p className="text-sm">
            {ts('Add the dagu server to {path}:', { path: part.path })}
          </p>
          <CommandBlock text={part.text} label="Copy configuration" />
        </div>
      );
    case 'link':
      return (
        <Button asChild size="sm" variant="outline" className="h-8">
          <a href={part.href}>
            {ts(part.label)}
            <ExternalLink className="h-3.5 w-3.5" aria-hidden="true" />
          </a>
        </Button>
      );
    case 'prompt':
      return (
        <div className="space-y-1.5">
          <p className="text-sm">
            {ts('Paste this into your agent, which adds Dagu to its client:')}
          </p>
          <CommandBlock text={part.text} label="Copy prompt" />
        </div>
      );
  }
}
