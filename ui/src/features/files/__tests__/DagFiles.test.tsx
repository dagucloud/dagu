// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { MemoryRouter } from 'react-router-dom';
import useSWR, { SWRConfig } from 'swr';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { components } from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import { RemoteNodeProvider } from '@/contexts/RemoteNodeContext';

type DAGDetails = components['schemas']['DAGDetails'];
type Step = components['schemas']['Step'];

// The files API of a DAG directory, which records the node of each read of
// the editor.
const server = vi.hoisted(() => ({
  canEdit: true,
  files: new Map<string, string>(),
  reads: [] as string[],
  // A save ends when it does.
  hold: null as Promise<void> | null,
}));

function reply(status: number, data?: unknown) {
  const error =
    status === 404
      ? { code: 'not_found', message: 'file not found' }
      : undefined;
  return { data, error, response: new Response(null, { status }) };
}

type Init = { params: { query: { path?: string; remoteNode?: string } } };

const client = {
  GET: async (path: string, init: Init) => {
    if (path === '/sync/config') return reply(200, { enabled: false });
    server.reads.push(init.params.query.remoteNode ?? '');
    const content = server.files.get(init.params.query.path ?? '');
    return content === undefined
      ? reply(404)
      : reply(200, { content, hash: 'h', size: content.length });
  },
  PUT: async (_: string, init: Init & { body: { content: string } }) => {
    await server.hold;
    server.files.set(init.params.query.path ?? '', init.body.content);
    return reply(200, { hash: 'saved', created: false });
  },
};

vi.mock('@/hooks/api', () => ({
  useClient: () => client,
  useQuery: (path: string, init: { params: { query: object } } | null) =>
    useSWR(init && [path, JSON.stringify(init)], async () => {
      const { data, error } = await client.GET(path, init as never);
      if (error) throw error;
      return data;
    }),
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
    label,
    onChange,
  }: {
    value: string;
    label: string;
    onChange: (value: string) => void;
  }) => (
    <textarea
      aria-label={label}
      value={value}
      onChange={(event) => onChange(event.target.value)}
    />
  ),
}));

import { DagFilesProvider, StepFileLinks } from '../DagFiles';

const LOAD: Step = {
  name: 'load',
  commands: [
    { command: 'sh', args: ['$DAG_DIR/scripts/load.sh', '>', 'out.csv'] },
  ],
};

function renderStep(
  step: Step,
  {
    folder = '',
    dagName = 'etl',
    remoteNode,
  }: { folder?: string | null; dagName?: string; remoteNode?: string } = {}
) {
  // The file defines the DAG of the step and another one.
  const dags = [
    { name: 'etl', steps: [step] },
    { name: 'child', steps: [] },
  ] as DAGDetails[];
  const page = (fileName: string) => (
    <SWRConfig value={{ provider: () => new Map(), dedupingInterval: 0 }}>
      <MemoryRouter>
        {/* The app bar names local; a page may name another node. */}
        <AppBarContext.Provider
          value={{ selectedRemoteNode: 'local' } as never}
        >
          <RemoteNodeProvider remoteNode={remoteNode}>
            <DagFilesProvider fileName={fileName} folder={folder} dags={dags}>
              <StepFileLinks dagName={dagName} stepName={step.name} />
            </DagFilesProvider>
          </RemoteNodeProvider>
        </AppBarContext.Provider>
      </MemoryRouter>
    </SWRConfig>
  );
  const view = render(page('etl.yaml'));
  // Shows the page of another DAG file in place, as Back or Forward does.
  return { showFile: (fileName: string) => view.rerender(page(fileName)) };
}

beforeEach(() => {
  localStorage.clear();
  server.canEdit = true;
  server.files.clear();
  server.reads = [];
  server.hold = null;
});

describe('StepFileLinks', () => {
  it('opens a file beside the DAG and gives the focus back on Escape', async () => {
    const user = userEvent.setup();
    server.files.set('etl/scripts/load.sh', 'echo load\n');
    renderStep(LOAD, { folder: 'etl' });

    const link = screen.getByRole('button', { name: 'etl/scripts/load.sh' });
    // The page reads the file only when it opens.
    expect(server.reads).toEqual([]);
    await user.click(link);

    const panel = screen.getByRole('dialog', { name: 'etl/scripts/load.sh' });
    expect(
      await within(panel).findByRole('textbox', { name: 'etl/scripts/load.sh' })
    ).toHaveValue('echo load\n');
    expect(panel).toHaveFocus();

    await user.keyboard('{Escape}');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    await waitFor(() => expect(link).toHaveFocus());
  });

  it('asks before it closes over text that is not saved', async () => {
    const user = userEvent.setup();
    server.files.set('scripts/load.sh', 'echo load\n');
    renderStep(LOAD);

    await user.click(screen.getByRole('button', { name: 'scripts/load.sh' }));
    const editor = await screen.findByRole('textbox', {
      name: 'scripts/load.sh',
    });
    await user.type(editor, 'exit 0');
    await user.keyboard('{Escape}');

    const ask = screen.getByRole('dialog', { name: 'Leave without saving?' });
    await user.click(within(ask).getByRole('button', { name: 'Cancel' }));
    expect(editor).toHaveValue('echo load\nexit 0');

    await user.click(screen.getByRole('button', { name: 'Close' }));
    await user.click(
      within(
        screen.getByRole('dialog', { name: 'Leave without saving?' })
      ).getByRole('button', { name: 'Leave' })
    );
    await waitFor(() =>
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    );
  });

  it('closes once a save ends that ran at the Escape', async () => {
    const user = userEvent.setup();
    server.files.set('scripts/load.sh', 'echo load\n');
    let endSave = () => {};
    server.hold = new Promise((resolve) => (endSave = resolve));
    renderStep(LOAD);

    await user.click(screen.getByRole('button', { name: 'scripts/load.sh' }));
    await user.type(
      await screen.findByRole('textbox', { name: 'scripts/load.sh' }),
      'exit 0'
    );
    await user.keyboard('{Control>}s{/Control}{Escape}');
    expect(
      screen.getByRole('dialog', { name: 'Leave without saving?' })
    ).toBeInTheDocument();

    endSave();
    await waitFor(() =>
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    );
    expect(server.files.get('scripts/load.sh')).toBe('echo load\nexit 0');
    // The saved text is not kept as a draft to recover.
    expect(localStorage).toHaveLength(0);
  });

  it('closes the file when the page shows another DAG', async () => {
    const user = userEvent.setup();
    server.files.set('scripts/load.sh', 'echo load\n');
    const { showFile } = renderStep(LOAD);
    await user.click(screen.getByRole('button', { name: 'scripts/load.sh' }));
    expect(
      await screen.findByRole('textbox', { name: 'scripts/load.sh' })
    ).toBeInTheDocument();

    showFile('other.yaml');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();

    // It stays closed when the page of its DAG comes back.
    showFile('etl.yaml');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  it('shows a viewer the message of the editor', async () => {
    const user = userEvent.setup();
    server.canEdit = false;
    server.files.set('scripts/load.sh', 'TOKEN=secret\n');
    renderStep(LOAD);

    await user.click(screen.getByRole('button', { name: 'scripts/load.sh' }));

    const panel = screen.getByRole('dialog', { name: 'scripts/load.sh' });
    expect(panel).toHaveTextContent(
      'Only people who may edit DAGs can open the text of files.'
    );
    expect(panel).not.toHaveTextContent('TOKEN');
    expect(
      within(panel).queryByRole('button', { name: 'Save' })
    ).not.toBeInTheDocument();
  });

  it('says that a file is gone', async () => {
    const user = userEvent.setup();
    renderStep(LOAD);

    await user.click(screen.getByRole('button', { name: 'scripts/load.sh' }));

    expect(
      await screen.findByText('scripts/load.sh is not there anymore.')
    ).toBeVisible();
  });

  it('opens the file on the node of the page', async () => {
    const user = userEvent.setup();
    server.files.set('scripts/load.sh', 'echo load\n');
    renderStep(LOAD, { remoteNode: 'edge' });

    await user.click(screen.getByRole('button', { name: 'scripts/load.sh' }));

    expect(
      await screen.findByRole('textbox', { name: 'scripts/load.sh' })
    ).toHaveValue('echo load\n');
    expect(server.reads).toEqual(['edge']);
  });

  it('reads each argument as it was before the server took its quotes off', () => {
    renderStep({
      name: 'load',
      // The server splits run: sh "$DAG_DIR/my scripts/load.sh"
      // "$DAG_DIR/load(1).sh" "$DAG_DIR/John's sql/load.sql"
      // "$DAG_DIR/it's Ann's.sql" --file="$DAG_DIR/b.sql" $DAG_DIR/a.sh;
      // echo into these. It keeps the quotes inside an argument. A pair of
      // apostrophes may have been quotes or not, and a ; may have ended the
      // word or been in quotes, so those arguments link nothing.
      commands: [
        {
          command: 'sh',
          args: [
            '$DAG_DIR/my scripts/load.sh',
            '$DAG_DIR/load(1).sh',
            "$DAG_DIR/John's sql/load.sql",
            "$DAG_DIR/it's Ann's.sql",
            '--file="$DAG_DIR/b.sql"',
            '$DAG_DIR/a.sh;',
            'echo',
          ],
        },
      ],
      script: 'psql -f "$DAG_DIR/sql/daily.sql"\n',
    });

    const links = screen.getByRole('list', { name: 'Files beside the DAG' });
    expect(
      within(links)
        .getAllByRole('button')
        .map((link) => link.textContent)
    ).toEqual([
      'my scripts/load.sh',
      'load(1).sh',
      "John's sql/load.sql",
      'b.sql',
      'sql/daily.sql',
    ]);
  });

  it('links no file of a DAG from another file', () => {
    renderStep(LOAD, { dagName: 'other' });
    expect(screen.queryByRole('button')).not.toBeInTheDocument();
  });

  it('links no file when the folder of the DAG is not known', () => {
    renderStep(LOAD, { folder: null });
    expect(screen.queryByRole('button')).not.toBeInTheDocument();
  });
});
