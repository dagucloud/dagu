// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  Box,
  MoreHorizontal,
  Plus,
  Server,
  Square,
  Trash2,
} from 'lucide-react';
import React from 'react';
import { Link } from 'react-router-dom';
import { SandboxState, type components } from '@/api/v1/schema';
import { PageControls } from '@/components/PageControls';
import {
  EmptyState,
  InlineLoadError,
  LoadErrorState,
  PageLoading,
} from '@/components/PageStates';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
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
import { useIsAdmin } from '@/contexts/AuthContext';
import { useNamespaces } from '@/contexts/NamespaceContext';
import { useScopedRemoteNode } from '@/contexts/RemoteNodeContext';
import { useQuery } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { formatBytes } from '@/lib/formatBytes';
import { getQueryErrorMessage } from '@/lib/queryErrors';
import {
  type SandboxRights,
  useHostSupported,
  useSandboxRights,
} from './access';
import { CopyableBlock } from './CopyableBlock';
import { HostCheck } from './HostCheck';
import { HostLoadError } from './HostLoadError';
import { HostSettingsLine, useHostSettings } from './HostSettings';
import {
  canMakeOn,
  defaultHost,
  hostID,
  type SandboxHost,
  useSandboxHosts,
  WORKER_HOST_READ,
  workerHosts,
} from './hosts';
import { NewSandboxDialog } from './NewSandboxDialog';
import {
  pathNamespace,
  sandboxesQuery,
  sandboxPath,
  targetOf,
  useCreateSandbox,
  useSandboxes,
} from './paths';
import { type PendingAction, SandboxActionDialog } from './SandboxActionDialog';
import { SignIns } from './SignIns';
import {
  NamespaceBadge,
  SandboxUses,
  StateBadge,
  UnsavedBadge,
} from './SandboxFacts';

type Sandbox = components['schemas']['Sandbox'];

/** The YAML of the empty page: a step that makes a first sandbox. */
export const FIRST_SANDBOX_YAML = `steps:
  - id: hello
    sandbox: { name: dev }
    run: node --version`;

/**
 * Lists the named sandboxes of the host of a node, with what the host lacks
 * to run one, and makes, stops, and deletes them. While workers manage the
 * sandboxes of their hosts too, it lists those of each host apart: those of
 * the server show at once, and those of a worker when it answers. It reads
 * them when it opens, when the user refreshes, after a stop or a deletion,
 * and every few seconds while one of them stops, and polls never otherwise.
 * On a host where Dagu never starts a sandbox, it offers neither a new
 * sandbox nor the YAML of a first one. Below, it lists the sign-ins of
 * agent CLIs of the selected namespace on each host.
 */
export default function SandboxesPage(): React.ReactElement {
  const { t, ts } = useI18n();
  const appBar = React.useContext(AppBarContext);
  const remoteNode = useScopedRemoteNode();
  const createSandbox = useCreateSandbox();
  const { namespace: selected } = useNamespaces();
  const namespacesListed = selected !== '';
  const isAdmin = useIsAdmin();
  const rights = useSandboxRights();
  const [pending, setPending] = React.useState<PendingAction | null>(null);
  const [creating, setCreating] = React.useState(false);
  // Each refresh counts up, which has every host read its sandboxes again.
  const [reads, setReads] = React.useState(0);
  const {
    hosts,
    error: hostsError,
    reload: reloadHosts,
  } = useSandboxHosts(remoteNode);
  const workers = workerHosts(hosts);

  const { setTitle } = appBar;
  React.useEffect(() => {
    setTitle(t('navigation.sandboxes'));
  }, [setTitle, t]);

  const query = { params: { query: { remoteNode } } };
  const list = useSandboxes(query);
  const check = useQuery('/sandboxes/check', query);
  const sandboxes = list.data?.sandboxes ?? [];
  const supported = useHostSupported(remoteNode, '', check.data?.supported);
  // A new sandbox goes to the server where Dagu starts sandboxes, unless its
  // check says it cannot run one, also while the check runs.
  const serverReady =
    supported === true &&
    !check.error &&
    (check.data?.missing.length ?? 0) === 0;
  const workerCanMake = workers.some((host) => canMakeOn(host));
  // While workers have hosts too, each host shows its own settings.
  const settings = useHostSettings(
    remoteNode,
    '',
    workers.length === 0 && supported === true,
    list.data
  );

  const refresh = async () => {
    setReads((count) => count + 1);
    await Promise.all([
      list.mutate(),
      check.mutate(),
      reloadHosts(),
      settings.mutate(),
    ]);
  };

  const rowsProps = {
    namespacesListed,
    remoteNode,
    rights,
    multiHost: workers.length > 0,
    onAction: setPending,
  };
  // The host of the server shows its settings only where Dagu starts a
  // sandbox.
  const settingsShown = (host: SandboxHost) =>
    host.connected && (!host.server || supported === true);
  let content: React.ReactNode;
  if (workers.length > 0) {
    content = (
      <SandboxTable namespacesListed={namespacesListed}>
        {hosts.map((host) => (
          <HostRows
            key={host.id}
            host={host}
            reads={reads}
            settingsShown={settingsShown(host)}
            onRetry={() => void reloadHosts()}
            {...rowsProps}
          />
        ))}
      </SandboxTable>
    );
  } else if (!list.data && list.error) {
    content = (
      <LoadErrorState
        title={ts("Couldn't load the sandboxes")}
        error={list.error}
        onRetry={() => void list.mutate()}
      />
    );
  } else if (
    !list.data ||
    (sandboxes.length === 0 &&
      supported === undefined &&
      !check.data &&
      !check.error)
  ) {
    content = <PageLoading />;
  } else if (sandboxes.length === 0) {
    content = supported ? <FirstSandbox /> : null;
  } else {
    content = (
      <SandboxTable namespacesListed={namespacesListed}>
        <TableBody>
          <SandboxRows sandboxes={sandboxes} host="" {...rowsProps} />
        </TableBody>
      </SandboxTable>
    );
  }

  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0 flex-1 basis-64">
          <div className="flex items-center gap-2 empty:hidden">
            <Title badge={<Badge variant="outline">{ts('Beta')}</Badge>}>
              {t('navigation.sandboxes')}
            </Title>
          </div>
          <p className="text-sm text-muted-foreground">
            {workers.length > 0
              ? ts(
                  'Named sandboxes on the host of this server and on the hosts of its workers. The DAGs that use them describe their settings.'
                )
              : ts(
                  'Named sandboxes on the host of this server. The DAGs that use them describe their settings.'
                )}
          </p>
        </div>
        <PageControls className="flex items-center gap-2">
          {isAdmin && (supported || workerCanMake) && (
            <Button
              size="sm"
              variant="primary"
              disabled={!list.data && !workerCanMake}
              onClick={() => setCreating(true)}
            >
              <Plus className="h-4 w-4" />
              {ts('New sandbox')}
            </Button>
          )}
          <RefreshButton
            onRefresh={refresh}
            isLoading={list.isValidating || check.isValidating}
            description={ts('Read the sandboxes and check the host again')}
          />
        </PageControls>
      </div>
      <HostCheck
        missing={check.data?.missing ?? []}
        unsupported={supported === false}
        error={check.error}
        onRetry={() => void check.mutate()}
        host={workers.length > 0 ? hosts[0] : undefined}
      />
      {!!hostsError && (
        <InlineLoadError
          error={{
            message: ts('The hosts of some workers are missing: {reason}', {
              reason: getQueryErrorMessage(
                hostsError,
                ts('The server did not respond.')
              ),
            }),
          }}
          onRetry={() => void reloadHosts()}
        />
      )}
      {workers.length === 0 && list.data && (
        <div className="flex justify-end">
          <HostSettingsLine
            remoteNode={remoteNode}
            host=""
            settings={settings.data}
            error={settings.error}
            onSaved={(saved) =>
              void settings.mutate(saved, { revalidate: false })
            }
            onStale={() => void settings.mutate()}
          />
        </div>
      )}
      {content}
      <SignIns
        remoteNode={remoteNode}
        namespace={namespacesListed ? selected : ''}
        serverSupported={supported}
        serverReady={serverReady}
        workers={workers}
        reads={reads}
      />
      <SandboxActionDialog
        pending={pending}
        remoteNode={remoteNode}
        onClose={() => setPending(null)}
        onDone={() => {
          setPending(null);
          setReads((count) => count + 1);
          void list.mutate();
        }}
        onUnknown={() => {
          setReads((count) => count + 1);
          void list.mutate();
        }}
      />
      {creating && (
        <NewSandboxDialog
          initial={{
            host: defaultHost(hosts, serverReady),
            name: '',
            namespace: namespacesListed ? selected : '',
            image: '',
          }}
          remoteNode={remoteNode}
          hosts={hosts}
          serverSupported={supported}
          onClose={() => setCreating(false)}
          onCreate={createSandbox}
        />
      )}
    </div>
  );
}

/** The table of sandboxes, whose bodies children give. */
function SandboxTable({
  namespacesListed,
  children,
}: {
  namespacesListed: boolean;
  children: React.ReactNode;
}): React.ReactElement {
  const { ts } = useI18n();
  return (
    <div className="card-obsidian overflow-auto">
      <Table className="min-w-[760px] text-xs">
        <TableHeader>
          <TableRow>
            <TableHead>{ts('Name')}</TableHead>
            {namespacesListed && <TableHead>{ts('Namespace')}</TableHead>}
            <TableHead className="w-[90px]">{ts('State')}</TableHead>
            <TableHead>{ts('Image')}</TableHead>
            <TableHead className="w-[80px] text-right">{ts('Size')}</TableHead>
            <TableHead className="w-[110px]">{ts('Last use')}</TableHead>
            <TableHead>{ts('Used by')}</TableHead>
            <TableHead className="w-[48px]">
              <span className="sr-only">{ts('Actions')}</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        {children}
      </Table>
    </div>
  );
}

/** What the rows of the sandboxes of each host share. */
type RowsProps = {
  namespacesListed: boolean;
  remoteNode: string;
  rights: (sandbox: Sandbox) => SandboxRights;
  /** Whether the page shows more than one host. */
  multiHost: boolean;
  onAction: (action: PendingAction) => void;
};

/**
 * The rows of the sandboxes of host, under a row that names the host. They
 * read the sandboxes when they mount and each time reads counts up, and
 * say so when the worker of the host does not answer. A host whose workers
 * are not connected is not asked. A retry calls onRetry too, which reads the
 * hosts again: a worker that did not answer may be gone by then.
 */
function HostRows({
  host,
  reads,
  settingsShown,
  onRetry,
  ...props
}: RowsProps & {
  host: SandboxHost;
  reads: number;
  /** Whether the header of the host shows its settings. */
  settingsShown: boolean;
  onRetry: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const id = hostID(host);
  const list = useSandboxes(
    host.connected
      ? { params: { query: sandboxesQuery(props.remoteNode, id) } }
      : null,
    WORKER_HOST_READ
  );
  const settings = useHostSettings(
    props.remoteNode,
    id,
    settingsShown,
    list.data
  );
  const { mutate } = list;
  const { mutate: readSettings } = settings;
  const readsSeen = React.useRef(reads);
  React.useEffect(() => {
    if (reads === readsSeen.current) return;
    readsSeen.current = reads;
    void mutate();
    void readSettings();
  }, [reads, mutate, readSettings]);
  const columns = props.namespacesListed ? 8 : 7;
  let body: React.ReactNode;
  if (!host.connected) {
    body = (
      <NoteRow columns={columns}>
        {ts('No worker of this host is connected.')}
      </NoteRow>
    );
  } else if (list.error) {
    body = (
      <NoteRow columns={columns}>
        <HostLoadError
          error={list.error}
          host={host.name}
          onRetry={() => {
            onRetry();
            void mutate();
          }}
        />
      </NoteRow>
    );
  } else if (!list.data) {
    body = (
      <NoteRow columns={columns}>
        <span role="status">{ts('Loading…')}</span>
      </NoteRow>
    );
  } else if (list.data.sandboxes.length === 0) {
    body = (
      <NoteRow columns={columns}>{ts('No sandboxes on this host')}</NoteRow>
    );
  } else {
    body = (
      <SandboxRows
        sandboxes={list.data.sandboxes}
        host={id}
        hostName={host.name}
        {...props}
      />
    );
  }
  return (
    <TableBody>
      <TableRow className="bg-muted/40 hover:bg-muted/40">
        <th
          scope="rowgroup"
          colSpan={columns}
          className="px-2 py-1.5 text-left font-medium"
        >
          <span className="flex flex-wrap items-center gap-2">
            <Server
              className="h-3.5 w-3.5 shrink-0 text-muted-foreground"
              aria-hidden="true"
            />
            <span className="break-all">{host.name}</span>
            {host.server && (
              <Badge variant="outline" size="sm">
                {ts('This server')}
              </Badge>
            )}
            {!host.server && !host.connected && (
              <Badge variant="warning" size="sm">
                {ts('Not connected')}
              </Badge>
            )}
            {!host.server && host.connected && !host.ready && (
              <Badge variant="warning" size="sm">
                {ts('Cannot run sandboxes')}
              </Badge>
            )}
            {namesWorkers(host) && (
              <span className="break-all font-normal text-muted-foreground">
                {host.workers.join(', ')}
              </span>
            )}
            {settingsShown && list.data && (
              <span className="ml-auto">
                <HostSettingsLine
                  remoteNode={props.remoteNode}
                  host={id}
                  hostName={host.name}
                  settings={settings.data}
                  error={settings.error}
                  onSaved={(saved) =>
                    void settings.mutate(saved, { revalidate: false })
                  }
                  onStale={() => void readSettings()}
                />
              </span>
            )}
          </span>
        </th>
      </TableRow>
      {body}
    </TableBody>
  );
}

/**
 * Whether the header of a host lists its workers: those of a host that the
 * ID of its only worker names add nothing.
 */
function namesWorkers(host: SandboxHost): boolean {
  return (
    host.workers.length > 0 &&
    !(host.workers.length === 1 && host.workers[0] === host.name)
  );
}

/** A row of the table that says something of a host. */
function NoteRow({
  columns,
  children,
}: {
  columns: number;
  children: React.ReactNode;
}): React.ReactElement {
  return (
    <TableRow>
      <TableCell
        colSpan={columns}
        className="whitespace-normal text-muted-foreground"
      >
        {children}
      </TableCell>
    </TableRow>
  );
}

/** The rows of sandboxes, of host: the ID of the host of a worker, or ''. */
function SandboxRows({
  sandboxes,
  host,
  hostName,
  namespacesListed,
  remoteNode,
  rights,
  multiHost,
  onAction,
}: RowsProps & {
  sandboxes: Sandbox[];
  host: string;
  hostName?: string;
}): React.ReactElement {
  const named = multiHost ? hostName : undefined;
  return (
    <>
      {sandboxes.map((sandbox) => (
        <SandboxRow
          key={`${pathNamespace(sandbox)}/${sandbox.name}`}
          sandbox={sandbox}
          host={host}
          namespacesListed={namespacesListed}
          remoteNode={remoteNode}
          rights={rights(sandbox)}
          onStop={() =>
            onAction({ kind: 'stop', sandbox, host, hostName: named })
          }
          onDelete={() =>
            onAction({ kind: 'delete', sandbox, host, hostName: named })
          }
        />
      ))}
    </>
  );
}

function SandboxRow({
  sandbox,
  host,
  namespacesListed,
  remoteNode,
  rights,
  onStop,
  onDelete,
}: {
  sandbox: Sandbox;
  host: string;
  namespacesListed: boolean;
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
          <Link
            to={sandboxPath(
              targetOf(sandbox, remoteNode, host, namespacesListed)
            )}
            className="break-words font-mono font-medium text-primary hover:underline"
          >
            {sandbox.name}
          </Link>
        </div>
      </TableCell>
      {namespacesListed && (
        <TableCell className="whitespace-normal break-words text-muted-foreground">
          <div className="flex flex-wrap items-center gap-1.5">
            {sandbox.namespace}
            <NamespaceBadge sandbox={sandbox} />
          </div>
        </TableCell>
      )}
      <TableCell>
        <div className="flex flex-col items-start gap-1">
          <StateBadge sandbox={sandbox} />
          <UnsavedBadge sandbox={sandbox} />
        </div>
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
        <SandboxUses
          sandbox={sandbox}
          namespacesListed={namespacesListed}
          remoteNode={remoteNode}
        />
      </TableCell>
      <TableCell>
        {(rights.stop || rights.delete) && (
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
            <DropdownMenuContent align="end">
              {rights.stop && (
                <DropdownMenuItem onClick={onStop} disabled={!running}>
                  <Square className="mr-2 h-4 w-4" />
                  {ts('Stop')}
                </DropdownMenuItem>
              )}
              {rights.delete && (
                <DropdownMenuItem
                  onClick={onDelete}
                  className="text-destructive"
                >
                  <Trash2 className="mr-2 h-4 w-4" />
                  {ts('Delete')}
                </DropdownMenuItem>
              )}
            </DropdownMenuContent>
          </DropdownMenu>
        )}
      </TableCell>
    </TableRow>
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
