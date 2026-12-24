// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  AlertTriangle,
  Box,
  MoreHorizontal,
  Square,
  SquareTerminal,
  Trash2,
} from 'lucide-react';
import React from 'react';
import { Link } from 'react-router-dom';
import { SandboxState, UserRole, type components } from '@/api/v1/schema';
import {
  EmptyState,
  InlineLoadError,
  LoadErrorState,
  PageLoading,
} from '@/components/PageStates';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import ConfirmDialog from '@/components/ui/confirm-dialog';
import { CopyButton } from '@/components/ui/copy-button';
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu';
import { RefreshButton } from '@/components/ui/refresh-button';
import RelativeTime from '@/components/ui/relative-time';
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table';
import Title from '@/components/ui/title';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useAuth, useIsAdmin } from '@/contexts/AuthContext';
import { useConfig } from '@/contexts/ConfigContext';
import { useNamespaces } from '@/contexts/NamespaceContext';
import { buildDAGRunPageURL } from '@/features/dag-runs/lib/dagRunUrls';
import { useClient, useQuery } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { formatBytes } from '@/lib/formatBytes';
import { findNamespace, namespaceLink } from '@/lib/namespace';
import { getQueryErrorMessage } from '@/lib/queryErrors';
import { normalizeAccess, roleAtLeast } from '@/lib/workspaceAccess';
import { NewTerminalDialog } from './NewTerminalDialog';
import {
  TerminalUnavailableHint,
  useTerminalBlock,
} from './TerminalUnavailable';
import { sandboxTerminalLink } from './terminal';

type Sandbox = components['schemas']['Sandbox'];
type SandboxHostNeed = components['schemas']['SandboxHostNeed'];

/** The YAML of the empty page: a step that makes a first sandbox. */
export const FIRST_SANDBOX_YAML = `steps:
  - id: hello
    sandbox: { name: dev }
    run: node --version`;

/** A stop or a deletion that the user asked for and has not confirmed. */
type PendingAction = { kind: 'stop' | 'delete'; sandbox: Sandbox };

/**
 * Lists the named sandboxes of the host of this server, with what the host
 * lacks to run one, and stops, deletes, and opens terminals in them. It reads
 * them when it opens and when the user refreshes, and never polls.
 */
export default function SandboxesPage(): React.ReactElement {
  const { t, ts } = useI18n();
  const appBar = React.useContext(AppBarContext);
  const remoteNode = appBar.selectedRemoteNode || 'local';
  const { enabled: namespacesOn } = useNamespaces();
  const isAdmin = useIsAdmin();
  const rights = useSandboxRights();
  const [pending, setPending] = React.useState<PendingAction | null>(null);
  const [newTerminal, setNewTerminal] = React.useState(false);

  const { setTitle } = appBar;
  React.useEffect(() => {
    setTitle(t('navigation.sandboxes'));
  }, [setTitle, t]);

  const query = { params: { query: { remoteNode } } };
  const list = useQuery('/sandboxes', query);
  const check = useQuery('/sandboxes/check', query);
  const sandboxes = list.data?.sandboxes ?? [];
  const missing = check.data?.missing ?? [];

  const refresh = async () => {
    await Promise.all([list.mutate(), check.mutate()]);
  };

  let content: React.ReactNode;
  if (!list.data && list.error) {
    content = (
      <LoadErrorState
        title={ts("Couldn't load the sandboxes")}
        error={list.error}
        onRetry={() => void list.mutate()}
      />
    );
  } else if (!list.data) {
    content = <PageLoading />;
  } else if (sandboxes.length === 0) {
    content = <FirstSandbox />;
  } else {
    content = (
      <div className="card-obsidian overflow-auto">
        <Table className="min-w-[760px] text-xs">
          <TableHeader>
            <TableRow>
              <TableHead>{ts('Name')}</TableHead>
              {namespacesOn && <TableHead>{ts('Namespace')}</TableHead>}
              <TableHead className="w-[90px]">{ts('State')}</TableHead>
              <TableHead>{ts('Image')}</TableHead>
              <TableHead className="w-[80px] text-right">
                {ts('Size')}
              </TableHead>
              <TableHead className="w-[110px]">{ts('Last use')}</TableHead>
              <TableHead>{ts('Used by')}</TableHead>
              <TableHead className="w-[48px]">
                <span className="sr-only">{ts('Actions')}</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {sandboxes.map((sandbox) => (
              <SandboxRow
                key={`${sandbox.deletedNamespaceId ?? sandbox.namespace}/${sandbox.name}`}
                sandbox={sandbox}
                namespacesOn={namespacesOn}
                remoteNode={remoteNode}
                rights={rights(sandbox)}
                onStop={() => setPending({ kind: 'stop', sandbox })}
                onDelete={() => setPending({ kind: 'delete', sandbox })}
              />
            ))}
          </TableBody>
        </Table>
      </div>
    );
  }

  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0 flex-1 basis-64">
          <Title>{t('navigation.sandboxes')}</Title>
          <p className="text-sm text-muted-foreground">
            {ts(
              'Named sandboxes on the host of this server. The DAGs that use them describe their settings.'
            )}
          </p>
        </div>
        <div className="flex items-center gap-2">
          {isAdmin && (
            <Button
              size="sm"
              className="h-8"
              onClick={() => setNewTerminal(true)}
            >
              <SquareTerminal className="h-4 w-4" />
              {ts('Open terminal')}
            </Button>
          )}
          <RefreshButton
            onRefresh={refresh}
            isLoading={list.isValidating || check.isValidating}
            description={ts('Read the sandboxes and check the host again')}
          />
        </div>
      </div>
      {check.error ? (
        <InlineLoadError
          error={check.error}
          onRetry={() => void check.mutate()}
        />
      ) : (
        missing.length > 0 && <HostCheck missing={missing} />
      )}
      {content}
      <SandboxActionDialog
        pending={pending}
        remoteNode={remoteNode}
        onClose={() => setPending(null)}
        onDone={() => {
          setPending(null);
          void list.mutate();
        }}
      />
      <NewTerminalDialog
        open={newTerminal}
        remoteNode={remoteNode}
        onClose={() => setNewTerminal(false)}
      />
    </div>
  );
}

/**
 * What the user may do with the sandboxes of a namespace. A terminal opens
 * only in a namespace that exists.
 */
type SandboxRights = { stop: boolean; delete: boolean; terminal: boolean };

/**
 * Returns what the user may do with each sandbox, as the server decides:
 * stop with the right to run the DAGs of its namespace, delete as its admin.
 * The sandboxes of a namespace that no longer exists, which only a user who
 * sees every namespace sees, take the role of the user in every namespace.
 */
function useSandboxRights(): (sandbox: Sandbox) => SandboxRights {
  const config = useConfig();
  const { user } = useAuth();
  const { enabled: namespacesOn, namespaces } = useNamespaces();
  return (sandbox) => {
    const existing =
      namespacesOn && !sandbox.deletedNamespaceId
        ? findNamespace(namespaces, sandbox.namespace)
        : undefined;
    const terminal = !namespacesOn || !!existing;
    if (config.authMode !== 'builtin') {
      return { stop: config.permissions.runDags, delete: true, terminal };
    }
    const everyNamespace =
      user && normalizeAccess(user.workspaceAccess).all ? user.role : null;
    const role = namespacesOn
      ? (existing?.role ?? everyNamespace)
      : (user?.role ?? null);
    return {
      stop: config.permissions.runDags && roleAtLeast(role, UserRole.operator),
      delete: roleAtLeast(role, UserRole.admin),
      terminal,
    };
  };
}

function SandboxRow({
  sandbox,
  namespacesOn,
  remoteNode,
  rights,
  onStop,
  onDelete,
}: {
  sandbox: Sandbox;
  namespacesOn: boolean;
  remoteNode: string;
  rights: SandboxRights;
  onStop: () => void;
  onDelete: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const running = sandbox.state === SandboxState.running;
  return (
    <TableRow>
      <TableCell className="whitespace-normal">
        <div className="flex flex-wrap items-center gap-1.5">
          <Box
            className="h-3.5 w-3.5 shrink-0 text-muted-foreground"
            aria-hidden="true"
          />
          <span className="break-words font-mono font-medium text-foreground">
            {sandbox.name}
          </span>
          {sandbox.kept && (
            <Badge
              variant="outline"
              size="sm"
              title={ts(
                'A person opened a shell in it, which can hold a sign-in, so Dagu never deletes it by itself.'
              )}
            >
              {ts('Kept')}
            </Badge>
          )}
        </div>
      </TableCell>
      {namespacesOn && (
        <TableCell className="whitespace-normal break-words text-muted-foreground">
          <div className="flex flex-wrap items-center gap-1.5">
            {sandbox.namespace}
            {sandbox.deletedNamespaceId && (
              <Badge
                variant="outline"
                size="sm"
                title={ts(
                  'This namespace no longer exists. A namespace created again under its name has none of its sandboxes.'
                )}
              >
                {ts('Deleted')}
              </Badge>
            )}
          </div>
        </TableCell>
      )}
      <TableCell>
        <Badge variant={running ? 'success' : 'default'}>
          {running ? ts('Running') : ts('Stopped')}
        </Badge>
      </TableCell>
      <TableCell className="whitespace-normal">
        <span className="break-words font-mono" title={sandbox.digest}>
          {sandbox.image}
        </span>
      </TableCell>
      <TableCell className="text-right tabular-nums text-muted-foreground">
        {sandbox.size > 0 ? formatBytes(sandbox.size) : '—'}
      </TableCell>
      <TableCell className="text-muted-foreground">
        <RelativeTime timestamp={sandbox.lastUsed} fallback={ts('Never')} />
      </TableCell>
      <TableCell className="whitespace-normal">
        {sandbox.uses.length === 0 ? (
          <span className="text-muted-foreground">—</span>
        ) : (
          <ul className="space-y-0.5">
            {sandbox.uses.map((use) => (
              <li key={`${use.dagRunId}/${use.stepName}`}>
                <Link
                  className="break-words text-primary hover:underline"
                  to={namespaceLink(
                    buildDAGRunPageURL({
                      rootDAGRunName: use.dagRunName,
                      rootDAGRunId: use.dagRunId,
                      remoteNode,
                      step: use.stepName,
                    }),
                    namespacesOn ? sandbox.namespace : ''
                  )}
                >
                  {use.dagName} / {use.stepName}
                </Link>
              </li>
            ))}
          </ul>
        )}
      </TableCell>
      <TableCell>
        <SandboxMenu
          sandbox={sandbox}
          namespacesOn={namespacesOn}
          remoteNode={remoteNode}
          rights={rights}
          onStop={onStop}
          onDelete={onDelete}
        />
      </TableCell>
    </TableRow>
  );
}

function SandboxMenu({
  sandbox,
  namespacesOn,
  remoteNode,
  rights,
  onStop,
  onDelete,
}: {
  sandbox: Sandbox;
  namespacesOn: boolean;
  remoteNode: string;
  rights: SandboxRights;
  onStop: () => void;
  onDelete: () => void;
}): React.ReactElement | null {
  const { ts } = useI18n();
  const isAdmin = useIsAdmin();
  const terminalBlock = useTerminalBlock(remoteNode);
  const running = sandbox.state === SandboxState.running;
  if (!isAdmin && !rights.stop && !rights.delete) return null;
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button
          variant="ghost"
          size="icon-sm"
          aria-label={ts('Actions for {name}', { name: sandbox.name })}
        >
          <MoreHorizontal className="h-4 w-4" />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="max-w-72">
        {isAdmin &&
          rights.terminal &&
          (terminalBlock ? (
            <DropdownMenuItem disabled className="whitespace-normal">
              <SquareTerminal className="mr-2 h-4 w-4 shrink-0" />
              <TerminalUnavailableHint
                block={terminalBlock}
                remoteNode={remoteNode}
              />
            </DropdownMenuItem>
          ) : (
            <DropdownMenuItem asChild>
              <Link
                {...sandboxTerminalLink({
                  name: sandbox.name,
                  namespace: namespacesOn ? sandbox.namespace : '',
                })}
              >
                <SquareTerminal className="mr-2 h-4 w-4" />
                {ts('Open terminal')}
              </Link>
            </DropdownMenuItem>
          ))}
        {rights.stop && (
          <DropdownMenuItem onClick={onStop} disabled={!running}>
            <Square className="mr-2 h-4 w-4" />
            {ts('Stop')}
          </DropdownMenuItem>
        )}
        {rights.delete && (
          <DropdownMenuItem onClick={onDelete} className="text-destructive">
            <Trash2 className="mr-2 h-4 w-4" />
            {ts('Delete')}
          </DropdownMenuItem>
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

/** What the host lacks to run a sandbox, with the commands that add it. */
function HostCheck({
  missing,
}: {
  missing: SandboxHostNeed[];
}): React.ReactElement {
  const { ts } = useI18n();
  return (
    <section
      aria-labelledby="sandbox-host-check"
      className="rounded-md border border-warning/30 bg-warning/10 p-3"
    >
      <div className="flex min-w-0 items-start gap-2">
        <AlertTriangle
          className="mt-0.5 h-4 w-4 shrink-0 text-warning"
          aria-hidden="true"
        />
        <div className="min-w-0 flex-1 space-y-2 text-sm">
          <div>
            <h2
              id="sandbox-host-check"
              className="text-sm font-medium text-foreground"
            >
              {ts('This host cannot run a sandbox')}
            </h2>
            <p className="text-muted-foreground">
              {ts(
                'Each sandboxed step fails here until the host has what is missing.'
              )}
            </p>
          </div>
          <ul className="space-y-2">
            {missing.map((need) => (
              <li key={need.what} className="space-y-1">
                <div className="break-words text-foreground">{need.what}</div>
                {need.fix && (
                  <CopyableBlock
                    text={need.fix}
                    label={ts('Copy the commands')}
                  />
                )}
              </li>
            ))}
          </ul>
        </div>
      </div>
    </section>
  );
}

/** A block of text to copy, such as commands or YAML. */
function CopyableBlock({
  text,
  label,
}: {
  text: string;
  label: string;
}): React.ReactElement {
  return (
    <div className="flex min-w-0 items-start gap-1 rounded-md bg-muted px-2 py-1">
      <pre className="min-w-0 flex-1 overflow-x-auto whitespace-pre font-mono text-xs leading-relaxed">
        {text}
      </pre>
      <CopyButton text={text} size="sm" label={label} />
    </div>
  );
}

/** The empty page, with the YAML of a step that makes a first sandbox. */
function FirstSandbox(): React.ReactElement {
  const { ts } = useI18n();
  return (
    <EmptyState
      icon={<Box />}
      title={ts('No sandboxes yet')}
      description={
        <span className="flex flex-col gap-2 text-left">
          <span>
            {ts(
              'A step that names a sandbox makes it when it first runs, and the steps that name it later share it:'
            )}
          </span>
          <CopyableBlock text={FIRST_SANDBOX_YAML} label={ts('Copy YAML')} />
        </span>
      }
    />
  );
}

/** Asks before a stop or a deletion, and sends it. */
function SandboxActionDialog({
  pending,
  remoteNode,
  onClose,
  onDone,
}: {
  pending: PendingAction | null;
  remoteNode: string;
  onClose: () => void;
  onDone: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const [submitting, setSubmitting] = React.useState(false);
  const [error, setError] = React.useState<string | null>(null);

  React.useEffect(() => {
    setSubmitting(false);
    setError(null);
  }, [pending]);

  const submit = async () => {
    if (!pending || submitting) return;
    setSubmitting(true);
    setError(null);
    const params = {
      path: {
        // The path names a namespace that no longer exists by its ID.
        namespace:
          pending.sandbox.deletedNamespaceId ?? pending.sandbox.namespace,
        name: pending.sandbox.name,
      },
      query: { remoteNode },
    };
    try {
      const { error: apiError } =
        pending.kind === 'stop'
          ? await client.POST('/sandboxes/{namespace}/{name}/stop', { params })
          : await client.DELETE('/sandboxes/{namespace}/{name}', { params });
      if (apiError) {
        setError(getQueryErrorMessage(apiError, ts('The request failed.')));
        return;
      }
      onDone();
    } catch (err) {
      setError(getQueryErrorMessage(err, ts('The request failed.')));
    } finally {
      setSubmitting(false);
    }
  };

  const name = pending?.sandbox.name ?? '';
  const deleting = pending?.kind === 'delete';
  return (
    <ConfirmDialog
      title={
        deleting
          ? ts('Delete sandbox {name}', { name })
          : ts('Stop sandbox {name}', { name })
      }
      buttonText={deleting ? ts('Delete') : ts('Stop')}
      visible={!!pending}
      dismissModal={() => !submitting && onClose()}
      cancelDisabled={submitting}
      submitDisabled={submitting}
      onSubmit={() => void submit()}
      initialFocus={deleting ? 'cancel' : 'confirm'}
    >
      <div className="space-y-2 text-sm">
        {pending?.sandbox.deletedNamespaceId && (
          <p>
            {ts('It belongs to the deleted namespace {namespace}.', {
              namespace: pending.sandbox.namespace,
            })}
          </p>
        )}
        <p>
          {deleting
            ? ts(
                'This deletes its files, with the tools installed in it and the sign-ins in it. The next step that names it makes it anew.'
              )
            : ts(
                'This stops it and keeps its files. The next step that names it starts it again.'
              )}
        </p>
        {error && (
          <p role="alert" className="text-destructive">
            {error}
          </p>
        )}
      </div>
    </ConfirmDialog>
  );
}
