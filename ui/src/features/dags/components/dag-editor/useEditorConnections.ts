// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ConnectionGrant,
  ConnectionProviderName,
  type components,
} from '@/api/v1/schema';
import { useConfig } from '@/contexts/ConfigContext';
import { useClient, useQuery } from '@/hooks/api';
import { PREFETCH_OPTIONS, whenEnabled } from '@/hooks/queryUtils';
import { useConnectionAttentionChange } from '@/hooks/useConnectionAttention';
import { LOCAL_NODE, useConnectionWorkspace } from '@/pages/connections/shared';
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
 * A literal connection name after a `connection:` key, quoted or not, in a
 * block or a flow mapping, before the end of its line, a comment, or the
 * next entry. A scan reads a draft that does not parse yet.
 */
const CONNECTION_FIELD =
  /(?:^|[\s{,])(["']?)connection\1:[ \t]*(["']?)([a-z0-9][a-z0-9-]{0,62})\2(?=[ \t]*(?:[,}#\r\n]|$))/gm;

/**
 * Whether a tools listing failed, as a whole or for one of its servers, so
 * that a refresh asks it again.
 */
function listingFailed(
  tools: EditorConnectionTools
): tools is Extract<EditorConnectionTools, { state: 'failed' | 'ready' }> {
  return (
    tools.state === 'failed' ||
    (tools.state === 'ready' && tools.servers.some((server) => server.error))
  );
}

/** Whether the connection has MCP tools to list. */
function hasTools(connection: Connection): boolean {
  return (
    connection.provider === ConnectionProviderName.mcp ||
    connection.services.length > 0
  );
}

/** The saved DAG of the editor, whose model choices its steps read. */
export interface SavedDag {
  name: string;
  /** The saved text. */
  spec: string | undefined;
  /** The workspace that the saved DAG names, or null before it is read. */
  workspace: string | null;
}

/**
 * Counts the changes of the saved text and of the list, during the render
 * that shows them, so that no render pairs a new list with older choices.
 */
function useChoicesRevision(
  spec: string | undefined,
  connections: unknown
): number {
  const seen = React.useRef({ spec, connections, revision: 0 });
  if (seen.current.spec !== spec || seen.current.connections !== connections) {
    seen.current = { spec, connections, revision: seen.current.revision + 1 };
  }
  return seen.current.revision;
}

/**
 * Returns the connections of the DAG's workspace, or of the page's namespace
 * while namespaces are on, for the editor, with the tools of each one that
 * spec names, other than a static mcp connection, or that a field asks for
 * with `readTools`. The list is read once, and the tools of each connection
 * once for each state of it that the list shows: a keystroke reads
 * nothing. The list, and the tools that failed to list for
 * a connection or one of its servers, are read again on refresh, and when
 * the live connection attention changes, as when a connection is
 * reconnected in another tab. A listing read again stays shown, marked
 * `retrying`, until the new one replaces it. It reads nothing and is
 * unavailable while connections are off, while workspace is null because
 * the DAG is not read yet, or for a DAG of a remote node, whose connections
 * this server does not serve. With saved, the list names the saved DAG
 * while the server reads its model choices for the list's owner, and a
 * revision that changes with the list and the saved text.
 */
export function useEditorConnections(
  workspace: string | null,
  remoteNode: string,
  spec: string | null,
  saved?: SavedDag
): EditorConnections {
  const enabled =
    useConfig().connectionsEnabled === true &&
    workspace !== null &&
    remoteNode === LOCAL_NODE;
  const client = useClient();
  // A namespace owns the connections of its DAGs, whatever their labels.
  const scope = useConnectionWorkspace(workspace);
  const savedScope = useConnectionWorkspace(saved?.workspace ?? null);
  const dag =
    saved && saved.workspace !== null && savedScope === scope
      ? saved.name
      : undefined;
  const { data, error, mutate } = useQuery(
    '/connections',
    whenEnabled(enabled, {
      params: { query: { workspace: scope, remoteNode: LOCAL_NODE } },
    }),
    // A failed list completes nothing, as a failed tools listing does, and
    // the forms take a connection name as text.
    { ...PREFETCH_OPTIONS, shouldRetryOnError: false }
  );
  const connections = enabled ? data?.connections : undefined;
  const choicesRevision = useChoicesRevision(saved?.spec, connections);

  // Tools by workspace, name, status, and credential generation: another
  // DAG's workspace has its own connections, and a connection whose
  // credential changes, as by a rotation or a reconnect, lists anew. A key without an
  // entry is not asked yet.
  const [tools, setTools] = React.useState<
    Record<string, EditorConnectionTools>
  >({});
  // The names that fields asked for, by key.
  const [asked, setAsked] = React.useState<Record<string, string>>({});
  // Counts the refreshes, each of which reads the failed listings again.
  const [refreshes, setRefreshes] = React.useState(0);
  const handledRefreshes = React.useRef(refreshes);
  const toolsKey = React.useCallback(
    (name: string) => {
      const listed = connections?.find((c) => c.name === name);
      return JSON.stringify([scope, name, listed?.status, listed?.generation]);
    },
    [connections, scope]
  );

  // The names, each once, of the connections with tools that spec names or
  // that a field asked for.
  const wantedKey = React.useMemo(() => {
    if (!connections?.some(hasTools)) {
      return '';
    }
    const withTools = new Set(
      connections.filter(hasTools).map((connection) => connection.name)
    );
    // Only mcp_servers takes a static mcp connection, and its field asks
    // for the tools of the entries it reads.
    const scanned = new Set(
      connections
        .filter((c) => hasTools(c) && c.grant !== ConnectionGrant.static)
        .map((c) => c.name)
    );
    const names = new Set<string>();
    for (const match of spec?.matchAll(CONNECTION_FIELD) ?? []) {
      if (scanned.has(match[3] ?? '')) {
        names.add(match[3] ?? '');
      }
    }
    for (const [key, name] of Object.entries(asked)) {
      if (key === toolsKey(name)) {
        names.add(name);
      }
    }
    return [...names]
      .filter((name) => withTools.has(name))
      .sort()
      .join('\n');
  }, [asked, connections, spec, toolsKey]);

  React.useEffect(() => {
    const again = handledRefreshes.current !== refreshes;
    handledRefreshes.current = refreshes;
    const wanted = wantedKey ? wantedKey.split('\n') : [];
    const fresh = wanted.filter((name) => tools[toolsKey(name)] === undefined);
    const retried = again
      ? wanted.filter((name) => {
          const entry = tools[toolsKey(name)];
          return entry && listingFailed(entry) && !entry.retrying;
        })
      : [];
    // A failed listing that nothing shows is dropped at a refresh, and read
    // anew when a step names its connection again.
    const dropped = again
      ? Object.keys(tools).filter(
          (key) =>
            listingFailed(tools[key]!) &&
            !wanted.some((name) => toolsKey(name) === key)
        )
      : [];
    if (fresh.length + retried.length + dropped.length === 0) {
      return;
    }
    setTools((prev) => {
      const next = { ...prev };
      for (const key of dropped) {
        delete next[key];
      }
      for (const name of fresh) {
        next[toolsKey(name)] = LOADING_TOOLS;
      }
      for (const name of retried) {
        const entry = prev[toolsKey(name)];
        if (entry?.state === 'failed' || entry?.state === 'ready') {
          next[toolsKey(name)] = { ...entry, retrying: true };
        }
      }
      return next;
    });
    // A listing read again that fails as a whole keeps the servers that it
    // listed before.
    const settle = (key: string, state: EditorConnectionTools) =>
      setTools((prev) => {
        const before = prev[key];
        const settled: EditorConnectionTools =
          state.state === 'failed' && before?.state === 'ready'
            ? { state: 'ready', servers: before.servers }
            : state;
        return { ...prev, [key]: settled };
      });
    for (const name of [...fresh, ...retried]) {
      const key = toolsKey(name);
      // A failed listing completes no tool, and is asked again on refresh.
      void client
        .GET('/connections/{name}/tools', {
          params: {
            path: { name },
            query: { workspace: scope, remoteNode: LOCAL_NODE },
          },
        })
        .then(({ data: listed }) =>
          settle(
            key,
            listed ? { state: 'ready', servers: listed.servers } : FAILED_TOOLS
          )
        )
        .catch(() => settle(key, FAILED_TOOLS));
    }
  }, [client, refreshes, scope, tools, toolsKey, wantedKey]);

  const refresh = React.useCallback(async () => {
    setRefreshes((count) => count + 1);
    // A failed read keeps the last list and resolves all the same.
    await mutate();
  }, [mutate]);
  useConnectionAttentionChange(enabled, refresh);

  const readTools = React.useCallback(
    (name: string) => {
      const key = toolsKey(name);
      setAsked((prev) =>
        prev[key] === undefined ? { ...prev, [key]: name } : prev
      );
    },
    [toolsKey]
  );

  return React.useMemo((): EditorConnections => {
    if (!enabled) {
      return NO_CONNECTIONS;
    }
    if (!connections) {
      return error ? { state: 'failed', refresh } : LOADING;
    }
    return {
      state: 'ready',
      workspace: scope,
      dag,
      choicesRevision: dag === undefined ? undefined : choicesRevision,
      // A failed read keeps the list read before, with the error.
      readFailed: Boolean(error),
      list: connections.map((connection) => ({
        ...connection,
        tools: hasTools(connection)
          ? (tools[toolsKey(connection.name)] ?? UNREAD_TOOLS)
          : NO_TOOLS,
      })),
      refresh,
      readTools,
    };
  }, [
    choicesRevision,
    connections,
    dag,
    enabled,
    error,
    readTools,
    refresh,
    scope,
    tools,
    toolsKey,
  ]);
}
