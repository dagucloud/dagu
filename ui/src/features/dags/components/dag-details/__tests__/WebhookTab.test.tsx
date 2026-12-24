// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react';
import userEvent from '@/test/userEvent';
import type { Client } from 'openapi-fetch';
import { SWRConfig } from 'swr';
import { createQueryHook } from 'swr-openapi';
import {
  afterEach,
  assert,
  beforeEach,
  describe,
  expect,
  it,
  vi,
} from 'vitest';
import type { paths } from '../../../../../api/v1/schema';
import { deferred } from '@/features/workflow-workspace/data/__tests__/fixtures';
import WebhookTab from '../WebhookTab';

const clientGet = vi.hoisted(() => vi.fn());
const clientPost = vi.hoisted(() => vi.fn());
const clientPut = vi.hoisted(() => vi.fn());

vi.mock('../../../../../contexts/ConfigContext', () => ({
  useConfig: () => ({ apiURL: '/api/v1' }),
}));

vi.mock('../../../../../contexts/RemoteNodeContext', () => ({
  useRemoteNode: () => 'local',
}));

vi.mock('../../../../../contexts/AuthContext', () => ({
  TOKEN_KEY: 'dagu_auth_token',
  useIsAdmin: () => true,
}));

vi.mock('../../../../../hooks/api', () => ({
  useClient: () => ({ GET: clientGet, POST: clientPost, PUT: clientPut }),
}));

// The cards hand their one-time secrets to the tab, which shows them.
vi.mock('../WebhookProfileSelectionCard', () => ({ default: () => null }));
vi.mock('../WebhookProfileTokensCard', () => ({
  default: ({ onTokenCreated }: { onTokenCreated: (t: string) => void }) => (
    <button type="button" onClick={() => onTokenCreated('profile-token')}>
      create profile token
    </button>
  ),
}));
vi.mock('../WebhookPublicURLCard', () => ({
  default: ({ onSecretCreated }: { onSecretCreated: (s: string) => void }) => (
    <button type="button" onClick={() => onSecretCreated('sender-secret')}>
      make sender secret
    </button>
  ),
}));

const webhook = {
  id: '00000000-0000-0000-0000-000000000001',
  dagName: 'deploy',
  tokenPrefix: 'dagu_wh_',
  enabled: true,
  authMode: 'token_only',
  hmac: { enabled: false, secretConfigured: false },
  profileSelection: { allowedProfiles: [] },
  createdAt: '2026-10-01T00:00:00Z',
  updatedAt: '2026-10-01T00:00:00Z',
  createdBy: 'alice',
};

const hmacWebhook = {
  ...webhook,
  authMode: 'token_and_hmac',
  hmac: {
    enabled: true,
    secretConfigured: true,
    enforcementMode: 'strict',
    algorithm: 'HMAC-SHA256',
  },
};

const BASE = '/api/v1/dags/deploy/webhook';
const ENDPOINT = `${window.location.origin}/api/v1/webhooks/deploy`;

function json(body: unknown, status = 200): Promise<Response> {
  return Promise.resolve(new Response(JSON.stringify(body), { status }));
}

let current: typeof webhook | null;

// Reads the webhook from the list of webhooks through SWR, as the chip of
// the workflow bar does.
const useWebhookQuery = createQueryHook(
  {
    GET: async () => ({ data: { webhooks: current ? [current] : [] } }),
  } as unknown as Client<paths>,
  '/'
);

function SharedWebhook() {
  const { data } = useWebhookQuery('/webhooks', {
    params: { query: { remoteNode: 'local' } },
  });
  const found = data?.webhooks.find((item) => item.dagName === 'deploy');
  const state = !data
    ? 'loading'
    : !found
      ? 'none'
      : found.enabled
        ? 'enabled'
        : 'disabled';
  return <output data-testid="shared-webhook">{state}</output>;
}

function calls(method: string, url: string) {
  return fetchMock.mock.calls.filter(
    ([input, init]) => input === url && (init?.method ?? 'GET') === method
  );
}

const fetchMock = vi.fn();

function renderTab() {
  const onSecretVisibleChange = vi.fn();
  render(
    <WebhookTab
      fileName="deploy"
      onSecretVisibleChange={onSecretVisibleChange}
    />
  );
  return onSecretVisibleChange;
}

async function delayFilterSave() {
  const pending = deferred();
  clientPut.mockReturnValueOnce(pending.promise);
  fireEvent.change(await screen.findByLabelText('Filter'), {
    target: { value: '.first' },
  });
  fireEvent.click(screen.getByRole('button', { name: 'Save filter' }));
  expect(screen.getByLabelText('Filter')).toBeEnabled();
  return () =>
    act(async () => {
      pending.resolve({ data: { ...webhook, jqFilter: '.first' } });
      await pending.promise;
    });
}

async function rotateToken(rotated: typeof webhook) {
  fetchMock.mockResolvedValueOnce(
    json({ webhook: rotated, token: 'new-token' })
  );
  fireEvent.click(screen.getByRole('button', { name: 'Regenerate token' }));
  fireEvent.click(
    within(await screen.findByRole('dialog')).getByRole('button', {
      name: 'Regenerate',
    })
  );
  fireEvent.click(await screen.findByRole('button', { name: 'Done' }));
  return screen.findByLabelText('Filter');
}

// parity:test-webhook-tab parity:api-webhook
describe('WebhookTab', () => {
  beforeEach(() => {
    current = webhook;
    fetchMock.mockImplementation((url: string, init?: RequestInit) => {
      const method = init?.method ?? 'GET';
      if (url === `${BASE}?remoteNode=local`) {
        if (method === 'GET') {
          return current ? json(current) : json({}, 404);
        }
        if (method === 'POST') {
          current = webhook;
          return json({ webhook, token: 'created-token' });
        }
        if (method === 'DELETE') {
          current = null;
          return json({});
        }
      }
      if (url === `${BASE}/regenerate?remoteNode=local`) {
        return json({ webhook, token: 'new-token' });
      }
      if (url === `${BASE}/toggle?remoteNode=local`) {
        current = { ...webhook, enabled: false };
        return json(current);
      }
      return json({}, 404);
    });
    vi.stubGlobal('fetch', fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    fetchMock.mockReset();
    clientGet.mockReset();
    clientPost.mockReset();
    clientPut.mockReset();
  });

  it('restarts failed save feedback without exposing transport details', async () => {
    renderTab();
    const field = await screen.findByLabelText('Filter');
    const save = screen.getByRole('button', { name: 'Save filter' });
    expect(field).toHaveAccessibleDescription(/restricted subset of jq syntax/);
    expect(
      screen.queryByText(/GitLab main branch push|refs\/heads\/main/)
    ).toBeNull();
    expect(screen.queryByRole('button', { name: 'Validate' })).toBeNull();
    fireEvent.change(field, { target: { value: '.ok' } });
    const retry = async () => {
      const pending = deferred();
      clientPut.mockReturnValueOnce(pending.promise);
      fireEvent.click(save);
      expect(screen.queryByRole('alert')).toBeNull();
      await act(async () => {
        pending.reject(new Error('sensitive transport details'));
      });
      expect(screen.getByRole('alert')).toHaveTextContent(
        'Could not reach the server'
      );
      expect(screen.queryByText(/sensitive transport details/)).toBeNull();
    };
    vi.useFakeTimers();
    try {
      await retry();
      act(() => vi.advanceTimersByTime(550));
      await retry();
      act(() => vi.advanceTimersByTime(550));
      expect(field.style.borderColor).toBe('var(--color-destructive)');
      act(() => vi.advanceTimersByTime(500));
      expect(field.style.borderColor).toBe('');
      expect(screen.getByRole('alert')).toBeVisible();
    } finally {
      vi.useRealTimers();
    }
  });

  it('keeps invalid edits and saves or clears the webhook filter', async () => {
    renderTab();
    const field = await screen.findByLabelText('Filter');
    const save = screen.getByRole('button', { name: 'Save filter' });
    clientPut.mockResolvedValueOnce({
      response: { status: 400 },
      error: { message: 'Invalid filter' },
    });
    fireEvent.change(field, { target: { value: 'map(.)' } });
    fireEvent.click(save);
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Invalid filter'
    );
    expect(field).toHaveValue('map(.)');
    expect(field).toHaveAccessibleDescription(
      /restricted subset.*Invalid filter/
    );
    expect(field.style.borderColor).toBe('var(--color-destructive)');
    expect(clientPost).not.toHaveBeenCalled();

    const jqFilter = '.kind == "push"\nand .main';
    clientPut.mockResolvedValueOnce({ data: { ...webhook, jqFilter } });
    fireEvent.change(field, { target: { value: jqFilter } });
    expect(screen.queryByRole('alert')).toBeNull();
    expect(field).toHaveAccessibleDescription(/restricted subset/);
    expect(field).not.toHaveAccessibleDescription(/Invalid filter/);
    expect(field.style.borderColor).toBe('');
    fireEvent.click(save);
    await screen.findByRole('status');
    expect(field).toHaveValue(jqFilter);
    expect(save).toBeDisabled();
    expect(screen.getByRole('status')).toHaveTextContent('Filter saved');
    expect(field.style.borderColor).toBe('var(--color-success)');
    expect(clientPut).toHaveBeenLastCalledWith(
      '/dags/{fileName}/webhook/filter',
      {
        params: {
          path: { fileName: 'deploy' },
          query: { remoteNode: 'local' },
        },
        body: { jqFilter, expectedWebhookId: webhook.id },
      }
    );
    clientPut.mockResolvedValueOnce({ data: webhook });
    fireEvent.click(screen.getByRole('button', { name: 'Clear filter' }));
    await waitFor(() => expect(field).toHaveValue(''));
    expect(clientPut.mock.lastCall?.[1].body).toEqual({
      jqFilter: '',
      expectedWebhookId: webhook.id,
    });
    expect(screen.getByRole('status')).toHaveTextContent('Filter cleared');
  });

  it('shows the saved filter when a delayed save completes', async () => {
    renderTab();
    const finish = await delayFilterSave();
    expect(screen.getByRole('button', { name: 'Save filter' })).toHaveAttribute(
      'aria-busy',
      'true'
    );
    await finish();
    expect(screen.getByLabelText('Filter')).toHaveValue('.first');
    expect(screen.getByLabelText('Filter')).toBeEnabled();
    expect(screen.getByRole('button', { name: 'Save filter' })).toBeDisabled();
  });

  it.each(['Save filter', 'Clear filter'])(
    'keeps the draft and requests a refresh on a stale %s',
    async (name) => {
      renderTab();
      const field = await screen.findByLabelText('Filter');
      fireEvent.change(field, { target: { value: '.draft' } });
      const pending = deferred();
      clientPut.mockReturnValueOnce(pending.promise);
      fireEvent.click(screen.getByRole('button', { name }));
      fireEvent.change(field, { target: { value: '.edited' } });
      pending.resolve({ response: { status: 409 } });
      expect(await screen.findByRole('alert')).toHaveTextContent('Refresh');
      expect(screen.queryByRole('status')).toBeNull();
      expect(field).toHaveValue('.edited');
      expect(clientPut.mock.lastCall?.[1].body).toEqual({
        expectedWebhookId: webhook.id,
        jqFilter: name === 'Save filter' ? '.draft' : '',
      });
    }
  );

  it('picks up external filter changes after each token rotation', async () => {
    renderTab();
    await screen.findByLabelText('Filter');
    const updated = { ...webhook, jqFilter: '.external' };
    expect(await rotateToken(updated)).toHaveValue('.external');
    expect(screen.getByRole('button', { name: 'Clear filter' })).toBeEnabled();
    expect(await rotateToken(webhook)).toHaveValue('');
    expect(screen.getByRole('button', { name: 'Clear filter' })).toBeDisabled();
    expect(clientGet).not.toHaveBeenCalled();
  });

  it('keeps the saved rule when rotation returns an older snapshot', async () => {
    renderTab();
    const field = await screen.findByLabelText('Filter');
    const rotation = deferred();
    fetchMock.mockReturnValueOnce(rotation.promise);
    fireEvent.click(screen.getByRole('button', { name: 'Regenerate token' }));
    fireEvent.click(
      within(await screen.findByRole('dialog')).getByRole('button', {
        name: 'Regenerate',
      })
    );
    fireEvent.change(field, { target: { value: '.new' } });
    clientPut.mockResolvedValueOnce({ data: { ...webhook, jqFilter: '.new' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save filter' }));
    await screen.findByRole('status');
    const read = deferred();
    clientGet.mockReturnValueOnce(read.promise);
    rotation.resolve(
      await json({
        webhook: { ...webhook, tokenPrefix: 'rotated' },
        token: 'new-token',
      })
    );
    fireEvent.click(await screen.findByRole('button', { name: 'Done' }));
    expect(screen.getByText('rotated')).toBeVisible();
    expect(screen.getByLabelText('Filter')).toHaveValue('.new');
    expect(screen.getByRole('button', { name: 'Save filter' })).toBeDisabled();
    expect(clientGet).toHaveBeenCalledTimes(1);
    await act(async () => {
      read.resolve({ data: { ...webhook, jqFilter: '.external' } });
      await read.promise;
    });
    expect(screen.getByLabelText('Filter')).toHaveValue('.external');
    expect(screen.getByText('rotated')).toBeVisible();
  });

  it('blocks overlapping writes across rotation but allows editing and retry', async () => {
    renderTab();
    const finish = await delayFilterSave();
    const rotated = { ...webhook, tokenPrefix: 'rotated' };
    const field = await rotateToken(rotated);
    const save = screen.getByRole('button', { name: 'Save filter' });
    const clear = screen.getByRole('button', { name: 'Clear filter' });
    fireEvent.change(field, { target: { value: 'env' } });
    expect(save).toBeDisabled();
    expect(clear).toBeDisabled();
    fireEvent.click(clear);
    fireEvent.click(save);
    expect(clientPut).toHaveBeenCalledTimes(1);
    await finish();
    expect(screen.getByText('rotated')).toBeVisible();
    expect(field).toHaveValue('env');
    expect(screen.queryByRole('status')).toBeNull();
    clientPut.mockResolvedValueOnce({
      response: { status: 400 },
      error: { message: 'Invalid filter' },
    });
    fireEvent.click(save);
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Invalid filter'
    );
    expect(field).toHaveValue('env');
    fireEvent.change(field, { target: { value: '.first' } });
    expect(save).toBeDisabled();
    fireEvent.change(field, { target: { value: '' } });
    expect(save).toBeEnabled();
    clientPut.mockResolvedValueOnce({ data: rotated });
    fireEvent.click(clear);
    expect(await screen.findByRole('status')).toHaveTextContent(
      'Filter cleared'
    );
    expect(clientPut.mock.lastCall?.[1].body).toEqual({
      jqFilter: '',
      expectedWebhookId: webhook.id,
    });
    expect(save).toBeDisabled();
    expect(clear).toBeDisabled();
  });

  async function replaceWebhook() {
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }));
    fireEvent.click(
      within(await screen.findByRole('dialog')).getByRole('button', {
        name: 'Delete',
      })
    );
    const create = await screen.findByRole('button', {
      name: 'Create webhook',
    });
    fetchMock.mockResolvedValueOnce(
      json({
        webhook: {
          ...webhook,
          id: 'replacement',
          tokenPrefix: 'replacement-token',
        },
        token: 'created-token',
      })
    );
    fireEvent.click(create);
    fireEvent.click(await screen.findByRole('button', { name: 'Done' }));
    const field = await screen.findByLabelText('Filter');
    expect(field).toHaveValue('');
    return field;
  }

  it('isolates a replacement save from a late save and rotation', async () => {
    renderTab();
    const finishOld = await delayFilterSave();
    const field = await replaceWebhook();
    const rotated = { ...webhook, id: 'replacement', tokenPrefix: 'rotated' };
    const rotation = deferred();
    fetchMock.mockReturnValueOnce(rotation.promise);
    fireEvent.click(screen.getByRole('button', { name: 'Regenerate token' }));
    fireEvent.click(
      within(await screen.findByRole('dialog')).getByRole('button', {
        name: 'Regenerate',
      })
    );
    const saved = { ...rotated, jqFilter: '.replacement' };
    fireEvent.change(field, { target: { value: saved.jqFilter } });
    clientPut.mockResolvedValueOnce({ data: saved });
    fireEvent.click(screen.getByRole('button', { name: 'Save filter' }));
    await screen.findByRole('status');
    await finishOld();
    clientGet.mockResolvedValueOnce({ data: saved });
    rotation.resolve(await json({ webhook: rotated, token: 'new-token' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Done' }));
    expect(screen.getByLabelText('Filter')).toHaveValue(saved.jqFilter);
    expect(screen.getByRole('button', { name: 'Clear filter' })).toBeEnabled();
    expect(screen.getByRole('button', { name: 'Save filter' })).toBeDisabled();
  });

  it('ignores a save for a deleted webhook after recreation', async () => {
    renderTab();
    const finish = await delayFilterSave();
    const field = await replaceWebhook();
    fireEvent.change(field, { target: { value: '.replacement' } });
    const save = screen.getByRole('button', { name: 'Save filter' });
    expect(save).toBeEnabled();
    const replacement = deferred();
    clientPut.mockReturnValueOnce(replacement.promise);
    fireEvent.click(save);
    await finish();
    expect(screen.getByText('replacement-token')).toBeVisible();
    expect(field).toHaveValue('.replacement');
    expect(save).toHaveAttribute('aria-busy', 'true');
    replacement.resolve({
      data: { ...webhook, id: 'replacement', jqFilter: '.replacement' },
    });
    expect(await screen.findByRole('status')).toHaveTextContent('Filter saved');
    expect(save).toBeDisabled();
  });

  // parity:webhook-regenerate-token parity:webhook-secret-reveal
  it('confirms before regenerating the webhook token', async () => {
    const onSecretVisibleChange = renderTab();
    const draft = '.ok and\n.ref == "main"';
    fireEvent.change(await screen.findByLabelText('Filter'), {
      target: { value: draft },
    });

    fireEvent.click(
      await screen.findByRole('button', { name: 'Regenerate token' })
    );

    const dialog = await screen.findByRole('dialog');
    expect(dialog).toHaveTextContent(
      'Callers using the current token lose access'
    );
    expect(
      fetchMock.mock.calls.some(([, init]) => init?.method === 'POST')
    ).toBe(false);

    fireEvent.click(within(dialog).getByRole('button', { name: 'Regenerate' }));

    expect(
      await screen.findByText('new-token', undefined, { timeout: 2000 })
    ).toBeVisible();
    expect(fetchMock).toHaveBeenCalledWith(
      '/api/v1/dags/deploy/webhook/regenerate?remoteNode=local',
      expect.objectContaining({ method: 'POST' })
    );
    await waitFor(() =>
      expect(onSecretVisibleChange).toHaveBeenLastCalledWith(true)
    );

    fireEvent.click(screen.getByRole('button', { name: 'Done' }));
    expect(onSecretVisibleChange).toHaveBeenLastCalledWith(false);
    expect(await screen.findByText('Endpoint')).toBeVisible();
    expect(screen.getByLabelText('Filter')).toHaveValue(draft);
  });

  it.each(['.saved', ''])(
    'keeps a confirmed PUT (%s) over an older Retry, then accepts external changes',
    async (jqFilter) => {
      const original = { ...webhook, jqFilter: '.old' };
      current = original;
      renderTab();
      const field = await screen.findByLabelText('Filter');
      const put = deferred();
      clientPut.mockReturnValueOnce(put.promise);
      if (jqFilter) {
        fireEvent.change(field, { target: { value: jqFilter } });
      }
      fireEvent.click(
        screen.getByRole('button', {
          name: jqFilter ? 'Save filter' : 'Clear filter',
        })
      );

      async function retry(snapshot: Promise<Response>) {
        fetchMock.mockReturnValueOnce(json({ message: 'offline' }, 500));
        fireEvent.click(screen.getByRole('switch'));
        fireEvent.click(
          within(await screen.findByRole('dialog')).getByRole('button', {
            name: 'Disable',
          })
        );
        const button = await screen.findByRole('button', { name: 'Retry' });
        fetchMock.mockReturnValueOnce(snapshot);
        fireEvent.click(button);
      }

      const read = deferred<Response>();
      await retry(read.promise);
      await act(async () => {
        put.resolve({ data: { ...original, jqFilter } });
        await put.promise;
      });
      read.resolve(await json(original));
      expect(await screen.findByLabelText('Filter')).toHaveValue(jqFilter);
      expect(
        screen.getByRole('button', { name: 'Save filter' })
      ).toBeDisabled();
      expect(
        screen.getByRole('button', { name: 'Clear filter' })
      ).toHaveProperty('disabled', !jqFilter);

      await retry(json({ ...original, jqFilter: '.external' }));
      expect(await screen.findByLabelText('Filter')).toHaveValue('.external');
    }
  );

  // parity:webhook-loading-error
  it('shows the load error and loads again on Retry', async () => {
    let failing = true;
    const defaultFetch = fetchMock.getMockImplementation()!;
    fetchMock.mockImplementation((url: string, init?: RequestInit) =>
      failing
        ? json({ message: 'store is down' }, 500)
        : defaultFetch(url, init)
    );
    renderTab();

    expect(screen.getByText('Loading webhook...')).toBeVisible();
    expect(await screen.findByText('store is down')).toBeVisible();

    failing = false;
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));

    expect(await screen.findByText('Endpoint')).toBeVisible();
  });

  // parity:webhook-create
  it('creates a webhook from the empty state and shows its token once', async () => {
    current = null;
    const onSecretVisibleChange = renderTab();

    expect(await screen.findByText('No webhook yet')).toBeVisible();
    await waitFor(() =>
      expect(onSecretVisibleChange).toHaveBeenLastCalledWith(false)
    );
    fireEvent.click(screen.getByRole('button', { name: 'Create webhook' }));

    expect(await screen.findByText('created-token')).toBeVisible();
    expect(screen.getByText('Webhook Token')).toBeVisible();
    expect(calls('POST', `${BASE}?remoteNode=local`)).toHaveLength(1);
    await waitFor(() =>
      expect(onSecretVisibleChange).toHaveBeenLastCalledWith(true)
    );

    fireEvent.click(screen.getByRole('button', { name: 'Done' }));
    expect(onSecretVisibleChange).toHaveBeenLastCalledWith(false);
  });

  // parity:webhook-endpoint-copy parity:webhook-token-meta
  // parity:webhook-curl-example
  it('shows the endpoint, the token metadata and an example request', async () => {
    const user = userEvent.setup();
    renderTab();

    const label = await screen.findByText('Endpoint');
    expect(screen.getAllByText(ENDPOINT)[0]).toBeVisible();
    expect(screen.getByText('dagu_wh_')).toBeVisible();
    expect(screen.getByText(/Token only/)).toBeVisible();
    expect(screen.getByText(/alice/)).toBeVisible();
    expect(screen.getByText('Example Request')).toBeVisible();
    expect(
      screen.getByText(/Authorization: Bearer <YOUR_TOKEN>/)
    ).toBeVisible();

    await user.click(within(label.parentElement!).getByRole('button'));
    await waitFor(async () =>
      expect(await navigator.clipboard.readText()).toBe(ENDPOINT)
    );
  });

  // parity:webhook-enable-toggle
  it('confirms before it disables the webhook', async () => {
    renderTab();

    fireEvent.click(await screen.findByRole('switch'));
    const dialog = await screen.findByRole('dialog');
    expect(dialog).toHaveTextContent(
      'Are you sure you want to disable this webhook?'
    );
    fireEvent.click(within(dialog).getByRole('button', { name: 'Disable' }));

    await waitFor(() =>
      expect(calls('POST', `${BASE}/toggle?remoteNode=local`)).toHaveLength(1)
    );
    expect(
      JSON.parse(
        calls('POST', `${BASE}/toggle?remoteNode=local`)[0]![1]!.body as string
      )
    ).toEqual({ enabled: false });
    expect(await screen.findByText('Disabled')).toBeVisible();
  });

  // Other views read the webhook through SWR; a change here reaches them.
  it('refreshes the shared webhook query after a toggle and a delete', async () => {
    render(
      <SWRConfig value={{ provider: () => new Map() }}>
        <SharedWebhook />
        <WebhookTab fileName="deploy" />
      </SWRConfig>
    );
    const shared = screen.getByTestId('shared-webhook');
    await waitFor(() => expect(shared).toHaveTextContent('enabled'));

    fireEvent.click(await screen.findByRole('switch'));
    const toggle = await screen.findByRole('dialog');
    fireEvent.click(within(toggle).getByRole('button', { name: 'Disable' }));
    await waitFor(() => expect(shared).toHaveTextContent('disabled'));

    fireEvent.click(screen.getByRole('button', { name: 'Delete' }));
    const remove = await screen.findByRole('dialog');
    fireEvent.click(within(remove).getByRole('button', { name: 'Delete' }));
    await waitFor(() => expect(shared).toHaveTextContent('none'));
  });

  // parity:webhook-delete
  it('deletes the webhook after confirmation', async () => {
    renderTab();

    fireEvent.change(await screen.findByLabelText('Filter'), {
      target: { value: '.old' },
    });
    fireEvent.click(await screen.findByRole('button', { name: 'Delete' }));
    const dialog = await screen.findByRole('dialog');
    fireEvent.click(within(dialog).getByRole('button', { name: 'Delete' }));

    expect(await screen.findByText('No webhook yet')).toBeVisible();
    expect(calls('DELETE', `${BASE}?remoteNode=local`)).toHaveLength(1);
    fireEvent.click(screen.getByRole('button', { name: 'Create webhook' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Done' }));
    expect(await screen.findByLabelText('Filter')).toHaveValue('');
  });

  // parity:webhook-hmac-enable parity:webhook-hmac-examples
  it('adds HMAC, shows its secret once, then the signing examples', async () => {
    clientPost.mockResolvedValue({
      data: { webhook: hmacWebhook, hmacSecret: 'hmac-secret' },
    });
    const onSecretVisibleChange = renderTab();

    const draft = '.ok and\n.ref == "main"';
    fireEvent.change(await screen.findByLabelText('Filter'), {
      target: { value: draft },
    });
    fireEvent.click(
      await screen.findByRole('button', { name: 'Keep Token and Add HMAC' })
    );

    expect(await screen.findByText('hmac-secret')).toBeVisible();
    expect(screen.getByText('Webhook HMAC Secret')).toBeVisible();
    expect(clientPost).toHaveBeenCalledWith(
      '/dags/{fileName}/webhook/hmac/enable',
      {
        params: {
          path: { fileName: 'deploy' },
          query: { remoteNode: 'local' },
        },
        body: { authMode: 'token_and_hmac', enforcementMode: 'strict' },
      }
    );
    await waitFor(() =>
      expect(onSecretVisibleChange).toHaveBeenLastCalledWith(true)
    );

    fireEvent.click(screen.getByRole('button', { name: 'Done' }));
    expect(onSecretVisibleChange).toHaveBeenLastCalledWith(false);
    expect(await screen.findByText('Generate HMAC')).toBeVisible();
    expect(screen.getByLabelText('Filter')).toHaveValue(draft);
    expect(screen.getByText('Shell (OpenSSL)')).toBeVisible();
    expect(screen.getByText('Node.js')).toBeVisible();
  });

  it('keeps unsaved authentication choices across filter saves and clears', async () => {
    const user = userEvent.setup();
    current = hmacWebhook;
    renderTab();
    const field = await screen.findByLabelText('Filter');
    const [mode, enforcement] = screen.getAllByRole('combobox');
    assert.isDefined(mode);
    assert.isDefined(enforcement);
    await user.click(enforcement);
    await user.click(await screen.findByRole('option', { name: 'Observe' }));
    clientPut.mockResolvedValueOnce({
      data: { ...hmacWebhook, jqFilter: '.ok' },
    });
    fireEvent.change(field, { target: { value: '.ok' } });
    await user.click(screen.getByRole('button', { name: 'Save filter' }));
    await waitFor(() => expect(field).toBeEnabled());
    expect(enforcement).toHaveTextContent('Observe');

    await user.click(mode);
    await user.click(await screen.findByRole('option', { name: 'HMAC only' }));
    clientPut.mockResolvedValueOnce({ data: { ...hmacWebhook } });
    await user.click(screen.getByRole('button', { name: 'Clear filter' }));
    await waitFor(() => expect(field).toHaveValue(''));
    expect(mode).toHaveTextContent('HMAC only');
    expect(enforcement).toBeDisabled();
  });

  it('ignores a save from an earlier visit to the same webhook', async () => {
    const { rerender } = render(<WebhookTab fileName="deploy" />);
    const finishFirst = await delayFilterSave();
    fetchMock.mockResolvedValueOnce(
      json({ ...webhook, id: 'other', jqFilter: '.other' })
    );
    rerender(<WebhookTab fileName="other" />);
    expect(await screen.findByLabelText('Filter')).toHaveValue('.other');
    rerender(<WebhookTab fileName="deploy" />);
    const field = await screen.findByLabelText('Filter');
    clientPut.mockResolvedValueOnce({ data: { ...webhook, jqFilter: '.new' } });
    fireEvent.change(field, { target: { value: '.new' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save filter' }));
    await screen.findByRole('status');
    await finishFirst();
    expect(field).toHaveValue('.new');
    expect(screen.getByRole('button', { name: 'Clear filter' })).toBeEnabled();
  });

  it('discards drafts when switching webhooks', async () => {
    const { rerender } = render(<WebhookTab fileName="deploy" />);
    fireEvent.change(await screen.findByLabelText('Filter'), {
      target: { value: '.old' },
    });
    const stale = deferred();
    clientPut.mockReturnValueOnce(stale.promise);
    fireEvent.click(screen.getByRole('button', { name: 'Save filter' }));
    fetchMock.mockResolvedValueOnce(
      json({ ...webhook, id: 'other', jqFilter: '.new' })
    );
    rerender(<WebhookTab fileName="other" />);
    await waitFor(() =>
      expect(screen.getByLabelText('Filter')).toHaveValue('.new')
    );
    await act(async () => {
      stale.resolve({ response: { status: 409 } });
      await stale.promise;
    });
    expect(screen.queryByRole('alert')).toBeNull();
    expect(screen.getByLabelText('Filter')).toHaveValue('.new');
  });

  // parity:webhook-hmac-settings parity:webhook-hmac-rotate-disable
  it('saves, rotates and disables HMAC', async () => {
    current = hmacWebhook;
    clientPost.mockImplementation((path: string) =>
      Promise.resolve(
        path.endsWith('/regenerate')
          ? { data: { webhook: hmacWebhook, hmacSecret: 'rotated-secret' } }
          : path.endsWith('/disable')
            ? { data: webhook }
            : { data: hmacWebhook }
      )
    );
    const onSecretVisibleChange = renderTab();
    const params = {
      path: { fileName: 'deploy' },
      query: { remoteNode: 'local' },
    };

    fireEvent.click(
      await screen.findByRole('button', { name: 'Save HMAC Settings' })
    );
    await waitFor(() =>
      expect(clientPost).toHaveBeenCalledWith(
        '/dags/{fileName}/webhook/hmac/configure',
        {
          params,
          body: { authMode: 'token_and_hmac', enforcementMode: 'strict' },
        }
      )
    );

    fireEvent.click(
      await screen.findByRole('button', { name: 'Regenerate HMAC Secret' })
    );
    let dialog = await screen.findByRole('dialog');
    fireEvent.click(within(dialog).getByRole('button', { name: 'Regenerate' }));
    expect(await screen.findByText('rotated-secret')).toBeVisible();
    await waitFor(() =>
      expect(onSecretVisibleChange).toHaveBeenLastCalledWith(true)
    );
    fireEvent.click(screen.getByRole('button', { name: 'Done' }));
    expect(onSecretVisibleChange).toHaveBeenLastCalledWith(false);

    fireEvent.click(
      await screen.findByRole('button', { name: 'Disable HMAC' })
    );
    dialog = await screen.findByRole('dialog');
    fireEvent.click(within(dialog).getByRole('button', { name: 'Disable' }));
    await waitFor(() =>
      expect(clientPost).toHaveBeenCalledWith(
        '/dags/{fileName}/webhook/hmac/disable',
        { params }
      )
    );
    expect(
      await screen.findByRole('button', { name: 'Use HMAC Only' })
    ).toBeVisible();
  });

  it('reports the sender and profile-token reveals of its cards', async () => {
    const onSecretVisibleChange = renderTab();

    fireEvent.click(
      await screen.findByRole('button', { name: 'make sender secret' })
    );
    expect(await screen.findByText('sender-secret')).toBeVisible();
    expect(screen.getByText('Signing Secret')).toBeVisible();
    await waitFor(() =>
      expect(onSecretVisibleChange).toHaveBeenLastCalledWith(true)
    );
    fireEvent.click(screen.getByRole('button', { name: 'Done' }));
    expect(onSecretVisibleChange).toHaveBeenLastCalledWith(false);

    fireEvent.click(
      await screen.findByRole('button', { name: 'create profile token' })
    );
    expect(await screen.findByText('profile-token')).toBeVisible();
    await waitFor(() =>
      expect(onSecretVisibleChange).toHaveBeenLastCalledWith(true)
    );
    fireEvent.click(screen.getByRole('button', { name: 'Done' }));
    expect(onSecretVisibleChange).toHaveBeenLastCalledWith(false);
  });

  // The host guards a shown secret: an unmount must not leave it guarded.
  it('reports the secret gone when the tab unmounts while it shows', async () => {
    const onSecretVisibleChange = vi.fn();
    const { unmount } = render(
      <WebhookTab
        fileName="deploy"
        onSecretVisibleChange={onSecretVisibleChange}
      />
    );
    fireEvent.click(
      await screen.findByRole('button', { name: 'make sender secret' })
    );
    await waitFor(() =>
      expect(onSecretVisibleChange).toHaveBeenLastCalledWith(true)
    );
    unmount();
    expect(onSecretVisibleChange).toHaveBeenLastCalledWith(false);
  });
});
