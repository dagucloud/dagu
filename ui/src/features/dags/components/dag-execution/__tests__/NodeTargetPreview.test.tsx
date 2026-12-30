// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { expect, it, vi } from 'vitest';
import { NodeTargetPreview } from '../NodeTargetPreview';

const client = vi.hoisted(() => ({ POST: vi.fn() }));
vi.mock('@/hooks/api', () => ({ useClient: () => client }));

it('previews the typed parameters, applies the node limit locally and refreshes on request', async () => {
  client.POST.mockResolvedValue({
    data: [
      {
        step: 'restart',
        nodes: [
          { name: 'web01' },
          { name: 'web02', disabled: true },
          { name: 'gw01', offline: true },
        ],
      },
      { step: 'loop', nodes: [], deferred: true },
    ],
  });
  const form = {
    view: {
      kind: 'typed',
      typedFields: [{ name: 'env', value: 'prod', hasValue: true }],
    },
  } as never;
  const view = render(<NodeTargetPreview fileName="deploy" form={form} />);
  expect(await screen.findByText('web02', {}, { timeout: 5000 })).toBeVisible();
  expect(screen.getByText(/Disabled/)).toBeVisible();
  expect(screen.getByText(/Offline/)).toBeVisible();
  expect(screen.getByText(/runtime values/)).toBeVisible();
  expect(client.POST).toHaveBeenCalledWith(
    '/dags/{fileName}/node-preview',
    expect.objectContaining({
      params: { path: { fileName: 'deploy' }, query: { remoteNode: 'local' } },
      body: { params: { env: 'prod' } },
    })
  );
  view.rerender(
    <NodeTargetPreview fileName="deploy" form={form} selected={['WEB01']} />
  );
  expect(screen.getByText('1 of 3 matched nodes in scope')).toBeVisible();
  expect(screen.getAllByText(/Excluded/)).toHaveLength(2);
  expect(client.POST).toHaveBeenCalledTimes(1);
  fireEvent.click(screen.getByRole('button', { name: 'Refresh' }));
  await waitFor(() => expect(client.POST).toHaveBeenCalledTimes(2), {
    timeout: 5000,
  });
});
