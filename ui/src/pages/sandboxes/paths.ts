// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { useNavigate } from 'react-router-dom';
import { SandboxState, type components } from '@/api/v1/schema';
import { useNamespaces } from '@/contexts/NamespaceContext';
import { useQuery } from '@/hooks/api';
import { usePageVisible } from '@/hooks/usePageVisible';
import {
  DELETED_NAMESPACE_PARAM,
  HOST_NAMESPACE_PARAM,
  namespaceLink,
} from '@/lib/namespace';
import type { WORKER_HOST_READ } from './hosts';

type Sandbox = components['schemas']['Sandbox'];

const SANDBOXES_PATH = '/sandboxes';

/**
 * The query parameter of the page of a sandbox of the host of a worker,
 * which names the host by its ID.
 */
export const SANDBOX_HOST_PARAM = 'host';

// The names of sandboxes (Spec 117, "The Field sandbox").
const SANDBOX_NAME = /^[a-z0-9][a-z0-9-]{0,62}$/;

/** Whether name is one that a sandbox can have. */
export function isSandboxName(name: string): boolean {
  return SANDBOX_NAME.test(name);
}

/** The named sandbox that a page shows. */
export type SandboxTarget = {
  /** The node on whose host, or on the host of whose worker, it is. */
  remoteNode: string;
  /** The ID of the host of a worker that has it; empty for the server's. */
  host: string;
  name: string;
  /** The namespace that exists; empty on a node that lists none. */
  namespace: string;
  /** The ID of the namespace when it no longer exists; empty otherwise. */
  deletedNamespaceId: string;
  /**
   * The ID of the namespace when only the registry of the host of the
   * worker holds it; empty otherwise.
   */
  hostNamespaceId: string;
};

/** The list of the sandboxes of remoteNode. */
export function sandboxesPath(remoteNode: string): string {
  return `${SANDBOXES_PATH}?${new URLSearchParams({ remoteNode })}`;
}

/**
 * The page of the sandbox of target. Its address names the node, the host,
 * and the namespace, so that it never opens the sandbox of the same name on
 * another node, on another host, or in another namespace. The node is named
 * even when local, as the app bar may pick another. The host is named by
 * the ID of its folder of sandboxes, which stays when its workers restart.
 */
export function sandboxPath(target: SandboxTarget): string {
  const path = `${SANDBOXES_PATH}/${encodeURIComponent(target.name)}`;
  const query = new URLSearchParams({ remoteNode: target.remoteNode });
  if (target.host) query.set(SANDBOX_HOST_PARAM, target.host);
  if (target.deletedNamespaceId) {
    query.set(DELETED_NAMESPACE_PARAM, target.deletedNamespaceId);
    return `${path}?${query}`;
  }
  if (target.hostNamespaceId) {
    query.set(HOST_NAMESPACE_PARAM, target.hostNamespaceId);
    return `${path}?${query}`;
  }
  return namespaceLink(`${path}?${query}`, target.namespace);
}

/**
 * The query of the requests for the sandboxes of host on remoteNode: the
 * host of the server for an empty host.
 */
export function sandboxesQuery(
  remoteNode: string,
  host: string
): { remoteNode: string; host?: string } {
  return host ? { remoteNode, host } : { remoteNode };
}

// How often a list of sandboxes is read again while one of them stops: a
// stop saves the files of the sandbox first, which can take minutes.
const STOPPING_READ_MS = 5000;

/**
 * Reads the sandboxes as useQuery does with init and config, and again
 * every few seconds while one of them stops and the tab is visible, until
 * none does. A read that fails keeps the last list, and the next read
 * follows as after one that succeeded.
 */
export function useSandboxes(
  init: { params: { query: { remoteNode: string; host?: string } } } | null,
  config?: typeof WORKER_HOST_READ
) {
  const list = useQuery('/sandboxes', init, config);
  const visible = usePageVisible();
  const stopping =
    list.data?.sandboxes.some(
      (sandbox) => sandbox.state === SandboxState.stopping
    ) ?? false;
  const { mutate } = list;
  // Not the refreshInterval of SWR, which reads nothing more once a read
  // failed until another read succeeds.
  React.useEffect(() => {
    if (!stopping || !visible) return;
    let timer: ReturnType<typeof setTimeout>;
    let live = true;
    const next = () => {
      timer = setTimeout(() => {
        void mutate().then(() => {
          if (live) next();
        });
      }, STOPPING_READ_MS);
    };
    next();
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [stopping, visible, mutate]);
  return list;
}

/**
 * The target of the page of sandbox, as the list of the sandboxes of host
 * on remoteNode names it.
 */
export function targetOf(
  sandbox: Sandbox,
  remoteNode: string,
  host: string,
  namespacesListed: boolean
): SandboxTarget {
  return {
    remoteNode,
    host,
    name: sandbox.name,
    namespace: namespacesListed ? sandbox.namespace : '',
    deletedNamespaceId: sandbox.deletedNamespaceId ?? '',
    hostNamespaceId: sandbox.hostNamespaceId ?? '',
  };
}

/**
 * Whether sandbox, of the list of the host of target, is the one of
 * target.
 */
export function isSandboxOf(sandbox: Sandbox, target: SandboxTarget): boolean {
  if (sandbox.name !== target.name) return false;
  if (target.deletedNamespaceId) {
    return sandbox.deletedNamespaceId === target.deletedNamespaceId;
  }
  if (target.hostNamespaceId) {
    return sandbox.hostNamespaceId === target.hostNamespaceId;
  }
  return (
    !sandbox.deletedNamespaceId &&
    !sandbox.hostNamespaceId &&
    (!target.namespace ||
      sandbox.namespace.toLowerCase() === target.namespace.toLowerCase())
  );
}

/**
 * The namespace of sandbox as the path of a stop or a deletion names it:
 * by its ID when the registry of the server does not hold it.
 */
export function pathNamespace(sandbox: Sandbox): string {
  return (
    sandbox.deletedNamespaceId ?? sandbox.hostNamespaceId ?? sandbox.namespace
  );
}

/**
 * The state of a navigation to the page of a sandbox that makes the sandbox
 * from image and opens its terminal. Only a page of Dagu where the person
 * asked for it sets it: a link from elsewhere has no state, so it never
 * makes a sandbox or opens a shell.
 */
type CreateState = { createSandbox: { image: string } };

export function createState(image: string): CreateState {
  return { createSandbox: { image } };
}

/**
 * Returns a function that opens the page of target, which makes the
 * sandbox from image and opens its terminal. The page opens in the
 * namespace of target from its first render: the routes mount a page anew
 * when the selected namespace changes, which would end the terminal that it
 * opened first and open a second one.
 */
export function useCreateSandbox(): (
  target: SandboxTarget,
  image: string
) => void {
  const navigate = useNavigate();
  const { selectNamespace } = useNamespaces();
  return React.useCallback(
    (target: SandboxTarget, image: string) => {
      if (target.namespace) selectNamespace(target.namespace);
      navigate(sandboxPath(target), { state: createState(image) });
    },
    [navigate, selectNamespace]
  );
}

/** The image of the create request in state, or null when it has none. */
export function createRequestOf(state: unknown): { image: string } | null {
  if (
    typeof state === 'object' &&
    state !== null &&
    'createSandbox' in state &&
    typeof state.createSandbox === 'object' &&
    state.createSandbox !== null &&
    'image' in state.createSandbox &&
    typeof state.createSandbox.image === 'string'
  ) {
    return { image: state.createSandbox.image };
  }
  return null;
}
