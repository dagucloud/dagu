// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { expect, test, type Page } from '@playwright/test';
import fs from 'node:fs';
import path from 'node:path';

const origin = 'https://dagu.localhost';
const keys = fs.readFileSync(
  path.join(__dirname, '../../desktop/splash/keys.js'),
  'utf8'
);
// The app fills in the language of its text, and whether it sets up MCP
// clients, as it fills in the origin.
const bridge = fs
  .readFileSync(
    path.join(__dirname, '../../desktop/src-tauri/src/window/bridge.js'),
    'utf8'
  )
  .replace('/* desktop keys */', keys)
  .replace('__LOCALE__', JSON.stringify('en'))
  .replace('__MCP__', 'true');

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() =>
    Object.defineProperty(navigator, 'platform', { value: 'MacIntel' })
  );
});

test('desktop remaps take effect in the open window @webkit', async ({
  page,
}) => {
  await page.addInitScript({
    content: bridge.replace('__ORIGIN__', JSON.stringify(origin)),
  });
  await page.route(origin + '/*', (route) =>
    route.fulfill({ contentType: 'text/html', body: '<input />' })
  );
  await page.goto(origin + '/dags');
  await page.evaluate(() => {
    history.pushState(null, '', '/dags/backup');
    window.dispatchEvent(
      new CustomEvent('dagu:shortcuts', {
        detail: { back: 'Meta+Shift+B', palette: 'Meta+P' },
      })
    );
  });
  const shortcuts = await page.evaluate(() => {
    const event = new KeyboardEvent('keydown', {
      key: '[',
      metaKey: true,
      cancelable: true,
    });
    window.dispatchEvent(event);
    return {
      previousBackKey: event.defaultPrevented,
      palette: window.daguDesktop?.paletteShortcut?.label,
    };
  });
  expect(shortcuts).toEqual({ previousBackKey: false, palette: '⌘P' });
  await page.locator('input').focus();
  await page.keyboard.press('Meta+Shift+b');
  await expect(page).toHaveURL(origin + '/dags/backup');
  await page.locator('input').blur();
  await page.keyboard.press('Meta+Shift+b');
  await expect(page).toHaveURL(origin + '/dags');
});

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

const english: Record<string, string> = JSON.parse(
  fs.readFileSync(path.join(__dirname, '../../desktop/locales/en.json'), 'utf8')
);
// The app fills each {{key}} mark of the startup page with its text.
const splash = fs
  .readFileSync(path.join(__dirname, '../../desktop/splash/index.html'), 'utf8')
  .replace(/\{\{([\w.]+)\}\}/g, (_, key: string) => english[key] ?? key)
  .replace('<!-- stage -->', 'Connecting to the local service');

function serveMascot(page: Page) {
  return page.route(origin + '/.dagu-desktop/mascot.png', (route) =>
    route.fulfill({
      path: path.join(__dirname, '../../assets/images/mascot.png'),
    })
  );
}

test('desktop startup shows the mascot and respects reduced motion @webkit', async ({
  page,
}) => {
  await page.route(origin + '/dags/backup', (route) =>
    route.fulfill({ contentType: 'text/html', body: splash })
  );
  await serveMascot(page);
  await page.emulateMedia({ reducedMotion: 'no-preference' });
  await page.goto(origin + '/dags/backup');
  const rocket = page.getByRole('button', { name: 'Boost the rocket' });
  await expect(page.locator('img')).toHaveJSProperty('complete', true);
  expect(
    await page.locator('img').evaluate((img) => img.naturalWidth)
  ).toBeGreaterThan(0);
  await expect(rocket).toBeVisible();
  await expect(page.getByRole('status')).toContainText('Connecting');
  await expect(page.getByRole('button', { name: 'Try again' })).toBeHidden();
  await rocket.click();
  await expect(page).toHaveURL(origin + '/dags/backup');
  await page.emulateMedia({ reducedMotion: 'reduce' });
  await expect
    .poll(() => page.evaluate(() => document.getAnimations().length))
    .toBe(0);
  await expect(page.locator('img')).toBeVisible();
});

test('desktop keeps the same mascot through startup and retries @webkit', async ({
  page,
}) => {
  const url = origin + '/dags/backup?remoteNode=local#logs';
  let state: { error: string } | { stage: string } | { ready: true } = {
    error: 'Dagu is not running.',
  };
  let pages = 0;
  await page.clock.install();
  await page.route(origin + '/**', (route) => {
    if (route.request().isNavigationRequest()) pages++;
    return route.fulfill({
      contentType: 'text/html',
      body: 'ready' in state ? 'Backup workflow' : splash,
    });
  });
  await serveMascot(page);
  await page.route(origin + '/.dagu-desktop/startup', (route) =>
    route.fulfill({ json: state })
  );
  await page.goto(url);
  const mascot = await page.locator('img').evaluateHandle((img) => img);
  const status = page.getByRole('status');
  await page.clock.fastForward(3000);
  await expect(status).toContainText('Dagu is not running.');
  state = { stage: 'Preparing your desktop session' };
  await page.getByRole('button', { name: 'Try again' }).click();
  await expect(page.getByText(state.stage)).toBeVisible();
  await expect(page.getByRole('button', { name: 'Try again' })).toBeHidden();
  expect(await mascot.evaluate((img) => img === document.images[0])).toBe(true);
  await expect(page.locator('img')).toBeVisible();
  expect(pages).toBe(1);

  state = { ready: true };
  await page.evaluate(() => window.dispatchEvent(new Event('dagu:startup')));
  await expect(page.getByText('Backup workflow')).toBeVisible();
  await expect(page).toHaveURL(url);
  expect(pages).toBe(2);
});

// While Dagu updates its data, the startup page says what the update waits
// for: the v2 processes and the runs, which it names, and disk space. It
// stops the runs on request with the keyboard. Many runs leave the button
// in the window. A failed request says why and leaves the button working;
// from a request on, the runs show as stopping while they end, also when the
// answer takes long, and when a check from before it ends after it. v2
// processes and runs that Dagu cannot stop get no button. The page counts the items that each step moves. The
// status announces only a change of phase.
test('desktop startup stops the runs that an update waits for @webkit', async ({
  page,
}) => {
  await page.setViewportSize({ width: 800, height: 600 });
  const v2 = [
    'scheduler 7f3a on studio.local',
    'coordinator 9c1e on studio.local',
  ];
  const runs = Array.from({ length: 12 }, (_, i) => `etl:run-${i + 1}`);
  let migration = {
    phase: 'waiting-for-v2',
    waitingFor: v2,
    moved: 0,
    total: 0,
  };
  let answer = Promise.resolve(502);
  let checked = Promise.resolve();
  const requests: string[] = [];
  await page.clock.install();
  await page.route(origin + '/**', (route) =>
    route.fulfill({
      status: 503,
      contentType: 'text/html',
      body: splash.replace('<body>', '<body class="migrating">'),
    })
  );
  await serveMascot(page);
  await page.route(origin + '/.dagu-desktop/startup', async (route) => {
    const json = { stage: 'Dagu is updating its data', migration };
    await checked;
    return route.fulfill({ json });
  });
  await page.route(origin + '/.dagu-desktop/stop-runs', async (route) => {
    requests.push(route.request().method());
    const status = await answer;
    return status === 204
      ? route.fulfill({ status })
      : route.fulfill({
          status,
          json: { code: 'bad_gateway', message: 'Dagu is not running.' },
        });
  });
  await page.goto(origin + '/dags');

  const status = page.getByRole('status');
  await expect(status).toContainText('Waiting for Dagu v2 to stop');
  await expect(page.getByRole('listitem')).toHaveText(v2);
  await expect(page.getByRole('button', { name: /Stop/ })).toBeHidden();

  migration = { ...migration, phase: 'waiting-for-runs', waitingFor: runs };
  await page.clock.fastForward(3000);
  await expect(status).toContainText('Waiting for runs to finish');
  await expect(status).not.toContainText(/\d/);
  await expect(page.getByRole('listitem')).toHaveText(runs);
  const stop = page.getByRole('button', { name: 'Stop 12 runs and update' });
  await expect(stop).toBeInViewport();

  await stop.focus();
  await page.keyboard.press('Enter');
  await expect(page.getByRole('alert')).toHaveText(
    'Dagu did not stop the runs: Dagu is not running.'
  );
  await expect(stop).toHaveAttribute('aria-disabled', 'false');
  let accept = (_: number) => {};
  answer = new Promise((resolve) => (accept = resolve));
  await page.keyboard.press('Enter');
  await expect(status).toContainText('Stopping runs…');
  await expect(page.getByRole('alert')).toHaveText('');
  const check = () => page.waitForRequest(origin + '/.dagu-desktop/startup');
  const showsStopping = async () => {
    await expect(status).toContainText('Stopping runs…');
    await expect(stop).toHaveAttribute('aria-disabled', 'true');
    await expect(stop).toBeFocused();
    await page.keyboard.press('Enter');
    expect(requests).toEqual(['POST', 'POST']);
  };
  for (let i = 0; i < 3; i++) {
    const checks = check();
    await page.clock.fastForward(3000);
    await (await checks).response();
    await showsStopping();
  }
  let end = () => {};
  checked = new Promise((resolve) => (end = resolve));
  const lateCheck = check();
  await page.clock.fastForward(3000);
  const late = await lateCheck;
  const accepted = page.waitForResponse(origin + '/.dagu-desktop/stop-runs');
  accept(204);
  await accepted;
  end();
  await late.response();
  await showsStopping();

  migration = {
    ...migration,
    phase: 'stopping-runs',
    waitingFor: ['etl:run-3'],
  };
  await page.clock.fastForward(3000);
  await expect(page.getByRole('listitem')).toHaveText(['etl:run-3']);
  await expect(
    page.getByRole('button', { name: 'Stop 1 run and update' })
  ).toHaveAttribute('aria-disabled', 'true');

  migration = {
    ...migration,
    phase: 'waiting-for-legacy-runs',
    waitingFor: ['etl:run-20'],
  };
  await page.clock.fastForward(3000);
  await expect(status).toContainText('Waiting for runs to finish');
  await expect(page.getByRole('listitem')).toHaveText(['etl:run-20']);
  await expect(page.getByRole('button', { name: /Stop/ })).toBeHidden();

  migration = { phase: 'moving', waitingFor: [], moved: 0, total: 0 };
  await page.clock.fastForward(3000);
  await expect(status).toContainText('Moving data');
  await expect(page.getByText(/Items moved/)).toBeHidden();
  migration = { ...migration, moved: 1200, total: 4000 };
  await page.clock.fastForward(3000);
  await expect(
    page.getByText('Items moved in this step: 1,200 of 4,000')
  ).toBeVisible();
  await expect(status).not.toContainText(/\d/);

  migration = { ...migration, phase: 'waiting-for-space' };
  await page.clock.fastForward(3000);
  await expect(status).toContainText('Waiting for disk space');
  await expect(page.getByText(/Items moved/)).toBeHidden();
  await expect(page.getByRole('listitem')).toHaveCount(0);
  await expect(page.getByRole('button', { name: /Stop/ })).toBeHidden();
});

for (const retry of ['Try again', 'Meta+r']) {
  test(`desktop ${retry} keeps the full workflow URL @webkit`, async ({
    page,
  }) => {
    await page.addInitScript({
      content: bridge.replace('__ORIGIN__', JSON.stringify(origin)),
    });
    const url = origin + '/dagu/dags/backup?remoteNode=local#logs';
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
    await serveMascot(page);
    await page.route(origin + '/.dagu-desktop/startup', (route) =>
      route.fulfill({ json: { ready: available } })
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

// The sign-in page shows no update, so the app tells of one in a dialog then.
test('a page that shows no update leaves the app to tell of it @webkit', async ({
  page,
}) => {
  await page.addInitScript(() => {
    const calls: string[] = [];
    Object.assign(window, {
      calls,
      __TAURI_INTERNALS__: {
        transformCallback: () => 1,
        invoke: async (command: string) => void calls.push(command),
      },
    });
  });
  await page.addInitScript({
    content: bridge.replace('__ORIGIN__', JSON.stringify(origin)),
  });
  await page.route(origin + '/*', (route) =>
    route.fulfill({ contentType: 'text/html', body: '' })
  );
  await page.goto(origin + '/dags');

  const calls = await page.evaluate(async () => {
    const follow = window.daguDesktop!.followUpdate!;
    const leaveCard = follow(() => {});
    const leaveBanner = follow(() => {});
    leaveCard();
    leaveBanner();
    follow(() => {});
    await new Promise((resolve) => setTimeout(resolve));
    return (window as unknown as { calls: string[] }).calls;
  });

  expect(calls).toEqual(['follow_update', 'leave_update', 'follow_update']);
});
