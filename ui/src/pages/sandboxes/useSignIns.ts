// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { components } from '@/api/v1/schema';
import { useQuery } from '@/hooks/api';
import { WORKER_HOST_READ } from './hosts';

export type SandboxSignIn = components['schemas']['SandboxSignIn'];

/**
 * The sign-in of an agent CLI that a person asked for: of cli, for
 * namespace on host of remoteNode.
 */
export type SignInTarget = {
  remoteNode: string;
  /** The ID of the host of a worker; empty for the server's. */
  host: string;
  /** The name of the host, where the page shows more than one. */
  hostName?: string;
  /** Empty on a node that lists no namespaces. */
  namespace: string;
  cli: string;
};

/**
 * Returns the sign-ins of the agent CLIs for namespace on host of
 * remoteNode, read when a component first asks, and again when one calls
 * mutate. Every reader of the same sign-ins shares one read. It reads
 * nothing while enabled is false.
 */
export function useSignIns(
  remoteNode: string,
  host: string,
  namespace: string,
  enabled = true
) {
  const query: { remoteNode: string; host?: string; namespace?: string } = {
    remoteNode,
  };
  if (host) query.host = host;
  if (namespace) query.namespace = namespace;
  return useQuery(
    '/sandboxes/sign-ins',
    enabled ? { params: { query } } : null,
    WORKER_HOST_READ
  );
}
