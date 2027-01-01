// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { beforeEach, expect, it, vi } from 'vitest';
import { NodeTargetPreview } from '../NodeTargetPreview';

const client = vi.hoisted(() => ({ POST: vi.fn() }));
vi.mock('@/hooks/api', () => ({ useClient: () => client }));

const params = '[{"env":"prod"}]';
// The preview waits for the params to rest before it asks the server.
const PATIENT = { timeout: 5000 };

beforeEach(() => {
  client.POST.mockReset();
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
      { step: 'typo', nodes: [], error: 'unknown node "web99"' },
    ],
  });
});

it('shows what each step targets for the params of the run', async () => {
  render(<NodeTargetPreview fileName="deploy" params={params} />);

  expect(await screen.findByText('web02', {}, PATIENT)).toBeVisible();
  expect(screen.getByText(/Disabled/)).toBeVisible();
  expect(screen.getByText(/Offline/)).toBeVisible();
  expect(screen.getByText(/runtime values/)).toBeVisible();
  expect(screen.getByText('unknown node "web99"')).toBeVisible();
  expect(client.POST).toHaveBeenCalledWith(
    '/dags/{fileName}/node-preview',
    expect.objectContaining({
      params: { path: { fileName: 'deploy' }, query: { remoteNode: 'local' } },
      body: { params },
    })
  );
});

it('applies the node limit without asking the server again', async () => {
  const view = render(<NodeTargetPreview fileName="deploy" params={params} />);
  await screen.findByText('web02', {}, PATIENT);

  view.rerender(
    <NodeTargetPreview fileName="deploy" params={params} selected={['WEB01']} />
  );
  expect(screen.getByText('1 of 3 matched nodes in scope')).toBeVisible();
  expect(screen.getAllByText(/Excluded/)).toHaveLength(2);

  view.rerender(
    <NodeTargetPreview fileName="deploy" params={params} selected={['db01']} />
  );
  expect(screen.getByText(/It will be skipped/)).toBeVisible();

  // The dialog starts no run while its limit names no node.
  view.rerender(
    <NodeTargetPreview fileName="deploy" params={params} selected={[]} />
  );
  expect(screen.getByText('3 of 3 matched nodes in scope')).toBeVisible();
  expect(client.POST).toHaveBeenCalledTimes(1);
});

it('keeps the last answer in place until the next one is in', async () => {
  const view = render(<NodeTargetPreview fileName="deploy" params={params} />);
  await screen.findByText('web02', {}, PATIENT);

  client.POST.mockResolvedValue({
    data: [{ step: 'restart', nodes: [{ name: 'dev01' }] }],
  });
  view.rerender(<NodeTargetPreview fileName="deploy" params="[]" />);
  expect(screen.getByText('web02')).toBeVisible();
  expect(screen.getByRole('region')).toHaveAttribute('aria-busy', 'true');
  expect(await screen.findByText('dev01', {}, PATIENT)).toBeVisible();
  expect(screen.queryByText('web02')).toBeNull();

  client.POST.mockResolvedValue({ error: { message: 'unavailable' } });
  fireEvent.click(screen.getByRole('button', { name: 'Refresh' }));
  expect(await screen.findByRole('alert', {}, PATIENT)).toHaveTextContent(
    'Could not load the target preview.'
  );
  await waitFor(() =>
    expect(screen.getByRole('region')).toHaveAttribute('aria-busy', 'false')
  );
});

// Each dag.run step is deferred, and a workflow can hold many of them.
it('lists the deferred steps in one entry', async () => {
  client.POST.mockResolvedValue({
    data: [
      { step: 'build', nodes: [], deferred: true },
      { step: 'restart', nodes: [{ name: 'web01' }] },
      { step: 'regions / deploy', nodes: [], deferred: true },
    ],
  });
  render(<NodeTargetPreview fileName="deploy" params={params} />);

  expect(await screen.findByText('restart', {}, PATIENT)).toBeVisible();
  expect(screen.getAllByText(/runtime values/)).toHaveLength(1);
  expect(screen.getByText('build, regions / deploy')).toBeVisible();
});
