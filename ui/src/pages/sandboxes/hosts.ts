// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { components } from '@/api/v1/schema';
import { useQuery } from '@/hooks/api';
import { getQueryErrorCode, readFailure } from '@/lib/queryErrors';

export type SandboxHost = components['schemas']['SandboxHost'];

// The code of the error of a request to the sandboxes of a worker that the
// worker did not take in time, so that it did nothing.
const NO_ANSWER = 'timeout';
// The code of the error of a request that the worker took and whose answer
// was lost, so that what it did is unknown.
const ANSWER_LOST = 'bad_gateway';
// The statuses of a request to the sandboxes of a worker that the worker
// never got: no worker of the host is connected, the call failed before it
// reached one, or none took it in time.
const NOT_TAKEN_STATUSES = [503, 504];

/**
 * The options of a read of the hosts, or of the host of a worker, whose
 * failure the page shows: a person retries it.
 */
export const WORKER_HOST_READ = {
  shouldRetryOnError: false,
  onError: () => undefined,
} as const;

/**
 * Returns the hosts of the sandboxes of remoteNode, the server's first, as
 * read once when the page opens and at reload. It is empty until the node
 * answers, and when the node lists no hosts, as one of an older release.
 * error says why the hosts of some workers, or all hosts, are missing.
 */
export function useSandboxHosts(remoteNode: string): {
  hosts: SandboxHost[];
  loading: boolean;
  error: unknown;
  reload: () => Promise<unknown>;
} {
  const { data, error, mutate } = useQuery(
    '/sandboxes/hosts',
    { params: { query: { remoteNode } } },
    WORKER_HOST_READ
  );
  const workersError = data?.workersError;
  return {
    hosts: data?.hosts ?? [],
    loading: !data && !error,
    error: readFailure(error) ?? (workersError && { message: workersError }),
    reload: () => mutate(),
  };
}

/** The hosts of workers of hosts, without the server's. */
export function workerHosts(hosts: SandboxHost[]): SandboxHost[] {
  return hosts.filter((host) => !host.server);
}

/**
 * The host whose ID is id among hosts, as a page names it: the server's for
 * an empty id.
 */
export function hostOf(
  hosts: SandboxHost[],
  id: string
): SandboxHost | undefined {
  return hosts.find((host) =>
    id ? !host.server && host.id === id : host.server
  );
}

/**
 * The host of a worker whose ID is id, which no worker reports: its workers
 * were removed, or have not sent a heartbeat since the coordinator started.
 */
export function goneHost(id: string): SandboxHost {
  return { id, name: id, server: false, connected: false, workers: [] };
}

/** The ID by which a page names host: empty for the server's. */
export function hostID(host: SandboxHost): string {
  return host.server ? '' : host.id;
}

/** Whether a sandbox can be made on host now. */
export function canMakeOn(host: SandboxHost): boolean {
  return host.server || (host.connected && host.ready === true);
}

/**
 * The host where a new sandbox goes unless the person picks another: the
 * server's when it can run one, or else the first host of a worker that
 * can.
 */
export function defaultHost(
  hosts: SandboxHost[],
  serverReady: boolean
): string {
  if (serverReady) return '';
  const worker = workerHosts(hosts).find(canMakeOn);
  return worker ? worker.id : '';
}

/** Whether error tells that the worker of a host did not answer in time. */
export function isNoAnswer(error: unknown): boolean {
  return getQueryErrorCode(error) === NO_ANSWER;
}

/** Whether error tells that the answer of the worker of a host was lost. */
export function isAnswerLost(error: unknown): boolean {
  return getQueryErrorCode(error) === ANSWER_LOST;
}

/**
 * Whether the status of a failed request to the host of a worker tells that
 * no worker got it, so that nothing changed on the host.
 */
export function isNotTaken(status: number): boolean {
  return NOT_TAKEN_STATUSES.includes(status);
}
