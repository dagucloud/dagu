// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Box, MoreHorizontal, Plus, Square, Trash2 } from 'lucide-react';
import React from 'react';
import { Link } from 'react-router-dom';
import { SandboxState, type components } from '@/api/v1/schema';
import {
  EmptyState,
  LoadErrorState,
  PageLoading,
} from '@/components/PageStates';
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
import {
  useFollowAppBarRemoteNode,
  useScopedRemoteNode,
} from '@/contexts/RemoteNodeContext';
import { useQuery } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { formatBytes } from '@/lib/formatBytes';
import { type SandboxRights, useSandboxRights } from './access';
import { CopyableBlock } from './CopyableBlock';
import { HostCheck } from './HostCheck';
import { NewSandboxDialog } from './NewSandboxDialog';
import { sandboxPath, targetOf, useCreateSandbox } from './paths';
import { type PendingAction, SandboxActionDialog } from './SandboxActionDialog';
import {
  DeletedNamespaceBadge,
  KeptBadge,
  SandboxUses,
  StateBadge,
} from './SandboxFacts';

type Sandbox = components['schemas']['Sandbox'];

/** The YAML of the empty page: a step that makes a first sandbox. */
export const FIRST_SANDBOX_YAML = `steps:
  - id: hello
    sandbox: { name: dev }
    run: node --version`;

/**
 * Lists the named sandboxes of the host of a node, with what the host lacks
 * to run one, and makes, stops, and deletes them. It reads them when
 * it opens, when the user refreshes, and after a stop or a deletion, and
 * never polls.
 */
export default function SandboxesPage(): React.ReactElement {
  const { t, ts } = useI18n();
  const appBar = React.useContext(AppBarContext);
  useFollowAppBarRemoteNode();
  const remoteNode = useScopedRemoteNode();
  const createSandbox = useCreateSandbox();
  const { enabled: namespacesOn, namespace: selected } = useNamespaces();
  const isAdmin = useIsAdmin();
  const rights = useSandboxRights();
  const [pending, setPending] = React.useState<PendingAction | null>(null);
  const [creating, setCreating] = React.useState(false);

  const { setTitle } = appBar;
  React.useEffect(() => {
    setTitle(t('navigation.sandboxes'));
  }, [setTitle, t]);

  const query = { params: { query: { remoteNode } } };
  const list = useQuery('/sandboxes', query);
  const check = useQuery('/sandboxes/check', query);
  const sandboxes = list.data?.sandboxes ?? [];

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
              variant="primary"
              disabled={!list.data}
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
        </div>
      </div>
      <HostCheck
        missing={check.data?.missing ?? []}
        error={check.error}
        onRetry={() => void check.mutate()}
      />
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
      {creating && (
        <NewSandboxDialog
          initial={{
            name: '',
            namespace: namespacesOn ? selected : '',
            image: '',
          }}
          remoteNode={remoteNode}
          onClose={() => setCreating(false)}
          onCreate={createSandbox}
        />
      )}
    </div>
  );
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
          <Link
            to={sandboxPath(targetOf(sandbox, remoteNode, namespacesOn))}
            className="break-words font-mono font-medium text-primary hover:underline"
          >
            {sandbox.name}
          </Link>
          {sandbox.kept && <KeptBadge />}
        </div>
      </TableCell>
      {namespacesOn && (
        <TableCell className="whitespace-normal break-words text-muted-foreground">
          <div className="flex flex-wrap items-center gap-1.5">
            {sandbox.namespace}
            {sandbox.deletedNamespaceId && <DeletedNamespaceBadge />}
          </div>
        </TableCell>
      )}
      <TableCell>
        <StateBadge sandbox={sandbox} />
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
          namespacesOn={namespacesOn}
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
