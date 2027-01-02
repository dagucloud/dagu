// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * What a page shows: the selected namespace, or the server, which is the same
 * whatever namespace is selected.
 */
export type PageScope = 'namespace' | 'server';

/** The scope of each page that the navigation lists, by its address. */
const PAGE_SCOPES = {
  '/': 'namespace',
  '/dags': 'namespace',
  '/dag-runs': 'namespace',
  '/queues': 'namespace',
  '/event-logs': 'namespace',
  '/artifacts': 'namespace',
  '/wiki': 'namespace',
  '/skills': 'namespace',
  '/files': 'namespace',
  '/base-config': 'namespace',
  '/profiles': 'namespace',
  '/connections': 'namespace',
  '/webhooks': 'namespace',
  '/notification-rules': 'namespace',
  '/nodes': 'namespace',

  '/system-status': 'server',
  '/terminal': 'server',
  '/screens': 'server',
  '/sandboxes': 'server',
  '/audit-logs': 'server',
  '/library': 'server',
  '/calendars': 'server',
  '/notification-channels': 'server',
  '/api-docs': 'server',
  '/access': 'server',
  '/users': 'server',
  '/api-keys': 'server',
  '/service-accounts': 'server',
  '/namespaces': 'server',
  '/remote-nodes': 'server',
  '/license': 'server',
  '/integrations': 'server',
} as const satisfies Record<string, PageScope>;

type PagePath = keyof typeof PAGE_SCOPES;

type PathOf<Scope extends PageScope> = {
  [Path in PagePath]: (typeof PAGE_SCOPES)[Path] extends Scope ? Path : never;
}[PagePath];

/** The address of a page of a scope, with or without a query. */
export type PageOf<Scope extends PageScope> =
  | PathOf<Scope>
  | `${PathOf<Scope>}?${string}`;

/**
 * Whether the page at pathname, or the list it belongs to, shows the server.
 * A page that the navigation does not list counts as one of the namespace.
 */
export function isServerPage(pathname: string): boolean {
  const root = `/${pathname.split('/')[1] ?? ''}`.toLowerCase();
  return (PAGE_SCOPES as Partial<Record<string, PageScope>>)[root] === 'server';
}
