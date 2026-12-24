// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, within } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { NodeStatus, SandboxLimit, type components } from '@/api/v1/schema';
import { RemoteNodeProvider } from '@/contexts/RemoteNodeContext';
import { node } from '../../data/__tests__/fixtures';
import { StepSandbox } from '../StepSandbox';

const session = vi.hoisted(() => ({ admin: true, terminalEnabled: true }));
vi.mock('@/contexts/AuthContext', () => ({
  useIsAdmin: () => session.admin,
}));
vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({ terminalEnabled: session.terminalEnabled }),
}));
vi.mock('@/contexts/NamespaceContext', () => ({
  useRequestNamespace: () => 'payments',
}));

type NodeSandbox = components['schemas']['NodeSandbox'];

const harness = { executorConfig: { type: 'harness', config: {} } };

function renderSandbox(
  sandbox: NodeSandbox,
  status = NodeStatus.Success,
  step: Record<string, unknown> = {},
  remoteNode = 'local'
) {
  render(
    <MemoryRouter>
      <RemoteNodeProvider remoteNode={remoteNode}>
        <StepSandbox node={node('fix', status, { step })} sandbox={sandbox} />
      </RemoteNodeProvider>
    </MemoryRouter>
  );
}

describe('StepSandbox', () => {
  beforeEach(() => {
    session.admin = true;
    session.terminalEnabled = true;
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

  it('offers an admin the terminal of the sandbox of a failed harness step', () => {
    renderSandbox({ name: 'dev' }, NodeStatus.Failed, harness);

    expect(
      screen.getByRole('link', { name: 'Open the sandbox terminal to sign in' })
    ).toHaveAttribute('href', '/terminal?sandbox=dev&namespace=payments');
  });

  it('says how to turn the web terminal on for a failed harness step', () => {
    session.terminalEnabled = false;
    renderSandbox({ name: 'dev' }, NodeStatus.Failed, harness);

    expect(
      screen.getByText('DAGU_TERMINAL_ENABLED=true').parentElement
    ).toHaveTextContent(
      'The web terminal is off. Set DAGU_TERMINAL_ENABLED=true on the server to open terminals.'
    );
  });

  it('says that the terminal opens only on this server for a run of a remote node', () => {
    renderSandbox({ name: 'dev' }, NodeStatus.Failed, harness, 'edge-1');

    expect(screen.queryByRole('link')).toBeNull();
    expect(screen.getAllByText('edge-1')[0]?.parentElement).toHaveTextContent(
      'The terminal opens on this server, not on edge-1. Open the UI of edge-1 for a terminal in its sandboxes.'
    );
  });

  it('offers no terminal for a step that succeeded, ran no harness, or to another user', () => {
    renderSandbox({ name: 'dev' }, NodeStatus.Success, harness);
    renderSandbox({ name: 'dev' }, NodeStatus.Failed);
    session.admin = false;
    renderSandbox({ name: 'dev' }, NodeStatus.Failed, harness);

    expect(screen.getAllByRole('region', { name: 'Sandbox' })).toHaveLength(3);
    expect(screen.queryByRole('link')).toBeNull();
    expect(screen.queryByText(/The web terminal is off/)).toBeNull();
  });
});
