// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { expect, test, type Page } from '@playwright/test';
import path from 'node:path';

// Load the bundled desktop pages with their native command boundary stubbed.
async function openPanel(
  page: Page,
  panel: 'settings' | 'welcome',
  invoke: (command: string, args?: Record<string, unknown>) => unknown
) {
  await page.setViewportSize({
    width: 560,
    height: panel === 'settings' ? 760 : 640,
  });
  await page.exposeFunction('invoke', invoke);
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
  port: 8080,
  url: 'http://127.0.0.1:8080',
  coordinator: false,
  browserPassword: true,
  commandLineTool: true,
  mcpClients: [{ id: 'cursor', name: 'Cursor' }],
  notices: true,
  removable: true,
  removeLabel: 'Remove Background Service…',
};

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
