// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { ConnectionProviderName, type components } from '@/api/v1/schema';
import { useConfig } from '@/contexts/ConfigContext';
import { useClient, useQuery } from '@/hooks/api';
import { PREFETCH_OPTIONS, whenEnabled } from '@/hooks/queryUtils';
import { useConnectionAttentionChange } from '@/hooks/useConnectionAttention';
import { LOCAL_NODE } from '@/pages/connections/shared';
import React from 'react';
import {
  NO_CONNECTIONS,
  type EditorConnections,
  type EditorConnectionTools,
} from './connectionSchema';

type Connection = components['schemas']['Connection'];

const LOADING: EditorConnections = { state: 'loading' };
const NO_TOOLS: EditorConnectionTools = { state: 'none' };
const UNREAD_TOOLS: EditorConnectionTools = { state: 'unread' };
const LOADING_TOOLS: EditorConnectionTools = { state: 'loading' };
const FAILED_TOOLS: EditorConnectionTools = { state: 'failed' };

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
 * Returns the connections of the DAG's project for the editor, with the
 * tools of each one that spec names. The list is read once, and the tools of
 * each connection once, for the editor's session: a keystroke reads nothing.
 * Both are read again on refresh, and when the live connection attention
 * changes, as when a connection is reconnected in another tab. It reads
 * nothing and is unavailable while connections are off, or for a DAG of a
 * remote node, whose connections this server does not serve.
 */
export function useEditorConnections(
  remoteNode: string,
  spec: string | null
): EditorConnections {
  const enabled =
    useConfig().connectionsEnabled === true && remoteNode === LOCAL_NODE;
  const client = useClient();
  const { data, error, mutate } = useQuery(
    '/connections',
    whenEnabled(enabled, { params: { query: { remoteNode: LOCAL_NODE } } }),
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

  // Tools by connection name. A name without an entry is not asked yet. A
  // Map, since a connection name such as "constructor" is an object key.
  const [tools, setTools] = React.useState<
    ReadonlyMap<string, EditorConnectionTools>
  >(() => new Map());

  React.useEffect(() => {
    if (!namedKey) {
      return;
    }
    const unasked = namedKey.split('\n').filter((name) => !tools.has(name));
    if (unasked.length === 0) {
      return;
    }
    const settle = (name: string, state: EditorConnectionTools) =>
      setTools((prev) => new Map(prev).set(name, state));
    setTools((prev) => {
      const next = new Map(prev);
      for (const name of unasked) {
        next.set(name, LOADING_TOOLS);
      }
      return next;
    });
    for (const name of unasked) {
      // A failed listing completes no tool, and is asked again on refresh.
      void client
        .GET('/connections/{name}/tools', {
          params: { path: { name }, query: { remoteNode: LOCAL_NODE } },
        })
        .then(({ data: listed }) =>
          settle(
            name,
            listed ? { state: 'ready', servers: listed.servers } : FAILED_TOOLS
          )
        )
        .catch(() => settle(name, FAILED_TOOLS));
    }
  }, [client, namedKey, tools]);

  const refresh = React.useCallback(() => {
    void mutate();
    setTools(
      (prev) =>
        new Map([...prev].filter(([, entry]) => entry.state !== 'failed'))
    );
  }, [mutate]);
  useConnectionAttentionChange(enabled, refresh);

  return React.useMemo((): EditorConnections => {
    if (!enabled) {
      return NO_CONNECTIONS;
    }
    if (!connections) {
      return error ? { state: 'failed', refresh } : LOADING;
    }
    return {
      state: 'ready',
      list: connections.map((connection) => ({
        name: connection.name,
        provider: connection.provider,
        status: connection.status,
        account: connection.account || undefined,
        tools: hasTools(connection)
          ? (tools.get(connection.name) ?? UNREAD_TOOLS)
          : NO_TOOLS,
      })),
      refresh,
    };
  }, [connections, enabled, error, refresh, tools]);
}
