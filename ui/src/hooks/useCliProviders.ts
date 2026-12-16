// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useQuery } from '@/hooks/api';
import { PREFETCH_OPTIONS } from '@/hooks/queryUtils';
import type { CliProvider } from '@/lib/cliProviders';

// The list belongs to the build of the server that serves the page and its
// DAG schema, whichever node the page shows.
const QUERY = { params: { query: { remoteNode: 'local' } } };

/**
 * Returns the built-in CLIs of the server (GET /cli-providers), or
 * undefined until they arrive. The list is fixed for the build of the
 * server, so the page reads it once and never again.
 */
export function useCliProviders(): CliProvider[] | undefined {
  const { data } = useQuery('/cli-providers', QUERY, PREFETCH_OPTIONS);
  return data?.providers;
}
