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

/** Each server keeps its own connections, so the editor reads this one's. */
const LOCAL_NODE = 'local';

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
 * Returns the connections of the DAG's project for the editor's completion,
 * with the tools of each one that spec names. The list is read once, and the
 * tools of each connection once, for the editor's session: a keystroke reads
 * nothing. It reads nothing and returns no connection while connections are
 * off, or for a DAG of a remote node, whose connections this server does not
 * serve.
 */
export function useEditorConnections(
  remoteNode: string,
  spec: string | null
): EditorConnectionHint[] {
  const enabled =
    useConfig()?.connectionsEnabled === true && remoteNode === LOCAL_NODE;
  const client = useClient();
  const { data } = useQuery(
    '/connections',
    whenEnabled(enabled, { params: { query: { remoteNode: LOCAL_NODE } } }),
    // A failed list completes nothing, as a failed tools listing does.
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

  // Tools by connection name.
  const [tools, setTools] = React.useState<
    Record<string, ConnectionToolServer[]>
  >({});
  const requested = React.useRef(new Set<string>());

  React.useEffect(() => {
    if (!namedKey) {
      return;
    }
    for (const name of namedKey.split('\n')) {
      if (requested.current.has(name)) {
        continue;
      }
      requested.current.add(name);
      // A failed listing completes no tool, and is not asked again.
      void client
        .GET('/connections/{name}/tools', {
          params: { path: { name }, query: { remoteNode: LOCAL_NODE } },
        })
        .then(({ data: listed }) => {
          if (listed) {
            setTools((prev) => ({ ...prev, [name]: listed.servers }));
          }
        })
        .catch(() => undefined);
    }
  }, [client, namedKey]);

  return React.useMemo(
    () =>
      (connections ?? []).map((connection) => ({
        name: connection.name,
        provider: connection.provider,
        servers: tools[connection.name],
      })),
    [connections, tools]
  );
}
