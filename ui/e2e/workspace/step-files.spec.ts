// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import fs from 'node:fs/promises';
import path from 'node:path';
import {
  loadStack,
  startDAG,
  uniqueName,
  waitForRunStatus,
} from '../helpers/e2e';
import {
  canvasNode,
  dagPath,
  expect,
  openWorkspace,
  signIn,
  test,
} from './fixtures';

test.beforeEach(async ({ page }) => {
  await signIn(page);
});

// A step fails in a script beside its DAG. The script is fixed from the step,
// and the step is retried, on the same page.
test(
  'fixes the script of a failed step and retries it',
  {
    tag: '@desktop',
  },
  async ({ page, request, inlineDAG }) => {
    test.setTimeout(150_000);
    const stack = await loadStack();
    const script = `${uniqueName('e2e-step-files')}/load.sh`;
    const file = path.join(stack.local.dagsDir, script);
    await fs.mkdir(path.dirname(file));
    await fs.writeFile(file, 'exit 1\n');
    const { dagName, fileName, token } = await inlineDAG(
      `steps:\n  - name: load\n    run: sh "$DAG_DIR/${script}"\n`
    );
    const runId = await startDAG(request, token, fileName);
    await waitForRunStatus(request, token, dagName, runId, ['failed']);

    await openWorkspace(page, dagPath(fileName, runId));
    await canvasNode(page, 'steps[0]').click();
    const step = page.getByRole('complementary', { name: 'Details of load' });
    await step.getByRole('button', { name: script }).click();

    const panel = page.getByRole('dialog', { name: script });
    const editor = panel.locator('.monaco-editor textarea').first();
    await expect(editor).toBeAttached({ timeout: 30_000 });
    // The fix is a first line that ends the script well.
    await editor.focus();
    await page.keyboard.insertText('exit 0\n');
    await expect(panel.getByText('Unsaved changes')).toBeVisible();
    await page.keyboard.press('ControlOrMeta+s');
    await expect.poll(() => fs.readFile(file, 'utf8')).toBe('exit 0\nexit 1\n');
    await expect(panel.getByText('Unsaved changes')).toHaveCount(0);
    await page.keyboard.press('Escape');
    await expect(panel).toHaveCount(0);

    await step.getByRole('button', { name: 'Retry step', exact: true }).click();
    await page
      .getByRole('dialog', { name: 'Retry this step?' })
      .getByRole('button', { name: 'Retry', exact: true })
      .click();
    await waitForRunStatus(request, token, dagName, runId, ['succeeded']);
    await expect(step.getByTestId('ww-step-facts-status')).toHaveText(
      'Succeeded',
      { timeout: 60_000 }
    );
  }
);
