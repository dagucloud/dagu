// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { components } from '@/api/v1/schema';

/** A built-in CLI as GET /cli-providers lists it. */
export type CliProvider = components['schemas']['CliProvider'];

/**
 * The built-in CLI that provider names, as the loader trims it, or
 * undefined for a value that names none or while the list is unknown.
 */
export function findCliProvider(
  providers: readonly CliProvider[] | undefined,
  provider: unknown
): CliProvider | undefined {
  if (typeof provider !== 'string') return undefined;
  const name = provider.trim();
  return providers?.find((cli) => cli.name === name);
}
