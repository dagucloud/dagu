// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { ConnectionProviderName, type components } from '@/api/v1/schema';
import { useConfig } from '@/contexts/ConfigContext';
import { useClient, useQuery } from '@/hooks/api';
import { PREFETCH_OPTIONS, whenEnabled } from '@/hooks/queryUtils';
import React from 'react';
import type { EditorConnectionHint } from './connectionSchema';

type Connection = components['schemas']['Connection'];
type ConnectionToolServer = components['schemas']['ConnectionToolServer'];

/** How the API names the workspace of DAGs without a workspace label. */
const GLOBAL_WORKSPACE = 'global';

/** A literal connection name after a `connection:` key, one per line. */
const CONNECTION_FIELD =
  /^[ \t-]*connection:[ \t]*["']?([a-z0-9][a-z0-9-]{0,62})["']?[ \t]*$/gm;

/** Whether the connection has MCP tools to list. */
function hasTools(connection: Connection): boolean {
  return (
    connection.provider === ConnectionProviderName.mcp ||
    connection.services.length > 0
  );
}

/**
 * Returns the connections of the DAG's workspace for the editor's
 * completion, with the tools of each one that spec names. The list is read
 * once, and the tools of each connection once, for the editor's session: a
 * keystroke reads nothing. While connections are off, or while workspace
 * is null because the DAG is not read yet, it reads nothing and returns no
 * connection.
 */
export function useEditorConnections(
  workspace: string | null,
  remoteNode: string,
  spec: string | null
): EditorConnectionHint[] {
  const enabled =
    useConfig()?.connectionsEnabled === true && workspace !== null;
  const client = useClient();
  const scope = workspace || GLOBAL_WORKSPACE;
  const { data } = useQuery(
    '/connections',
    whenEnabled(enabled, {
      params: { query: { workspace: scope, remoteNode } },
    }),
    PREFETCH_OPTIONS
  );
  const connections = enabled ? data?.connections : undefined;

  // The names, each once, of the connections with tools that spec names.
  const namedKey = React.useMemo(() => {
    if (!spec || !connections?.some(hasTools)) {
      return '';
    }
    const withTools = new Set(
      connections.filter(hasTools).map((connection) => connection.name)
    );
    const names = new Set<string>();
    for (const match of spec.matchAll(CONNECTION_FIELD)) {
      const name = match[1] ?? '';
      if (withTools.has(name)) {
        names.add(name);
      }
    }
    return [...names].sort().join('\n');
  }, [connections, spec]);

  // Tools by remote node, workspace, and name: another DAG's workspace has
  // its own connections.
  const [tools, setTools] = React.useState<
    Record<string, ConnectionToolServer[]>
  >({});
  const requested = React.useRef(new Set<string>());
  const toolsKey = React.useCallback(
    (name: string) => JSON.stringify([remoteNode, scope, name]),
    [remoteNode, scope]
  );

  React.useEffect(() => {
    if (!namedKey) {
      return;
    }
    for (const name of namedKey.split('\n')) {
      const key = toolsKey(name);
      if (requested.current.has(key)) {
        continue;
      }
      requested.current.add(key);
      // A failed listing completes no tool, and is not asked again.
      void client
        .GET('/connections/{name}/tools', {
          params: { path: { name }, query: { workspace: scope, remoteNode } },
        })
        .then(({ data: listed }) => {
          if (listed) {
            setTools((prev) => ({ ...prev, [key]: listed.servers }));
          }
        })
        .catch(() => undefined);
    }
  }, [client, namedKey, remoteNode, scope, toolsKey]);

  return React.useMemo(
    () =>
      (connections ?? []).map((connection) => ({
        name: connection.name,
        provider: connection.provider,
        servers: tools[toolsKey(connection.name)],
      })),
    [connections, tools, toolsKey]
  );
}
