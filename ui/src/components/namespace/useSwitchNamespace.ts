// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { useLocation, useNavigate } from 'react-router-dom';
import { usePageLeaveGuard, useNamespaces } from '@/contexts/NamespaceContext';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useClient } from '@/hooks/api';
import {
  linkedNamespace,
  namespaceLink,
  showsNamespaceResource,
} from '@/lib/namespace';
import { isServerPage } from '@/lib/pageScope';
import { normalizeWikiPagePathFromURL } from '@/pages/wiki/lib/wiki-page-url';

type Client = ReturnType<typeof useClient>;

// Pages of one DAG, run, wiki page, queue, or connection. A switch keeps a
// DAG, wiki page, queue, or connection page when the other namespace has one of
// that name, and shows the list otherwise.
const DAG_PAGE = /^\/dags\/([^/]+)/;
const LOG_TABS = new Set(['log', 'dagRun-log']);
const WIKI_PAGE = /^\/wiki\/(.+)$/;
const QUEUE_PAGE = /^\/queues\/([^/]+)\/?$/;
const CONNECTION_PAGE = /^\/connections\/([^/]+)\/?$/;
const RUN_PAGE = /^\/(dag-runs\/[^/]+\/[^/]+|backfills\/[^/]+)/;
const VIEW_PAGE = /^\/views\/[^/]/;
// A page of the server that also shows the sign-ins of the namespace, or one
// sandbox of it.
const SANDBOX_PAGE = /^\/sandboxes(\/|$)/i;

function decoded(segment: string): string {
  try {
    return decodeURIComponent(segment);
  } catch {
    return segment;
  }
}

/**
 * Whether a read in the namespace finds what it asks for. Only a 404 says
 * that it does not: on any other failure the page stays and shows it.
 */
async function found(read: Promise<{ response: Response }>): Promise<boolean> {
  try {
    return (await read).response.status !== 404;
  } catch {
    return true;
  }
}

/**
 * The page of namespace that matches the page at pathname and search in the
 * namespace shown before. Its address names namespace where it names one: on a
 * page of one resource, and where a link named the namespace shown before,
 * which would otherwise select that namespace again.
 */
export async function equivalentPage(
  client: Client,
  remoteNode: string,
  namespace: string,
  pathname: string,
  search: string
): Promise<string> {
  const page = await matchingPage(
    client,
    remoteNode,
    namespace,
    pathname,
    search
  );
  const [path = '', query = ''] = page.split('?', 2);
  return showsNamespaceResource(path, query) ||
    linkedNamespace(new URLSearchParams(search)) !== null
    ? namespaceLink(page, namespace)
    : page;
}

async function matchingPage(
  client: Client,
  remoteNode: string,
  namespace: string,
  pathname: string,
  search: string
): Promise<string> {
  const dag = DAG_PAGE.exec(pathname);
  if (dag) {
    // A DAG page may read another node than the one of the sidebar.
    const pageNode = new URLSearchParams(search).get('remoteNode');
    const exists = await found(
      client.GET('/dags/{fileName}', {
        params: {
          path: { fileName: decoded(dag[1]!) },
          query: { remoteNode: pageNode || remoteNode, namespace },
        },
      })
    );
    if (!exists) return '/dags';
    // A log tab shows a run of the namespace shown before.
    const tab = pathname.slice(dag[0].length + 1);
    const page = LOG_TABS.has(tab) ? dag[0] : pathname;
    return pageNode
      ? `${page}?${new URLSearchParams({ remoteNode: pageNode })}`
      : page;
  }
  const wiki = WIKI_PAGE.exec(pathname);
  if (wiki) {
    const exists = await found(
      client.GET('/wiki/page', {
        params: {
          query: {
            remoteNode,
            namespace,
            path: normalizeWikiPagePathFromURL(decoded(wiki[1]!)),
          },
        },
      })
    );
    return exists ? pathname : '/wiki';
  }
  const queue = QUEUE_PAGE.exec(pathname);
  if (queue) {
    const exists = await found(
      client.GET('/queues/{name}', {
        params: {
          path: { name: decoded(queue[1]!) },
          query: { remoteNode, namespace },
        },
      })
    );
    return exists ? pathname : '/queues';
  }
  const connection = CONNECTION_PAGE.exec(pathname);
  if (connection) {
    const exists = await found(
      client.GET('/connections/{name}', {
        params: {
          path: { name: decoded(connection[1]!) },
          // The connections page reads the local server only.
          query: { remoteNode: 'local', namespace },
        },
      })
    );
    return exists ? pathname : '/connections';
  }
  if (RUN_PAGE.test(pathname)) {
    return '/dag-runs';
  }
  // A saved view's ID is its own namespace's, and the overview opens views.
  if (VIEW_PAGE.test(pathname)) {
    return '/';
  }
  // A page of the server would look as if nothing was switched.
  if (isServerPage(pathname) && !SANDBOX_PAGE.test(pathname)) {
    return '/';
  }
  return `${pathname}${search}`;
}

/**
 * Returns the function that selects a namespace and opens the page there
 * that matches the page shown.
 */
export function useSwitchNamespace(): (name: string) => void {
  const { namespace, selectNamespace } = useNamespaces();
  const location = useLocation();
  const navigate = useNavigate();
  const client = useClient();
  const remoteNode = useRemoteNode();
  const guardLeave = usePageLeaveGuard();
  // A later switch, or leaving the page, wins over a switch whose check is
  // still running.
  const attempt = React.useRef(0);
  React.useEffect(() => {
    attempt.current++;
  }, [location.pathname, location.search, remoteNode]);

  return React.useCallback(
    (name: string) => {
      if (name === namespace) return;
      const current = ++attempt.current;
      void equivalentPage(
        client,
        remoteNode,
        name,
        location.pathname,
        location.search
      ).then((page) => {
        if (current !== attempt.current) return;
        // The switch takes every page away, so a page with a draft asks
        // first, with the draft as it is once the check answers.
        guardLeave(() => {
          selectNamespace(name);
          navigate(page, {
            replace: page === `${location.pathname}${location.search}`,
          });
        });
      });
    },
    [
      client,
      guardLeave,
      location,
      navigate,
      namespace,
      remoteNode,
      selectNamespace,
    ]
  );
}
