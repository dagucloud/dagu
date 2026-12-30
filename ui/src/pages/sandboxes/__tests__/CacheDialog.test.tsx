// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, render, screen, waitFor, within } from '@testing-library/react';
import React from 'react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { SandboxCacheKind, type components } from '@/api/v1/schema';
import { useClient, useQuery } from '@/hooks/api';
import { sandboxSettings } from '@/test/sandboxSettings';
import userEvent from '@/test/userEvent';
import { HostSettingsLine } from '../HostSettings';

vi.mock('@/hooks/api', () => ({ useQuery: vi.fn(), useClient: vi.fn() }));
vi.mock('@/contexts/AuthContext', () => ({ useIsAdmin: () => true }));

const useQueryMock = useQuery as unknown as ReturnType<typeof vi.fn>;
const useClientMock = useClient as unknown as ReturnType<typeof vi.fn>;

type CacheItem = components['schemas']['SandboxCacheItem'];

const MIB = 1024 ** 2;
const GIB = 1024 ** 3;

// An image whose digest repeats digit, used now, that no sandbox needs.
function item(digit: string, overrides: Partial<CacheItem>): CacheItem {
  return {
    id: `sha256:${digit.repeat(64)}`,
    kind: SandboxCacheKind.image,
    names: [],
    size: GIB,
    lastUsed: new Date().toISOString(),
    neededBy: [],
    ...overrides,
  };
}

// What a host keeps of the 12 GiB that its line shows.
const CLAUDE = item('d', {
  kind: SandboxCacheKind.cli,
  names: ['claude 2.1.0'],
  size: 200 * MIB,
});
const NODE = item('a', {
  names: ['node:26', 'node:lts'],
  size: 2 * GIB,
  neededBy: [{ namespace: 'default', name: 'dev' }, { namespace: 'team' }],
});
const UNTAGGED = item('c', { size: 300 * MIB });
const PYTHON = item('b', { names: ['python:3.13'] });

type CacheRead = { data?: { items: CacheItem[] }; error?: unknown };

// Answers the list of the cache with items, and returns its mutation. As
// with SWR, each read again shows its answer, the next of reads or the
// last once they run out, and gives the error of a failed one to onError.
function serveCache(items: CacheItem[], reads: CacheRead[] = []) {
  let answer: CacheRead = { data: { items } };
  let show = () => {};
  let onError = (_error: unknown) => {};
  const mutate = vi.fn(async () => {
    answer = reads.shift() ?? answer;
    if (answer.error) onError(answer.error);
    show();
  });
  useQueryMock.mockImplementation(
    (
      _path: unknown,
      _init: unknown,
      config?: { onError?: (error: unknown) => void }
    ) => {
      const [, setShown] = React.useState(answer);
      show = () => setShown(answer);
      onError = config?.onError ?? onError;
      return { ...answer, mutate };
    }
  );
  return mutate;
}

// Shows the line of the host of the worker hostName, or of the server
// without it, opens its disk, and returns the dialog and onStale.
async function openDisk(hostName?: string) {
  const onStale = vi.fn();
  render(
    <HostSettingsLine
      remoteNode="local"
      host={hostName ?? ''}
      hostName={hostName}
      settings={sandboxSettings()}
      error={undefined}
      onSaved={vi.fn()}
      onStale={onStale}
    />
  );
  await userEvent.click(
    screen.getByRole('button', {
      name: hostName
        ? `Disk 12 of 60 GiB on the host ${hostName}: show what uses it`
        : 'Disk 12 of 60 GiB: show what uses it',
    })
  );
  return {
    dialog: screen.getByRole('dialog', { name: 'Disk space' }),
    onStale,
  };
}

describe('CacheDialog', () => {
  beforeEach(() => {
    useQueryMock.mockReset();
    useClientMock.mockReset();
  });

  // The dialog splits the figure of the line into what it lists, with the
  // share that nothing needs, and the sandboxes, and lists the largest item
  // first. An image that a sandbox needs, also the sandbox of a run, has no
  // Delete.
  it('shows what takes the disk, and which sandboxes keep an image', async () => {
    serveCache([CLAUDE, NODE, UNTAGGED, PYTHON]);
    const { dialog, onStale } = await openDisk();

    expect(useQueryMock).toHaveBeenCalledWith(
      '/sandboxes/cache',
      { params: { query: { remoteNode: 'local' } } },
      expect.anything()
    );
    // The figure of the line is read again with the list.
    expect(onStale).toHaveBeenCalledOnce();
    const figure = (label: string) =>
      within(dialog).getByText(label).nextElementSibling;
    expect(figure('Images and agent CLIs')).toHaveTextContent('3.5 GB');
    expect(figure('Sandboxes')).toHaveTextContent('8.5 GB');
    within(dialog).getByText('Up to 1.5 GB of it unused');

    const rows = within(dialog).getAllByRole('listitem');
    ['node:26', 'python:3.13', 'sha256:cccccccccccc', 'claude 2.1.0'].forEach(
      (name, i) => expect(rows[i]).toHaveTextContent(name)
    );
    const node = rows[0]!;
    expect(node).toHaveTextContent('node:lts');
    expect(node).toHaveTextContent('Needed by default/dev, a run or a sign-in');
    expect(within(node).queryByRole('button')).toBeNull();
    within(rows[2]!).getByRole('button', {
      name: 'Delete sha256:cccccccccccc',
    });
  });

  // The server refuses an item that a sandbox made since the list was read
  // needs, so the list is read again.
  it('shows why the server refused a deletion, and reads the list again', async () => {
    const mutate = serveCache([NODE, PYTHON]);
    const DELETE = vi.fn().mockResolvedValue({
      error: { code: 'conflict', message: 'the sandbox default/ci needs it' },
      response: { status: 409 },
    });
    useClientMock.mockReturnValue({ DELETE });
    const { dialog, onStale } = await openDisk();

    const trigger = within(dialog).getByRole('button', {
      name: 'Delete python:3.13',
    });
    await userEvent.click(trigger);
    const question = within(dialog).getByRole('group', {
      name: 'Delete python:3.13? Dagu downloads it again when a sandbox needs it, and its tag may then give a newer image.',
    });
    expect(
      within(question).getByRole('button', { name: 'Cancel' })
    ).toHaveFocus();
    await userEvent.click(
      within(question).getByRole('button', { name: 'Delete' })
    );

    expect(DELETE).toHaveBeenCalledWith('/sandboxes/cache', {
      params: { query: { remoteNode: 'local', id: PYTHON.id } },
    });
    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'the sandbox default/ci needs it'
    );
    expect(within(dialog).queryByRole('group')).toBeNull();
    expect(trigger).toHaveFocus();
    expect(mutate).toHaveBeenCalledOnce();
    expect(onStale).toHaveBeenCalledTimes(2);
  });

  it('deletes each unused item on the host of a worker', async () => {
    const mutate = serveCache([NODE, PYTHON, UNTAGGED, CLAUDE]);
    const DELETE = vi.fn().mockResolvedValue({
      data: { deleted: [PYTHON, UNTAGGED, CLAUDE] },
      response: { status: 200 },
    });
    useClientMock.mockReturnValue({ DELETE });
    const { dialog, onStale } = await openDisk('gpu-1');

    within(dialog).getByText(
      'Images and agent CLIs that Dagu keeps for the sandboxes of the host gpu-1.'
    );
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Delete unused' })
    );
    const question = within(dialog).getByRole('group', {
      name: 'Delete the unused images and agent CLIs, up to 1.5 GB in all? Dagu downloads one again when a sandbox needs it, and a tag may then give a newer image.',
    });
    await userEvent.click(
      within(question).getByRole('button', { name: 'Delete' })
    );

    expect(DELETE).toHaveBeenCalledWith('/sandboxes/cache', {
      params: { query: { remoteNode: 'local', host: 'gpu-1', unused: true } },
    });
    expect(await within(dialog).findByRole('status')).toHaveTextContent(
      'Deleted 3 items and freed 1.5 GB.'
    );
    expect(mutate).toHaveBeenCalledOnce();
    expect(onStale).toHaveBeenCalledTimes(2);
  });

  // The worker may have deleted the item before its answer was lost, so the
  // dialog never sends the deletion again. Until it reads the list again,
  // it shows why it cannot instead of the old list, which would offer the
  // deletion once more.
  it('says that a deletion whose answer was lost has an unknown outcome', async () => {
    const mutate = serveCache(
      [PYTHON],
      [
        {
          data: { items: [PYTHON] },
          error: { code: 'internal_error', message: 'gpu-1 went away' },
        },
        { data: { items: [CLAUDE] } },
      ]
    );
    const DELETE = vi.fn().mockResolvedValue({
      error: { code: 'bad_gateway', message: 'the answer was lost' },
      response: { status: 502 },
    });
    useClientMock.mockReturnValue({ DELETE });
    const { dialog } = await openDisk('gpu-1');

    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Delete python:3.13' })
    );
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Delete' })
    );

    await within(dialog).findByText(
      'The answer of the worker was lost, so whether it happened is unknown.'
    );
    within(dialog).getByText('gpu-1 went away');
    expect(within(dialog).queryByRole('list')).toBeNull();
    expect(
      within(dialog).queryByRole('button', { name: /^Delete/ })
    ).toBeNull();

    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Try again' })
    );
    expect(
      within(dialog).getByRole('button', { name: 'Delete claude 2.1.0' })
    ).toBeEnabled();
    expect(DELETE).toHaveBeenCalledOnce();
    expect(mutate).toHaveBeenCalledTimes(2);
  });

  // The list on the screen can be the one that SWR kept from an earlier
  // opening, while it reads the list again. When that read fails, a
  // question asked on the old list goes with it, and the next list does
  // not bring it back.
  it('takes back the question when the list cannot be read', async () => {
    const mutate = serveCache(
      [PYTHON],
      [
        {
          data: { items: [PYTHON] },
          error: { code: 'internal_error', message: 'gpu-1 went away' },
        },
        { data: { items: [PYTHON] } },
      ]
    );
    const { dialog } = await openDisk();
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Delete unused' })
    );

    await act(() => mutate());
    within(dialog).getByText('gpu-1 went away');
    expect(within(dialog).queryByRole('group')).toBeNull();

    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Try again' })
    );
    within(dialog).getByRole('list');
    expect(within(dialog).queryByRole('group')).toBeNull();
  });

  // A deletion changes the figure of the disk while the dialog is open. Its
  // button stays the element that gets the focus back when the dialog closes.
  it('gives the focus back to the disk once its figure changed', async () => {
    serveCache([]);
    const props = {
      remoteNode: 'local',
      host: '',
      error: undefined,
      onSaved: vi.fn(),
      onStale: vi.fn(),
    };
    const { rerender } = render(
      <HostSettingsLine {...props} settings={sandboxSettings()} />
    );
    await userEvent.click(
      screen.getByRole('button', {
        name: 'Disk 12 of 60 GiB: show what uses it',
      })
    );
    const disk = sandboxSettings().maxDisk;
    rerender(
      <HostSettingsLine
        {...props}
        settings={sandboxSettings({ maxDisk: { ...disk, used: 10 * GIB } })}
      />
    );
    await userEvent.keyboard('{Escape}');

    await waitFor(() =>
      expect(
        screen.getByRole('button', {
          name: 'Disk 10 of 60 GiB: show what uses it',
        })
      ).toHaveFocus()
    );
  });
});
