// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { components } from '@/api/v1/schema';
import { useQuery } from '@/hooks/api';
import { getQueryErrorCode } from '@/lib/queryErrors';

export type SandboxHost = components['schemas']['SandboxHost'];

// The code of the error of a request to the sandboxes of a worker that the
// worker did not take in time, so that it did nothing.
const NO_ANSWER = 'timeout';
// The code of the error of a request that the worker took and whose answer
// was lost, so that what it did is unknown.
const ANSWER_LOST = 'bad_gateway';

/** A query that never retries by itself: a person retries it. */
const NO_RETRY = { shouldRetryOnError: false } as const;

/**
 * The options of a read of the host of a worker, whose failure the page
 * shows in place of what it reads: a person retries it.
 */
export const WORKER_HOST_READ = {
  ...NO_RETRY,
  onError: () => undefined,
} as const;

/**
 * Returns the hosts of the sandboxes of remoteNode, the server's first, as
 * read once when the page opens and at reload. It is empty until the node
 * answers, and when the node lists no hosts, as one of an older release.
 */
export function useSandboxHosts(remoteNode: string): {
  hosts: SandboxHost[];
  loading: boolean;
  reload: () => Promise<unknown>;
} {
  const { data, error, mutate } = useQuery(
    '/sandboxes/hosts',
    { params: { query: { remoteNode } } },
    NO_RETRY
  );
  return {
    hosts: data?.hosts ?? [],
    loading: !data && !error,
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
