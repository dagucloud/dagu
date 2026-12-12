// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { ConnectionProviderName, type components } from '@/api/v1/schema';
import { useConfig } from '@/contexts/ConfigContext';
import { useClient, useQuery } from '@/hooks/api';
import { PREFETCH_OPTIONS, whenEnabled } from '@/hooks/queryUtils';
import { LOCAL_NODE, useConnectionWorkspace } from '@/pages/connections/shared';
import React from 'react';
import { NO_CONNECTIONS, type EditorConnections } from './connectionSchema';

type Connection = components['schemas']['Connection'];
type ConnectionToolServer = components['schemas']['ConnectionToolServer'];

const LOADING: EditorConnections = { state: 'loading' };
const FAILED: EditorConnections = { state: 'failed' };

/**
 * A literal connection name after a `connection:` key, in a block or a flow
 * mapping, before the end of its line, a comment, or the next entry. A scan
 * reads a draft that does not parse yet.
 */
const CONNECTION_FIELD =
  /(?:^|[\s{,])connection:[ \t]*(["']?)([a-z0-9][a-z0-9-]{0,62})\1(?=[ \t]*(?:[,}#\r\n]|$))/gm;

/** Whether the connection has MCP tools to list. */
function hasTools(connection: Connection): boolean {
  return (
    connection.provider === ConnectionProviderName.mcp ||
    connection.services.length > 0
  );
}

/**
 * Returns the connections of the DAG's workspace, or of the page's project
 * while projects are on, for the editor, with the tools of each one that
 * spec names. The list is read once, and the tools of each connection once,
 * for the editor's session: a keystroke reads nothing. It reads nothing
 * and is unavailable while connections are off, while workspace is null
 * because the DAG is not read yet, or for a DAG of a remote node, whose
 * connections this server does not serve.
 */
export function useEditorConnections(
  workspace: string | null,
  remoteNode: string,
  spec: string | null
): EditorConnections {
  const enabled =
    useConfig()?.connectionsEnabled === true &&
    workspace !== null &&
    remoteNode === LOCAL_NODE;
  const client = useClient();
  // A project owns the connections of its DAGs, whatever their labels.
  const scope = useConnectionWorkspace(workspace);
  const { data, error } = useQuery(
    '/connections',
    whenEnabled(enabled, {
      params: { query: { workspace: scope, remoteNode: LOCAL_NODE } },
    }),
    // A failed list completes nothing, as a failed tools listing does, and
    // the forms take a connection name as text.
    { ...PREFETCH_OPTIONS, shouldRetryOnError: false }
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
      const name = match[2] ?? '';
      if (withTools.has(name)) {
        names.add(name);
      }
    }
    return [...names].sort().join('\n');
  }, [connections, spec]);

  // Tools by workspace and name: another DAG's workspace has its own
  // connections.
  const [tools, setTools] = React.useState<
    Record<string, ConnectionToolServer[]>
  >({});
  const requested = React.useRef(new Set<string>());
  const toolsKey = React.useCallback(
    (name: string) => JSON.stringify([scope, name]),
    [scope]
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
          params: {
            path: { name },
            query: { workspace: scope, remoteNode: LOCAL_NODE },
          },
        })
        .then(({ data: listed }) => {
          if (listed) {
            setTools((prev) => ({ ...prev, [key]: listed.servers }));
          }
        })
        .catch(() => undefined);
    }
  }, [client, namedKey, scope, toolsKey]);

  return React.useMemo((): EditorConnections => {
    if (!enabled) {
      return NO_CONNECTIONS;
    }
    if (!connections) {
      return error ? FAILED : LOADING;
    }
    return {
      state: 'ready',
      workspace: scope,
      list: connections.map((connection) => ({
        name: connection.name,
        provider: connection.provider,
        status: connection.status,
        account: connection.account || undefined,
        servers: tools[toolsKey(connection.name)],
      })),
    };
  }, [connections, enabled, error, scope, tools, toolsKey]);
}
