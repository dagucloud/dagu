// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { expect, test } from '@playwright/test';
import { spawn, type ChildProcess } from 'node:child_process';
import { mkdir, mkdtemp, rm, utimes, writeFile } from 'node:fs/promises';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { stackEnv } from './helpers/stacks';

// A server whose data lists a v2 scheduler waits to migrate it, and gives a
// browser the page of the migration. It runs on a home of its own, since it
// migrates the data that it finds.
test.describe.configure({ mode: 'serial' });

let server: ChildProcess;
let home: string;
let entry: string;
let keepEntry: NodeJS.Timeout;
// A page below a namespace, under a base path, with a query and a fragment.
let address: string;

test.beforeAll(async () => {
  home = await mkdtemp(path.join(os.tmpdir(), 'dagu-migration-page-'));
  entry = path.join(home, 'data', 'service-registry', 'scheduler', 'v2.json');
  await mkdir(path.dirname(entry), { recursive: true });
  await writeFile(
    entry,
    JSON.stringify({
      id: 'v2',
      host: '<img src=x>old-host',
      port: 8090,
      pid: 1,
      status: 1,
      startedAt: '2026-01-01T00:00:00Z',
    })
  );
  // The registry drops an entry that is not renewed for 30 seconds.
  keepEntry = setInterval(() => {
    const now = new Date();
    utimes(entry, now, now).catch(() => {});
  }, 5_000);
  const port = await freePort();
  const env = Object.fromEntries(
    Object.entries(process.env).filter(([name]) => !name.startsWith('DAGU_'))
  );
  server = spawn(
    stackEnv(0).DAGU_E2E_BIN,
    ['server', '--host=127.0.0.1', `--port=${port}`],
    {
      env: {
        ...env,
        DAGU_HOME: home,
        DAGU_BASE_PATH: '/dagu',
        DAGU_AUTH_MODE: 'none',
      },
      stdio: 'ignore',
    }
  );
  const origin = `http://127.0.0.1:${port}`;
  address = `${origin}/dagu/namespaces/migration-report?from=upgrade#moves`;
  await expect
    .poll(
      async () =>
        (await fetch(`${origin}/dagu/api/v1/health`).catch(() => null))?.status,
      { timeout: 30_000 }
    )
    .toBe(200);
});

test.afterAll(async () => {
  clearInterval(keepEntry);
  if (server?.exitCode === null) {
    const exited = new Promise((resolve) => server.once('exit', resolve));
    server.kill();
    await exited;
  }
  await rm(home, { recursive: true, force: true });
});

test('names what the migration waits for as text', async ({ page }) => {
  await page.goto(address);
  await expect(page.getByRole('status')).toHaveText(
    'Waiting for Dagu v2 to stop'
  );
  await expect(page.locator('#detail')).toHaveText(
    /^Stop these Dagu v2 processes\./
  );
  await expect(page.getByRole('listitem')).toHaveText([
    'scheduler v2 on <img src=x>old-host',
  ]);
  await expect(page.locator('img')).toHaveCount(0);
});

test('follows the phases of the migration @webkit', async ({ page }) => {
  let migration: object = {};
  await page.route('**/api/v1/health', (route) =>
    route.fulfill({ json: { status: 'migrating', migration } })
  );
  const phases = [
    {
      migration: { phase: 'stopping-runs', waitingFor: ['etl:run-1'] },
      state: 'Cancelling active runs',
      detail: /You can retry them after the update\.$/,
      names: ['etl:run-1'],
    },
    {
      migration: { phase: 'waiting-for-runs', waitingFor: ['etl:run-1'] },
      state: 'Waiting for runs to finish',
      detail: /No run is cancelled\.$/,
      names: ['etl:run-1'],
    },
    {
      // Runs in a v2 namespace, which no process can cancel.
      migration: {
        phase: 'waiting-for-legacy-runs',
        waitingFor: ['etl:run-2'],
      },
      state: 'Waiting for runs to finish',
      detail: /No run is cancelled\.$/,
      names: ['etl:run-2'],
    },
    {
      migration: { phase: 'planning' },
      state: 'Planning the update',
      detail: /^Nothing to do\./,
      names: [],
    },
    {
      // A step that has planned no moves.
      migration: { phase: 'moving', moved: 0, total: 0 },
      state: 'Moving data',
      detail: /^Nothing to do\./,
      names: [],
    },
    {
      migration: { phase: 'moving', moved: 1234, total: 4000 },
      state: 'Moving data',
      detail: /^Nothing to do\./,
      names: [],
      moved: 'Items moved in this step: 1,234 of 4,000',
    },
    {
      migration: {
        phase: 'waiting-for-space',
        space: {
          path: '/srv/dagu/data',
          neededBytes: 12_400_000_000,
          freeBytes: 2_100_000_000,
        },
      },
      state: 'Waiting for disk space',
      detail: /^Free at least 10\.3\sGB on the disk of this folder\./,
      names: ['/srv/dagu/data'],
    },
  ];
  await page.goto(address);
  const count = page.locator('#count');
  for (const phase of phases) {
    migration = phase.migration;
    await expect(page.getByRole('status')).toHaveText(phase.state);
    await expect(page.locator('#detail')).toHaveText(phase.detail);
    await expect(page.getByRole('listitem')).toHaveText(phase.names);
    if (phase.moved) await expect(count).toHaveText(phase.moved);
    else await expect(count).toBeHidden();
  }
});

// The gate closes its listeners before the server opens its own, and a
// proxy answers meanwhile, or hides the health endpoint: no such answer
// ends the migration.
test('says when Dagu does not answer, and goes on asking', async ({ page }) => {
  const proxy = [
    { status: 502, contentType: 'text/html', body: '' },
    { status: 404, body: '404 page not found' },
    { status: 200, contentType: 'text/html', body: '<p>Maintenance</p>' },
    { status: 200, json: { status: 'unavailable' } },
  ];
  let asked = 0;
  let migrating = false;
  await page.route('**/api/v1/health', (route) =>
    migrating
      ? route.fulfill({
          json: { status: 'migrating', migration: { phase: 'planning' } },
        })
      : route.fulfill(proxy[asked++ % proxy.length])
  );
  let loads = 0;
  page.on('load', () => loads++);
  await page.clock.install();
  await page.goto(address);
  // A request starts only once the one before has been answered.
  await expect
    .poll(() => asked, { timeout: 10_000 })
    .toBeGreaterThan(proxy.length);
  const status = page.getByRole('status');
  await expect(status).toHaveText('Loading...');
  await page.clock.fastForward(15_000);
  await expect(status).toHaveText('No answer from Dagu');
  // A proxy that hides the endpoint leaves the reader a way into Dagu.
  const reload = page.getByRole('button', { name: 'Reload' });
  await expect(reload).toBeVisible();
  const safe = page.getByText('The update goes on without it.');
  await expect(safe).toBeHidden();
  expect(loads).toBe(1);

  migrating = true;
  await page.clock.fastForward(2_000);
  await expect(status).toHaveText('Planning the update');
  await expect(reload).toBeHidden();
  await expect(safe).toBeVisible();
});

// Health is Dagu's own from the first request, as after a migration that
// ends before the page asks, but the address still gets the page: it
// reloads once, then waits for a click and asks no more.
test('reloads once while the address still gets the page', async ({ page }) => {
  let asked = 0;
  await page.route('**/api/v1/health', (route) => {
    asked++;
    return route.fulfill({
      json: {
        status: 'healthy',
        version: '3.0.0',
        uptime: 1,
        timestamp: '2026-01-01T00:00:00Z',
      },
    });
  });
  let loads = 0;
  page.on('load', () => loads++);
  await page.clock.install();
  await page.goto(address);
  await expect(page.getByRole('status')).toHaveText('Dagu is ready');
  await page.clock.runFor(10_000);
  await expect(page.getByRole('button', { name: 'Reload' })).toBeVisible();
  expect(loads).toBe(2);
  expect(asked).toBe(2);
});

// The page has Simplified Chinese only, which Traditional is not.
for (const [locale, heading] of [
  ['zh-TW', 'Dagu is updating its data'],
  ['zh-CN', 'Dagu 正在更新数据'],
] as const) {
  test.describe(() => {
    test.use({ locale });

    test(`speaks to a browser in ${locale}`, async ({ page }) => {
      await page.goto(address);
      await expect(page.getByRole('heading')).toHaveText(heading);
    });
  });
}

test('opens the address once the migration is over', async ({ page }) => {
  await page.goto(address);
  await expect(page.getByRole('status')).toHaveText(
    'Waiting for Dagu v2 to stop'
  );
  const reloaded = page.waitForEvent(
    'framenavigated',
    (frame) => frame === page.mainFrame()
  );
  const opened = page.waitForResponse((response) =>
    response.request().isNavigationRequest()
  );
  clearInterval(keepEntry);
  await rm(entry);
  expect((await opened).status()).toBe(200);
  expect((await reloaded).url()).toBe(address);
  await expect(page.getByText('Dagu is updating its data')).toHaveCount(0);
});

async function freePort(): Promise<number> {
  const probe = net.createServer();
  await new Promise<void>((resolve) => probe.listen(0, '127.0.0.1', resolve));
  const { port } = probe.address() as net.AddressInfo;
  await new Promise((resolve) => probe.close(resolve));
  return port;
}
