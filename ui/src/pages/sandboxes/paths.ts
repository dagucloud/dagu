// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { useNavigate } from 'react-router-dom';
import type { components } from '@/api/v1/schema';
import { useNamespaces } from '@/contexts/NamespaceContext';
import { DELETED_NAMESPACE_PARAM, namespaceLink } from '@/lib/namespace';

type Sandbox = components['schemas']['Sandbox'];

export const SANDBOXES_PATH = '/sandboxes';

// The names of sandboxes (Spec 117, "The Field sandbox").
const SANDBOX_NAME = /^[a-z0-9][a-z0-9-]{0,62}$/;

/** Whether name is one that a sandbox can have. */
export function isSandboxName(name: string): boolean {
  return SANDBOX_NAME.test(name);
}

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
