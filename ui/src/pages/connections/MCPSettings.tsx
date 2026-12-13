// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { OAuthAppKind } from '@/api/v1/schema';
import { useQuery } from '@/hooks/api';
import { whenEnabled } from '@/hooks/queryUtils';
import { useI18n } from '@/i18n/I18nProvider';
import React from 'react';
import { ScopeList } from './ConnectDialog';
import {
  type Connection,
  CopyableValue,
  LOCAL_NODE,
  useCanReadOAuthApps,
} from './shared';

/**
 * The MCP server, client, and scopes of an mcp connection, read-only: its
 * URL never changes, and its token goes to no other host.
 */
export function MCPSettings({
  connection,
}: {
  connection: Connection;
}): React.ReactElement {
  const { ts } = useI18n();
  const canReadApps = useCanReadOAuthApps();
  // Those who may not read apps see the app's ID.
  const { data: app } = useQuery(
    '/oauth-apps/{appId}',
    whenEnabled(canReadApps, {
      params: {
        path: { appId: connection.app },
        query: { remoteNode: LOCAL_NODE },
      },
    })
  );
  const kinds: Record<OAuthAppKind, string> = {
    [OAuthAppKind.cimd]: ts('Client ID Metadata Document (CIMD)'),
    [OAuthAppKind.dcr]: ts('Dynamic client registration (DCR)'),
    [OAuthAppKind.byo]: ts('An MCP app an admin added'),
  };
  // A kind that a newer server adds shows as it is named.
  const kind = app?.kind ? (kinds[app.kind] ?? app.kind) : undefined;

  return (
    <section className="card-obsidian space-y-3 p-3 text-sm">
      <h2 className="text-sm font-semibold">{ts('MCP server')}</h2>
      {connection.resource && (
        <CopyableValue
          label={ts('MCP server URL')}
          value={connection.resource}
        />
      )}
      <dl className="grid gap-x-6 gap-y-2 sm:grid-cols-[max-content_1fr]">
        <dt className="text-muted-foreground">{ts('OAuth client')}</dt>
        <dd className="min-w-0 break-words">{kind ?? connection.app}</dd>
        {app?.kind === OAuthAppKind.byo && (
          <>
            <dt className="text-muted-foreground">{ts('OAuth app')}</dt>
            <dd className="min-w-0 break-words">{app.name}</dd>
          </>
        )}
        {connection.scopes.length > 0 && (
          <>
            <dt className="text-muted-foreground">{ts('Scopes')}</dt>
            <dd className="min-w-0">
              <ScopeList scopes={connection.scopes} />
            </dd>
          </>
        )}
      </dl>
      {connection.grantedScopes.length > 0 && (
        <div className="space-y-1">
          <h3 className="text-xs font-medium text-muted-foreground">
            {ts('Granted scopes')}
          </h3>
          <ScopeList scopes={connection.grantedScopes} />
        </div>
      )}
    </section>
  );
}
