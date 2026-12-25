// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, within } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { NodeStatus, SandboxLimit, type components } from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import { RemoteNodeProvider } from '@/contexts/RemoteNodeContext';
import { node } from '../../data/__tests__/fixtures';
import { StepSandbox } from '../StepSandbox';

const session = vi.hoisted(() => ({ admin: true }));
vi.mock('@/contexts/AuthContext', () => ({
  useIsAdmin: () => session.admin,
}));
vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({ terminalEnabled: true }),
}));
vi.mock('@/contexts/NamespaceContext', () => ({
  useRequestNamespace: () => 'payments',
  useNamespaces: () => ({
    enabled: true,
    namespaces: [{ name: 'payments' }],
  }),
}));

type NodeSandbox = components['schemas']['NodeSandbox'];

const harness = { executorConfig: { type: 'harness', config: {} } };

// Renders the step of a run of remoteNode on the worker workerId, while the
// app bar selects appBarNode.
function renderSandbox(
  sandbox: NodeSandbox,
  status = NodeStatus.Success,
  step: Record<string, unknown> = {},
  remoteNode = 'local',
  appBarNode = remoteNode,
  workerId = 'local'
) {
  render(
    <MemoryRouter>
      <AppBarContext.Provider
        value={{ selectedRemoteNode: appBarNode } as never}
      >
        <RemoteNodeProvider remoteNode={remoteNode}>
          <StepSandbox
            node={node('fix', status, { step })}
            sandbox={sandbox}
            workerId={workerId}
          />
        </RemoteNodeProvider>
      </AppBarContext.Provider>
    </MemoryRouter>
  );
}

describe('StepSandbox', () => {
  beforeEach(() => {
    session.admin = true;
  });

  it('shows the sandbox, its image and digest, and the limits it reached', () => {
    renderSandbox({
      name: 'dev',
      image: 'node:26',
      digest: 'sha256:0123456789abcdef0123',
      limits: [SandboxLimit.memory, SandboxLimit.disk],
    });

    const section = screen.getByRole('region', { name: 'Sandbox' });
    expect(within(section).getByText('dev')).toBeVisible();
    expect(
      within(section).getByText('node:26@sha256:0123456789ab…')
    ).toHaveAttribute('title', 'sha256:0123456789abcdef0123');
    expect(within(section).getByText('Reached its memory limit')).toBeVisible();
    expect(within(section).getByText('Reached its disk limit')).toBeVisible();
  });

  it('names a sandbox of the run when the step names none', () => {
    renderSandbox({ image: 'node:26' });

    expect(screen.getByText('A sandbox of the run')).toBeVisible();
  });

  it('shows the first refused destinations, and all of them on request', async () => {
    const refused = Array.from({ length: 7 }, (_, i) => `10.0.0.${i}:443`);
    renderSandbox({ name: 'dev', refused });

    expect(screen.getByText('Refused destinations (7)')).toBeVisible();
    expect(screen.queryByText('10.0.0.6:443')).toBeNull();
    await userEvent.click(screen.getByRole('button', { name: 'Show all 7' }));
    expect(screen.getByText('10.0.0.6:443')).toBeVisible();
  });

  // A sandbox of the same name on the node that the app bar selects is
  // another sandbox, on another host.
  it('links an admin to the sandbox of a failed harness step on the node of the run', () => {
    renderSandbox(
      { name: 'dev' },
      NodeStatus.Failed,
      harness,
      'local',
      'edge-1'
    );

    expect(
      screen.getByRole('link', { name: 'Open the sandbox to sign in' })
    ).toHaveAttribute(
      'href',
      '/sandboxes/dev?remoteNode=local&namespace=payments'
    );
  });

  // The command makes the sandbox again if it is gone, from the image that
  // the step can use.
  it('gives the command of the shell for a run of a remote node', () => {
    renderSandbox(
      { name: 'dev', image: 'node:26' },
      NodeStatus.Failed,
      harness,
      'edge-1'
    );

    expect(screen.queryByRole('link')).toBeNull();
    expect(
      screen.getByText(
        'dagu sandbox shell --namespace payments --image node:26 dev'
      )
    ).toBeVisible();
  });

  // The sandbox of a run on a worker is on the host of the worker, which the
  // web terminal does not reach.
  it('gives the command of the shell and the worker for a run on a worker', () => {
    renderSandbox(
      { name: 'dev', image: 'node:26' },
      NodeStatus.Failed,
      harness,
      'local',
      'local',
      'gpu-1'
    );

    expect(screen.queryByRole('link')).toBeNull();
    expect(screen.getByText('gpu-1')).toBeVisible();
    expect(
      screen.getByText(
        'dagu sandbox shell --namespace payments --image node:26 dev'
      )
    ).toBeVisible();
  });

  it('offers no sandbox for a step that succeeded, ran no harness, or to another user', () => {
    renderSandbox({ name: 'dev' }, NodeStatus.Success, harness);
    renderSandbox({ name: 'dev' }, NodeStatus.Failed);
    session.admin = false;
    renderSandbox({ name: 'dev' }, NodeStatus.Failed, harness);

    expect(screen.getAllByRole('region', { name: 'Sandbox' })).toHaveLength(3);
    expect(screen.queryByRole('link')).toBeNull();
  });
});
