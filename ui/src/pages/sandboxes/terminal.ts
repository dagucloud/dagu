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

/** The terminal page with a shell in the sandbox of target. */
export function sandboxTerminalPath(target: SandboxTerminal): string {
  return `/terminal?${sandboxTerminalQuery(target).toString()}`;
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
