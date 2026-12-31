// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  canvasNode,
  dagPath,
  expect,
  openWorkspace,
  signIn,
  test,
} from './fixtures';

// A render without end freezes the tab only on some of the moves: it takes a
// certain count of React updates before the move. This many moves meet it.
const MOVES = 20;

test(
  'goes Back and Forward between two workflows',
  {
    tag: '@desktop',
  },
  async ({ page, inlineDAG }) => {
    await signIn(page);
    const first = await inlineDAG('steps:\n  - name: one\n    run: echo 1\n');
    const second = await inlineDAG('steps:\n  - name: two\n    run: echo 2\n');
    await openWorkspace(page, dagPath(first.fileName));
    // The command palette opens the second workflow without a page load.
    await page.keyboard.press('ControlOrMeta+k');
    const palette = page.getByRole('dialog', { name: 'Command palette' });
    await expect(palette).toBeVisible();
    await page.keyboard.type(second.dagName);
    await palette
      .getByRole('option', { name: new RegExp(`^${second.dagName}`) })
      .click();
    const step = canvasNode(page, 'steps[0]');
    await expect(step).toContainText('two', { timeout: 30_000 });

    for (let move = 1; move <= MOVES; move++) {
      const back = move % 2 === 1;
      // Not page.goBack(): it waits for an answer of the page, which a frozen
      // tab never gives.
      await page.evaluate(
        (delta) => setTimeout(() => history.go(delta)),
        back ? -1 : 1
      );
      await expect(step, `move ${move}`).toContainText(back ? 'one' : 'two', {
        timeout: 10_000,
      });
    }
  }
);
