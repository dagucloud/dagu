// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { components } from '@/api/v1/schema';

type OutputValue = components['schemas']['StepOutputValue'];

const LINK_PROTOCOLS = new Set(['http:', 'https:']);

/**
 * The address to open for an output the server marked as a link. The server
 * decides which values qualify; the protocol is checked again so that a link
 * can only open a web page.
 */
export function stepOutputHref(output: OutputValue): string | undefined {
  if (!output.link) return undefined;
  try {
    const url = new URL(output.value);
    return LINK_PROTOCOLS.has(url.protocol) ? url.href : undefined;
  } catch {
    return undefined;
  }
}
