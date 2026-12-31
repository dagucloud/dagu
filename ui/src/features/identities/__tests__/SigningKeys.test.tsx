// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, render, screen, within } from '@testing-library/react';
import React from 'react';
import { SWRConfig } from 'swr';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  IdentityKeyState,
  IdentityRotationStep,
  type components,
} from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import dayjs from '@/lib/dayjs';
import userEvent from '@/test/userEvent';
import { SigningKeys } from '../SigningKeys';

type Status = components['schemas']['IdentityStatus'];
type Key = components['schemas']['IdentityKey'];

const mocks = vi.hoisted(() => ({
  /** What the server answers to GET /identity. */
  status: {} as unknown,
  /** What it answers to a rotation. */
  rotation: {} as unknown,
  requests: [] as string[],
  serverId: undefined as string | undefined,
}));

vi.mock('@/hooks/useLicense', () => ({
  useLicenseState: () => ({ license: { serverId: mocks.serverId } }),
}));

vi.mock('@/hooks/api', async () => {
  const { default: useSWR } = await import('swr');
  type Init = { params: { query: { remoteNode: string } }; body?: unknown };
  const record = (method: string, path: string, { params, body }: Init) =>
    mocks.requests.push(
      [method, path, params.query.remoteNode, JSON.stringify(body)]
        .filter(Boolean)
        .join(' ')
    );
  return {
    useQuery: (path: string, init: Init) =>
      useSWR([path, init], async () => {
        record('GET', path, init);
        return mocks.status;
      }),
    useClient: () => ({
      POST: async (path: string, init: Init) => {
        record('POST', path, init);
        return mocks.rotation;
      },
    }),
  };
});

const NOW = new Date('2026-12-28T10:00:00Z');

function minutesFromNow(minutes: number): string {
  return new Date(NOW.getTime() + minutes * 60_000).toISOString();
}

function shown(time: string): string {
  return dayjs(time).format('YYYY-MM-DD HH:mm');
}

const current: Key = {
  kid: 'kid-current',
  state: IdentityKeyState.current,
  createdAt: minutesFromNow(-3 * 24 * 60),
};
const next: Key = {
  kid: 'kid-next',
  state: IdentityKeyState.next,
  createdAt: minutesFromNow(0),
};

function statusOf(keys: Key[], rest: Partial<Status> = {}): Status {
  return { serverId: '0198', keys, trustBoundary: '', ...rest };
}

const ACKNOWLEDGED = { acknowledgedAt: minutesFromNow(-1) };

async function renderKeys({ connected = true, remoteNode = 'local' } = {}) {
  mocks.serverId = connected ? 'srv-1' : undefined;
  render(
    <SWRConfig value={{ provider: () => new Map(), dedupingInterval: 0 }}>
      <AppBarContext.Provider
        value={{ selectedRemoteNode: remoteNode } as never}
      >
        <SigningKeys />
      </AppBarContext.Provider>
    </SWRConfig>
  );
  await act(() => vi.advanceTimersByTimeAsync(0));
}

function row(kid: string): HTMLElement {
  return screen.getByRole('row', { name: new RegExp(kid) });
}

async function press(name: string): Promise<void> {
  await userEvent.click(screen.getByRole('button', { name }));
  await act(() => vi.advanceTimersByTimeAsync(0));
}

beforeEach(() => {
  vi.useFakeTimers({ now: NOW, shouldAdvanceTime: true });
  mocks.requests = [];
});

afterEach(() => {
  vi.useRealTimers();
});

describe('SigningKeys', () => {
  it.each([
    ['connected', true, undefined],
    ['not connected', false, 'it is not connected to Dagu Cloud'],
  ])(
    'shows nothing for a server without a key that is %s',
    async (_, connected, error) => {
      mocks.status = statusOf([], { error });
      await renderKeys({ connected });
      expect(mocks.requests).toEqual(['GET /identity local']);
      expect(screen.queryByText('Signing keys')).toBeNull();
    }
  );

  it('shows why keys cannot be read, and offers no rotation', async () => {
    mocks.status = statusOf([], { error: 'read the identity key set: denied' });
    await renderKeys();
    expect(screen.getByRole('alert')).toHaveTextContent('denied');
    expect(screen.queryByRole('button')).toBeNull();
  });

  it('says that a server that is not connected sends no keys', async () => {
    mocks.status = statusOf([current], {
      error: 'it is not connected to Dagu Cloud',
    });
    await renderKeys({ connected: false });
    expect(screen.getByRole('alert')).toHaveTextContent('not connected');
    expect(row('kid-current')).toBeVisible();
    expect(screen.getByText(/^Dagu Cloud gets no new keys/)).toBeVisible();
  });

  it('shows each key with its state and age', async () => {
    mocks.status = statusOf(
      [
        {
          kid: 'kid-old',
          state: IdentityKeyState.retired,
          createdAt: minutesFromNow(-9 * 24 * 60),
          retiredAt: minutesFromNow(-5),
        },
        current,
      ],
      { cloudUpload: ACKNOWLEDGED }
    );
    await renderKeys();
    expect(row('kid-old')).toHaveTextContent('Retired');
    expect(row('kid-old')).toHaveTextContent('9 days ago');
    expect(row('kid-current')).toHaveTextContent('Current');
    expect(row('kid-current')).toHaveTextContent('3 days ago');
    expect(
      screen.getByText(
        `Dagu Cloud has had the keys since ${shown(ACKNOWLEDGED.acknowledgedAt)}.`
      )
    ).toBeVisible();
    expect(screen.queryByRole('button', { name: 'Activate' })).toBeNull();
    expect(screen.queryByText(/Google Cloud and Vault/)).toBeNull();
  });

  it('says why Dagu Cloud lacks the keys, and asks again on demand', async () => {
    mocks.status = statusOf([current], {
      cloudUpload: { error: 'the clock of this server is wrong' },
    });
    await renderKeys();
    expect(
      screen.getByText(/does not have the keys: the clock of this server/)
    ).toBeVisible();

    mocks.status = statusOf([current], { cloudUpload: ACKNOWLEDGED });
    await press('Check again');
    expect(screen.getByText(/has had the keys since/)).toBeVisible();
    expect(screen.queryByRole('button', { name: 'Check again' })).toBeNull();
  });

  // The server sends the key to Dagu Cloud after its answer to the rotation,
  // so only a later read tells from when the key can sign.
  it('adds a next key, which can be activated once its time comes', async () => {
    mocks.status = statusOf([current], { cloudUpload: ACKNOWLEDGED });
    await renderKeys({ remoteNode: 'plant' });
    mocks.rotation = { data: statusOf([current, next], { cloudUpload: {} }) };
    await press('Add next key');
    expect(row('kid-next')).toHaveTextContent('One hour after Dagu Cloud');
    expect(screen.getByRole('button', { name: 'Activate' })).toBeDisabled();
    expect(screen.queryByRole('button', { name: 'Add next key' })).toBeNull();
    expect(screen.getByRole('status')).toHaveTextContent(
      /before you activate it.*Google Cloud and Vault.*Keys only.*AWS, Azure/
    );

    const activatableAt = minutesFromNow(60);
    mocks.status = statusOf([current, { ...next, activatableAt }], {
      cloudUpload: ACKNOWLEDGED,
    });
    await act(() => vi.advanceTimersByTimeAsync(3_000));
    expect(row('kid-next')).toHaveTextContent(`From ${shown(activatableAt)}`);
    expect(screen.getByRole('button', { name: 'Activate' })).toBeDisabled();

    await act(() => vi.advanceTimersByTimeAsync(60 * 60_000));
    expect(screen.getByRole('button', { name: 'Activate' })).toBeEnabled();
    expect(mocks.requests).toEqual([
      'GET /identity plant',
      'POST /identity/rotate plant {"step":"add"}',
      'GET /identity plant',
    ]);
  });

  it('says what to do while a next key waits, also after a reload', async () => {
    mocks.status = statusOf([current, next], { cloudUpload: {} });
    await renderKeys();
    expect(screen.getByText(/server is sending them/)).toBeVisible();
    expect(screen.getByRole('status')).toHaveTextContent('Keys only');
  });

  it('shows why the server refused an activation', async () => {
    const activatableAt = minutesFromNow(-1);
    mocks.status = statusOf([current, { ...next, activatableAt }], {
      cloudUpload: ACKNOWLEDGED,
    });
    await renderKeys();
    mocks.rotation = {
      error: { message: 'verifiers may not know the next key yet' },
    };
    mocks.requests = [];
    await press('Activate');
    expect(screen.getByRole('alert')).toHaveTextContent(
      'verifiers may not know the next key yet'
    );
    expect(mocks.requests).toEqual([
      `POST /identity/rotate local {"step":"${IdentityRotationStep.activate}"}`,
      'GET /identity local',
    ]);
  });

  it('asks before it replaces the keys, then says what to do', async () => {
    mocks.status = statusOf([current], { cloudUpload: ACKNOWLEDGED });
    await renderKeys();
    mocks.requests = [];
    await press('Replace all keys');
    const dialog = screen.getByRole('dialog');
    expect(dialog).toHaveTextContent(/trust the old keys, also a leaked one/);
    expect(dialog).toHaveTextContent(
      /AWS, Azure.*until Dagu Cloud has the new key and their copy/
    );
    expect(dialog).toHaveTextContent(/A running step can fail/);
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Cancel' })
    );
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(mocks.requests).toEqual([]);

    const replacement = { ...current, kid: 'kid-new' };
    mocks.rotation = { data: statusOf([replacement], { cloudUpload: {} }) };
    await press('Replace all keys');
    await userEvent.click(
      within(screen.getByRole('dialog')).getByRole('button', {
        name: 'Replace all keys',
      })
    );
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(mocks.requests).toEqual([
      'POST /identity/rotate local {"step":"replace"}',
    ]);
    expect(row('kid-new')).toBeVisible();
    expect(screen.getByRole('status')).toHaveTextContent(
      /until it has the new key.*Keys only.*once Dagu Cloud has it and their copy/
    );
  });
});
