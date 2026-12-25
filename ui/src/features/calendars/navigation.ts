// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { NAMESPACE_PARAM } from '@/lib/namespace';

/** The page of a calendar on remoteNode. */
export function calendarPath(name: string, remoteNode: string): string {
  return withQuery(`/calendars/${encodeURIComponent(name)}`, { remoteNode });
}

/** The calendar list of remoteNode. */
export function calendarsPath(remoteNode: string): string {
  return withQuery('/calendars', { remoteNode });
}

/**
 * The page of a DAG on remoteNode, opened in the DAG's namespace or
 * workspace.
 */
export function dagPath(
  fileName: string,
  remoteNode: string,
  { workspace, namespace }: { workspace?: string; namespace?: string } = {}
): string {
  return withQuery(`/dags/${encodeURIComponent(fileName)}`, {
    remoteNode,
    workspace,
    namespace,
  });
}

function withQuery(
  path: string,
  {
    remoteNode,
    workspace,
    namespace,
  }: { remoteNode: string; workspace?: string; namespace?: string }
): string {
  // The node is named even when local, as the app bar may pick another.
  const params = new URLSearchParams({ remoteNode });
  if (workspace) {
    params.set('workspace', workspace);
  }
  if (namespace) {
    params.set(NAMESPACE_PARAM, namespace);
  }
  const query = params.toString();
  return query ? `${path}?${query}` : path;
}
