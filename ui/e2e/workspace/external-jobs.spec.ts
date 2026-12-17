// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { writeFile } from 'node:fs/promises';
import path from 'node:path';
import {
  startDAG,
  uniqueName,
  waitForDAGAvailable,
  waitForRunStatus,
  writeLocalDAG,
} from '../helpers/e2e';
import { stackEnv, workerStackIndex } from '../helpers/stacks';
import { adminToken, expect, signIn, test } from './fixtures';

test('shows external jobs and safe links on a step run', async ({
  page,
  request,
  gotoWorkspace,
}) => {
  const token = await adminToken(request);
  const dagName = uniqueName('e2e-external-jobs');
  const fileName = await writeLocalDAG(
    dagName,
    `
steps:
  - id: submit
    external_jobs: true
    run: |
      printf '%s\\n' '{"provider":"batch","id":"one","status":"ready","url":"https://jobs.example.test/jobs/one"}' >> "$DAGU_EXTERNAL_JOBS_FILE"
      printf '%s\\n' '{"provider":"batch","id":"two","status":"queued","url":"javascript:alert(1)"}' >> "$DAGU_EXTERNAL_JOBS_FILE"
  - id: each
    foreach:
      items: [one, two]
      max_concurrent: 2
      steps:
        - id: submit_item
          external_jobs: true
          run: |
            printf '%s\\n' '{"provider":"batch","id":"shared","status":"running"}' >> "$DAGU_EXTERNAL_JOBS_FILE"
`
  );
  try {
    await waitForDAGAvailable(request, token, fileName);
    const runId = await startDAG(request, token, fileName);
    await waitForRunStatus(request, token, dagName, runId, ['succeeded']);
    const executionIds = await Promise.all(
      [0, 1].map(async (item) => {
        const response = await request.get(
          `/api/v1/dag-runs/${encodeURIComponent(dagName)}/${encodeURIComponent(runId)}/steps/each/foreach/${item}?remoteNode=local`,
          { headers: { Authorization: `Bearer ${token}` } }
        );
        await expect(response).toBeOK();
        const { steps } = await response.json();
        expect(steps[0].externalJobs).toEqual([
          expect.objectContaining({
            provider: 'batch',
            id: 'shared',
            status: 'running',
            executionId: expect.any(String),
          }),
        ]);
        return steps[0].externalJobs[0].executionId;
      })
    );
    expect(executionIds[0]).not.toBe(executionIds[1]);
    await signIn(page);
    await gotoWorkspace(
      page,
      `/dags/${encodeURIComponent(fileName)}?run=${encodeURIComponent(runId)}&step=submit&ndv=expanded`
    );
    if ((page.viewportSize()?.width ?? 0) < 768) {
      await page
        .getByRole('tablist', { name: 'Step data' })
        .getByRole('tab', { name: 'Output', exact: true })
        .click();
    }

    const jobs = page.getByRole('region', { name: 'External jobs' });
    await expect(jobs).toBeVisible({ timeout: 30_000 });
    const link = jobs.getByRole('link', { name: 'batch / one' });
    const attributes = await link.evaluate((element) => ({
      href: element.getAttribute('href'),
      rel: element.getAttribute('rel'),
    }));
    expect(attributes).toEqual({
      href: 'https://jobs.example.test/jobs/one',
      rel: 'noopener noreferrer',
    });
    await expect(jobs.getByText('ready')).toBeVisible();
    await expect(jobs.getByText('batch / two')).toBeVisible();
    await expect(jobs.getByText('queued')).toBeVisible();
    await expect(jobs.getByRole('link')).toHaveCount(1);
  } finally {
    await request.delete(
      `/api/v1/dags/${encodeURIComponent(fileName)}?remoteNode=local`,
      { headers: { Authorization: `Bearer ${token}` } }
    );
  }
});

for (const subRun of [false, true]) {
  test(`refreshes an open ${subRun ? 'child' : 'root'} foreach after archiving @desktop`, async ({
    page,
    request,
    gotoWorkspace,
  }) => {
    test.setTimeout(120_000);
    const token = await adminToken(request);
    const dagName = uniqueName('e2e-open-foreach');
    const dir = stackEnv(workerStackIndex()).DAGU_E2E_STATE_DIR;
    const gate = path.join(dir, `${dagName}-finish`);
    const parentGate = `${gate}-parent`;
    const waitStep = (file: string) => `  - id: later
    run: |
      for n in $(seq 1 180); do
        if test -f ${JSON.stringify(file)}; then exit 0; fi
        sleep 0.5
      done
      exit 1
`;
    const body = `steps:
  - id: each
    foreach:
      items: [one]
      steps:
        - id: body
          external_jobs: true
          run: |
            printf '%s\\n' '{"provider":"batch","id":"archived","status":"done"}' >> "$DAGU_EXTERNAL_JOBS_FILE"
${waitStep(gate)}`;
    const fileName = await writeLocalDAG(
      dagName,
      `worker_selector: {role: e2e}
${
  subRun
    ? `steps:
  - id: call
    action: dag.run
    with:
      dag: ${dagName}-child
${waitStep(parentGate)}---
name: ${dagName}-child
`
    : ''
}${body}`
    );
    const headers = { Authorization: `Bearer ${token}` };
    const state = async (base: string) =>
      (
        await (
          await request.get(`${base}?remoteNode=local`, { headers })
        ).json()
      ).dagRunDetails;
    let releaseStale = () => {};
    const holdStale = new Promise<void>((resolve) => {
      releaseStale = resolve;
    });
    try {
      await waitForDAGAvailable(request, token, fileName);
      const runId = await startDAG(request, token, fileName);
      const base = `/api/v1/dag-runs/${dagName}/${runId}`;
      const root = await waitForRunStatus(request, token, dagName, runId, [
        'running',
      ]);
      expect(root.workerId).toMatch(/^worker-[12]$/);
      let childId: string | undefined;
      if (subRun) {
        await expect
          .poll(async () => {
            childId = (await state(base))?.nodes[0]?.subRuns?.[0]?.dagRunId;
            return childId;
          })
          .toBeTruthy();
      }
      const holder = childId ? `${base}/sub-dag-runs/${childId}` : base;
      await expect
        .poll(async () => (await state(holder))?.nodes[0]?.statusLabel)
        .toBe('succeeded');

      const list = `${holder}/steps/each/foreach`;
      let requests = 0;
      let firstTotal: number | undefined;
      await page.route(
        (url) => url.pathname === list,
        async (route) => {
          const first = ++requests === 1;
          const response = await route.fetch();
          if (first) {
            firstTotal = (await response.json()).total;
            // On the child, keep the empty response in flight even after the
            // request for the published archive has completed.
            if (subRun) await holdStale;
          }
          await route.fulfill({ response });
        }
      );
      await signIn(page);
      await gotoWorkspace(
        page,
        `/dags/${fileName}?run=${runId}&step=each&ndv=expanded${childId ? `&subRun=${childId}` : ''}`
      );
      if (subRun) {
        await page
          .getByRole('dialog')
          .getByRole('tab', { name: 'Details' })
          .click();
      }
      await expect.poll(() => firstTotal, { timeout: 25_000 }).toBe(0);
      if (!subRun)
        await expect(
          page.getByText('No item records for this run.')
        ).toBeVisible();
      expect(requests).toBe(1);

      await writeFile(gate, '');
      await expect
        .poll(async () => (await state(holder))?.statusLabel)
        .toBe('succeeded');
      if (subRun) expect((await state(base)).statusLabel).toBe('running');
      const item = page.getByRole('button', { name: 'Item 0' });
      await expect(item).toBeVisible({ timeout: 15_000 });
      releaseStale();
      const itemResponse = page.waitForResponse((response) =>
        new URL(response.url()).pathname.startsWith(`${list}/`)
      );
      await item.click();
      const record = await (await itemResponse).json();
      const attempt = (await state(holder)).attemptId;
      expect(attempt).toBeTruthy();
      expect(record.steps[0].externalJobs[0].runAttemptId).toBe(attempt);
      await expect(
        page.getByText('batch / archived', { exact: true })
      ).toBeVisible();
      await page.waitForTimeout(2250);
      expect(requests).toBe(2);
      await expect(
        page.getByText('batch / archived', { exact: true })
      ).toBeVisible();
    } finally {
      releaseStale();
      await writeFile(gate, '');
      await writeFile(parentGate, '');
      await request.delete(`/api/v1/dags/${fileName}?remoteNode=local`, {
        headers,
      });
    }
  });
}

test('opens external jobs from an earlier distributed foreach execution @desktop', async ({
  page,
  request,
  gotoWorkspace,
}) => {
  const token = await adminToken(request);
  const dagName = uniqueName('e2e-job-history');
  const fileName = await writeLocalDAG(
    dagName,
    `
worker_selector:
  role: e2e
steps:
  - id: each
    retry_policy:
      limit: 1
      interval_sec: 0
    foreach:
      items: [one]
      steps:
        - id: body
          external_jobs: true
          run: |
            marker=$(dirname "$DAGU_EXTERNAL_JOBS_FILE")/e2e-external-jobs-$DAG_RUN_ID
            if test -f "$marker"; then
              printf '%s\\n' '{"provider":"batch","id":"latest","status":"done"}' >> "$DAGU_EXTERNAL_JOBS_FILE"
              echo "latest body"
              rm "$marker"
              exit 0
            fi
            echo "first body"
            touch "$marker"
            for id in $(seq 1 33); do
              printf '{"provider":"batch","id":"first-%s","status":"failed"}\\n' "$id" >> "$DAGU_EXTERNAL_JOBS_FILE"
            done
            exit 1
`
  );
  try {
    await waitForDAGAvailable(request, token, fileName);
    const runId = await startDAG(request, token, fileName);
    const run = await waitForRunStatus(request, token, dagName, runId, [
      'succeeded',
    ]);
    expect(run.workerId).toMatch(/^worker-[12]$/);
    const collection = `/api/v1/dag-runs/${encodeURIComponent(dagName)}/${encodeURIComponent(runId)}/steps/each/foreach`;
    const headers = { Authorization: `Bearer ${token}` };
    const response = await request.get(`${collection}?remoteNode=local`, {
      headers,
    });
    await expect(response).toBeOK();
    const { executions } = await response.json();
    expect(executions).toHaveLength(2);
    expect(
      executions.map(
        (option: { execution: { retryCount: number } }) =>
          option.execution.retryCount
      )
    ).toEqual([0, 1]);
    const history = await request.get(
      `${collection}?remoteNode=local&parent=${encodeURIComponent(executions[0].parent)}`,
      { headers }
    );
    await expect(history).toBeOK();
    const { items } = await history.json();
    const log = await request.get(
      `${collection}/${encodeURIComponent(items[0].item)}/steps/body/log?remoteNode=local`,
      { headers }
    );
    await expect(log).toBeOK();
    expect((await log.json()).content).toContain('first body');
    await signIn(page);
    await gotoWorkspace(
      page,
      `/dags/${encodeURIComponent(fileName)}?run=${encodeURIComponent(runId)}&step=each&ndv=expanded`
    );

    const jobs = page.getByRole('region', { name: 'External jobs' });
    await page.getByRole('button', { name: 'Item 0' }).click();
    await expect(jobs.getByText('batch / latest')).toBeVisible();
    await expect(
      jobs.getByText('Some earlier external jobs were omitted.')
    ).toHaveCount(0);

    const executionPicker = page.getByRole('combobox', {
      name: 'Foreach execution',
    });
    await executionPicker.selectOption({ index: 1 });
    await expect(
      page.getByRole('button', { name: 'Item 0' }).getByText('failed')
    ).toBeVisible();
    await page.getByRole('button', { name: 'Item 0' }).click();
    await expect(
      jobs.getByText('batch / first-2', { exact: true })
    ).toBeVisible();
    await expect(
      jobs.getByText('Some earlier external jobs were omitted.')
    ).toBeVisible();
  } finally {
    await request.delete(
      `/api/v1/dags/${encodeURIComponent(fileName)}?remoteNode=local`,
      { headers: { Authorization: `Bearer ${token}` } }
    );
  }
});
