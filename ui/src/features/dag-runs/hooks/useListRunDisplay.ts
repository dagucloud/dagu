// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Status, type components } from '@/api/v1/schema';
import { useRemoteNode } from '@/contexts/RemoteNodeContext';
import { useQuery } from '@/hooks/api';
import {
  runDisplayStatus,
  summaryDisplayStatus,
  type RunDisplayStatus,
} from '@/lib/runDisplayStatus';

/**
 * How often a running run of a service DAG reads its steps again, in ms: a
 * step that fails leaves the run Running, so only a new read shows it.
 */
const RUNNING_REFRESH_MS = 60_000;

/**
 * How long a list reuses the list of service DAGs, in ms: a row that mounts
 * later reads it again once this time has passed.
 */
const SERVICE_LIST_TTL_MS = 5 * 60_000;

/**
 * The status that a list prints for a run. The summary of a run has no steps,
 * but it has what a running run waits for, which comes before Healthy. A
 * running run that does not wait can be "Healthy" only when its workflow is a
 * service DAG (restart_policy), so the hook reads the list of service DAGs
 * first (one request shared by all the rows of every list). Only a run of
 * such a workflow reads its details (once, and again every minute while it
 * runs): runDisplayStatus then decides, with the failed steps in view. Until
 * the details are there, and for every run that is not running, the API
 * status stands. A definition edited after the run started can hide a
 * continuous step of that run until it ends.
 */
export function useListRunDisplay(
  name: string,
  dagRunId: string | undefined,
  status: Status | undefined,
  waitingFor?: components['schemas']['StepWait']
): RunDisplayStatus | undefined {
  const remoteNode = useRemoteNode();
  const running = status === Status.Running && !!dagRunId && !waitingFor;
  const services = useQuery(
    '/service-dags',
    running ? { params: { query: { remoteNode } } } : null,
    {
      revalidateOnFocus: false,
      revalidateOnReconnect: false,
      shouldRetryOnError: false,
      dedupingInterval: SERVICE_LIST_TTL_MS,
    }
  );
  const service = (services.data?.dags ?? []).some((dag) => dag.name === name);
  const enabled = running && service;
  const { data } = useQuery(
    '/dag-runs/{name}/{dagRunId}',
    enabled
      ? {
          params: {
            path: { name, dagRunId: dagRunId! },
            query: { remoteNode },
          },
        }
      : null,
    {
      revalidateOnFocus: false,
      refreshInterval: RUNNING_REFRESH_MS,
    }
  );
  if (status === undefined) return undefined;
  const details = data?.dagRunDetails;
  // Without the details a failed step cannot show: the API status stands.
  // The wait is that of the summary, as cached details can be older.
  return details && details.dagRunId === dagRunId
    ? runDisplayStatus({ ...details, waitingFor }, { service })
    : summaryDisplayStatus({ status, waitingFor }, { service: false });
}
