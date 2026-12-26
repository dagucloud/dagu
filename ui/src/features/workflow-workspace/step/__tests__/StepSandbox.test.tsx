// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, within } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { NodeStatus, SandboxLimit, type components } from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import { RemoteNodeProvider } from '@/contexts/RemoteNodeContext';
import { useQuery } from '@/hooks/api';
import { node } from '../../data/__tests__/fixtures';
import { StepSandbox } from '../StepSandbox';

vi.mock('@/hooks/api', () => ({ useQuery: vi.fn() }));
const session = vi.hoisted(() => ({ admin: true, sandboxSupported: true }));
vi.mock('@/contexts/AuthContext', () => ({
  useIsAdmin: () => session.admin,
}));
vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({
    authMode: 'builtin',
    sandboxSupported: session.sandboxSupported,
    permissions: { writeDags: true, runDags: true },
  }),
}));
vi.mock('@/contexts/NamespaceContext', () => ({
  useRequestNamespace: () => 'payments',
  useNamespaces: () => ({
    enabled: true,
    namespaces: [{ name: 'payments' }],
  }),
}));

type NodeSandbox = components['schemas']['NodeSandbox'];
type SandboxHost = components['schemas']['SandboxHost'];

const useQueryMock = useQuery as unknown as ReturnType<typeof vi.fn>;

// The hosts of sandboxes that the server lists: its own, and that of the
// worker gpu-1, which connected is whether it is connected.
function serveHosts(connected = true) {
  const hosts: SandboxHost[] = [
    {
      id: 'host-of-server',
      name: 'server',
      server: true,
      connected: true,
      workers: ['local-worker'],
    },
    {
      id: 'host-of-gpu',
      name: 'gpu-1',
      server: false,
      ready: true,
      connected,
      workers: ['gpu-1'],
    },
  ];
  useQueryMock.mockReturnValue({ data: { hosts }, mutate: vi.fn() });
}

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
    session.sandboxSupported = true;
    useQueryMock.mockClear();
    serveHosts();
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

  // The page of a sandbox of a worker names the host of the worker, which
  // stays when the worker restarts. A worker that shares the folder of the
  // sandboxes of the server has those of the server.
  it('links to the sandbox on the host of the worker of the run', () => {
    renderSandbox(
      { name: 'dev', image: 'node:26' },
      NodeStatus.Failed,
      harness,
      'local',
      'local',
      'gpu-1'
    );
    renderSandbox(
      { name: 'dev', image: 'node:26' },
      NodeStatus.Failed,
      harness,
      'local',
      'local',
      'local-worker'
    );

    expect(
      screen
        .getAllByRole('link', { name: 'Open the sandbox to sign in' })
        .map((link) => link.getAttribute('href'))
    ).toEqual([
      '/sandboxes/dev?remoteNode=local&host=host-of-gpu&namespace=payments',
      '/sandboxes/dev?remoteNode=local&namespace=payments',
    ]);
  });

  // The web terminal reaches no worker that is not connected, nor one that
  // does not manage the sandboxes of its host, as one of an older release.
  it('gives the command of the shell and the worker for a run on a worker it cannot reach', () => {
    serveHosts(false);
    renderSandbox(
      { name: 'dev', image: 'node:26' },
      NodeStatus.Failed,
      harness,
      'local',
      'local',
      'gpu-1'
    );
    renderSandbox(
      { name: 'dev', image: 'node:26' },
      NodeStatus.Failed,
      harness,
      'local',
      'local',
      'cpu-1'
    );

    expect(screen.queryByRole('link')).toBeNull();
    expect(screen.getByText('gpu-1')).toBeVisible();
    expect(screen.getByText('cpu-1')).toBeVisible();
    expect(
      screen.getAllByText(
        'dagu sandbox shell --namespace payments --image node:26 dev'
      )
    ).toHaveLength(2);
  });

  // The sandbox of a run on a worker is on the host of the worker, which
  // this one does not change.
  it('offers no sandbox on the host of this server where none ever runs', () => {
    session.sandboxSupported = false;
    renderSandbox({ name: 'dev' }, NodeStatus.Failed, harness);
    expect(screen.getByRole('region', { name: 'Sandbox' })).toBeVisible();
    expect(screen.queryByRole('link')).toBeNull();
    expect(screen.queryByText(/dagu sandbox shell/)).toBeNull();

    renderSandbox(
      { name: 'dev', image: 'node:26' },
      NodeStatus.Failed,
      harness,
      'local',
      'local',
      'gpu-1'
    );
    expect(
      screen.getByRole('link', { name: 'Open the sandbox to sign in' })
    ).toHaveAttribute(
      'href',
      '/sandboxes/dev?remoteNode=local&host=host-of-gpu&namespace=payments'
    );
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
