// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { components } from '@/api/v1/schema';
import { takesNamespace } from '@/api/v1/namespaceOperations';
import {
  readMigratedLocalStorage,
  writeLocalStorage,
} from '@/lib/local-storage-migration';

export type Namespace = components['schemas']['Namespace'];

/** The query parameter that names the namespace of a request or a link. */
export const NAMESPACE_PARAM = 'namespace';
// The parameter that names it in links of releases with projects.
const LEGACY_NAMESPACE_PARAM = 'project';
export const DEFAULT_NAMESPACE_NAME = 'default';
const NAMESPACE_STORAGE_KEY = 'dagu-selected-namespace';
const LEGACY_NAMESPACE_STORAGE_KEY = 'dagu-selected-project';

type RequestInit = {
  params?: { query?: Record<string, unknown> | object };
} & object;

/**
 * Returns init with namespace in its query when the operation of method and
 * path takes namespace and init names none. A query whose namespace is null
 * asks for no namespace; the client leaves null out of the URL. A null init,
 * which skips a query, stays null.
 */
export function withNamespace<Init>(
  method: string,
  path: string,
  init: Init,
  namespace: string
): Init {
  if (!namespace || init === null || !takesNamespace(method, path)) {
    return init;
  }
  const current = (init ?? {}) as RequestInit;
  const query = (current.params?.query ?? {}) as Record<string, unknown>;
  if (query[NAMESPACE_PARAM] !== undefined) {
    return init;
  }
  return {
    ...current,
    params: {
      ...current.params,
      query: { ...query, [NAMESPACE_PARAM]: namespace },
    },
  } as Init;
}

/**
 * The namespaces that a namespace list or migration report of the API names.
 * A remote node of a release with projects names them projects.
 */
export function namespacesOf<T>(data: { namespaces?: T[] } | undefined): T[] {
  return (
    data?.namespaces ?? (data as { projects?: T[] } | undefined)?.projects ?? []
  );
}

/**
 * The namespace of a run or task of the API. A remote node of a release with
 * projects names it project.
 */
export function namespaceOf(item: { namespace?: string }): string | undefined {
  return item.namespace ?? (item as { project?: string }).project;
}

/** The namespaces a selector offers: those not being deleted. */
export function selectableNamespaces(namespaces: Namespace[]): Namespace[] {
  return namespaces.filter((namespace) => namespace.state !== 'deleting');
}

/** Finds the namespace called name, without regard to case as the API does. */
export function findNamespace(
  namespaces: Namespace[],
  name: string | null | undefined
): Namespace | undefined {
  const wanted = name?.trim().toLowerCase();
  if (!wanted) return undefined;
  return namespaces.find(
    (namespace) => namespace.name.toLowerCase() === wanted
  );
}

/**
 * The namespace that the query of a page link names, or null when it names
 * none. Links of releases with projects name it project.
 */
export function linkedNamespace(params: URLSearchParams): string | null {
  return params.get(NAMESPACE_PARAM) ?? params.get(LEGACY_NAMESPACE_PARAM);
}

export function getStoredNamespace(): string {
  return (
    readMigratedLocalStorage(
      NAMESPACE_STORAGE_KEY,
      LEGACY_NAMESPACE_STORAGE_KEY
    )?.trim() ?? ''
  );
}

export function persistNamespace(name: string): void {
  // The selection lasts for this page when the browser refuses storage.
  writeLocalStorage(NAMESPACE_STORAGE_KEY, name);
}

// A page of one resource of a namespace: a workflow and its runs, a run, a
// backfill, a queue, a wiki page, a connection, a skill, a sandbox, or a
// saved view. The router matches paths without regard to case.
const NAMESPACE_RESOURCE_PAGE =
  /^\/(dags|dag-runs|backfills|queues|wiki|connections|skills|sandboxes|views)\/[^/]/i;

/**
 * The query parameter of the page of a resource that a namespace delete
 * left, such as a sandbox, which names that namespace by its ID: a namespace
 * created again may have its name.
 */
export const DELETED_NAMESPACE_PARAM = 'deletedNamespace';

/**
 * The query parameter of the page of a sandbox of the host of a worker in a
 * namespace that only the namespace registry of that host holds, which names
 * that namespace by its ID.
 */
export const HOST_NAMESPACE_PARAM = 'hostNamespace';

// The list page of each kind of resource page.
const RESOURCE_LISTS: Record<string, string> = {
  dags: '/dags',
  'dag-runs': '/dag-runs',
  backfills: '/dag-runs',
  queues: '/queues',
  wiki: '/wiki',
  connections: '/connections',
  skills: '/skills',
  sandboxes: '/sandboxes',
  // A saved view opens from the overview.
  views: '/',
};

// A list page that shows one saved view with ?view=<id>, or all of its items
// with ?view=all.
const SAVED_VIEW_LIST_PAGE = /^\/(dags|dag-runs|artifacts)\/?$/i;
const ALL_ITEMS_VIEW = 'all';

/**
 * Whether the page at pathname and search shows one resource of a namespace,
 * so that its address names the namespace. A list page that shows a saved
 * view does: the view is its namespace's. A page of a resource of a deleted
 * namespace, or of one that only the host of a worker holds, does not.
 */
export function showsNamespaceResource(
  pathname: string,
  search: string
): boolean {
  const query = new URLSearchParams(search);
  if (NAMESPACE_RESOURCE_PAGE.test(pathname)) {
    return (
      !query.has(DELETED_NAMESPACE_PARAM) && !query.has(HOST_NAMESPACE_PARAM)
    );
  }
  if (!SAVED_VIEW_LIST_PAGE.test(pathname)) return false;
  const view = query.get('view')?.trim() ?? '';
  return view !== '' && view !== ALL_ITEMS_VIEW;
}

/**
 * The list page of the kind of resource that the page at pathname shows, or
 * '' when it shows no resource of a namespace.
 */
export function namespaceResourceList(pathname: string): string {
  const kind = NAMESPACE_RESOURCE_PAGE.exec(pathname)?.[1]?.toLowerCase();
  return kind ? (RESOURCE_LISTS[kind] ?? '') : '';
}

/**
 * Returns the URL of a page with ?namespace= naming namespace, so that the link
 * opens the page in that namespace. An empty namespace leaves it as it is.
 */
export function namespaceLink(url: string, namespace: string): string {
  if (!namespace) return url;
  const [path, query = ''] = url.split('?', 2) as [string, string?];
  const params = new URLSearchParams(query);
  params.delete(LEGACY_NAMESPACE_PARAM);
  params.set(NAMESPACE_PARAM, namespace);
  return `${path}?${params.toString()}`;
}
