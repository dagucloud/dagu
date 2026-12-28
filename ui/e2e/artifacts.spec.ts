// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { expect, test } from './helpers/test';
import {
  enqueueDAG,
  loadStack,
  loginViaAPI,
  signInAsAdmin,
  uniqueName,
  waitForDAGAvailable,
  waitForRunStatus,
  writeLocalDAG,
} from './helpers/e2e';

test('browses artifacts and returns from previews with the keyboard', async ({
  page,
  request,
}, testInfo) => {
  const stack = await loadStack();
  const token = await loginViaAPI(
    request,
    stack.auth.adminUsername,
    stack.auth.adminPassword
  );
  const name = uniqueName('e2e-artifacts');
  const fileName = await writeLocalDAG(
    name,
    `
name: ${name}
type: graph
steps:
  - id: first
    action: artifact.write
    with:
      path: a/a.txt
      content: First artifact
  - id: second
    action: artifact.write
    with:
      path: a/b.txt
      content: |
        ${Array.from({ length: 100 }, (_, i) => `Artifact line ${i}`).join('\n        ')}
  - id: html
    action: artifact.write
    with:
      path: z/report.html
      content: '<h1>Artifact report</h1><button>Embedded control</button>'
`
  );
  await waitForDAGAvailable(request, token, fileName);
  const olderRun = await enqueueDAG(request, token, fileName);
  await waitForRunStatus(request, token, name, olderRun, ['succeeded']);
  const newerRun = await enqueueDAG(request, token, fileName);
  await waitForRunStatus(request, token, name, newerRun, ['succeeded']);

  await signInAsAdmin(page);
  await page.goto(`/artifacts?name=${encodeURIComponent(name)}`);
  const tree = page.getByRole('tree', { name: 'Artifacts', exact: true });
  const first = tree.getByRole('treeitem', { name: 'a.txt', exact: true });
  const second = tree.getByRole('treeitem', { name: 'b.txt', exact: true });
  await expect(first).toBeFocused();
  await page.keyboard.press('j');
  await expect(second).toBeFocused();
  await page.keyboard.press('Enter');
  const preview = page.getByRole('region', { name: 'b.txt', exact: true });
  await expect(preview).toBeFocused();
  await expect(preview).toContainText('Artifact line 99');
  await page.keyboard.press('ArrowDown');
  await expect
    .poll(() => preview.evaluate((element) => element.scrollTop))
    .toBeGreaterThan(0);
  await expect(second).toHaveAttribute('aria-selected', 'true');
  await page.keyboard.press('Escape');
  await expect(second).toBeFocused();

  await page.keyboard.press('j');
  const folder = tree.getByRole('treeitem', { name: 'z', exact: true });
  await expect(folder).toBeFocused();
  await page.keyboard.press('ArrowRight');
  await page.keyboard.press('ArrowRight');
  const html = tree.getByRole('treeitem', { name: 'report.html', exact: true });
  await expect(html).toBeFocused();
  await page.keyboard.press('Enter');
  const htmlPreview = page.getByRole('region', {
    name: 'report.html',
    exact: true,
  });
  await expect(htmlPreview).toBeFocused();
  await expect(
    page
      .frameLocator('iframe[title="HTML artifact preview"]')
      .getByRole('heading', { name: 'Artifact report' })
  ).toBeVisible();
  // The preview fills the panel, less its padding, and keeps the light scheme
  // of its white background in the dark theme.
  const htmlFrame = page.getByTitle('HTML artifact preview');
  await expect
    .poll(async () => {
      const panel = await htmlPreview.boundingBox();
      const frame = await htmlFrame.boundingBox();
      return panel && frame ? panel.height - frame.height : Infinity;
    })
    .toBeLessThanOrEqual(40);
  await page.emulateMedia({ colorScheme: 'dark' });
  await expect(page.locator('html')).toHaveCSS('color-scheme', 'dark');
  await expect(htmlFrame).toHaveCSS('color-scheme', 'light');
  await page.emulateMedia({ colorScheme: null });
  await page.keyboard.press('Tab');
  const embeddedControl = page
    .frameLocator('iframe[title="HTML artifact preview"]')
    .getByRole('button', { name: 'Embedded control' });
  await expect(embeddedControl).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(embeddedControl).toBeFocused();
  await page.keyboard.press('Shift+Tab');
  await expect(
    page.getByRole('button', { name: 'Download', exact: true })
  ).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(html).toBeFocused();
  await page.keyboard.press('j');
  await expect(
    tree.getByRole('treeitem', { name, exact: true }).nth(1)
  ).toBeFocused();
  await page.keyboard.press('Enter');
  await page.keyboard.press('ArrowRight');
  await page.keyboard.press('ArrowRight');
  await page.keyboard.press('ArrowRight');
  await expect(first.nth(1)).toBeFocused();
  await page.keyboard.press('Tab');
  await expect(
    page.getByRole('link', { name: 'Open DAG run', exact: true })
  ).toBeFocused();
  await expect(
    page.getByRole('link', { name: 'Open DAG run', exact: true })
  ).toHaveAttribute('href', `/dags/${name}?remoteNode=local&run=${olderRun}`);
  await page.keyboard.press('Shift+Tab');
  await page.keyboard.press('/');
  const filter = page.getByPlaceholder('Filter by file name...');
  await expect(filter).toBeFocused();
  await filter.pressSequentially('jk');
  await expect(filter).toHaveValue('jk');
  await page.keyboard.press('Escape');
  await expect(first.nth(1)).toBeFocused();
  await page.screenshot({ path: testInfo.outputPath('artifact-keyboard.png') });

  await page.goto(`/dag-runs/${name}/${newerRun}?tab=artifacts`);
  const runFile = page.getByRole('treeitem', { name: 'a.txt', exact: true });
  await runFile.focus();
  await page.keyboard.press('j');
  await expect(
    page.getByRole('treeitem', { name: 'b.txt', exact: true })
  ).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(
    page.getByRole('region', { name: 'b.txt', exact: true })
  ).toBeFocused();
  await page.keyboard.press('Escape');
  await page.keyboard.press('k');
  await expect(runFile).toBeFocused();
});

test('shows a saved diff as one', async ({ page, request }) => {
  const stack = await loadStack();
  const token = await loginViaAPI(
    request,
    stack.auth.adminUsername,
    stack.auth.adminPassword
  );
  const name = uniqueName('e2e-diff-artifact');
  const fileName = await writeLocalDAG(
    name,
    `
name: ${name}
steps:
  - id: diff
    action: artifact.write
    with:
      path: changes.diff
      content: |
        diff --git a/app.py b/app.py
        index 35340d6..3f821d1 100644
        --- a/app.py
        +++ b/app.py
        @@ -1,2 +1,2 @@
         def greet(name):
        -    return "Hello, " + name
        +    return f"Hello, {name}!"
        diff --git a/old.md b/new.md
        similarity index 100%
        rename from old.md
        rename to new.md
        diff --git a/passwd b/passwd
        new file mode 120000
        index 0000000..3594e94
        --- /dev/null
        +++ b/passwd
        @@ -0,0 +1 @@
        +/etc/passwd
        \\ No newline at end of file
        diff --git "a/invoice\\342\\200\\256fdp.exe" "b/invoice\\342\\200\\256fdp.exe"
        new file mode 100644
        index 0000000..e86802d
        diff --git a/two  spaces.txt b/two  spaces.txt
        new file mode 100644
        index 0000000..e69de29
`
  );
  await waitForDAGAvailable(request, token, fileName);
  const run = await enqueueDAG(request, token, fileName);
  await waitForRunStatus(request, token, name, run, ['succeeded']);

  await signInAsAdmin(page);
  await page.goto(`/dag-runs/${name}/${run}?tab=artifacts`);
  await page
    .getByRole('treeitem', { name: 'changes.diff', exact: true })
    .click();
  const preview = page.getByRole('region', {
    name: 'changes.diff',
    exact: true,
  });
  const files = preview.getByRole('navigation', { name: '5 changed files' });
  await expect(files.getByRole('button')).toHaveText([
    'app.py +1 −1',
    'old.md → new.md Renamed file +0 −0',
    'passwd New file Symbolic link +1 −0',
    // U+202E, which would show the name as "invoiceexe.pdf".
    '"invoice\\342\\200\\256fdp.exe" New file +0 −0',
    'two  spaces.txt New file +0 −0',
  ]);
  // Matching text collapses spaces, and the text as it shows keeps them.
  const twoSpaces = files.getByText('two  spaces.txt', { exact: true });
  expect(await twoSpaces.evaluate((path) => path.innerText)).toBe(
    'two  spaces.txt'
  );
  // The header of the file, which the list leads to, folds it.
  const file = (expanded: boolean) =>
    preview.getByRole('button', { name: 'app.py +1 −1', expanded });
  await expect(file(true)).toBeVisible();
  const added = preview.getByText('return f"Hello, {name}!"').locator('..');
  const removed = preview.getByText('return "Hello, " + name').locator('..');
  await expect(added).toHaveText(/^2\+/);
  await expect(removed).toHaveText(/^2-/);

  // Added and removed lines have backgrounds of their own in both themes.
  for (const colorScheme of ['light', 'dark'] as const) {
    await page.emulateMedia({ colorScheme });
    const backgrounds = await Promise.all(
      [added, removed].map((row) =>
        row.evaluate((element) => getComputedStyle(element).backgroundColor)
      )
    );
    expect(backgrounds[0]).not.toBe(backgrounds[1]);
    expect(backgrounds).not.toContain('rgba(0, 0, 0, 0)');
  }
  await page.emulateMedia({ colorScheme: null });

  await file(true).click();
  await expect(file(false)).toBeVisible();
  await expect(added).toBeHidden();

  await page.getByRole('button', { name: 'Raw', exact: true }).click();
  await expect(preview.locator('pre')).toContainText(
    'diff --git a/app.py b/app.py'
  );
});
