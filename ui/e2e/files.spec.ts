// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import fs from 'node:fs/promises';
import path from 'node:path';
import { expect, test } from './helpers/test';
import { loadStack, signInAsAdmin, uniqueName } from './helpers/e2e';

const SCRIPT = '#!/bin/sh\necho loaded\n';

test.describe('Files', () => {
  test.beforeEach(async ({ page }) => {
    await signInAsAdmin(page, { defaultScope: true });
  });

  // The stacks run without git sync.
  test('adds, edits, and deletes a script while Git sync is off', async ({
    page,
  }) => {
    const stack = await loadStack();
    const folder = uniqueName('e2e-files');
    const script = `${folder}/load.sh`;
    const file = path.join(stack.local.dagsDir, folder, 'load.sh');

    await page.goto('/files');
    await expect(page.getByText(/^Git sync is off for /)).toBeVisible();
    await expect(page.getByRole('tablist')).toHaveCount(0);

    await page.getByRole('button', { name: 'Add file' }).click();
    const dialog = page.getByRole('dialog', { name: 'Add file' });
    await dialog.getByLabel('Path').fill(script);
    await dialog.getByRole('button', { name: 'Add', exact: true }).click();

    const row = page.getByRole('treeitem', { name: 'load.sh', exact: true });
    await expect(row).toHaveAttribute('aria-selected', 'true');
    expect(await fs.readFile(file, 'utf8')).toBe('');

    await page.locator('.monaco-editor textarea').first().focus();
    await page.keyboard.insertText(SCRIPT);
    await expect(page.getByText('Unsaved changes')).toBeVisible();
    await page.keyboard.press('ControlOrMeta+s');
    // Desktop Chrome of Playwright says that it runs on Windows, where Monaco
    // would end the lines with CRLF.
    await expect.poll(() => fs.readFile(file, 'utf8')).toBe(SCRIPT);
    await expect(page.getByText('Unsaved changes')).toHaveCount(0);

    await page.getByRole('button', { name: 'Delete', exact: true }).click();
    await page
      .getByRole('dialog', { name: `Delete ${script}?` })
      .getByRole('button', { name: 'Delete' })
      .click();
    await expect(row).toHaveCount(0);
    await expect(fs.access(file)).rejects.toThrow();
  });
});
