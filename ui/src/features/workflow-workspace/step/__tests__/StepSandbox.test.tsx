// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, render, screen, within } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { NodeStatus, SandboxLimit, type components } from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import { RemoteNodeProvider } from '@/contexts/RemoteNodeContext';
import { applyEdit } from '@/features/visual-editor/doc';
import { useQuery } from '@/hooks/api';
import { node } from '../../data/__tests__/fixtures';
import { StepSandbox } from '../StepSandbox';
import type { NetworkEditor } from '../useSandboxNetwork';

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

// An editor of text, saved at first, that applies each edit as the visual
// editor does, and tells its subscribers of each save and of each change of
// the text that set makes; one that replace makes, they have not heard of
// yet.
function fakeEditor(initial: string) {
  let text = initial;
  let saved = initial;
  const listeners = new Set<() => void>();
  const notify = () => act(() => listeners.forEach((listener) => listener()));
  const replace = (next: string) => {
    text = next;
  };
  const set = (next: string) => {
    replace(next);
    notify();
  };
  const save = () => {
    saved = text;
    notify();
  };
  const editor: NetworkEditor = {
    isDirty: () => text !== saved,
    getBuffer: () => text,
    subscribe: (listener) => {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    getDag: () => undefined,
    edit: (op) => {
      const result = applyEdit(text, op);
      if (result.ok) set(result.text);
      return result;
    },
  };
  return { editor, text: () => text, set, replace, save };
}

// Renders the step fix with sandbox, whose details edit the document of
// editor.
function renderWithEditor(sandbox: NodeSandbox, editor: NetworkEditor | null) {
  render(
    <MemoryRouter>
      <RemoteNodeProvider remoteNode="local">
        <StepSandbox node={node('fix')} sandbox={sandbox} editor={editor} />
      </RemoteNodeProvider>
    </MemoryRouter>
  );
}

const REFUSED: NodeSandbox = {
  name: 'dev',
  refused: ['169.254.169.254:80', 'api.example.com:443', '192.168.1.5:5432'],
  allowedBy: {
    'api.example.com:443': 'api.example.com',
    '192.168.1.5:5432': 'host.internal:5432',
  },
};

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

  // The metadata address has no entry that allows it. The host is reached
  // as host.internal, which the row names.
  it('adds the entry of a refused destination to the YAML, as one edit that undo takes back', async () => {
    const before = `steps:
  - name: fix
    sandbox:
      name: dev # shared with the tests
    run: npm test
`;
    const doc = fakeEditor(before);
    renderWithEditor(REFUSED, doc.editor);

    const rows = screen.getAllByRole('listitem');
    expect(within(rows[0]!).queryByRole('button')).toBeNull();
    expect(within(rows[2]!).getByText('→ host.internal:5432')).toBeVisible();
    await userEvent.click(
      screen.getByRole('button', { name: 'Allow api.example.com' })
    );
    expect(doc.text()).toBe(`steps:
  - name: fix
    sandbox:
      name: dev # shared with the tests
      network:
        - "*"
        - api.example.com
    run: npm test
`);
    expect(within(rows[1]!).getByText('Allowed after you save')).toBeVisible();
    expect(
      screen.getByRole('button', { name: 'Allow host.internal:5432' })
    ).toBeVisible();

    doc.save();
    expect(
      within(rows[1]!).getByText('Allowed from the next run')
    ).toBeVisible();

    doc.set(before);
    expect(
      screen.getByRole('button', { name: 'Allow api.example.com' })
    ).toBeVisible();
  });

  // The rows can show the document as it was before an edit that moved
  // its steps.
  it('adds the entry to the step as the document has it at the click', async () => {
    const fix = `  - name: fix
    sandbox: { network: [pypi.org] }
    run: npm test
`;
    const other = `  - name: other
    sandbox: { network: [] }
    run: ls
`;
    const doc = fakeEditor(`steps:\n${fix}${other}`);
    renderWithEditor(REFUSED, doc.editor);

    doc.replace(`steps:\n${other}${fix}`);
    await userEvent.click(
      screen.getByRole('button', { name: 'Allow api.example.com' })
    );
    expect(doc.text()).toBe(`steps:
${other}  - name: fix
    sandbox: {network: [pypi.org, api.example.com]}
    run: npm test
`);
  });

  it('says that the YAML allows a destination before a click', () => {
    const doc = fakeEditor(`sandbox:
  name: dev
  network: ["*", "API.example.com:443"]
steps:
  - name: fix
    run: npm test
`);
    renderWithEditor(REFUSED, doc.editor);

    expect(screen.getByText('Allowed from the next run')).toBeVisible();
    expect(screen.getAllByRole('button', { name: /^Allow/ })).toHaveLength(1);
  });

  it('offers and explains nothing until the text of the editor loads', () => {
    const doc = fakeEditor('');
    renderWithEditor(REFUSED, doc.editor);
    expect(screen.queryByText(/does not describe/)).toBeNull();

    doc.set('steps:\n  - name: fix\n    sandbox: true\n    run: npm test\n');
    expect(
      screen.getByRole('button', { name: 'Allow api.example.com' })
    ).toBeVisible();
  });

  it('offers no entry without an editor, or where the YAML does not describe the sandbox', () => {
    renderWithEditor(REFUSED, null);
    expect(screen.queryByRole('button', { name: /^Allow/ })).toBeNull();

    renderWithEditor(
      REFUSED,
      fakeEditor(`steps:
  - name: fix
    action: run-tests
`).editor
    );
    renderWithEditor(
      REFUSED,
      fakeEditor(`steps:
  - name: other
    run: npm test
`).editor
    );
    renderWithEditor(
      REFUSED,
      fakeEditor(`steps:
  - name: fix
    sandbox: { name: dev }
    run: npm test
  - name: lint
    action: lint-it
`).editor
    );
    expect(screen.queryByRole('button', { name: /^Allow/ })).toBeNull();
    expect(
      screen.getByText('The action of this step decides its sandbox.')
    ).toBeVisible();
    expect(
      screen.getByText(
        'This workflow does not describe the sandbox of this step.'
      )
    ).toBeVisible();
    expect(
      screen.getByText(
        'A custom action of this workflow can describe this sandbox too. Edit its network in YAML.'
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
