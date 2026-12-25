// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ConnectionGrant,
  ConnectionProviderName,
  ConnectionStatus,
} from '@/api/v1/schema';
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
import { useIsAdmin } from '@/contexts/AuthContext';
import { useNamespaces } from '@/contexts/NamespaceContext';
import { useClient, useQuery } from '@/hooks/api';
import { useCliProviders } from '@/hooks/useCliProviders';
import type { CliProvider } from '@/lib/cliProviders';
import { whenEnabled } from '@/hooks/queryUtils';
import { isIdentityProvider } from '@/features/identities/settings';
import { useI18n } from '@/i18n/I18nProvider';
import { Plus } from 'lucide-react';
import React, { useContext, useEffect, useState } from 'react';
import { Link, useNavigate, useSearchParams } from 'react-router-dom';
import {
  type Connection,
  type ConnectionPageState,
  ConnectionStatusBadge,
  GLOBAL_WORKSPACE,
  LOCAL_NODE,
  PROVIDER_LABELS,
  RemoteNodeNotice,
  SignInEnds,
  connectRoute,
  connectionPath,
  useConnectionAccess,
  useConnectionWorkspace,
  workspaceForSelection,
} from './shared';
import { KeyState } from './ModelSettings';
import { NewConnectionDialog } from './NewConnectionDialog';
import { SharedKeyList } from './SharedKeys';
import { StaticSummary, toolListingFetch } from './StaticMCP';
import { worksWith } from './model';

const COLUMN_COUNT = 4;

/**
 * Lists the connections of one workspace with their provider, account, and
 * status. The workspace comes from the address, else the app bar. While
 * namespaces are on, it lists the connections of the page's namespace.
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
  const appBarContext = useContext(AppBarContext);
  const { t, ts } = useI18n();
  const [searchParams, setSearchParams] = useSearchParams();
  const navigate = useNavigate();
  const client = useClient();
  const { enabled: namespacesEnabled } = useNamespaces();
  const workspace = useConnectionWorkspace(
    searchParams.get('workspace'),
    workspaceForSelection(appBarContext.workspaceSelection)
  );
  const { data, error, isLoading, mutate } = useQuery('/connections', {
    params: { query: { workspace, remoteNode: LOCAL_NODE } },
  });
  const connections = data?.connections ?? [];
  const { canTest, canManage } = useConnectionAccess(workspace);
  const [adding, setAdding] = useState(false);
  // Shared keys are apps of the server, which only an admin manages.
  const isAdmin = useIsAdmin();
  const {
    data: appList,
    error: appsError,
    mutate: reloadApps,
  } = useQuery(
    '/oauth-apps',
    whenEnabled(isAdmin, { params: { query: { remoteNode: LOCAL_NODE } } })
  );
  const sharedKeys = (appList?.apps ?? []).filter(
    (app) => app.provider === ConnectionProviderName.model
  );
  const clis = useCliProviders() ?? [];

  /**
   * Lists the tools of created, a static mcp connection, once, and reloads
   * the list. The create's probe keeps nothing that the server returned,
   * so this listing stores the catalog that the new row shows.
   */
  async function listCreated(created: Connection) {
    if (canTest && created.status === ConnectionStatus.connected) {
      // A failed listing is held by the server, and the row shows it.
      await client
        .GET('/connections/{name}/tools', {
          params: {
            path: { name: created.name },
            query: { workspace: created.workspace, remoteNode: LOCAL_NODE },
          },
          // The row reads the catalog once the listing has stored it.
          fetch: toolListingFetch,
        })
        .catch(() => undefined);
    }
    await mutate();
  }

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
            {namespacesEnabled
              ? ts(
                  'Accounts that DAGs in this namespace use by name. Dagu keeps and refreshes their tokens.'
                )
              : ts(
                  'Accounts that DAGs in this workspace use by name. Dagu keeps and refreshes their tokens.'
                )}
          </p>
        </div>
        <div className="flex items-center gap-2">
          {!namespacesEnabled && (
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
                {(appBarContext.workspaces ?? []).map((item) => (
                  <SelectItem key={item.id} value={item.name}>
                    {item.name}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          )}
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
          onClose={() => {
            setAdding(false);
            // The dialog may have created a shared key, shared or not.
            if (isAdmin) void reloadApps();
          }}
          // A new connection's page opens, signing in at once when it needs
          // to. A static mcp connection stays in the list, whose row shows
          // its tools or why they could not be listed.
          onCreated={(created) => {
            if (created.grant === ConnectionGrant.static) {
              void listCreated(created);
              return;
            }
            navigate(connectionPath(created.name, workspace), {
              state: {
                connect: connectRoute(created) === 'sign-in',
              } as ConnectionPageState,
            });
          }}
          onShared={(shared) => {
            if (shared.here) navigate(connectionPath(shared.name, workspace));
            else void mutate();
          }}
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
              message(
                namespacesEnabled
                  ? ts('No connections in this namespace.')
                  : ts('No connections in this workspace.')
              )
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
                  <TableCell>
                    {PROVIDER_LABELS[connection.provider]}
                    {connection.preset && (
                      <span className="text-muted-foreground">
                        {' · '}
                        {connection.preset}
                      </span>
                    )}
                  </TableCell>
                  <TableCell className="whitespace-normal break-words">
                    {connection.provider === ConnectionProviderName.model ? (
                      // A model connection has no account: its row shows
                      // when its key was set and what can use it.
                      <ModelSummary connection={connection} clis={clis} />
                    ) : connection.grant === ConnectionGrant.static ? (
                      <StaticSummary connection={connection} />
                    ) : (
                      connection.account || (
                        <span className="text-muted-foreground">—</span>
                      )
                    )}
                  </TableCell>
                  <TableCell>
                    {isIdentityProvider(connection.provider) ? (
                      <span className="text-muted-foreground">—</span>
                    ) : (
                      <ConnectionStatusBadge
                        status={connection.status}
                        provider={connection.provider}
                        grant={connection.grant}
                      />
                    )}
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
      {isAdmin && (
        <SharedKeyList
          apps={sharedKeys}
          loadError={appList ? undefined : appsError}
          onRetry={() => void reloadApps()}
          onChanged={() => {
            void reloadApps();
            void mutate();
          }}
        />
      )}
    </div>
  );
}

function ModelSummary({
  connection,
  clis,
}: {
  connection: Connection;
  clis: CliProvider[];
}): React.ReactElement {
  const { ts } = useI18n();
  const consumers = worksWith(connection, clis);
  return (
    <>
      <KeyState connection={connection} />
      {consumers.length > 0 && (
        <span className="text-muted-foreground">
          {' · '}
          {ts('Works with {consumers}', { consumers: consumers.join(', ') })}
        </span>
      )}
    </>
  );
}
