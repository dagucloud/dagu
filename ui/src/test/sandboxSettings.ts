// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { SandboxHostSettingSourceKind, type components } from '@/api/v1/schema';

type HostSettings = components['schemas']['SandboxHostSettings'];

const GIB = 1024 ** 3;
const BUILT_IN = { kind: SandboxHostSettingSourceKind.default };

/**
 * A GET /sandboxes/settings answer for the tests: a host of 16 GiB whose
 * settings are all built-in defaults, with 4 GiB, 2 CPUs and 12 GiB in use,
 * and overrides on top.
 */
export function sandboxSettings(
  overrides: Partial<HostSettings> = {}
): HostSettings {
  return {
    maxMemory: {
      value: 8 * GIB,
      default: 8 * GIB,
      source: BUILT_IN,
      used: 4 * GIB,
      total: 16 * GIB,
    },
    maxCpus: { source: BUILT_IN, used: 2, total: 8 },
    maxDisk: {
      value: 60 * GIB,
      default: 60 * GIB,
      source: BUILT_IN,
      used: 12 * GIB,
      total: 500 * GIB,
    },
    keepUnused: { source: BUILT_IN },
    defaultImage: { value: 'node:26', default: 'node:26', source: BUILT_IN },
    defaultCpus: { value: 2, default: 2, source: BUILT_IN },
    defaultMemory: { value: 4 * GIB, default: 4 * GIB, source: BUILT_IN },
    defaultDisk: { value: 20 * GIB, default: 20 * GIB, source: BUILT_IN },
    ...overrides,
  };
}
