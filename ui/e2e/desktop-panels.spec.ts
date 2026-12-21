// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { expect, test, type Page } from '@playwright/test';
import { readFileSync } from 'node:fs';
import path from 'node:path';

// The texts that the app gives the panels in English.
const messages = {
  locale: 'en',
  messages: JSON.parse(
    readFileSync(path.join(__dirname, '../../desktop/locales/en.json'), 'utf8')
  ),
};

const notifications = {
  permission: 'allowed',
  settings: 'System Settings',
  muted: [] as string[],
  mutedWorkflows: [] as { namespace: string; name: string }[],
  mutedNamespaces: [] as string[],
  updates: true,
};

// Load the bundled desktop pages with their native command boundary stubbed.
// The panels read the notifications apart from their own view.
async function openPanel(
  page: Page,
  panel: 'settings' | 'welcome' | 'shortcuts',
  invoke: (command: string, args?: Record<string, unknown>) => unknown,
  readNotifications: () => unknown = () => notifications
) {
  await page.setViewportSize({
    width: 560,
    height: panel === 'settings' ? 760 : 740,
  });
  await page.exposeFunction(
    'invoke',
    (command: string, args?: Record<string, unknown>) =>
      command === 'read_messages'
        ? messages
        : command === 'read_notifications'
          ? readNotifications()
          : invoke(command, args)
  );
  await page.addInitScript(
    'window.__TAURI_INTERNALS__ = { invoke: window.invoke }'
  );
  await page.route('https://tauri.localhost/*', (route) =>
    route.fulfill({
      path: path.join(
        __dirname,
        '../../desktop/splash',
        path.basename(route.request().url())
      ),
      headers: { 'Content-Security-Policy': "default-src 'self'" },
    })
  );
  await page.goto(`https://tauri.localhost/${panel}.html`);
}

const settings = {
  trayAvailable: true,
  schedulesPaused: false,
  startup: {
    launchAtLogin: true,
    startMinimized: true,
  },
  port: 8080,
  url: 'http://127.0.0.1:8080',
  coordinator: false,
  browserPassword: true,
  commandLineTool: true,
  mcpClients: [{ id: 'cursor', name: 'Cursor' }],
  notices: true,
  removable: false,
};

test('desktop shortcuts can be changed, cancelled and reset @webkit', async ({
  page,
}) => {
  let saved: Record<string, string> = {};
  await page.addInitScript(() =>
    Object.defineProperty(navigator, 'platform', { value: 'MacIntel' })
  );
  await openPanel(page, 'shortcuts', (command, args) => {
    if (command === 'read_shortcuts') return saved;
    if (command === 'save_shortcuts') {
      saved = args!.bindings as Record<string, string>;
    }
  });
  const search = page.getByRole('button', { name: /Command palette/ });
  const status = page.getByRole('status');
  await expect(search).toContainText('⌘K');
  await search.click();
  await page.keyboard.press('Meta+r');
  await expect(status).toContainText('Reload');
  await page.keyboard.press('Meta+c');
  await expect(status).toContainText('reserved');
  await page.keyboard.press('Escape');
  await expect(search).toContainText('⌘K');
  expect(saved).toEqual({});

  await search.click();
  await page.keyboard.press('Meta+Shift+p');
  await expect(search).toContainText('⇧⌘P');
  expect(saved).toEqual({ palette: 'Meta+Shift+P' });
  await page.reload();
  await expect(search).toContainText('⇧⌘P');
  await page.getByRole('button', { name: 'Restore defaults' }).click();
  await expect(search).toContainText('⌘K');
  expect(saved).toEqual({});
});

test('desktop keeps the last shortcut if saving fails @webkit', async ({
  page,
}) => {
  await page.addInitScript(() =>
    Object.defineProperty(navigator, 'platform', { value: 'MacIntel' })
  );
  await openPanel(page, 'shortcuts', (command) => {
    if (command === 'read_shortcuts') return { help: 'Meta+Shift+H' };
    throw new Error('Unable to write shortcuts');
  });
  const help = page.getByRole('button', { name: /Keyboard shortcuts/ });
  await help.click();
  await page.keyboard.press('Meta+Shift+j');
  await expect(page.getByRole('status')).toContainText(
    'Unable to write shortcuts'
  );
  await expect(help).toContainText('⇧⌘H');
  await expect(help).toBeEnabled();
});

test('desktop startup remembers the window choice across login changes @webkit', async ({
  page,
}) => {
  let startup = settings.startup;
  await openPanel(page, 'settings', (command, args) => {
    if (command === 'read_settings') return { ...settings, startup };
    if (command === 'save_startup') {
      startup = args!.startup as typeof startup;
    }
  });
  const login = page.getByRole('checkbox', { name: /Launch at login/ });
  const minimized = page.getByRole('checkbox', { name: /Start minimized/ });
  await expect(login).toBeChecked();
  await expect(minimized).toBeChecked();
  await minimized.uncheck();
  await login.uncheck();
  await expect(minimized).toBeDisabled();
  await expect(login).toBeEnabled();
  await page.reload();
  await expect(login).toBeEnabled();
  await expect(login).not.toBeChecked();
  await login.check();
  await expect(minimized).toBeEnabled();
  await expect(minimized).not.toBeChecked();
});

test('desktop settings pause and resume schedules without stopping Dagu @webkit', async ({
  page,
}) => {
  const actions: unknown[] = [];
  let schedulesPaused = false;
  await openPanel(page, 'settings', (command, args) => {
    if (command === 'read_settings') return { ...settings, schedulesPaused };
    actions.push([command, args]);
    schedulesPaused = args?.paused === true;
  });
  const pause = page.getByRole('button', { name: 'Pause Schedules' });
  const resume = page.getByRole('button', { name: 'Resume Schedules' });
  await pause.click();
  await expect(resume).toBeEnabled();
  await expect(page.getByText(settings.url)).toBeVisible();
  await resume.click();
  await expect(pause).toBeEnabled();
  expect(actions).toEqual([
    ['set_schedules_paused', { paused: true }],
    ['set_schedules_paused', { paused: false }],
  ]);
});

test('desktop settings report an unavailable scheduler @webkit', async ({
  page,
}) => {
  await openPanel(page, 'settings', () => ({
    ...settings,
    schedulesPaused: null,
  }));
  await expect(page.getByText('Schedule status unavailable.')).toBeVisible();
  await expect(
    page.getByRole('button', { name: 'Pause Schedules' })
  ).toBeDisabled();
});

test('desktop settings stay steady while a switch saves @webkit', async ({
  page,
}) => {
  let resume!: () => void;
  const pending = new Promise<void>((resolve) => {
    resume = resolve;
  });
  let startup = settings.startup;
  await openPanel(page, 'settings', async (command, args) => {
    if (command === 'read_settings') {
      return {
        ...settings,
        startup,
        mcpClients: [...settings.mcpClients, { id: 'vscode', name: 'VS Code' }],
      };
    }
    await pending;
    startup = args!.startup as typeof startup;
  });
  const toggle = page.getByRole('checkbox', { name: /Start minimized/ });
  const form = page.getByRole('group');
  const main = page.getByRole('main');
  const button = page.getByRole('button', { name: 'Install CLI…' });
  const client = page.getByRole('combobox', { name: 'Client' });
  await expect(page.getByText('2 detected')).toBeVisible();
  await client.selectOption('vscode');
  await expect(toggle).toBeEnabled();
  const bounds = await main.boundingBox();
  await toggle.uncheck();
  await expect(button).toBeDisabled();
  await expect(form).toHaveCSS('opacity', '1');
  await expect(button).toHaveCSS('opacity', '1');
  expect(await main.boundingBox()).toEqual(bounds);
  resume();
  await expect(button).toBeEnabled();
  await expect(client).toHaveValue('vscode');
  await expect(toggle).not.toBeChecked();
  expect(await main.boundingBox()).toEqual(bounds);
});

test('desktop startup restores the login choice on failure @webkit', async ({
  page,
}) => {
  await openPanel(page, 'settings', (command) => {
    if (command === 'read_settings') {
      return { ...settings, trayAvailable: false };
    }
    throw new Error('Cannot update the login item');
  });
  const login = page.getByRole('checkbox', { name: /Launch at login/ });
  await expect(
    page.getByRole('checkbox', { name: /Start minimized/ })
  ).toBeDisabled();
  // The failed save checks the box again at once, so uncheck() could find
  // it checked after its click.
  await login.click();
  await expect(page.getByRole('status')).toContainText(
    'Cannot update the login item'
  );
  await expect(login).toBeChecked();
  await expect(login).toBeEnabled();
});

test('desktop skips unchanged ports and protects edits on refocus @webkit', async ({
  page,
}) => {
  const saves: unknown[] = [];
  await openPanel(page, 'settings', (command, args) => {
    if (command === 'read_settings') return settings;
    saves.push(args);
  });
  const port = page.getByRole('spinbutton', { name: /Port/i });
  await expect(port).toHaveValue('8080');
  await port.press('Enter');
  await expect(page.getByRole('button', { name: /Save/ })).toBeDisabled();
  expect(saves).toEqual([]);
  await port.fill('9000');
  await page.evaluate(() => window.dispatchEvent(new Event('focus')));
  await expect(port).toHaveValue('9000');
  await port.press('Escape');
  await expect(port).toHaveValue('8080');
});

test('desktop reconciles a failed restart and keeps the error visible @webkit', async ({
  page,
}) => {
  await openPanel(page, 'settings', (command) => {
    if (command === 'read_settings') return settings;
    throw new Error('Could not restart Dagu');
  });
  const port = page.getByRole('spinbutton', { name: /Port/i });
  await expect(port).toHaveValue('8080');
  await port.fill('9000');
  const coordinator = page.getByRole('checkbox', { name: /coordinator/i });
  await coordinator.click();
  await expect(page.getByRole('status')).toContainText(
    'Could not restart Dagu'
  );
  await expect(coordinator).not.toBeChecked();
  await expect(port).toHaveValue('9000');
  await expect(page.getByRole('status')).toBeInViewport();
});

test('desktop shows a port saved before a restart failure @webkit', async ({
  page,
}) => {
  let port = settings.port;
  await openPanel(page, 'settings', (command, args) => {
    if (command === 'read_settings') return { ...settings, port };
    port = Number(args?.port);
    throw new Error('Restart timed out');
  });
  const input = page.getByRole('spinbutton', { name: /Port/i });
  await expect(input).toHaveValue('8080');
  await input.fill('9000');
  await input.press('Enter');
  await expect(page.getByRole('status')).toContainText('Restart timed out');
  await expect(input).toBeEnabled();
  // An answer to the notification question of the welcome panel leaves the
  // error alone.
  await page.evaluate(() => window.dispatchEvent(new Event('dagu:refresh')));
  await expect(page.getByRole('status')).toContainText('Restart timed out');
  await expect(input).toHaveValue('9000');
  await expect(page.getByRole('button', { name: /Save/ })).toBeDisabled();
});

test('desktop serializes restarts and shows the saved address @webkit', async ({
  page,
}) => {
  let view = settings;
  let resume!: () => void;
  const pending = new Promise<void>((resolve) => {
    resume = resolve;
  });
  await openPanel(page, 'settings', async (command, args) => {
    if (command === 'read_settings') return view;
    expect(args).toEqual({ port: 9000 });
    await pending;
    view = { ...settings, port: 9000, url: 'http://127.0.0.1:9000' };
  });
  const port = page.getByRole('spinbutton', { name: /Port/i });
  await expect(port).toHaveValue('8080');
  await port.fill('9000');
  await port.press('Enter');
  const coordinator = page.getByRole('checkbox', { name: /coordinator/i });
  await expect(coordinator).toBeDisabled();
  resume();
  await expect(page.getByText('http://127.0.0.1:9000')).toBeVisible();
  await expect(coordinator).toBeEnabled();
});

test('welcome keeps only the selected credentials across refocus @webkit', async ({
  page,
}) => {
  const kept: unknown[] = [];
  await openPanel(page, 'welcome', (command, args) => {
    if (command === 'read_welcome') {
      return { credentials: ['FIRST', 'SECOND'], unsupported: [] };
    }
    kept.push(args);
  });
  const keep = page.getByRole('button', { name: /Keep/ });
  await page.getByLabel('FIRST').uncheck();
  await page.getByLabel('SECOND').uncheck();
  await expect(keep).toBeDisabled();
  await page.getByLabel('SECOND').check();
  await page.evaluate(() => window.dispatchEvent(new Event('focus')));
  await keep.click();
  await expect.poll(() => kept).toEqual([{ names: ['SECOND'] }]);
});

test('desktop copies the full certificate path from settings @webkit', async ({
  page,
}) => {
  const caFile = '/Users/ada/' + 'long path/'.repeat(12) + 'peer-ca.crt';
  const copied: string[] = [];
  await page.exposeFunction('copyText', (text: string) => copied.push(text));
  await page.addInitScript(
    'Object.defineProperty(navigator, "clipboard", { value: { writeText: window.copyText } })'
  );
  await openPanel(page, 'settings', () => ({
    ...settings,
    coordinator: true,
    caFile,
  }));
  await page.getByRole('button', { name: 'Copy certificate path' }).click();
  await expect(page.getByRole('status')).toHaveText('Copied to clipboard.');
  expect(copied).toEqual([caFile]);
});

test('welcome recovers from a failed read and closes on Escape @webkit', async ({
  page,
}) => {
  let ready = false;
  const calls: string[] = [];
  await openPanel(page, 'welcome', (command) => {
    if (command !== 'read_welcome') return calls.push(command);
    if (!ready) throw new Error('Profile unavailable');
    return { dataDir: '/data', credentials: [], unsupported: [] };
  });
  await expect(page.getByRole('status')).toContainText('Profile unavailable');
  ready = true;
  await page.getByRole('button', { name: 'Retry' }).click();
  await expect(page.getByText('/data')).toBeVisible();
  await page.keyboard.press('Escape');
  await expect.poll(() => calls).toEqual(['plugin:window|close']);
});

// The panels show the language of the app, and a pick there sets it.
test('settings picks the language of the app @webkit', async ({ page }) => {
  const picked: unknown[] = [];
  await openPanel(page, 'settings', (command, args) => {
    if (command === 'read_settings') return settings;
    if (command === 'set_locale') picked.push(args);
    return null;
  });
  const language = page.getByRole('combobox', { name: /Display language/ });
  await expect(language).toHaveValue('en');

  await language.selectOption('ja');
  await expect.poll(() => picked).toEqual([{ locale: 'ja' }]);
});

// Each status of a run has its own switch, on until the user turns it off.
test('settings turns off the notices of one status @webkit', async ({
  page,
}) => {
  const saved: unknown[] = [];
  let muted: string[] = [];
  await openPanel(
    page,
    'settings',
    (command, args) => {
      if (command === 'read_settings') return settings;
      saved.push(args);
      muted = args?.on ? [] : [String(args?.key)];
      return null;
    },
    () => ({ ...notifications, muted })
  );
  const succeeded = page.getByRole('checkbox', { name: /^Succeeded/ });
  await expect(succeeded).toBeChecked();

  await succeeded.uncheck();
  await expect.poll(() => saved).toEqual([{ key: 'succeeded', on: false }]);
  await expect(succeeded).not.toBeChecked();
  await expect(page.getByRole('checkbox', { name: /^Failed/ })).toBeChecked();
  await expect(page.getByRole('checkbox', { name: /^Updates/ })).toBeChecked();
});

// Each muted workflow and namespace has an Unmute button, and a workflow
// names its namespace. From the keyboard, the focus moves on to the next
// one, or to the list's heading once it is empty. The notifications reach
// the page after the view, so they come late here.
test('settings unmutes a muted workflow or namespace @webkit', async ({
  page,
}) => {
  const saved: unknown[] = [];
  const muted = {
    workflow: [{ namespace: 'data', name: 'etl' }],
    namespace: ['ops'],
  };
  await openPanel(
    page,
    'settings',
    (command, args) => {
      if (command === 'read_settings') return settings;
      saved.push(args);
      const { kind, name } = args!.source as {
        kind: keyof typeof muted;
        name: string;
      };
      if (kind === 'workflow') {
        muted.workflow = muted.workflow.filter(
          (listed) => listed.name !== name
        );
      } else {
        muted.namespace = muted.namespace.filter((listed) => listed !== name);
      }
      return null;
    },
    async () => {
      const read = {
        ...notifications,
        mutedWorkflows: muted.workflow,
        mutedNamespaces: muted.namespace,
      };
      await new Promise((resolve) => setTimeout(resolve, 300));
      return read;
    }
  );
  const hint = page.locator('#muted-hint');
  await expect(hint).toHaveText(messages.messages['notifications.mutedHint']);

  await expect(page.getByText('Workflow in data')).toBeVisible();
  await page.getByRole('button', { name: 'Unmute etl (data)' }).focus();
  await page.keyboard.press('Enter');

  await expect(
    page.getByRole('button', { name: 'Unmute etl (data)' })
  ).toHaveCount(0);
  const ops = page.getByRole('button', { name: 'Unmute ops' });
  await expect(ops).toBeFocused();

  await page.keyboard.press('Enter');

  await expect(hint).toHaveText(messages.messages['notifications.mutedNone']);
  await expect(page.getByRole('heading', { name: 'Muted' })).toBeFocused();
  expect(saved).toEqual([
    {
      source: { kind: 'workflow', namespace: 'data', name: 'etl' },
      muted: false,
    },
    { source: { kind: 'namespace', name: 'ops' }, muted: false },
  ]);
});

test('welcome asks to allow notifications, then opens their settings @webkit', async ({
  page,
}) => {
  let permission = 'notAsked';
  const calls: string[] = [];
  const asked = 'Choose Allow in the notification that just appeared.';
  await openPanel(
    page,
    'welcome',
    (command) => {
      if (command === 'read_welcome') {
        return { credentials: [], unsupported: [] };
      }
      calls.push(command);
      return permission === 'notAsked' ? asked : '';
    },
    () => ({ ...notifications, permission })
  );
  await page.getByRole('button', { name: 'Turn On…' }).click();
  await expect(page.getByRole('status')).toHaveText(asked);
  // The app has the panel read its view again once the user answers.
  permission = 'denied';
  await page.evaluate(() => window.dispatchEvent(new Event('dagu:refresh')));
  await expect(
    page.getByText(
      'Off. Turn on notifications for Dagu Desktop in System Settings.'
    )
  ).toBeVisible();
  // An empty status is hidden, which getByRole leaves out.
  await expect(page.locator('#status')).toBeEmpty();
  await page.getByRole('button', { name: 'Open System Settings…' }).click();
  await expect
    .poll(() => calls)
    .toEqual(['set_up_notifications', 'set_up_notifications']);
});
