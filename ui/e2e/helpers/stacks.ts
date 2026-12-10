// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import path from 'node:path';

// Each Playwright worker runs its tests against a Dagu stack of its own, so a
// test that stops a service or counts runs sees only the work of its worker.
// The Playwright config starts one stack per worker; a worker finds its stack
// by its parallel index. DAGU_E2E_STATE_DIR holds one directory per stack,
// and the DAGU_E2E_*_PORT variables set the ports of the first stack.

const repoRoot = path.resolve(__dirname, '../../..');
const stateRoot =
  process.env.DAGU_E2E_STATE_DIR ??
  path.resolve(repoRoot, 'ui/test-results/e2e-stack');
const binPath =
  process.env.DAGU_E2E_BIN ?? path.resolve(repoRoot, '.local/bin/dagu-e2e');

// The ports of a stack are this far from those of the stack before it.
const portStride = 10;

/** The number of Playwright workers, which is also the number of stacks. */
export const workerCount = Number(
  process.env.DAGU_E2E_WORKERS ?? (process.env.CI ? 3 : 1)
);

/** Returns the environment that scripts/e2e/start-stack.sh reads for a stack. */
export function stackEnv(index: number) {
  return {
    DAGU_E2E_STATE_DIR: path.join(stateRoot, `stack-${index}`),
    DAGU_E2E_BIN: binPath,
    DAGU_E2E_SERVER_PORT: stackPort('DAGU_E2E_SERVER_PORT', 32180, index),
    DAGU_E2E_COORDINATOR_PORT: stackPort(
      'DAGU_E2E_COORDINATOR_PORT',
      32181,
      index
    ),
    DAGU_E2E_REMOTE_SERVER_PORT: stackPort(
      'DAGU_E2E_REMOTE_SERVER_PORT',
      32182,
      index
    ),
  };
}

/** Returns the index of the stack of the calling worker process. */
export function workerStackIndex(): number {
  return Number(process.env.TEST_PARALLEL_INDEX ?? 0);
}

function stackPort(name: string, firstPort: number, index: number): string {
  return String(Number(process.env[name] ?? firstPort) + index * portStride);
}
