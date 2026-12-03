// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { APIRequestContext, Locator, Page } from '@playwright/test';
import { readFileSync } from 'node:fs';
import path from 'node:path';
import {
  loadStack,
  loginViaAPI,
  signInAsAdmin,
  startDAG,
  uniqueName,
  waitForDAGAvailable,
  waitForRunStatus,
  writeLocalDAG,
  type RunStatusLabel,
} from '../../helpers/e2e';
import { test as base, expect } from '../../helpers/test';

export { expect };

const FIXTURE_DAG_DIR = path.resolve(__dirname, '../../fixtures/dags');

// Same limit as ir.DAGNameMaxLen: the API refuses a longer file name, '.yaml'
// included.
const MAX_FILE_NAME = 40;

/** Opens an app path. The workflow page is the workspace. */
export async function gotoWorkspace(page: Page, target: string): Promise<void> {
  await page.goto(target);
}

/** The path of the workflow page, on one run when given. */
export function dagPath(fileName: string, runId?: string): string {
  const base = `/dags/${encodeURIComponent(fileName)}`;
  return runId ? `${base}?run=${encodeURIComponent(runId)}` : base;
}

/** Opens an app path and waits for the first step of the canvas. */
export async function openWorkspace(page: Page, target: string): Promise<void> {
  await gotoWorkspace(page, target);
  await expect(page.getByTestId('workflow-workspace')).toBeVisible({
    timeout: 30_000,
  });
  await expect(canvasNode(page, 'steps[0]')).toBeVisible({ timeout: 30_000 });
}

/** A step of the editable canvas, by its key such as steps[0]. */
export function canvasNode(page: Page, key: string): Locator {
  return page.getByTestId('ww-canvas').getByTestId(`ve-canvas-node-${key}`);
}

/** A query value of the page URL, or null. */
export function query(page: Page, key: string): string | null {
  return new URL(page.url()).searchParams.get(key);
}

/**
 * Signs in as the stack admin and selects the default workspace scope, from
 * the next page load on. The sign-in form has tests of its own; a token from
 * the API saves each test a page load.
 */
export async function signIn(page: Page): Promise<void> {
  await signInAsAdmin(page, { defaultScope: true });
}

/** Signs in to the API as the stack admin and returns the bearer token. */
export async function adminToken(request: APIRequestContext): Promise<string> {
  const stack = await loadStack();
  return loginViaAPI(
    request,
    stack.auth.adminUsername,
    stack.auth.adminPassword
  );
}

/**
 * Waits until the page is at the path and has these query values. A null
 * value means that the key is absent.
 */
export async function expectAt(
  page: Page,
  pathname: string,
  query: Record<string, string | null>
): Promise<void> {
  await expect
    .poll(
      () => {
        const url = new URL(page.url());
        const values = Object.keys(query).map(
          (key) => `${key}=${url.searchParams.get(key)}`
        );
        return [url.pathname, ...values];
      },
      { timeout: 30_000 }
    )
    .toEqual([
      pathname,
      ...Object.entries(query).map(([key, value]) => `${key}=${value}`),
    ]);
}

export type FixtureDAG = { dagName: string; fileName: string };

/** The API of the worker's stack, signed in as the admin. */
export type WorkerAPI = { request: APIRequestContext; token: string };

/** Reads the fixture DAG e2e/fixtures/dags/<file>. */
export function fixtureSpec(file: string): string {
  return readFileSync(path.join(FIXTURE_DAG_DIR, file), 'utf8');
}

/** Writes the YAML under a unique name and waits until the API has it. */
export async function createDAG(
  api: WorkerAPI,
  spec: string,
  prefix: string
): Promise<FixtureDAG> {
  const dagName = uniqueName(prefix);
  const fileName = await writeLocalDAG(dagName, spec);
  await waitForDAGAvailable(api.request, api.token, fileName);
  return { dagName, fileName };
}

/** Deletes a DAG that createDAG wrote. */
export async function deleteDAG(
  api: WorkerAPI,
  fileName: string
): Promise<void> {
  await api.request.delete(
    `/api/v1/dags/${encodeURIComponent(fileName)}?remoteNode=local`,
    { headers: { Authorization: `Bearer ${api.token}` } }
  );
}

/** The sub-run that the step of a finished root run started. */
export async function subRunOf(
  api: WorkerAPI,
  dagName: string,
  dagRunId: string,
  step: string
): Promise<string> {
  let subRunId = '';
  await expect
    .poll(
      async () => {
        const response = await api.request.get(
          `/api/v1/dag-runs/${encodeURIComponent(dagName)}/${encodeURIComponent(dagRunId)}?remoteNode=local`,
          { headers: { Authorization: `Bearer ${api.token}` } }
        );
        if (!response.ok()) return '';
        const body = (await response.json()) as {
          dagRunDetails: {
            nodes?: {
              step: { name: string };
              subRuns?: { dagRunId: string }[];
            }[];
          };
        };
        subRunId =
          body.dagRunDetails.nodes?.find((node) => node.step.name === step)
            ?.subRuns?.[0]?.dagRunId ?? '';
        return subRunId;
      },
      { timeout: 30_000 }
    )
    .not.toBe('');
  return subRunId;
}

/** Starts a run and waits until it ends with one of the statuses. */
export async function runToEnd(
  api: WorkerAPI,
  dag: FixtureDAG,
  statuses: RunStatusLabel[] = ['succeeded'],
  body: Record<string, unknown> = {}
): Promise<string> {
  const runId = await startDAG(api.request, api.token, dag.fileName, body);
  await waitForRunStatus(api.request, api.token, dag.dagName, runId, statuses);
  return runId;
}

/** A DAG of the test, with the admin token of the API. */
export type InlineDAG = FixtureDAG & { token: string };

type WorkspaceFixtures = {
  gotoWorkspace: (page: Page, target: string) => Promise<void>;
  /**
   * Writes a copy of e2e/fixtures/dags/<file> under a unique name. The copy
   * is deleted after the test.
   */
  fixtureDAG: (file: string, prefix?: string) => Promise<InlineDAG>;
  /**
   * Writes the YAML under a unique name; a function gets that name for the
   * YAML. The DAG is deleted after the test.
   */
  inlineDAG: (
    spec: string | ((dagName: string) => string),
    prefix?: string
  ) => Promise<InlineDAG>;
};

/**
 * Hands the test a writer of DAGs under unique names, and deletes what it
 * wrote after the test.
 */
async function writeDAGs(
  request: APIRequestContext,
  use: (
    write: (
      spec: (dagName: string) => string,
      prefix: string
    ) => Promise<InlineDAG>
  ) => Promise<void>
): Promise<void> {
  const token = await adminToken(request);
  const created: string[] = [];
  await use(async (spec, prefix) => {
    const dagName = uniqueName(prefix);
    expect(
      `${dagName}.yaml`.length,
      `file name of ${dagName}`
    ).toBeLessThanOrEqual(MAX_FILE_NAME);
    const fileName = await writeLocalDAG(dagName, spec(dagName));
    created.push(fileName);
    await waitForDAGAvailable(request, token, fileName);
    return { dagName, fileName, token };
  });
  const leftBehind: string[] = [];
  for (const fileName of created) {
    const response = await request.delete(
      `/api/v1/dags/${encodeURIComponent(fileName)}?remoteNode=local`,
      { headers: { Authorization: `Bearer ${token}` } }
    );
    // 404: the test renamed or deleted the workflow itself.
    if (![204, 404].includes(response.status())) {
      leftBehind.push(`${fileName}: HTTP ${response.status()}`);
    }
  }
  expect(leftBehind, 'test DAGs not deleted').toEqual([]);
}

type WorkspaceWorkerFixtures = {
  /**
   * The API for the fixtures that a spec shares among the tests of one
   * worker: a DAG and its runs that the tests only read.
   */
  workerAPI: WorkerAPI;
};

export const test = base.extend<WorkspaceFixtures, WorkspaceWorkerFixtures>({
  workerAPI: [
    async ({ playwright }, use) => {
      const stack = await loadStack();
      const request = await playwright.request.newContext({
        baseURL: stack.local.baseURL,
      });
      await use({ request, token: await adminToken(request) });
      await request.dispose();
    },
    { scope: 'worker' },
  ],
  // eslint-disable-next-line no-empty-pattern
  gotoWorkspace: async ({}, use) => {
    await use(gotoWorkspace);
  },
  fixtureDAG: async ({ request }, use) => {
    await writeDAGs(request, (write) =>
      use((file, prefix = 'e2e-ws') => write(() => fixtureSpec(file), prefix))
    );
  },
  inlineDAG: async ({ request }, use) => {
    await writeDAGs(request, (write) =>
      use((spec, prefix = 'e2e-ws') =>
        write(typeof spec === 'string' ? () => spec : spec, prefix)
      )
    );
  },
});
