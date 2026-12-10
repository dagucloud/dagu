// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { defineConfig, devices } from '@playwright/test';
import path from 'node:path';
import { stackEnv, workerCount } from './e2e/helpers/stacks';

const repoRoot = path.resolve(__dirname, '..');
const fullyParallel = process.env.PLAYWRIGHT_FULLY_PARALLEL === 'true';
// DAGU_E2E_WEBKIT=true adds the webkit project. A run without it, such as
// the E2E job of ci.yaml, needs Chromium alone.
const webkit = process.env.DAGU_E2E_WEBKIT === 'true';

export default defineConfig({
  testDir: './e2e',
  fullyParallel,
  forbidOnly: Boolean(process.env.CI),
  retries: process.env.CI ? 1 : 0,
  // Each worker runs on its own stack below, so the count comes from
  // DAGU_E2E_WORKERS: a larger --workers leaves a worker without a stack.
  workers: workerCount,
  timeout: 90_000,
  reporter: [
    ['list'],
    ['html', { open: 'never', outputFolder: 'playwright-report' }],
  ],
  // The base URL and the storage state of a test come from the stack of its
  // worker; see e2e/helpers/test.ts.
  use: {
    // Recording every test costs the CPU that the parallel workers share, so
    // CI records a trace and a video only when it retries a failed test.
    trace: process.env.CI ? 'on-first-retry' : 'retain-on-failure',
    screenshot: 'only-on-failure',
    video: process.env.CI ? 'on-first-retry' : 'retain-on-failure',
  },
  // A test tagged for one layout runs only in its project, so it does not
  // count as skipped in the other project's share of a shard.
  projects: [
    {
      name: 'chromium',
      grepInvert: /@phone/,
      use: {
        ...devices['Desktop Chrome'],
        browserName: 'chromium',
        viewport: { width: 1440, height: 900 },
      },
    },
    {
      name: 'workspace-mobile',
      testDir: './e2e/workspace',
      grepInvert: /@desktop/,
      use: {
        ...devices['Desktop Chrome'],
        browserName: 'chromium',
        viewport: { width: 390, height: 844 },
      },
    },
    // The main flows, tagged @webkit, in WebKit: the engine of the Dagu
    // Desktop window on macOS and Linux.
    ...(webkit
      ? [
          {
            name: 'webkit',
            grep: /@webkit/,
            use: {
              ...devices['Desktop Safari'],
              browserName: 'webkit' as const,
              viewport: { width: 1440, height: 900 },
            },
          },
        ]
      : []),
  ],
  webServer: Array.from({ length: workerCount }, (_, index) => {
    const env = stackEnv(index);
    return {
      command: './scripts/e2e/start-stack.sh',
      cwd: repoRoot,
      // The remote server starts last, so its health means that the whole
      // stack is up and its workers are registered.
      url: `http://127.0.0.1:${env.DAGU_E2E_REMOTE_SERVER_PORT}/api/v1/health`,
      timeout: 90_000,
      // Allow six sequential 10-second service shutdowns plus cleanup overhead.
      gracefulShutdown: { signal: 'SIGTERM', timeout: 90_000 },
      reuseExistingServer: false,
      stdout: 'pipe',
      stderr: 'pipe',
      env: { ...process.env, ...env },
    };
  }),
});
