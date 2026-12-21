// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { components } from '@/api/v1/schema';
import { takesProject } from '@/api/v1/projectOperations';

export type Project = components['schemas']['Namespace'];

/** The query parameter that names the project of a page link. */
export const PROJECT_PARAM = 'project';
/** The query parameter that names the namespace of an API request. */
export const NAMESPACE_PARAM = 'namespace';
export const DEFAULT_PROJECT_NAME = 'default';
const PROJECT_STORAGE_KEY = 'dagu-selected-project';

type RequestInit = {
  params?: { query?: Record<string, unknown> | object };
} & object;

/**
 * Returns init with project in its query when the operation of method and
 * path takes project and init names none. A query whose project is null
 * asks for no project; the client leaves null out of the URL. A null init,
 * which skips a query, stays null.
 */
export function withProject<Init>(
  method: string,
  path: string,
  init: Init,
  project: string
): Init {
  if (!project || init === null || !takesProject(method, path)) {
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
      query: { ...query, [NAMESPACE_PARAM]: project },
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

/** The projects a selector offers: those not being deleted. */
export function selectableProjects(projects: Project[]): Project[] {
  return projects.filter((project) => project.state !== 'deleting');
}

/** Finds the project called name, without regard to case as the API does. */
export function findProject(
  projects: Project[],
  name: string | null | undefined
): Project | undefined {
  const wanted = name?.trim().toLowerCase();
  if (!wanted) return undefined;
  return projects.find((project) => project.name.toLowerCase() === wanted);
}

export function getStoredProject(): string {
  try {
    return localStorage.getItem(PROJECT_STORAGE_KEY)?.trim() ?? '';
  } catch {
    return '';
  }
}

export function persistProject(name: string): void {
  try {
    localStorage.setItem(PROJECT_STORAGE_KEY, name);
  } catch {
    // The selection lasts for this page when the browser refuses storage.
  }
}

// A page of one resource of a project: a workflow and its runs, a run, a
// backfill, a queue, a wiki page, a connection, a skill, or a saved view.
// The router matches paths without regard to case.
const PROJECT_RESOURCE_PAGE =
  /^\/(dags|dag-runs|backfills|queues|wiki|connections|skills|views)\/[^/]/i;

// The list page of each kind of resource page.
const RESOURCE_LISTS: Record<string, string> = {
  dags: '/dags',
  'dag-runs': '/dag-runs',
  backfills: '/dag-runs',
  queues: '/queues',
  wiki: '/wiki',
  connections: '/connections',
  skills: '/skills',
  // A saved view opens from the overview.
  views: '/',
};

// A list page that shows one saved view with ?view=<id>, or all of its items
// with ?view=all.
const SAVED_VIEW_LIST_PAGE = /^\/(dags|dag-runs|artifacts)\/?$/i;
const ALL_ITEMS_VIEW = 'all';

/**
 * Whether the page at pathname and search shows one resource of a project,
 * so that its address names the project. A list page that shows a saved
 * view does: the view is its project's.
 */
export function showsProjectResource(
  pathname: string,
  search: string
): boolean {
  if (PROJECT_RESOURCE_PAGE.test(pathname)) return true;
  if (!SAVED_VIEW_LIST_PAGE.test(pathname)) return false;
  const view = new URLSearchParams(search).get('view')?.trim() ?? '';
  return view !== '' && view !== ALL_ITEMS_VIEW;
}

/**
 * The list page of the kind of resource that the page at pathname shows, or
 * '' when it shows no resource of a project.
 */
export function projectResourceList(pathname: string): string {
  const kind = PROJECT_RESOURCE_PAGE.exec(pathname)?.[1]?.toLowerCase();
  return kind ? (RESOURCE_LISTS[kind] ?? '') : '';
}

/**
 * Returns the URL of a page with ?project= naming project, so that the link
 * opens the page in that project. An empty project leaves it as it is.
 */
export function projectLink(url: string, project: string): string {
  if (!project) return url;
  const [path, query = ''] = url.split('?', 2) as [string, string?];
  const params = new URLSearchParams(query);
  params.set(PROJECT_PARAM, project);
  return `${path}?${params.toString()}`;
}
