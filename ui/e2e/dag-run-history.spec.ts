// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { Page } from '@playwright/test';
import { expect, test } from './helpers/test';
import {
  loadStack,
  loginViaAPI,
  signInAsAdmin,
  startDAG,
  uniqueName,
  waitForDAGAvailable,
  waitForRunStatus,
  writeLocalDAG,
} from './helpers/e2e';

// The wait for the workflow page's first render once its code loads, which
// takes longer than the default wait on a slow WebKit runner. Later waits on
// the same page keep the default.
const FIRST_RENDER = { timeout: 30_000 };

// The Activity lanes select a lane's newest run on the first arrow key.
async function openNewestRunFromLane(page: Page, dagName: string) {
  const lane = page.getByRole('group', { name: new RegExp(`^${dagName}:`) });
  await lane.focus();
  await lane.press('ArrowRight');
  await lane.press('Enter');
}

// A row of the run list or of the Activity lanes opens the run on its workflow
// page: no overlay and no side panel. The run list has no Grouped view.
for (const view of ['list', 'activity'] as const) {
  test(`opens a run on its workflow page from the ${view} view @webkit`, async ({
    page,
    request,
  }) => {
    const stack = await loadStack();
    const token = await loginViaAPI(
      request,
      stack.auth.adminUsername,
      stack.auth.adminPassword
    );
    const dagName = uniqueName(`history-${view}`);
    const fileName = await writeLocalDAG(
      dagName,
      `
name: ${dagName}
steps:
  - name: result
    run: echo history-output
    output: RESULT
`
    );
    await waitForDAGAvailable(request, token, fileName);
    const runId = await startDAG(request, token, fileName);
    await waitForRunStatus(request, token, dagName, runId, ['succeeded']);
    await signInAsAdmin(page);

    const here = () => {
      const url = new URL(page.url());
      return { path: url.pathname, run: url.searchParams.get('run') };
    };

    if (view === 'activity') {
      await page.goto('/dashboard');
      await page.getByLabel('Filter workflows').fill(dagName);
      await openNewestRunFromLane(page, dagName);
    } else {
      await page.goto(`/dag-runs?name=${dagName}`);
      await page
        .getByRole('row')
        .filter({ hasText: dagName })
        .first()
        .getByText(runId, { exact: true })
        .click();
    }
    await expect
      .poll(() => here())
      .toEqual({ path: `/dags/${dagName}`, run: runId });
    // The run opens in the Run panel of the workflow page, not in a side panel.
    // The click can come before the app has preloaded the page's code: the
    // page then loads it and renders for the first time.
    await expect(page.getByTestId('ww-pane')).toBeVisible(FIRST_RENDER);
    await expect(page.locator('.dagRun-modal-content')).toHaveCount(0);

    if (view === 'list') {
      const row = page.getByRole('row').filter({ hasText: dagName }).first();
      await page.goBack();
      await expect(page).toHaveURL(/\/dag-runs\?/);
      const [popup] = await Promise.all([
        page.context().waitForEvent('page'),
        row.click({ modifiers: ['ControlOrMeta'] }),
      ]);
      await expect
        .poll(() => {
          const url = new URL(popup.url());
          return { path: url.pathname, run: url.searchParams.get('run') };
        })
        .toEqual({ path: `/dags/${dagName}`, run: runId });
      await popup.close();
      // The list stays where it was.
      expect(new URL(page.url()).pathname).toBe('/dag-runs');
    }
  });
}

// `dagu start --name` stores a run under a name that no file has, and only the
// URL holds it. The page stays on that run through what it writes to the URL,
// and does not fall back to another run of the file.
test('keeps a run started under another name @webkit', async ({
  page,
  request,
}) => {
  const stack = await loadStack();
  const token = await loginViaAPI(
    request,
    stack.auth.adminUsername,
    stack.auth.adminPassword
  );
  const dagName = uniqueName('named-run');
  const runName = `${dagName}-custom`;
  const fileName = await writeLocalDAG(
    dagName,
    `
name: ${dagName}
steps:
  - name: build
    run: echo named-run-output
`
  );
  await waitForDAGAvailable(request, token, fileName);
  const plainRunId = await startDAG(request, token, fileName);
  await waitForRunStatus(request, token, dagName, plainRunId, ['succeeded']);
  const runId = await startDAG(request, token, fileName, { dagName: runName });
  await waitForRunStatus(request, token, runName, runId, ['succeeded']);
  await signInAsAdmin(page);

  // After a goto or a reload, the page renders for the first time.
  const expectRunShown = async (wait?: typeof FIRST_RENDER) => {
    await expect(page.getByTestId('ww-identity').first()).toContainText(
      runName,
      wait
    );
    await expect(page.getByTestId('ww-run-chip').first()).toContainText(runId);
  };

  await page.goto(`/dags/${runName}?run=${runId}`);
  await expectRunShown(FIRST_RENDER);

  await page
    .getByTestId('ww-run-steps-nav')
    .getByText('build', { exact: true })
    .click();
  await expect(page).toHaveURL(/[?&]step=build/);
  await expectRunShown();
  await expect(
    page.getByTestId('ww-dock').getByText('named-run-output').first()
  ).toBeVisible();

  await page.reload();
  await expectRunShown(FIRST_RENDER);

  const logHref = await page
    .locator('a[target="_blank"][href*="/log?"]')
    .first()
    .getAttribute('href');
  expect(logHref).toBeTruthy();
  const logPage = await page.context().newPage();
  await logPage.goto(logHref as string);
  await expect(logPage.getByTestId('ww-popout-bar')).toContainText(runId);
  await expect(logPage.getByText('named-run-output').first()).toBeVisible();
  await logPage.close();
});
