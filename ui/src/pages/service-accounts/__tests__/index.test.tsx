// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { Link, MemoryRouter, Route, Routes } from 'react-router-dom';
import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import {
  APIKeyAllowedSurfaces,
  APIKeyAttributionClass,
  ServiceAccountManager,
  UserRole,
  type components,
} from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import { AuthProvider, useCanManageAPIKeys } from '@/contexts/AuthContext';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import dayjs from '@/lib/dayjs';
import userEvent from '@/test/userEvent';
import ServiceAccountsPage from '..';
import ServiceAccountPage from '../ServiceAccountPage';

type ServiceAccount = components['schemas']['ServiceAccount'];
type APIKey = components['schemas']['APIKey'];

const client = vi.hoisted(() => ({
  GET: vi.fn(),
  POST: vi.fn(),
  PATCH: vi.fn(),
  DELETE: vi.fn(),
}));

vi.mock('@/hooks/api', () => ({ useClient: () => client }));

const appBarValue = {
  title: '',
  setTitle: () => undefined,
  remoteNodes: ['local'],
  setRemoteNodes: () => undefined,
  selectedRemoteNode: 'local',
  selectRemoteNode: () => undefined,
  workspaces: [],
};

const ciBot: ServiceAccount = {
  id: 'sa-1',
  name: 'ci-bot',
  description: 'Deploys from CI',
  role: UserRole.operator,
  workspaceAccess: { all: true, grants: [] },
  disabled: false,
  keyCount: 2,
  lastUsedAt: '2026-05-22T10:30:00Z',
  createdAt: '2026-05-01T00:00:00Z',
  createdBy: 'admin',
  updatedAt: '2026-05-01T00:00:00Z',
};

const ciKey: APIKey = {
  id: 'key-1',
  name: 'ci-bot-1',
  role: UserRole.operator,
  workspaceAccess: { all: true, grants: [] },
  allowedSurfaces: [APIKeyAllowedSurfaces.rest_api],
  attributionClass: APIKeyAttributionClass.service_account,
  serviceAccountId: 'sa-1',
  serviceAccountName: 'ci-bot',
  keyPrefix: 'dagu_abc',
  createdAt: '2026-05-01T00:00:00Z',
  updatedAt: '2026-05-01T00:00:00Z',
  createdBy: 'admin',
  lastUsedAt: null,
};

/** An answer of the API client: data on success, error otherwise. */
function answer(status: number, body?: unknown) {
  const ok = status < 300;
  return {
    data: ok ? body : undefined,
    error: ok ? undefined : body,
    response: { ok, status },
  };
}

// Basic auth: the real auth hooks answer without a request, and the user
// counts as an admin there, as on such a server.
const config = {
  basePath: '/',
  apiURL: '/api/v1',
  authMode: 'basic',
  setupRequired: false,
} as Config;

function renderAt(path: string, extra?: React.ReactNode, remoteNode = 'local') {
  render(
    <ConfigContext.Provider value={config}>
      <AuthProvider>
        <AppBarContext.Provider
          value={{ ...appBarValue, selectedRemoteNode: remoteNode }}
        >
          <MemoryRouter initialEntries={[path]}>
            <Routes>
              <Route
                path="/service-accounts"
                element={<ServiceAccountsPage />}
              />
              <Route
                path="/service-accounts/:serviceAccountId"
                element={<ServiceAccountPage />}
              />
            </Routes>
            {extra}
          </MemoryRouter>
        </AppBarContext.Provider>
      </AuthProvider>
    </ConfigContext.Provider>
  );
}

/** Shows whether the real permission hook lets the user open the pages. */
function PermissionProbe() {
  return useCanManageAPIKeys() ? <span>may manage</span> : null;
}

/** Opens ci-bot's page, whose account holds one key unless keys says. */
async function openAccount(
  account: ServiceAccount = ciBot,
  keys: APIKey[] = [ciKey]
) {
  client.GET.mockResolvedValue(
    answer(200, { serviceAccount: account, apiKeys: keys })
  );
  renderAt('/service-accounts/sa-1');
  await screen.findByRole('heading', { name: /ci-bot/ });
}

/** Opens the account dialog once the list has answered. */
async function openCreateAccount() {
  const button = await screen.findByRole('button', { name: 'Create account' });
  await waitFor(() => expect(button).toBeEnabled());
  await userEvent.setup().click(button);
}

/** Fills in the key dialog with a name and submits it. */
async function createKey(name: string) {
  const user = userEvent.setup();
  await user.click(screen.getByRole('button', { name: 'Create key' }));
  const dialog = await screen.findByRole('dialog');
  await user.type(within(dialog).getByLabelText('Name'), name);
  await user.click(within(dialog).getByRole('button', { name: 'Create key' }));
  return dialog;
}

/** Opens the Rotate dialog of ci-bot-1. */
async function openRotate() {
  const user = userEvent.setup();
  await user.click(
    screen.getByRole('button', { name: 'Actions for ci-bot-1' })
  );
  await user.click(await screen.findByRole('menuitem', { name: 'Rotate' }));
  return screen.findByRole('dialog');
}

const DAY = 24 * 60 * 60 * 1000;

describe('Service accounts', () => {
  beforeEach(() => {
    Object.values(client).forEach((fn) => fn.mockReset());
  });

  afterEach(() => {
    vi.clearAllMocks();
  });

  it('lists accounts with their access, key count, last use, and state', async () => {
    client.GET.mockResolvedValue(
      answer(200, {
        serviceAccounts: [
          ciBot,
          { ...ciBot, id: 'sa-2', name: 'old-bot', disabled: true },
        ],
      })
    );
    renderAt('/service-accounts');

    const row = (await screen.findByText('ci-bot')).closest('tr')!;
    expect(within(row).getByText('operator')).toBeVisible();
    expect(within(row).getByText('2')).toBeVisible();
    // The list shows times in the browser's zone.
    expect(
      within(row).getByText(dayjs(ciBot.lastUsedAt).format('MMM D, YYYY HH:mm'))
    ).toBeVisible();
    expect(within(row).getByText('Enabled')).toBeVisible();
    expect(within(row).getByRole('link')).toHaveAttribute(
      'href',
      '/service-accounts/sa-1'
    );
    const old = screen.getByText('old-bot').closest('tr')!;
    expect(within(old).getByText('Disabled')).toBeVisible();
    expect(client.GET).toHaveBeenCalledTimes(1);
    expect(client.GET).toHaveBeenCalledWith('/service-accounts', {
      params: { query: { remoteNode: 'local' } },
    });
  });

  it('shows a new key once and refetches when it is closed', async () => {
    await openAccount();
    client.POST.mockResolvedValue(
      answer(201, { apiKey: { ...ciKey, id: 'key-2' }, key: 'dagu_secret' })
    );

    await createKey('ci-bot-2');

    expect(await screen.findByText('dagu_secret')).toBeVisible();
    expect(client.POST).toHaveBeenCalledWith(
      '/service-accounts/{serviceAccountId}/keys',
      expect.objectContaining({
        params: {
          path: { serviceAccountId: 'sa-1' },
          query: { remoteNode: 'local' },
        },
        body: expect.objectContaining({ name: 'ci-bot-2' }),
      })
    );
    await userEvent.setup().click(screen.getByRole('button', { name: 'Done' }));
    await waitFor(() =>
      expect(screen.queryByText('dagu_secret')).not.toBeInTheDocument()
    );
    expect(client.GET).toHaveBeenCalledTimes(2);
  });

  // The API answers 409 for a taken name or the 11th key, which the dialog
  // names in plain words, and 403 for the install's key limit, which keeps
  // the server's words.
  it.each([
    [
      'a taken key name',
      answer(409, { code: 'already_exists', message: 'exists' }),
      'An API key with this name already exists.',
    ],
    [
      'an 11th key',
      answer(409, { code: 'conflict', message: 'limit' }),
      'A service account holds at most 10 keys. Delete one of its keys to create another.',
    ],
  ])('names %s when a key is refused', async (_case, refusal, message) => {
    await openAccount();
    client.POST.mockResolvedValue(refusal);

    const dialog = await createKey('ci-bot-2');

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(message);
  });

  // A timeout makes the client throw; the dialog says so and can retry.
  it('keeps a dialog usable when a request gets no answer', async () => {
    await openAccount();
    client.POST.mockRejectedValue(new Error('timeout'));

    const dialog = await createKey('ci-bot-2');

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'The request failed.'
    );
    expect(
      within(dialog).getByRole('button', { name: 'Create key' })
    ).toBeEnabled();
  });

  // Moving to another account starts a fresh view, so the previous
  // account's name never stands beside an action on the next one.
  it('shows nothing of the previous account while the next one loads', async () => {
    client.GET.mockResolvedValueOnce(
      answer(200, { serviceAccount: ciBot, apiKeys: [ciKey] })
    );
    client.GET.mockReturnValue(new Promise(() => undefined));
    renderAt(
      '/service-accounts/sa-1',
      <Link to="/service-accounts/sa-2">next</Link>
    );
    await screen.findByRole('heading', { name: /ci-bot/ });

    await userEvent.setup().click(screen.getByRole('link', { name: 'next' }));

    expect(screen.queryByRole('heading', { name: /ci-bot/ })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Delete' })).toBeNull();
  });

  // The answer of a create holds the only copy of the secret, so the
  // dialog cannot be dismissed until it arrives.
  it('keeps the key dialog open until a slow create answers', async () => {
    await openAccount();
    let answerCreate: (value: unknown) => void = () => undefined;
    client.POST.mockReturnValue(
      new Promise((resolve) => {
        answerCreate = resolve;
      })
    );
    const user = userEvent.setup();

    const dialog = await createKey('ci-bot-2');
    expect(
      within(dialog).getByRole('button', { name: 'Cancel' })
    ).toBeDisabled();
    await user.keyboard('{Escape}');
    expect(screen.getByRole('dialog')).toBeVisible();

    answerCreate(answer(201, { apiKey: ciKey, key: 'dagu_slow' }));
    expect(await screen.findByText('dagu_slow')).toBeVisible();
    await user.click(screen.getByRole('button', { name: 'Done' }));
    await waitFor(() => expect(client.GET).toHaveBeenCalledTimes(2));
  });

  // A key deleted elsewhere answers 404; the page reads the account again
  // so the gone key and its actions leave.
  it('reads the account again when a delete finds the key gone', async () => {
    await openAccount();
    client.DELETE.mockResolvedValue(answer(404, { code: 'not_found' }));
    const user = userEvent.setup();

    await user.click(
      screen.getByRole('button', { name: 'Actions for ci-bot-1' })
    );
    await user.click(await screen.findByRole('menuitem', { name: 'Delete' }));
    await user.click(
      within(await screen.findByRole('dialog')).getByRole('button', {
        name: 'Delete',
      })
    );

    await waitFor(() => expect(client.GET).toHaveBeenCalledTimes(2));
  });

  // A server whose own auth is not built-in can still manage accounts on a
  // selected node that serves them, through that node's credentials, so the
  // permission hook lets the user in and the node's answer decides.
  it('manages accounts on a remote node that serves them', async () => {
    client.GET.mockResolvedValue(answer(200, { serviceAccounts: [ciBot] }));
    renderAt('/service-accounts', <PermissionProbe />, 'worker-1');

    expect(await screen.findByText('ci-bot')).toBeVisible();
    expect(screen.getByText('may manage')).toBeInTheDocument();
    expect(
      screen.getByRole('button', { name: 'Create account' })
    ).toBeVisible();
    expect(client.GET).toHaveBeenCalledWith('/service-accounts', {
      params: { query: { remoteNode: 'worker-1' } },
    });
  });

  // A selected node that does not serve accounts answers 403; the page then
  // offers no action.
  it('offers no action when the selected node refuses the list', async () => {
    client.GET.mockResolvedValue(
      answer(403, { code: 'forbidden', message: 'not available' })
    );
    renderAt('/service-accounts', undefined, 'worker-1');

    expect(
      await screen.findByText('You do not have permission to access this page.')
    ).toBeVisible();
    expect(screen.queryByRole('button', { name: 'Create account' })).toBeNull();
  });

  // Until the node answers, no form can open that a 403 would then close
  // with the user's input in it.
  it('offers Create account only after the node answers', async () => {
    let answerList: (value: unknown) => void = () => undefined;
    client.GET.mockReturnValue(
      new Promise((resolve) => {
        answerList = resolve;
      })
    );
    renderAt('/service-accounts', undefined, 'worker-1');

    expect(
      await screen.findByRole('button', { name: 'Create account' })
    ).toBeDisabled();
    answerList(answer(403, { code: 'forbidden', message: 'not available' }));

    expect(
      await screen.findByText('You do not have permission to access this page.')
    ).toBeVisible();
    expect(screen.queryByRole('dialog')).toBeNull();
  });

  // Saving a key deleted elsewhere answers 404; once the account read shows
  // the key gone, the dialog closes so the same save cannot be sent again,
  // and the error stays on the page.
  it('closes the edit dialog of a key found gone', async () => {
    await openAccount();
    client.PATCH.mockResolvedValue(answer(404, { code: 'not_found' }));
    const user = userEvent.setup();

    await user.click(
      screen.getByRole('button', { name: 'Actions for ci-bot-1' })
    );
    await user.click(await screen.findByRole('menuitem', { name: 'Edit' }));
    client.GET.mockResolvedValue(
      answer(200, { serviceAccount: { ...ciBot, keyCount: 0 }, apiKeys: [] })
    );
    await user.click(
      within(await screen.findByRole('dialog')).getByRole('button', {
        name: 'Save changes',
      })
    );

    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    expect(screen.getByRole('alert')).toHaveTextContent(
      'The service account or key no longer exists, or you no longer manage it.'
    );
    expect(screen.queryByText('ci-bot-1')).toBeNull();
    expect(client.PATCH).toHaveBeenCalledTimes(1);
  });

  it('names the role select by its label', async () => {
    client.GET.mockResolvedValue(answer(200, { serviceAccounts: [] }));
    renderAt('/service-accounts');

    await openCreateAccount();

    expect(
      within(await screen.findByRole('dialog')).getByRole('combobox', {
        name: 'Role',
      })
    ).toBeVisible();
  });

  it('names a taken account name', async () => {
    client.GET.mockResolvedValue(answer(200, { serviceAccounts: [] }));
    client.POST.mockResolvedValue(
      answer(409, { code: 'already_exists', message: 'exists' })
    );
    renderAt('/service-accounts');
    const user = userEvent.setup();

    await openCreateAccount();
    const dialog = await screen.findByRole('dialog');
    await user.type(within(dialog).getByLabelText('Name'), 'ci-bot');
    await user.click(
      within(dialog).getByRole('button', { name: 'Create account' })
    );

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'A service account with this name already exists.'
    );
  });

  it('disables an account after confirmation', async () => {
    await openAccount();
    client.PATCH.mockResolvedValue(
      answer(200, { serviceAccount: { ...ciBot, disabled: true } })
    );
    const user = userEvent.setup();

    await user.click(screen.getByRole('button', { name: 'Disable' }));
    expect(client.PATCH).not.toHaveBeenCalled();
    client.GET.mockResolvedValue(
      answer(200, {
        serviceAccount: { ...ciBot, disabled: true },
        apiKeys: [ciKey],
      })
    );
    const confirm = await screen.findByRole('dialog');
    await user.click(within(confirm).getByRole('button', { name: 'Disable' }));

    expect(client.PATCH).toHaveBeenCalledWith(
      '/service-accounts/{serviceAccountId}',
      {
        params: {
          path: { serviceAccountId: 'sa-1' },
          query: { remoteNode: 'local' },
        },
        body: { disabled: true },
      }
    );
    expect(await screen.findByText('Disabled')).toBeVisible();
    expect(screen.getByRole('button', { name: 'Enable' })).toBeVisible();
  });

  // The server configuration decides a managed account and its key, so the
  // page offers only Disable.
  it('offers only Disable for an account the configuration manages', async () => {
    await openAccount({ ...ciBot, managedBy: ServiceAccountManager.config }, [
      { ...ciKey, serviceAccountManagedBy: ServiceAccountManager.config },
    ]);

    expect(screen.getByText('Managed by Config')).toBeVisible();
    expect(screen.getByRole('button', { name: 'Disable' })).toBeVisible();
    for (const name of [
      'Edit',
      'Delete',
      'Create key',
      'Actions for ci-bot-1',
    ]) {
      expect(screen.queryByRole('button', { name })).toBeNull();
    }
  });

  // Rotate creates a key with the old key's surfaces, then sets the old key
  // to expire 7 days from now, and shows the new secret once.
  it('rotates a key and expires the old one in 7 days', async () => {
    const key = {
      ...ciKey,
      allowedSurfaces: [APIKeyAllowedSurfaces.a2a, APIKeyAllowedSurfaces.mcp],
    };
    await openAccount(ciBot, [key]);
    client.POST.mockResolvedValue(
      answer(201, { apiKey: { ...key, id: 'key-2' }, key: 'dagu_rotated' })
    );
    client.PATCH.mockResolvedValue(answer(200, { apiKey: key }));

    const dialog = await openRotate();
    await userEvent
      .setup()
      .click(within(dialog).getByRole('button', { name: 'Rotate' }));

    expect(await screen.findByText('dagu_rotated')).toBeVisible();
    expect(screen.queryByRole('alert')).toBeNull();
    const params = {
      path: { serviceAccountId: 'sa-1' },
      query: { remoteNode: 'local' },
    };
    expect(client.POST).toHaveBeenCalledWith(
      '/service-accounts/{serviceAccountId}/keys',
      {
        params,
        body: expect.objectContaining({
          name: expect.stringMatching(/^ci-bot-1-\d{8}$/),
          allowedSurfaces: key.allowedSurfaces,
        }),
      }
    );
    expect(client.PATCH).toHaveBeenCalledWith(
      '/service-accounts/{serviceAccountId}/keys/{keyId}',
      {
        params: { ...params, path: { ...params.path, keyId: 'key-1' } },
        body: { expiresAt: expect.any(String) },
      }
    );
    // The form holds whole minutes.
    const { expiresAt } = client.PATCH.mock.calls[0]![1].body;
    expect(
      Math.abs(Date.parse(expiresAt) - (Date.now() + 7 * DAY))
    ).toBeLessThan(2 * 60 * 1000);
  });

  it('refuses an expiry later than the old key already has', async () => {
    const expiresAt = new Date(Date.now() + 2 * DAY).toISOString();
    await openAccount(ciBot, [{ ...ciKey, expiresAt }]);

    const dialog = await openRotate();
    const field = within(dialog).getByLabelText('Old key expires');
    // The default is the old key's own expiry when it comes first.
    expect(field).toHaveValue(dayjs(expiresAt).format('YYYY-MM-DDTHH:mm'));
    fireEvent.change(field, {
      target: {
        value: dayjs().add(5, 'day').format('YYYY-MM-DDTHH:mm'),
      },
    });
    await userEvent
      .setup()
      .click(within(dialog).getByRole('button', { name: 'Rotate' }));

    expect(within(dialog).getByRole('alert')).toHaveTextContent(
      'The old key cannot expire later than it already does.'
    );
    expect(client.POST).not.toHaveBeenCalled();
    expect(client.PATCH).not.toHaveBeenCalled();
  });

  it('changes nothing when the account already holds 10 keys', async () => {
    await openAccount();
    client.POST.mockResolvedValue(
      answer(409, { code: 'conflict', message: 'limit' })
    );

    const dialog = await openRotate();
    await userEvent
      .setup()
      .click(within(dialog).getByRole('button', { name: 'Rotate' }));

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'A service account holds at most 10 keys. Delete one of its keys to create another.'
    );
    expect(client.PATCH).not.toHaveBeenCalled();
  });

  // The new key exists once its create answers, so its secret is shown even
  // when the old key keeps working past the rotation.
  it('shows the new secret when the old key cannot be set to expire', async () => {
    await openAccount();
    client.POST.mockResolvedValue(
      answer(201, { apiKey: { ...ciKey, id: 'key-2' }, key: 'dagu_rotated' })
    );
    // A refusal is known to leave the old expiry in place.
    client.PATCH.mockResolvedValue(
      answer(400, { code: 'bad_request', message: 'Invalid API key expiry' })
    );

    const dialog = await openRotate();
    await userEvent
      .setup()
      .click(within(dialog).getByRole('button', { name: 'Rotate' }));

    expect(await screen.findByText('dagu_rotated')).toBeVisible();
    expect(screen.getByRole('alert')).toHaveTextContent(
      'The old key was not set to expire. It keeps its previous expiry.'
    );
  });

  // No answer to the expiry update leaves it unknown whether the old key
  // expires, so the warning says so instead of claiming it does not.
  it('says the old expiry is unknown when its update gets no answer', async () => {
    await openAccount();
    client.POST.mockResolvedValue(
      answer(201, { apiKey: { ...ciKey, id: 'key-2' }, key: 'dagu_rotated' })
    );
    // A remote node's proxy answers 502 when the node's answer is lost.
    client.PATCH.mockResolvedValue(
      answer(502, { code: 'bad_gateway', message: 'upstream' })
    );

    const dialog = await openRotate();
    await userEvent
      .setup()
      .click(within(dialog).getByRole('button', { name: 'Rotate' }));

    expect(await screen.findByText('dagu_rotated')).toBeVisible();
    expect(screen.getByRole('alert')).toHaveTextContent(
      "No answer came when setting the old key's expiry, so it may or may not expire."
    );
  });

  // Either answer may hold the only copy of the secret, so the dialog stays
  // open while the create or the expiry update is pending.
  it('stays open while the create or the expiry update is pending', async () => {
    await openAccount();
    let created: (value: unknown) => void = () => undefined;
    let expired: (value: unknown) => void = () => undefined;
    client.POST.mockReturnValue(new Promise((resolve) => (created = resolve)));
    client.PATCH.mockReturnValue(new Promise((resolve) => (expired = resolve)));
    const user = userEvent.setup();

    const dialog = await openRotate();
    await user.click(within(dialog).getByRole('button', { name: 'Rotate' }));
    await user.keyboard('{Escape}');
    expect(screen.getByRole('dialog')).toBe(dialog);

    created(
      answer(201, { apiKey: { ...ciKey, id: 'key-2' }, key: 'dagu_rotated' })
    );
    await waitFor(() => expect(client.PATCH).toHaveBeenCalled());
    await user.keyboard('{Escape}');
    expect(screen.getByRole('dialog')).toBe(dialog);

    expired(answer(200, { apiKey: ciKey }));
    expect(await screen.findByText('dagu_rotated')).toBeVisible();
  });

  // In a repeated hour after the clocks go back, a local time names two
  // instants; an untouched default sends the instant it was made from.
  it('keeps the default expiry instant across a repeated hour', async () => {
    const zone = process.env.TZ;
    process.env.TZ = 'America/New_York';
    vi.useFakeTimers({ toFake: ['Date'] });
    vi.setSystemTime(new Date('2026-10-30T12:00:00Z'));
    try {
      // 06:30 UTC is the second 01:30 in New York on this day.
      const expiresAt = '2026-11-01T06:30:00.000Z';
      await openAccount(ciBot, [{ ...ciKey, expiresAt }]);
      client.POST.mockResolvedValue(
        answer(201, { apiKey: { ...ciKey, id: 'key-2' }, key: 'dagu_rotated' })
      );
      client.PATCH.mockResolvedValue(answer(200, { apiKey: ciKey }));

      const dialog = await openRotate();
      await userEvent
        .setup()
        .click(within(dialog).getByRole('button', { name: 'Rotate' }));

      expect(await screen.findByText('dagu_rotated')).toBeVisible();
      expect(client.PATCH.mock.calls[0]![1].body).toEqual({ expiresAt });
    } finally {
      vi.useRealTimers();
      if (zone === undefined) delete process.env.TZ;
      else process.env.TZ = zone;
    }
  });

  // The page may be stale: a key that another session expired since it
  // loaded must not be brought back by a later expiry.
  it('refuses to rotate a key that expired since the page loaded', async () => {
    await openAccount();
    client.GET.mockResolvedValue(
      answer(200, {
        serviceAccount: ciBot,
        apiKeys: [
          { ...ciKey, expiresAt: '2026-01-01T00:00:00Z', expired: true },
        ],
      })
    );

    const dialog = await openRotate();
    await userEvent
      .setup()
      .click(within(dialog).getByRole('button', { name: 'Rotate' }));

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'The old key has expired. Create a new key instead.'
    );
    expect(client.POST).not.toHaveBeenCalled();
    expect(client.PATCH).not.toHaveBeenCalled();
  });

  // A deadline another session shortened since the page loaded must not be
  // pushed out again by the time the form still shows.
  it('refuses to rotate past a deadline shortened since the page loaded', async () => {
    await openAccount();
    client.GET.mockResolvedValue(
      answer(200, {
        serviceAccount: ciBot,
        apiKeys: [
          { ...ciKey, expiresAt: new Date(Date.now() + DAY).toISOString() },
        ],
      })
    );

    const dialog = await openRotate();
    await userEvent
      .setup()
      .click(within(dialog).getByRole('button', { name: 'Rotate' }));

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'The old key cannot expire later than it already does.'
    );
    expect(client.POST).not.toHaveBeenCalled();
    expect(client.PATCH).not.toHaveBeenCalled();
  });

  // A refused read before Rotate changes nothing and says why in the
  // server's words.
  it('changes nothing when the read before Rotate is refused', async () => {
    await openAccount();
    client.GET.mockResolvedValue(
      answer(403, { code: 'forbidden', message: 'You no longer manage it' })
    );

    const dialog = await openRotate();
    await userEvent
      .setup()
      .click(within(dialog).getByRole('button', { name: 'Rotate' }));

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'You no longer manage it'
    );
    expect(client.POST).not.toHaveBeenCalled();
    expect(client.PATCH).not.toHaveBeenCalled();
  });

  // An expired key has nothing to hand over, so it offers no Rotate.
  it('shows when each key expires', async () => {
    const expiresAt = '2027-03-01T12:00:00Z';
    const used = { lastUsedAt: '2026-05-22T10:30:00Z' };
    await openAccount(ciBot, [
      { ...ciKey, ...used, expiresAt },
      { ...ciKey, ...used, id: 'key-2', name: 'old', expired: true },
      { ...ciKey, ...used, id: 'key-3', name: 'forever' },
    ]);

    const row = (name: string) => screen.getByText(name).closest('tr')!;
    expect(
      within(row('ci-bot-1')).getByText(
        dayjs(expiresAt).format('MMM D, YYYY HH:mm')
      )
    ).toBeVisible();
    expect(within(row('old')).getByText('Expired')).toBeVisible();
    expect(within(row('forever')).getByText('No expiry')).toBeVisible();
    await userEvent
      .setup()
      .click(within(row('old')).getByRole('button', { name: /Actions/ }));
    expect(await screen.findByRole('menuitem', { name: 'Edit' })).toBeVisible();
    expect(screen.queryByRole('menuitem', { name: 'Rotate' })).toBeNull();
  });

  it('says an account is gone when the API answers 404', async () => {
    client.GET.mockResolvedValue(
      answer(404, { code: 'not_found', message: 'Service account not found' })
    );
    renderAt('/service-accounts/sa-9');

    expect(
      await screen.findByText(
        'The service account or key no longer exists, or you no longer manage it.'
      )
    ).toBeVisible();
  });
});
