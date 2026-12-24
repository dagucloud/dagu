// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { NAMESPACE_PARAM } from '@/lib/namespace';

/**
 * The query parameters of the terminal page, and of its WebSocket, that run
 * the shell in a named sandbox: its name, and the image to make it from if
 * there is none. The namespace goes in NAMESPACE_PARAM.
 */
export const SANDBOX_PARAM = 'sandbox';
export const SANDBOX_IMAGE_PARAM = 'image';

/** A named sandbox that a terminal opens a shell in. */
export type SandboxTerminal = {
  name: string;
  /** Empty while namespaces are off. */
  namespace: string;
  /** Empty for the image of the sandbox, or the default one. */
  image?: string;
};

/** The query that the terminal page and its WebSocket take for target. */
export function sandboxTerminalQuery(target: SandboxTerminal): URLSearchParams {
  const query = new URLSearchParams({ [SANDBOX_PARAM]: target.name });
  if (target.namespace) query.set(NAMESPACE_PARAM, target.namespace);
  if (target.image) query.set(SANDBOX_IMAGE_PARAM, target.image);
  return query;
}

/**
 * The state of a navigation to the terminal page from a page of Dagu where
 * the person chose the sandbox, with the query of that sandbox. The terminal
 * page connects to it at once. A link from elsewhere has no state, and the
 * page asks first, since the terminal can make the sandbox from any image.
 */
type SandboxTerminalState = { confirmedSandbox: string };

/**
 * The link to the terminal page with a shell in the sandbox of target, for a
 * page of Dagu where the person chose it.
 */
export function sandboxTerminalLink(target: SandboxTerminal): {
  to: string;
  state: SandboxTerminalState;
} {
  const query = sandboxTerminalQuery(target).toString();
  return { to: `/terminal?${query}`, state: { confirmedSandbox: query } };
}

/**
 * The query of the sandbox that the person chose before the navigation with
 * state to the terminal page, or null.
 */
export function confirmedSandboxQuery(state: unknown): string | null {
  if (
    typeof state === 'object' &&
    state !== null &&
    'confirmedSandbox' in state &&
    typeof state.confirmedSandbox === 'string'
  ) {
    return state.confirmedSandbox;
  }
  return null;
}

/** The sandbox that the query of the terminal page names, or null. */
export function sandboxTerminalOf(
  query: URLSearchParams
): SandboxTerminal | null {
  const name = query.get(SANDBOX_PARAM);
  if (!name) return null;
  return {
    name,
    namespace: query.get(NAMESPACE_PARAM) ?? '',
    image: query.get(SANDBOX_IMAGE_PARAM) ?? undefined,
  };
}
