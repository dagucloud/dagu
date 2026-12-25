// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { components } from '@/api/v1/schema';
import { DELETED_NAMESPACE_PARAM, namespaceLink } from '@/lib/namespace';

type Sandbox = components['schemas']['Sandbox'];

export const SANDBOXES_PATH = '/sandboxes';

/** The named sandbox that a page shows. */
export type SandboxTarget = {
  name: string;
  /** The namespace that exists; empty while namespaces are off. */
  namespace: string;
  /** The ID of the namespace when it no longer exists; empty otherwise. */
  deletedNamespaceId: string;
};

/**
 * The page of the sandbox of target. Its address names the namespace, so
 * that it never opens the sandbox of the same name in another one.
 */
export function sandboxPath(target: SandboxTarget): string {
  const path = `${SANDBOXES_PATH}/${encodeURIComponent(target.name)}`;
  if (target.deletedNamespaceId) {
    const query = new URLSearchParams({
      [DELETED_NAMESPACE_PARAM]: target.deletedNamespaceId,
    });
    return `${path}?${query}`;
  }
  return namespaceLink(path, target.namespace);
}

/** The target of the page of sandbox, as the list of the API names it. */
export function targetOf(
  sandbox: Sandbox,
  namespacesOn: boolean
): SandboxTarget {
  return {
    name: sandbox.name,
    namespace: namespacesOn ? sandbox.namespace : '',
    deletedNamespaceId: sandbox.deletedNamespaceId ?? '',
  };
}

/** Whether sandbox, of the list of the API, is the one of target. */
export function isSandboxOf(sandbox: Sandbox, target: SandboxTarget): boolean {
  if (sandbox.name !== target.name) return false;
  if (target.deletedNamespaceId) {
    return sandbox.deletedNamespaceId === target.deletedNamespaceId;
  }
  return (
    !sandbox.deletedNamespaceId &&
    (!target.namespace ||
      sandbox.namespace.toLowerCase() === target.namespace.toLowerCase())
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
