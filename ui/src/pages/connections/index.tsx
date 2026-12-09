// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { ConnectionStatus } from '@/api/v1/schema';
import { InlineLoadError } from '@/components/PageStates';
import { Button } from '@/components/ui/button';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select';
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
import { useQuery } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { workspaceNameFromLabels } from '@/lib/workspace';
import { Plus } from 'lucide-react';
import React, { useContext, useEffect, useMemo, useState } from 'react';
import { Link, useSearchParams } from 'react-router-dom';
import {
  ConnectionStatusBadge,
  GLOBAL_WORKSPACE,
  LOCAL_NODE,
  PROVIDER_LABELS,
  RemoteNodeNotice,
  SignInEnds,
  connectionPath,
  useConnectionAccess,
} from './shared';
import { NewConnectionDialog } from './NewConnectionDialog';

const COLUMN_COUNT = 4;

/**
 * Lists the connections of one workspace with their provider, account, and
 * status. The workspace comes from the address, else it is the global one.
 */
export default function ConnectionsPage(): React.ReactElement {
  const appBarContext = useContext(AppBarContext);
  const { t } = useI18n();
  const remote =
    !!appBarContext.selectedRemoteNode &&
    appBarContext.selectedRemoteNode !== LOCAL_NODE;

  useEffect(() => {
    appBarContext.setTitle(t('navigation.connections'));
  }, [appBarContext, t]);

  if (remote) return <RemoteNodeNotice />;
  return <ConnectionList />;
}

function ConnectionList(): React.ReactElement {
  const { t, ts } = useI18n();
  const [searchParams, setSearchParams] = useSearchParams();
  const workspace = searchParams.get('workspace') || GLOBAL_WORKSPACE;
  const { data, error, isLoading, mutate } = useQuery('/connections', {
    params: { query: { workspace, remoteNode: LOCAL_NODE } },
  });
  // The workspaces that DAGs name by label, and the one of the address.
  const { data: labelsData } = useQuery('/dags/labels', {
    params: { query: { remoteNode: LOCAL_NODE } },
  });
  const workspaces = useMemo(() => {
    const names = new Set<string>();
    for (const label of labelsData?.labels ?? []) {
      const name = workspaceNameFromLabels([label]);
      if (name) names.add(name);
    }
    if (workspace !== GLOBAL_WORKSPACE) names.add(workspace);
    return [...names].sort();
  }, [labelsData?.labels, workspace]);
  const connections = data?.connections ?? [];
  const { canManage } = useConnectionAccess(workspace);
  const [adding, setAdding] = useState(false);

  function message(text: string): React.ReactElement {
    return (
      <TableRow>
        <TableCell
          colSpan={COLUMN_COUNT}
          className="py-8 text-center text-muted-foreground"
        >
          {text}
        </TableCell>
      </TableRow>
    );
  }

  return (
    <div className="flex h-full min-h-0 flex-col gap-4 overflow-hidden">
      <div className="flex shrink-0 flex-wrap items-center justify-between gap-3">
        <div className="min-w-0 flex-1 basis-64">
          <Title>{t('navigation.connections')}</Title>
          <p className="text-sm text-muted-foreground">
            {ts(
              'Accounts that DAGs in this workspace use by name. Dagu keeps and refreshes their tokens.'
            )}
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Select
            value={workspace}
            onValueChange={(value) => setSearchParams({ workspace: value })}
          >
            <SelectTrigger
              className="h-7 w-[180px]"
              aria-label={ts('Workspace')}
            >
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={GLOBAL_WORKSPACE}>{ts('Global')}</SelectItem>
              {workspaces.map((name) => (
                <SelectItem key={name} value={name}>
                  {name}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          {canManage && (
            <Button size="sm" variant="primary" onClick={() => setAdding(true)}>
              <Plus className="h-4 w-4" />
              {ts('New connection')}
            </Button>
          )}
        </div>
      </div>
      {canManage && (
        <NewConnectionDialog
          workspace={workspace}
          existing={connections.map((connection) => connection.name)}
          open={adding}
          onClose={() => setAdding(false)}
        />
      )}

      <div className="card-obsidian min-h-0 flex-1 !overflow-auto">
        <Table className="text-xs">
          <TableHeader>
            <TableRow>
              <TableHead className="w-[260px]">{ts('Name')}</TableHead>
              <TableHead className="w-[180px]">{ts('Provider')}</TableHead>
              <TableHead>{ts('Account')}</TableHead>
              <TableHead className="w-[140px]">{ts('Status')}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {isLoading ? (
              message(ts('Loading connections…'))
            ) : error && !data ? (
              <TableRow>
                <TableCell colSpan={COLUMN_COUNT} className="py-8">
                  <InlineLoadError
                    error={error}
                    onRetry={() => void mutate()}
                  />
                </TableCell>
              </TableRow>
            ) : connections.length === 0 ? (
              message(ts('No connections in this workspace.'))
            ) : (
              connections.map((connection) => (
                <TableRow key={connection.name}>
                  <TableCell>
                    <Link
                      to={connectionPath(connection.name, connection.workspace)}
                      className="font-medium text-primary hover:underline"
                    >
                      {connection.name}
                    </Link>
                  </TableCell>
                  <TableCell>{PROVIDER_LABELS[connection.provider]}</TableCell>
                  <TableCell className="whitespace-normal break-words">
                    {connection.account || (
                      <span className="text-muted-foreground">—</span>
                    )}
                  </TableCell>
                  <TableCell>
                    <ConnectionStatusBadge status={connection.status} />
                    {/* As on the badge, only a connected sign-in counts
                        down; another status already says what to do. */}
                    {connection.status === ConnectionStatus.connected &&
                      connection.refreshTokenExpiresAt && (
                        <SignInEnds
                          expiresAt={connection.refreshTokenExpiresAt}
                          className="mt-1 block whitespace-normal"
                        />
                      )}
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      </div>
    </div>
  );
}
