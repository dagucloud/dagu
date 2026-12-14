// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useMemo } from 'react';
import { PathsDagsGetParametersQuerySort } from '@/api/v1/schema';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useQuery } from '@/hooks/api';
import { whenEnabled } from '@/hooks/queryUtils';
import { useDebouncedValue } from '@/hooks/useDebouncedValue';

/** The most DAGs that one read of the list gives (the API maximum). */
export const DAG_CATALOG_SIZE = 100;

const SEARCH_DELAY_MS = 250;

const QUERY_OPTIONS = { keepPreviousData: true } as const;

/** A DAG of the DAGs directory, as a pick of a DAG tool shows it. */
export interface DagCatalogItem {
  /** The name that a step uses to name the DAG: its file name. */
  name: string;
  /** The name that the DAG declares. */
  title: string;
  /** The description of the DAG, or empty. */
  description: string;
}

export interface DagCatalog {
  state: 'loading' | 'ready' | 'failed';
  /** The DAGs whose names match the search, as the server last listed them. */
  dags: DagCatalogItem[];
  /** Whether the server has more DAGs that match than the list holds. */
  truncated: boolean;
}

/**
 * The DAGs of the DAGs directory whose names match search, read while
 * enabled. The server filters the list, so a directory with more DAGs
 * than one read gives is searched too.
 */
export function useDagCatalog(enabled: boolean, search: string): DagCatalog {
  const remoteNode = useRemoteNode();
  const needle = useDebouncedValue(search.trim(), SEARCH_DELAY_MS);
  const { data, error, isLoading } = useQuery(
    '/dags',
    whenEnabled(enabled, {
      params: {
        query: {
          remoteNode,
          perPage: DAG_CATALOG_SIZE,
          // A sort by run reads the runs of every match before the page.
          sort: PathsDagsGetParametersQuerySort.name,
          ...(needle ? { name: needle } : {}),
        },
      },
    }),
    QUERY_OPTIONS
  );
  const dags = useMemo(
    () =>
      (data?.dags ?? []).map((file) => ({
        name: file.fileName,
        title: file.dag.name,
        description: file.dag.description?.trim() ?? '',
      })),
    [data?.dags]
  );
  // The error of the current read wins over the list of an earlier one.
  if (error && !isLoading) {
    return { state: 'failed', dags: [], truncated: false };
  }
  return {
    state: data ? 'ready' : 'loading',
    dags,
    truncated: data?.pagination.hasNextPage ?? false,
  };
}
