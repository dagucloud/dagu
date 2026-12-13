// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { expect, test } from '@playwright/test';
import fs from 'node:fs';
import path from 'node:path';

const origin = 'https://dagu.localhost';
const bridge = fs.readFileSync(
  path.join(__dirname, '../../desktop/src-tauri/src/window/bridge.js'),
  'utf8'
);

test('desktop history shortcuts leave editors in control @webkit', async ({
  page,
}) => {
  await page.addInitScript({
    content: bridge.replace('__ORIGIN__', JSON.stringify(origin)),
  });
  await page.route(origin + '/*', (route) =>
    route.fulfill({ contentType: 'text/html', body: '<input />' })
  );
  await page.goto(origin + '/dags');
  await page.evaluate(() => history.pushState(null, '', '/dags/backup'));

  // Dispatch directly so the browser running the test cannot navigate for us.
  const key = (key: string, modifiers: KeyboardEventInit) =>
    page.evaluate(
      ({ key, modifiers }) => {
        const event = new KeyboardEvent('keydown', {
          key,
          ...modifiers,
          bubbles: true,
          cancelable: true,
        });
        document.activeElement!.dispatchEvent(event);
        return event.defaultPrevented;
      },
      { key, modifiers }
    );

  await page.locator('input').focus();
  expect(await key('[', { metaKey: true })).toBe(false);
  expect(await key('ArrowLeft', { altKey: true })).toBe(false);
  await page.locator('input').blur();

  expect(await key('[', { metaKey: true })).toBe(true);
  await expect(page).toHaveURL(origin + '/dags');
  expect(await key('ArrowRight', { altKey: true })).toBe(true);
  await expect(page).toHaveURL(origin + '/dags/backup');
});

for (const retry of ['Try again', 'Meta+r']) {
  test(`desktop ${retry} keeps the full workflow URL @webkit`, async ({
    page,
  }) => {
    await page.addInitScript({
      content: bridge.replace('__ORIGIN__', JSON.stringify(origin)),
    });
    const url = origin + '/dagu/dags/backup?remoteNode=local#logs';
    const splash = fs.readFileSync(
      path.join(__dirname, '../../desktop/splash/index.html'),
      'utf8'
    );
    let available = false;
    await page.route(origin + '/**', (route) =>
      route.fulfill({
        status: available ? 200 : 502,
        contentType: 'text/html',
        body: available
          ? 'Backup workflow'
          : splash.replace('<!-- reason -->', 'Dagu is not running.'),
      })
    );
    await page.goto(url);
    available = true;
    if (retry === 'Try again') {
      await page.getByRole('button', { name: retry }).click();
    } else {
      await page.keyboard.press(retry);
    }
    await expect(page.getByText('Backup workflow')).toBeVisible();
    await expect(page).toHaveURL(url);
  });
}
