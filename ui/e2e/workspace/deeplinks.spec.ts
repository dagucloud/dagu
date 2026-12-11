// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { Page } from '@playwright/test';
import type { RunStatusLabel } from '../helpers/e2e';
import {
  adminToken,
  createDAG,
  deleteDAG,
  expect,
  expectAt,
  runToEnd,
  signIn,
  subRunOf,
  test as base,
  type FixtureDAG,
} from './fixtures';

// Old and new workflow URLs in a browser: each link lands on the URL and the
// zone that the legacy table (state/legacyLinks.ts, rules R1-R11) gives, and
// every redirect keeps remoteNode and workspace. The workspace is one tab:
// the old Executions route redirects to the workflow route, and a link to a
// run opens the Run panel.
// parity:test-details-content-tabs parity:test-e2e-run-page-links
// parity:shell-remote-node

// The workspace label lets the page show the workflow while ?workspace names
// that workspace.
const WORKSPACE = 'e2elinks';

function labelledSpec(marker: string): string {
  return `
labels:
  - workspace=${WORKSPACE}
steps:
  - name: hello
    run: |
      sleep 1
      echo ${marker}
`;
}

// The child DAG is in the same file, so its sub-run belongs to the parent run.
const PARENT_WITH_CHILD = `
labels:
  - workspace=${WORKSPACE}
steps:
  - name: call-child
    action: dag.run
    with:
      dag: deeplink-child
---
name: deeplink-child
steps:
  - name: inner
    run: echo deeplink-child-output
`;

// The step log of every run of the shared DAG holds this line.
const MARKER = 'deep-link-marker';

/** A labelled DAG with three finished runs, oldest first. */
type LinkDAG = FixtureDAG & { runs: [string, string, string] };

const test = base.extend<
  object,
  {
    /**
     * The DAG that the links open. The links only read it, so the tests of a
     * worker share it and its runs.
     */
    linkDAG: LinkDAG;
  }
>({
  linkDAG: [
    async ({ workerAPI }, use) => {
      const dag = await createDAG(
        workerAPI,
        labelledSpec(MARKER),
        'e2e-ws-deep'
      );
      const runs: string[] = [];
      for (let i = 0; i < 3; i++) runs.push(await runToEnd(workerAPI, dag));
      await use({ ...dag, runs: runs as LinkDAG['runs'] });
      await deleteDAG(workerAPI, dag.fileName);
    },
    { scope: 'worker', timeout: 120_000 },
  ],
});

/** The query of every link: the keys that each redirect must keep. */
const CARRY = `remoteNode=local&workspace=${WORKSPACE}`;

function withCarry(target: string): string {
  return `${target}${target.includes('?') ? '&' : '?'}${CARRY}`;
}

type Zone =
  | 'editor'
  | 'yaml'
  | 'dock'
  | 'history'
  | 'overview'
  | 'webhook'
  | 'notifications'
  | 'incidents'
  | 'wiki';

/**
 * The pane, the Run panel, the YAML panel, the tab of the Workflow panel or
 * the launcher panel that the URL shows.
 */
async function expectZone(page: Page, zone: Zone): Promise<void> {
  if (zone === 'editor' || zone === 'yaml') {
    await expect(page.getByTestId('ww-pane')).toBeVisible({ timeout: 30_000 });
    if (zone === 'yaml') {
      await expect(page.getByTestId('ndv')).toHaveAttribute(
        'data-state',
        'docked',
        { timeout: 30_000 }
      );
      await expect(page.getByTestId('yaml-file-body')).toBeVisible();
    }
    return;
  }
  if (zone === 'dock' || zone === 'history') {
    const dock = page.getByTestId('ww-dock');
    await expect(dock).toHaveAttribute('data-state', 'open', {
      timeout: 30_000,
    });
    if (zone === 'history') {
      await expect(
        dock.getByRole('tab', { name: 'History', exact: true })
      ).toHaveAttribute('aria-selected', 'true');
      await expect(
        dock.getByRole('grid', { name: 'Steps by run' })
      ).toBeVisible({ timeout: 30_000 });
    }
    return;
  }
  if (zone === 'webhook') {
    await expect(page.getByTestId('ve-launcher-panel-webhook')).toBeVisible({
      timeout: 30_000,
    });
    return;
  }
  const tabs = page.getByTestId('ww-workflow-tabs');
  await expect(
    tabs.getByRole('tab', { name: ZONE_TABS[zone], exact: true })
  ).toHaveAttribute('aria-selected', 'true', { timeout: 30_000 });
  await expect(page.getByTestId(`ww-wtab-body-${zone}`)).toBeVisible();
  if (zone === 'overview') {
    await expect(page.getByTestId('ww-runtime-profile')).toBeVisible();
  }
}

function runPagePath(dagName: string, runId: string): string {
  return `/dag-runs/${encodeURIComponent(dagName)}/${encodeURIComponent(runId)}`;
}

const ZONE_TABS = {
  overview: 'Overview',
  notifications: 'Notifications',
  incidents: 'Incidents',
  wiki: 'Wiki',
} as const;

test.describe('workspace deep links', () => {
  test.beforeEach(async ({ page }) => {
    await signIn(page);
  });

  // R2, R3, R5, R6, R9, R10 (the panel paths) and R11.
  // parity:shell-docs-redirect parity:page-legacy-docs-redirect
  // parity:shell-remote-node
  test('opens each workflow tab path in its zone or panel', async ({
    page,
    linkDAG,
    gotoWorkspace,
  }) => {
    test.setTimeout(180_000);
    // The History tab of the Run panel needs a run: the DAG has runs.
    const base = `/dags/${encodeURIComponent(linkDAG.fileName)}`;

    // R11, D6: the redirect replaces the history entry, so Back leaves the
    // workflow. A pushed redirect would bring Back to /executions and then
    // redirect again to the workflow route.
    await test.step('R11 /executions?step', async () => {
      const previous = page.url();
      await gotoWorkspace(page, withCarry(`${base}/executions?step=hello`));
      await expectAt(page, base, {
        step: 'hello',
        remoteNode: 'local',
        workspace: WORKSPACE,
      });
      await expectZone(page, 'editor');
      await page.goBack();
      await expect(page).toHaveURL(previous);
    });
    const rows: {
      rule: string;
      from: string;
      to: string;
      query?: Record<string, string>;
      zone: Zone;
    }[] = [
      { rule: 'R3', from: '/status', to: '', zone: 'editor' },
      // The old Spec tab was the YAML: the editor drops ?yaml and opens the
      // YAML panel.
      {
        rule: 'R5',
        from: '/spec',
        to: '',
        query: { yaml: null },
        zone: 'yaml',
      },
      { rule: 'R11', from: '/unknown-tab', to: '', zone: 'editor' },
      {
        rule: 'R2',
        from: '/docs',
        to: '',
        query: { wtab: 'wiki', panel: null },
        zone: 'wiki',
      },
      // The History grid is the History tab of the Run panel.
      {
        rule: 'R9',
        from: '/history',
        to: '',
        query: { dock: 'history' },
        zone: 'history',
      },
      // The runtime profile of the old settings path is in the Overview tab.
      {
        rule: 'R6',
        from: '/settings',
        to: '',
        query: { panel: null, wtab: null },
        zone: 'overview',
      },
      {
        rule: 'R10',
        from: '/webhook',
        to: '',
        query: { panel: null },
        zone: 'webhook',
      },
      {
        rule: 'R10',
        from: '/notifications',
        to: '',
        query: { wtab: 'notifications', panel: null },
        zone: 'notifications',
      },
      {
        rule: 'R10',
        from: '/incidents',
        to: '',
        query: { wtab: 'incidents', panel: null },
        zone: 'incidents',
      },
      {
        rule: 'R10',
        from: '/wiki',
        to: '',
        query: { wtab: 'wiki', panel: null },
        zone: 'wiki',
      },
    ];

    for (const row of rows) {
      await test.step(`${row.rule} ${row.from}`, async () => {
        await gotoWorkspace(page, withCarry(`${base}${row.from}`));
        await expectAt(page, `${base}${row.to}`, {
          ...row.query,
          remoteNode: 'local',
          workspace: WORKSPACE,
        });
        await expectZone(page, row.zone);
      });
    }
  });

  test('jumps to a child workflow beyond the visible tabs', async ({
    page,
    inlineDAG,
    gotoWorkspace,
  }) => {
    const children = [
      'extract-orders-from-source-system',
      'normalize-customer-records-from-import',
      'publish-daily-report-to-operations',
      'reconcile-orders-with-warehouse',
    ];
    const spec = children.reduce(
      (text, name) =>
        `${text}---\nname: ${name}\nsteps:\n  - name: child-step\n    run: echo child\n`,
      labelledSpec('parent')
    );
    const dag = await inlineDAG(spec, 'e2e-ws-document-jump');
    await gotoWorkspace(
      page,
      withCarry(`/dags/${encodeURIComponent(dag.fileName)}/spec`)
    );

    const strip = page.getByRole('tablist', { name: 'Document' });
    const lastName = children.at(-1)!;
    const lastTab = strip.getByRole('tab', { name: lastName, exact: true });
    const visible = () =>
      lastTab.evaluate((tab) => {
        const strip = tab.closest('[role="tablist"]')!;
        const bounds = strip.getBoundingClientRect();
        const rect = tab.getBoundingClientRect();
        return rect.left >= bounds.left - 1 && rect.right <= bounds.right + 1;
      });
    await expect.poll(visible).toBe(false);

    const jump = page.getByRole('button', { name: 'DAG list' });
    await jump.click();
    await page.getByRole('menuitemradio', { name: lastName }).click();
    await expect(lastTab).toHaveAttribute('aria-selected', 'true');
    await expect.poll(visible).toBe(true);
    await expect(page.getByRole('menu')).toBeHidden();

    await jump.click();
    await expect(
      page.getByRole('menuitemradio', { name: lastName })
    ).toHaveAttribute('aria-checked', 'true');
    await page.getByRole('menuitemradio', { name: /\(Parent\)/ }).click();
    await expect(strip.getByRole('tab', { name: dag.dagName })).toHaveAttribute(
      'aria-selected',
      'true'
    );
  });

  // R4. parity:run-page-subrun-deeplink parity:shell-subdag-run-load
  test('opens /spec of a sub-run on the root run of that sub-run', async ({
    page,
    request,
    inlineDAG,
    gotoWorkspace,
  }) => {
    test.setTimeout(150_000);
    const parent = await inlineDAG(PARENT_WITH_CHILD, 'e2e-ws-deep-parent');
    const api = { request, token: parent.token };
    const rootId = await runToEnd(api, parent);
    const subId = await subRunOf(api, parent.dagName, rootId, 'call-child');

    await gotoWorkspace(
      page,
      withCarry(
        `/dags/${encodeURIComponent(parent.fileName)}/spec?dagRunId=${rootId}&subDAGRunId=${subId}`
      )
    );
    // The workflow page has no address for a sub-run: the link opens its root run.
    await expectAt(page, `/dags/${encodeURIComponent(parent.fileName)}`, {
      run: rootId,
      subDAGRunId: null,
      remoteNode: 'local',
      workspace: WORKSPACE,
    });
    await expect(
      page
        .getByRole('heading', { level: 1, name: parent.dagName, exact: true })
        .first()
    ).toBeVisible({ timeout: 30_000 });
  });

  test(
    'keeps the sub-run canvas above activity in short viewports',
    { tag: '@desktop' },
    async ({ page, request, inlineDAG, gotoWorkspace }) => {
      const parent = await inlineDAG(PARENT_WITH_CHILD, 'e2e-ws-child-layout');
      const api = { request, token: parent.token };
      const rootId = await runToEnd(api, parent);
      const subId = await subRunOf(api, parent.dagName, rootId, 'call-child');

      await page.setViewportSize({ width: 1568, height: 713 });
      await gotoWorkspace(
        page,
        withCarry(
          `/dags/${encodeURIComponent(parent.fileName)}?run=${rootId}&subRun=${subId}`
        )
      );
      const dialog = page.getByRole('dialog', { name: 'deeplink-child' });
      const canvas = dialog.getByRole('region', { name: 'Workflow canvas' });
      const activity = dialog.getByRole('region', { name: 'Activity' });
      await expect(canvas).toBeVisible({ timeout: 30_000 });

      for (const height of [713, 500]) {
        await page.setViewportSize({ width: 1568, height });
        await expect
          .poll(async () => {
            const graph = await canvas.boundingBox();
            const panel = await activity.boundingBox();
            return graph && panel ? graph.y + graph.height - panel.y : Infinity;
          })
          .toBeLessThanOrEqual(0);
      }

      const log = activity.getByRole('tab', { name: 'Run log' });
      await log.click();
      await expect(log).toHaveAttribute('aria-selected', 'true');
    }
  );

  // R11: the old Executions route is the workflow route. It redirects, with
  // replace, to /dags/:f with every key; ?run opens the Run panel on the run
  // (parity:chg-classic-executions-link parity:history-selection-url).
  // The timeline bars need a wide window. A phone shows the run in its run
  // picker: phone.spec covers it.
  test(
    'redirects /executions to the workflow route',
    { tag: '@desktop' },
    async ({ page, linkDAG, gotoWorkspace }) => {
      test.setTimeout(150_000);
      const [, older, latest] = linkDAG.runs;
      const base = `/dags/${encodeURIComponent(linkDAG.fileName)}`;
      const carried = { remoteNode: 'local', workspace: WORKSPACE };

      await test.step('/executions?run', async () => {
        await gotoWorkspace(page, withCarry(`${base}/executions?run=${older}`));
        await expectAt(page, base, { ...carried, run: older });
        // ?run in the URL at load opens the Run panel on that run, in the
        // one pane of the tab.
        await expectZone(page, 'editor');
        await expectZone(page, 'dock');
        await expect(page.getByTestId(`ww-run-bar-${older}`)).toHaveAttribute(
          'aria-selected',
          'true',
          { timeout: 30_000 }
        );
        await expect(page.getByTestId('ww-pane')).toHaveCount(1);
      });

      await test.step('/executions', async () => {
        await gotoWorkspace(page, withCarry(`${base}/executions`));
        // No run in the link: the page names the latest run, and the Run
        // panel stays collapsed.
        await expectAt(page, base, { ...carried, run: latest });
        await expectZone(page, 'editor');
        await expect(page.getByTestId('ww-dock')).toHaveAttribute(
          'data-state',
          'collapsed'
        );
      });
    }
  );
});

// The run list, the NDV and the dock need the desktop layout.
test.describe('workspace deep links to runs', { tag: '@desktop' }, () => {
  test.beforeEach(async ({ page }) => {
    await signIn(page);
  });

  // R1, R5 and R6 with a run, R7 and R8.
  // parity:shell-run-redirect parity:overview-legacy-run-redirect
  // parity:history-selection-url
  test('opens the run links of the legacy table on the run', async ({
    page,
    linkDAG,
    gotoWorkspace,
  }) => {
    test.setTimeout(150_000);
    const dag = linkDAG;
    // Oldest first. The History grid of the Run panel shows the runs in this
    // order, so ?idx=1 names the second run.
    const runs = linkDAG.runs;
    const base = `/dags/${encodeURIComponent(dag.fileName)}`;
    const carried = {
      remoteNode: 'local',
      workspace: WORKSPACE,
    };
    // The cell of the step in the column of a run on the History grid; ?run
    // selects the column.
    const cell = (runId: string) =>
      page.getByTestId(`ww-history-cell-hello-${runId}`);

    await test.step('R1 /status?dagRunId', async () => {
      await gotoWorkspace(
        page,
        withCarry(`${base}/status?dagRunId=${runs[0]}`)
      );
      await expectAt(page, base, { ...carried, run: runs[0] });
      await expect(
        page
          .getByRole('heading', { level: 1, name: dag.dagName, exact: true })
          .first()
      ).toBeVisible({ timeout: 30_000 });
    });

    await test.step('R5 /spec?dagRunId', async () => {
      await gotoWorkspace(
        page,
        withCarry(`${base}/spec?dagRunId=${runs[1]}&dagRunName=${dag.dagName}`)
      );
      // The old Spec tab was the YAML: the editor opens it and keeps ?run.
      await expectAt(page, base, {
        run: runs[1],
        yaml: null,
        dagRunId: null,
        dagRunName: null,
        ...carried,
      });
      await expectZone(page, 'yaml');
    });

    await test.step('R6 /webhook?dagRunId', async () => {
      await gotoWorkspace(
        page,
        withCarry(`${base}/webhook?dagRunId=${runs[1]}`)
      );
      // A panel is not about one run: the link's run goes, and the page names
      // the latest run.
      await expectAt(page, base, {
        run: runs[2],
        dagRunId: null,
        panel: null,
        ...carried,
      });
      await expectZone(page, 'webhook');
    });

    await test.step('R7 /history?dagRunId&idx', async () => {
      await gotoWorkspace(
        page,
        withCarry(`${base}/history?dagRunId=${runs[0]}&idx=2`)
      );
      await expectAt(page, base, {
        run: runs[0],
        dock: 'history',
        idx: null,
        dagRunId: null,
        ...carried,
      });
      await expectZone(page, 'history');
      await expect(cell(runs[0])).toHaveAttribute('aria-selected', 'true', {
        timeout: 30_000,
      });
    });

    await test.step('R8 /history?idx', async () => {
      await gotoWorkspace(page, withCarry(`${base}/history?idx=1`));
      await expectAt(page, base, {
        run: runs[1],
        dock: 'history',
        idx: null,
        ...carried,
      });
      // The redirect waits for the run history and opens the Run panel on
      // its History tab; the run is selected on the grid.
      await expectZone(page, 'history');
      await expect(cell(runs[1])).toHaveAttribute('aria-selected', 'true', {
        timeout: 30_000,
      });
    });
  });

  // The Run panel is always on the page: ?dock=log opens it on the step log.
  // parity:execution-log-viewer
  test('opens the dock log of ?step&dock=log', async ({
    page,
    linkDAG,
    gotoWorkspace,
  }) => {
    test.setTimeout(150_000);
    const base = `/dags/${encodeURIComponent(linkDAG.fileName)}`;

    await gotoWorkspace(page, withCarry(`${base}?step=hello&dock=log`));
    const dock = page.getByTestId('ww-dock');
    await expect(
      dock.getByRole('tab', { name: 'Log', exact: true })
    ).toHaveAttribute('aria-selected', 'true', { timeout: 30_000 });
    await expect(dock).toHaveAttribute('data-state', 'open');
    const log = dock.getByTestId('ww-step-run');
    await expect(log).toHaveAttribute('data-step', 'hello');
    await expect(log).toHaveAttribute('data-variant', 'logs');
    await expect(log).toContainText(MARKER, { timeout: 30_000 });

    await expectAt(page, base, {
      step: 'hello',
      dock: 'log',
      remoteNode: 'local',
      workspace: WORKSPACE,
    });
  });

  // ?def=run shows the definition that the run used, read-only, in place of
  // the editor. The old Executions route keeps the key, and the back button
  // of the snapshot returns to the current definition.
  test('opens the read-only definition of ?run&def=run', async ({
    page,
    linkDAG,
    gotoWorkspace,
  }) => {
    test.setTimeout(150_000);
    const runId = linkDAG.runs[1];
    const base = `/dags/${encodeURIComponent(linkDAG.fileName)}`;
    const carried = { remoteNode: 'local', workspace: WORKSPACE };

    await gotoWorkspace(
      page,
      withCarry(`${base}/executions?run=${runId}&def=run`)
    );
    await expectAt(page, base, { ...carried, run: runId, def: 'run' });
    const snapshot = page.getByTestId('ww-run-definition');
    await expect(snapshot).toBeVisible({ timeout: 30_000 });
    await expect(snapshot).toHaveAttribute('data-run-id', runId);
    await expect(snapshot.getByTestId('ve-canvas-node-steps[0]')).toBeVisible({
      timeout: 30_000,
    });

    await page.getByTestId('ww-run-snapshot-back').click();
    await expectAt(page, base, { ...carried, run: runId, def: null });
    await expect(page.getByTestId('ww-run-definition')).toHaveCount(0);
    await expect(page.getByTestId('ww-canvas')).toBeVisible();
  });

  // The node view of a step fills the zone: ?ndv=expanded. It holds the Run
  // panel collapsed, even when the same link has ?dock.
  // parity:drawer-url-sync
  test('opens the node view of ?step&ndv=expanded over the collapsed dock', async ({
    page,
    linkDAG,
    gotoWorkspace,
  }) => {
    test.setTimeout(150_000);
    const base = `/dags/${encodeURIComponent(linkDAG.fileName)}`;

    await gotoWorkspace(
      page,
      withCarry(`${base}?step=hello&ndv=expanded&dock=log`)
    );
    const ndv = page.getByTestId('ww-pane').getByTestId('ndv');
    await expect(ndv).toBeVisible({ timeout: 30_000 });
    await expect(ndv).toHaveAttribute('data-state', 'expanded');
    await expectZone(page, 'editor');
    await expect(page.getByTestId('ww-dock')).toHaveAttribute(
      'data-state',
      'collapsed'
    );
    await expectAt(page, base, {
      step: 'hello',
      ndv: 'expanded',
      remoteNode: 'local',
      workspace: WORKSPACE,
    });
  });

  // parity:test-e2e-run-page-links parity:runpage-header
  test('redirects the old run page to the workflow with the run', async ({
    page,
    request,
    fixtureDAG,
  }) => {
    test.setTimeout(180_000);
    const token = await adminToken(request);
    // No workspace label: the old link names no workspace.
    const dag = await fixtureDAG('visual-params.yaml', 'e2e-ws-deep-show');
    const api = { request, token };
    const finished: RunStatusLabel[] = ['succeeded', 'partially_succeeded'];
    const older = await runToEnd(api, dag, finished);
    await runToEnd(api, dag, finished);
    // The source file name of the run may come with or without '.yaml'.
    const workflowPath = new RegExp(`^/dags/${dag.dagName}(\\.yaml)?$`);

    await test.step('opens the run in the workspace', async () => {
      await page.goto(runPagePath(dag.dagName, older));

      await expect
        .poll(() => new URL(page.url()).pathname, { timeout: 30_000 })
        .toMatch(workflowPath);
      const url = new URL(page.url());
      expect(url.searchParams.get('run')).toBe(older);
      expect(url.searchParams.get('remoteNode')).toBe('local');
      await expectZone(page, 'editor');
      await expectZone(page, 'dock');
      await expect(page.getByTestId(`ww-run-bar-${older}`)).toHaveAttribute(
        'aria-selected',
        'true',
        { timeout: 30_000 }
      );
    });
  });
});
