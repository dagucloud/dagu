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
import { MemoryRouter } from 'react-router-dom';
import useSWR, { SWRConfig, useSWRConfig } from 'swr';
import { beforeEach, describe, expect, it, vi } from 'vitest';

type StoredFile = {
  content?: string;
  hash: string;
  size: number;
  dag?: string;
};

// A DAG directory on a server that writes a file only over the version
// that the request names, as the files API does.
const server = vi.hoisted(() => ({
  canEdit: true,
  pushEnabled: true,
  files: new Map<string, StoredFile>(),
  // Paths whose read the server refuses, with its message.
  refused: new Map<string, string>(),
  saves: 0,
  // A save waits for this, when set, before the server reads the file.
  hold: null as Promise<void> | null,
}));

function reply(status: number, data?: unknown, message = `HTTP ${status}`) {
  const error = status >= 400 ? { code: String(status), message } : undefined;
  return { data, error, response: new Response(null, { status }) };
}

type Init = { params: { query: { path?: string; hash?: string } } };

const client = {
  GET: async (path: string, init: Init) => {
    if (path === '/sync/config') {
      return reply(200, {
        enabled: !server.pushEnabled,
        pushEnabled: server.pushEnabled,
      });
    }
    const name = init.params.query.path ?? '';
    const refusal = server.refused.get(name);
    if (refusal) return reply(400, undefined, refusal);
    const file = server.files.get(name);
    return file ? reply(200, { ...file }) : reply(404);
  },
  PUT: async (
    _: string,
    init: Init & { body: { content: string; hash?: string } }
  ) => {
    await server.hold;
    const name = init.params.query.path ?? '';
    const file = server.files.get(name);
    if (file ? init.body.hash !== file.hash : init.body.hash) return reply(409);
    server.saves += 1;
    const hash = `saved-${server.saves}`;
    server.files.set(name, {
      content: init.body.content,
      hash,
      size: init.body.content.length,
    });
    return reply(200, { hash, created: !file });
  },
  DELETE: async (_: string, init: Init) => {
    const name = init.params.query.path ?? '';
    const file = server.files.get(name);
    if (!file) return reply(404);
    if (init.params.query.hash !== file.hash) return reply(409);
    server.files.delete(name);
    return reply(204);
  },
};

vi.mock('@/hooks/api', () => ({
  useClient: () => client,
  useQuery: (path: string, init: Init | null, options?: object) =>
    useSWR(
      init && [path, JSON.stringify(init)],
      async () => {
        const { data, error } = await client.GET(path, init!);
        if (error) throw error;
        return data;
      },
      options
    ),
}));

vi.mock('@/contexts/AuthContext', () => ({
  useCanWrite: () => server.canEdit,
}));

vi.mock('@/contexts/UserPreference', () => ({
  useResolvedTheme: () => 'light',
}));

// Monaco does not run in jsdom; a text area takes its place.
vi.mock('../FileTextEditor', () => ({
  default: ({
    value,
    readOnly,
    label,
    onChange,
  }: {
    value: string;
    readOnly: boolean;
    label: string;
    onChange: (value: string) => void;
  }) => (
    <textarea
      aria-label={label}
      value={value}
      readOnly={readOnly}
      onChange={(event) => onChange(event.target.value)}
    />
  ),
}));

import { QueryFeedback } from '@/components/QueryFeedback';
import { RemoteNodeProvider } from '@/contexts/RemoteNodeContext';
import {
  SettingsLeaveGuardProvider,
  useSettingsLeaveGuard,
} from '@/features/workflow-workspace/settings/useSettingsLeaveGuard';
import { FileEditor } from '../FileEditor';

// Reads every query again, as the Refresh of the page does.
let refresh: () => Promise<unknown> = async () => {};

function Refresher() {
  const { mutate } = useSWRConfig();
  refresh = () => mutate(() => true);
  return null;
}

// Closes the file as soon as it is saved, before the next render.
function ClosingEditor({
  path,
  onClosed,
}: {
  path: string;
  onClosed: () => void;
}) {
  const { guard } = useSettingsLeaveGuard();
  return <FileEditor path={path} onSaved={() => guard(onClosed)} />;
}

function renderEditor(
  path: string,
  remoteNode?: string,
  editor = <FileEditor path={path} />
) {
  return render(
    <SWRConfig value={{ provider: () => new Map(), dedupingInterval: 0 }}>
      <QueryFeedback>
        <MemoryRouter>
          <RemoteNodeProvider remoteNode={remoteNode}>
            <Refresher />
            {editor}
          </RemoteNodeProvider>
        </MemoryRouter>
      </QueryFeedback>
    </SWRConfig>
  );
}

function put(path: string, content: string) {
  server.saves += 1;
  server.files.set(path, {
    content,
    hash: `saved-${server.saves}`,
    size: content.length,
  });
}

beforeEach(() => {
  localStorage.clear();
  server.canEdit = true;
  server.pushEnabled = true;
  server.files.clear();
  server.refused.clear();
  server.saves = 0;
  server.hold = null;
});

describe('FileEditor', () => {
  it('refuses a save that comes second and shows both versions', async () => {
    const user = userEvent.setup();
    put('scripts/load.sh', 'echo one\n');
    renderEditor('scripts/load.sh');

    const editor = await screen.findByRole('textbox', {
      name: 'scripts/load.sh',
    });
    await user.type(editor, 'echo mine');
    // Someone else saves first.
    put('scripts/load.sh', 'echo theirs\n');
    await user.click(screen.getByRole('button', { name: 'Save' }));

    const dialog = await screen.findByRole('dialog', {
      name: 'scripts/load.sh changed on the server',
    });
    expect(dialog).toHaveTextContent('Saved version');
    expect(dialog).toHaveTextContent('echo theirs');
    expect(dialog).toHaveTextContent('Your changes');
    expect(dialog).toHaveTextContent('echo mine');
    expect(server.files.get('scripts/load.sh')?.content).toBe('echo theirs\n');

    // Kept, the text replaces the version that is shown now.
    await user.click(screen.getByRole('button', { name: 'Keep my changes' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() =>
      expect(server.files.get('scripts/load.sh')?.content).toBe(
        'echo one\necho mine'
      )
    );
  });

  it('keeps the text typed while a refused save ran', async () => {
    const user = userEvent.setup();
    put('scripts/load.sh', 'echo one\n');
    renderEditor('scripts/load.sh');

    const editor = await screen.findByRole('textbox', {
      name: 'scripts/load.sh',
    });
    await user.type(editor, 'echo two');
    let release = () => {};
    server.hold = new Promise((resolve) => (release = resolve));
    await user.click(screen.getByRole('button', { name: 'Save' }));
    await user.type(editor, ' three');
    put('scripts/load.sh', 'echo theirs\n');
    release();

    const dialog = await screen.findByRole('dialog', {
      name: 'scripts/load.sh changed on the server',
    });
    expect(dialog).toHaveTextContent('echo two three');
    server.hold = null;
    await user.click(screen.getByRole('button', { name: 'Keep my changes' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() =>
      expect(server.files.get('scripts/load.sh')?.content).toBe(
        'echo one\necho two three'
      )
    );
  });

  it('keeps the text that was undone while a save ran', async () => {
    const user = userEvent.setup();
    put('scripts/load.sh', 'echo one\n');
    renderEditor('scripts/load.sh');

    const editor = await screen.findByRole('textbox', {
      name: 'scripts/load.sh',
    });
    await user.type(editor, 'echo two');
    let release = () => {};
    server.hold = new Promise((resolve) => (release = resolve));
    await user.click(screen.getByRole('button', { name: 'Save' }));
    // Undone to the version that the save replaces.
    fireEvent.change(editor, { target: { value: 'echo one\n' } });
    release();

    await waitFor(() =>
      expect(server.files.get('scripts/load.sh')?.content).toBe(
        'echo one\necho two'
      )
    );
    expect(editor).toHaveValue('echo one\n');
    expect(screen.getByRole('status')).toHaveTextContent('Unsaved changes');
  });

  it('can be closed as soon as it is saved', async () => {
    const user = userEvent.setup();
    const onClosed = vi.fn();
    put('scripts/load.sh', 'echo one\n');
    renderEditor(
      'scripts/load.sh',
      undefined,
      <SettingsLeaveGuardProvider>
        <ClosingEditor path="scripts/load.sh" onClosed={onClosed} />
      </SettingsLeaveGuardProvider>
    );

    await user.type(
      await screen.findByRole('textbox', { name: 'scripts/load.sh' }),
      'echo two'
    );
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() =>
      expect(screen.queryByText('Unsaved changes')).not.toBeInTheDocument()
    );
    await waitFor(() => expect(onClosed).toHaveBeenCalledTimes(1));
  });

  it('decides nothing when the dialog of a clash closes', async () => {
    const user = userEvent.setup();
    put('scripts/load.sh', 'echo one\n');
    renderEditor('scripts/load.sh');

    const editor = await screen.findByRole('textbox', {
      name: 'scripts/load.sh',
    });
    await user.type(editor, 'echo mine');
    put('scripts/load.sh', 'echo theirs\n');
    await user.click(screen.getByRole('button', { name: 'Save' }));
    await screen.findByRole('dialog', {
      name: 'scripts/load.sh changed on the server',
    });
    await user.keyboard('{Escape}');
    await waitFor(() =>
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    );
    expect(editor).toHaveValue('echo one\necho mine');

    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(
      await screen.findByRole('dialog', {
        name: 'scripts/load.sh changed on the server',
      })
    ).toHaveTextContent('echo theirs');
    expect(server.files.get('scripts/load.sh')?.content).toBe('echo theirs\n');
  });

  it('keeps a draft over the version that the dialog showed', async () => {
    const user = userEvent.setup();
    put('scripts/load.sh', 'echo one\n');
    renderEditor('scripts/load.sh');

    const editor = await screen.findByRole('textbox', {
      name: 'scripts/load.sh',
    });
    await user.type(editor, 'echo mine');
    put('scripts/load.sh', 'echo theirs\n');
    await user.click(screen.getByRole('button', { name: 'Save' }));
    await screen.findByRole('dialog', {
      name: 'scripts/load.sh changed on the server',
    });
    // A newer version comes in while the dialog shows the one before.
    put('scripts/load.sh', 'echo newest\n');
    await act(() => refresh());
    await user.click(screen.getByRole('button', { name: 'Keep my changes' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(
      await screen.findByRole('dialog', {
        name: 'scripts/load.sh changed on the server',
      })
    ).toHaveTextContent('echo newest');
    expect(server.files.get('scripts/load.sh')?.content).toBe('echo newest\n');
  });

  it('offers no draft back that was given up for a version that is not text', async () => {
    const user = userEvent.setup();
    put('data/report.txt', 'one\n');
    const { unmount } = renderEditor('data/report.txt');
    await user.type(
      await screen.findByRole('textbox', { name: 'data/report.txt' }),
      'mine'
    );
    // The draft reaches browser storage, as when the tab is hidden.
    act(() => {
      window.dispatchEvent(new Event('pagehide'));
    });
    // Someone saves a version that is not text.
    server.files.set('data/report.txt', { hash: 'binary', size: 2_000_000 });
    await user.click(screen.getByRole('button', { name: 'Save' }));
    await user.click(
      await screen.findByRole('button', { name: 'Use the saved version' })
    );
    unmount();

    put('data/report.txt', 'two\n');
    renderEditor('data/report.txt');

    await screen.findByRole('textbox', { name: 'data/report.txt' });
    expect(
      screen.queryByRole('button', { name: 'Restore' })
    ).not.toBeInTheDocument();
  });

  it('shows a refused read once, as the server words it', async () => {
    const refusal =
      'Scripts/load.sh is spelled otherwise on disk, as scripts/load.sh; use that path';
    server.refused.set('Scripts/load.sh', refusal);
    renderEditor('Scripts/load.sh');

    expect(await screen.findByRole('alert')).toHaveTextContent(refusal);
    expect(screen.getAllByText(refusal)).toHaveLength(1);
  });

  it('shows only the size of a file over 1 MB', async () => {
    server.files.set('data/big.csv', { hash: 'big', size: 2 * 1024 * 1024 });
    renderEditor('data/big.csv');

    expect(
      await screen.findByText(
        'The file is over 1 MB or is not text, so it does not open here. Size: 2.0 MB.'
      )
    ).toBeVisible();
    expect(screen.queryByRole('textbox')).not.toBeInTheDocument();
    expect(
      screen.queryByRole('button', { name: 'Save' })
    ).not.toBeInTheDocument();
  });

  // Dagu loads no DAG from it, so it has no page of its own.
  it('edits a YAML file that is no DAG', async () => {
    const user = userEvent.setup();
    put('scripts/config.yaml', 'retries: 1\n');
    renderEditor('scripts/config.yaml');

    const editor = await screen.findByRole('textbox', {
      name: 'scripts/config.yaml',
    });
    await user.clear(editor);
    await user.type(editor, 'retries: 2');
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() =>
      expect(server.files.get('scripts/config.yaml')?.content).toBe(
        'retries: 2'
      )
    );
    expect(screen.getByRole('status')).not.toHaveTextContent('Unsaved changes');
  });

  it('leaves a DAG to its own page on the node of the file', async () => {
    server.files.set('etl.yaml', {
      content: 'steps: []\n',
      hash: 'dag',
      size: 10,
      dag: 'etl',
    });
    renderEditor('etl.yaml', 'edge');

    expect(
      await screen.findByRole('textbox', { name: 'etl.yaml' })
    ).toHaveAttribute('readonly');
    expect(screen.getByRole('link', { name: 'Open the DAG' })).toHaveAttribute(
      'href',
      '/dags/etl?remoteNode=edge'
    );
    expect(
      screen.queryByRole('button', { name: 'Save' })
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole('button', { name: 'Delete' })
    ).not.toBeInTheDocument();
  });

  it('shows no text to a viewer', async () => {
    server.canEdit = false;
    put('scripts/load.sh', 'TOKEN=secret\n');
    renderEditor('scripts/load.sh');

    expect(
      screen.getByText(
        'Only people who may edit DAGs can open the text of files.'
      )
    ).toBeVisible();
    expect(screen.queryByText(/TOKEN/)).not.toBeInTheDocument();
    expect(
      screen.queryByRole('button', { name: 'Save' })
    ).not.toBeInTheDocument();
  });

  it('keeps the files read-only while Git sync only pulls', async () => {
    server.pushEnabled = false;
    put('scripts/load.sh', 'echo one\n');
    renderEditor('scripts/load.sh');

    expect(
      await screen.findByText(
        'Read-only: publishing is off, so files change only with a pull.'
      )
    ).toBeVisible();
    expect(
      screen.getByRole('textbox', { name: 'scripts/load.sh' })
    ).toHaveAttribute('readonly');
    expect(
      screen.queryByRole('button', { name: 'Delete' })
    ).not.toBeInTheDocument();
  });

  it('deletes only the version that it shows', async () => {
    const user = userEvent.setup();
    put('scripts/old.sh', 'echo old\n');
    renderEditor('scripts/old.sh');

    await screen.findByRole('textbox', { name: 'scripts/old.sh' });
    put('scripts/old.sh', 'echo new\n');
    await user.click(screen.getByRole('button', { name: 'Delete' }));
    await user.click(
      within(
        screen.getByRole('dialog', { name: 'Delete scripts/old.sh?' })
      ).getByRole('button', {
        name: 'Delete',
      })
    );

    expect(
      await screen.findByText(
        'Someone saved scripts/old.sh after you opened it, so it was not deleted. Its new version shows now.'
      )
    ).toBeVisible();
    expect(server.files.get('scripts/old.sh')?.content).toBe('echo new\n');
  });

  it('deletes only the version that a draft was typed on', async () => {
    const user = userEvent.setup();
    put('scripts/load.sh', 'echo one\n');
    renderEditor('scripts/load.sh');

    const editor = await screen.findByRole('textbox', {
      name: 'scripts/load.sh',
    });
    await user.type(editor, 'echo mine');
    // Someone saves, and the page reads the file again.
    put('scripts/load.sh', 'echo theirs\n');
    await act(() => refresh());
    await user.click(screen.getByRole('button', { name: 'Delete' }));
    await user.click(
      within(
        screen.getByRole('dialog', { name: 'Delete scripts/load.sh?' })
      ).getByRole('button', { name: 'Delete' })
    );

    expect(
      await screen.findByRole('dialog', {
        name: 'scripts/load.sh changed on the server',
      })
    ).toHaveTextContent('echo theirs');
    expect(server.files.get('scripts/load.sh')?.content).toBe('echo theirs\n');
    expect(editor).toHaveValue('echo one\necho mine');
  });
});
