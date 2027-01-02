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
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { components } from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import { WithNamespacesOn } from '@/test/namespaces';
import SkillPage from '..';

type SkillDetail = components['schemas']['SkillDetail'];

const HASH = 'a'.repeat(64);
const NEW_HASH = 'b'.repeat(64);

const h = vi.hoisted(() => ({
  detail: undefined as unknown,
  canWrite: true,
  mutate: vi.fn(),
  get: vi.fn(),
  put: vi.fn(),
  del: vi.fn(),
  /** The namespace that the read and the client of the page address. */
  namespaces: [] as string[],
}));

// The real hooks name the namespace of useRequestNamespace in each request; the
// fakes record it.
vi.mock('@/hooks/api', async () => {
  const { useRequestNamespace } = await import('@/contexts/NamespaceContext');
  const client = {
    GET: (...args: unknown[]) => h.get(...args),
    PUT: (...args: unknown[]) => h.put(...args),
    DELETE: (...args: unknown[]) => h.del(...args),
  };
  return {
    useQuery: () => {
      h.namespaces.push(useRequestNamespace());
      return { data: h.detail, mutate: h.mutate };
    },
    useClient: () => {
      h.namespaces.push(useRequestNamespace());
      return client;
    },
  };
});
vi.mock('../../useCanWriteSkills', () => ({
  useCanWriteSkills: () => h.canWrite,
}));
vi.mock('@/features/files/FileTextEditor', () => ({
  default: ({
    value,
    readOnly,
    onChange,
  }: {
    value: string;
    readOnly?: boolean;
    onChange?: (value: string) => void;
  }) => (
    <textarea
      aria-label="Editor"
      value={value}
      readOnly={readOnly}
      onChange={(event) => onChange?.(event.target.value)}
    />
  ),
}));

function detail(overrides: Partial<SkillDetail> = {}): SkillDetail {
  return {
    name: 'pdf',
    content: '---\nname: pdf\n---\nRead PDFs.\n',
    hash: HASH,
    errors: [],
    warnings: [],
    files: [
      { path: 'SKILL.md', size: 30, sha256: 's', text: true },
      { path: 'references/forms.md', size: 12, sha256: 'f', text: true },
    ],
    summary: {
      name: 'pdf',
      description: 'Reads PDF files',
      hash: HASH,
      valid: true,
      errors: [],
      warnings: [],
      fileCount: 2,
      totalBytes: 42,
      bodyLines: 1,
      bodyTokens: 1,
    },
    ...overrides,
  };
}

function writeResult(hash: string) {
  return {
    data: { hash, errors: [], warnings: [], files: [] },
    response: new Response(null, { status: 200 }),
  };
}

function fileRead(text: string) {
  return {
    data: text,
    response: new Response(null, {
      status: 200,
      headers: { ETag: `"${HASH}"` },
    }),
  };
}

function renderPage(path = '/skills/pdf') {
  const tree = () => (
    <MemoryRouter initialEntries={[path]}>
      <AppBarContext.Provider
        value={{ setTitle: vi.fn(), selectedRemoteNode: 'local' } as never}
      >
        <Routes>
          <Route path="/skills/:name" element={<SkillPage />} />
          <Route path="/skills" element={<p>skill list</p>} />
        </Routes>
      </AppBarContext.Provider>
    </MemoryRouter>
  );
  const view = render(tree());
  // Renders again, as after a revalidation that changed h.detail.
  return () => view.rerender(tree());
}

async function editSkill(text: string) {
  const editor = await screen.findByRole('textbox', { name: 'Editor' });
  await userEvent.clear(editor);
  await userEvent.type(editor, text);
}

describe('SkillPage', () => {
  beforeEach(() => {
    h.canWrite = true;
    h.detail = detail();
    h.mutate.mockReset();
    h.get.mockReset();
    h.put.mockReset();
    h.del.mockReset();
    h.namespaces = [];
    // Like SWR, a mutate with data puts it in the cache the page reads.
    h.mutate.mockImplementation(async (data?: unknown) => {
      if (data) h.detail = data;
    });
  });

  it('shows SKILL.md and the files, read-only for a user who may not write', async () => {
    h.canWrite = false;
    renderPage();

    const editor = await screen.findByRole('textbox', { name: 'Editor' });
    expect(editor).toHaveValue('---\nname: pdf\n---\nRead PDFs.\n');
    expect(editor).toHaveAttribute('readonly');
    expect(
      screen.getByRole('button', { name: /references\/forms\.md/ })
    ).toBeInTheDocument();
    expect(
      screen.queryByRole('button', { name: /Save/ })
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole('button', { name: /Delete skill/ })
    ).not.toBeInTheDocument();
  });

  it('saves SKILL.md with the hash that the editor read', async () => {
    h.put.mockResolvedValue(writeResult(NEW_HASH));
    renderPage();

    await editSkill('new text');
    await userEvent.click(screen.getByRole('button', { name: /Save/ }));

    await waitFor(() => expect(h.mutate).toHaveBeenCalled());
    expect(h.put).toHaveBeenCalledWith(
      '/skills/{name}',
      expect.objectContaining({
        params: expect.objectContaining({ header: { 'If-Match': HASH } }),
        body: { content: 'new text' },
      })
    );
  });

  it('previews Markdown references in read-only mode', async () => {
    h.canWrite = false;
    h.get.mockResolvedValue(fileRead('## Forms'));
    renderPage();
    await userEvent.click(
      screen.getByRole('button', { name: /references\/forms\.md/ })
    );
    await userEvent.click(
      await screen.findByRole('button', { name: 'Preview' })
    );
    expect(await screen.findByRole('heading', { name: 'Forms' })).toBeVisible();
    await userEvent.click(screen.getByRole('button', { name: 'Source' }));
    expect(screen.getByRole('textbox', { name: 'Editor' })).toHaveAttribute(
      'readonly'
    );
  });

  it('previews unsaved Markdown and returns to the same source', async () => {
    renderPage();
    const editor = await screen.findByRole('textbox', { name: 'Editor' });
    const text = '---\nname: pdf\n---\n# Draft\n\n**Read** this first.';
    fireEvent.change(editor, { target: { value: text } });
    await userEvent.click(screen.getByRole('button', { name: 'Preview' }));

    expect(await screen.findByRole('heading', { name: 'Draft' })).toBeVisible();
    expect(screen.getByRole('strong')).toHaveTextContent('Read');
    expect(editor).not.toBeVisible();
    expect(h.put).not.toHaveBeenCalled();
    await userEvent.click(screen.getByRole('button', { name: 'Edit' }));
    expect(editor).toBeVisible();
    expect(editor).toHaveValue(text);
    expect(screen.getByRole('button', { name: 'Save' })).toBeEnabled();
  });

  it('hides valid front matter and opens links within the skill', async () => {
    h.detail = detail({
      content:
        '---\r\nname: pdf\r\n--- \t\r\n[Read forms](./references/forms.md)',
    });
    h.get.mockResolvedValue(fileRead('## Forms\n\n[Start](../SKILL.md)'));
    renderPage();
    await userEvent.click(
      await screen.findByRole('button', { name: 'Preview' })
    );
    const link = await screen.findByRole('button', { name: 'Read forms' });
    expect(screen.queryByText(/name: pdf/)).not.toBeVisible();
    await userEvent.click(link);
    expect(await screen.findByRole('heading', { name: 'Forms' })).toBeVisible();
    await userEvent.click(screen.getByRole('button', { name: 'Start' }));
    expect(
      await screen.findByRole('button', { name: 'Read forms' })
    ).toBeVisible();
  });

  it.each(['Edit', 'Preview'])(
    'shows the file before until the next one is read, under %s',
    async (mode) => {
      let answer: (value: unknown) => void = () => undefined;
      h.get.mockReturnValue(new Promise((resolve) => (answer = resolve)));
      renderPage();
      await screen.findByRole('textbox', { name: 'Editor' });
      await userEvent.click(screen.getByRole('button', { name: mode }));
      const text = (content: string) =>
        mode === 'Edit'
          ? screen.getByDisplayValue(content)
          : screen.getByText(content, { selector: 'p' });
      const first = mode === 'Edit' ? /Read PDFs/ : 'Read PDFs.';
      await waitFor(() => expect(text(first as string)).toBeVisible());

      const next = screen.getByRole('button', {
        name: /references\/forms\.md/,
      });
      await userEvent.click(next);
      expect(next).toHaveAttribute('aria-current', 'page');
      expect(text(first as string)).toBeVisible();
      expect(screen.queryByRole('status')).not.toBeInTheDocument();

      await act(async () => answer(fileRead('Forms')));
      expect(text('Forms')).toBeVisible();
      expect(screen.queryByText('Read PDFs.')).not.toBeInTheDocument();
    }
  );

  it('hides valid front matter prefixed with a UTF-8 BOM', async () => {
    h.detail = detail({
      content: '\uFEFF---\r\nname: pdf\r\n---\r\n# Body',
    });
    renderPage();
    await userEvent.click(
      await screen.findByRole('button', { name: 'Preview' })
    );
    expect(await screen.findByRole('heading', { name: 'Body' })).toBeVisible();
    expect(screen.queryByText(/name: pdf/)).not.toBeVisible();
  });

  it('previews skill diagrams as code and remote images as alt text', async () => {
    renderPage();
    const editor = await screen.findByRole('textbox', { name: 'Editor' });
    const text = [
      '```mermaid',
      'graph TD',
      '  A --> B',
      '```',
      '![Example diagram](https://example.org/diagram.png)',
    ].join('\n');
    fireEvent.change(editor, { target: { value: text } });
    await userEvent.click(screen.getByRole('button', { name: 'Preview' }));

    expect(await screen.findByRole('code')).toHaveTextContent(
      'graph TD A --> B'
    );
    expect(screen.getByText('Example diagram')).toBeVisible();
  });

  it('saves the current draft with Command+S from preview', async () => {
    h.put.mockResolvedValue(writeResult(NEW_HASH));
    renderPage();
    await editSkill('# Changed');
    await userEvent.click(screen.getByRole('button', { name: 'Preview' }));
    await screen.findByRole('heading', { name: 'Changed' });
    expect(fireEvent.keyDown(document, { key: 's', metaKey: true })).toBe(
      false
    );
    await waitFor(() => expect(h.mutate).toHaveBeenCalled());
    expect(h.put).toHaveBeenCalledTimes(1);
    expect(h.put.mock.calls[0]![1].body.content).toBe('# Changed');
  });

  it('saves a supporting file with Ctrl+S and ignores other combinations', async () => {
    h.detail = detail({
      files: [
        { path: 'scripts/extract.py', size: 12, sha256: 'p', text: true },
      ],
    });
    h.get.mockResolvedValue(fileRead('before'));
    h.put.mockResolvedValue(writeResult(NEW_HASH));
    renderPage();
    await userEvent.click(
      screen.getByRole('button', { name: /scripts\/extract.py/ })
    );
    const editor = await screen.findByDisplayValue('before');
    expect(
      screen.queryByRole('button', { name: 'Preview' })
    ).not.toBeInTheDocument();
    fireEvent.change(editor, { target: { value: 'after' } });
    const keys = { key: 's', ctrlKey: true };
    expect(fireEvent.keyDown(editor, { ...keys, shiftKey: true })).toBe(true);
    fireEvent.keyDown(editor, { ...keys, repeat: true });
    expect(h.put).not.toHaveBeenCalled();
    expect(fireEvent.keyDown(editor, keys)).toBe(false);
    await waitFor(() => expect(h.mutate).toHaveBeenCalled());
    expect(h.put).toHaveBeenCalledTimes(1);
    const [route, init] = h.put.mock.calls[0]!;
    expect(route).toBe('/skills/{name}/files');
    expect(init.params.query.path).toBe('scripts/extract.py');
    expect(await init.body.text()).toBe('after');
  });

  // A 409 must never lead to a write with the new hash: the draft stays,
  // the save is blocked, and only a reload, which drops the draft, lifts it.
  it('keeps the draft and blocks the save after a conflict until a reload', async () => {
    h.put.mockResolvedValue({
      error: { code: 'conflict', message: 'changed', hash: NEW_HASH },
      response: new Response(null, { status: 409 }),
    });
    renderPage();

    await editSkill('mine');
    await userEvent.click(screen.getByRole('button', { name: /Save/ }));

    expect(
      await screen.findByText(/The skill changed on the server/)
    ).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'Editor' })).toHaveValue('mine');
    expect(screen.getByRole('button', { name: /Save/ })).toBeDisabled();
    fireEvent.keyDown(document, { key: 's', metaKey: true });
    expect(h.put).toHaveBeenCalledTimes(1);

    const current = detail({ hash: NEW_HASH, content: 'theirs' });
    h.get.mockResolvedValue({
      data: current,
      response: new Response(null, { status: 200 }),
    });
    await userEvent.click(screen.getByRole('button', { name: 'Reload' }));

    await waitFor(() =>
      expect(screen.getByRole('textbox', { name: 'Editor' })).toHaveValue(
        'theirs'
      )
    );
    expect(
      screen.queryByText(/The skill changed on the server/)
    ).not.toBeInTheDocument();

    // The next save starts from the version that the reload read.
    h.put.mockResolvedValue(writeResult('c'.repeat(64)));
    await editSkill('merged');
    await userEvent.click(screen.getByRole('button', { name: /Save/ }));
    await waitFor(() => expect(h.put).toHaveBeenCalledTimes(2));
    expect(h.put.mock.calls[1]![1].params.header).toEqual({
      'If-Match': NEW_HASH,
    });
  });

  // A confirmation authorizes the version that it was opened on, never one
  // that a revalidation brought in while it was open.
  it('deletes a file with the hash of the version shown when its dialog opened', async () => {
    h.del.mockResolvedValue(writeResult(NEW_HASH));
    h.get.mockResolvedValue({
      data: 'form rules',
      response: new Response(null, {
        status: 200,
        headers: { ETag: `"${HASH}"` },
      }),
    });
    const rerender = renderPage();

    await userEvent.click(
      screen.getByRole('button', { name: /references\/forms\.md/ })
    );
    await userEvent.click(
      await screen.findByRole('button', { name: /Delete file/ })
    );
    expect(
      await screen.findByText('Delete references/forms.md?')
    ).toBeInTheDocument();

    h.detail = detail({ hash: NEW_HASH });
    rerender();
    await userEvent.click(screen.getByRole('button', { name: /^Delete$/ }));

    await waitFor(() => expect(h.del).toHaveBeenCalled());
    expect(h.del.mock.calls[0]![1].params).toMatchObject({
      query: { path: 'references/forms.md' },
      header: { 'If-Match': HASH },
    });
  });

  // A path differs from another one by a trailing space; a replacement
  // writes the one that the API listed.
  it('replaces a file at its exact path and refuses one above 4 MiB', async () => {
    h.detail = detail({
      files: [
        { path: 'SKILL.md', size: 30, sha256: 's', text: true },
        { path: 'assets/logo.png ', size: 3, sha256: 'l', text: false },
      ],
    });
    h.put.mockResolvedValue(writeResult(NEW_HASH));
    renderPage();
    const user = userEvent.setup();

    await user.click(screen.getByRole('button', { name: /assets\/logo\.png/ }));
    await user.click(screen.getByRole('button', { name: 'Replace' }));
    const input = await screen.findByLabelText('File from the computer');

    await user.upload(
      input,
      new File([new Uint8Array(4 * 1024 * 1024 + 1)], 'big.png')
    );
    expect(screen.getByText(/A file can hold at most/)).toBeInTheDocument();
    const dialog = screen.getByRole('dialog');
    expect(
      within(dialog).getByRole('button', { name: 'Replace' })
    ).toBeDisabled();

    await user.upload(input, new File(['png'], 'logo.png'));
    await user.click(within(dialog).getByRole('button', { name: 'Replace' }));

    await waitFor(() => expect(h.put).toHaveBeenCalled());
    expect(h.put.mock.calls[0]![1].params).toMatchObject({
      query: { path: 'assets/logo.png ' },
      header: { 'If-Match': HASH },
    });
  });

  // The editor caches one file text: a saved file reopened after another
  // file is read again, never left loading.
  it('reads a saved file again after another file was open', async () => {
    const files = ['references/a.md', 'references/b.md'];
    h.detail = detail({
      files: [
        { path: 'SKILL.md', size: 30, sha256: 's', text: true },
        ...files.map((path) => ({ path, size: 6, sha256: path, text: true })),
      ],
    });
    const texts: Record<string, string> = {
      'references/a.md': 'a text',
      'references/b.md': 'b text',
    };
    h.get.mockImplementation(
      async (_route: string, init: { params: { query: { path: string } } }) =>
        fileRead(texts[init.params.query.path] ?? '')
    );
    h.put.mockImplementation(
      async (
        _route: string,
        init: { params: { query: { path: string } }; body: Blob }
      ) => {
        texts[init.params.query.path] = await init.body.text();
        return writeResult(NEW_HASH);
      }
    );
    // The reread after a save gets the version that the write made.
    h.mutate.mockImplementation(async (data?: unknown) => {
      h.detail = data ?? { ...(h.detail as SkillDetail), hash: NEW_HASH };
    });
    renderPage();
    const editor = () => screen.getByRole('textbox', { name: 'Editor' });

    await userEvent.click(screen.getByRole('button', { name: /a\.md/ }));
    await waitFor(() => expect(editor()).toHaveValue('a text'));
    fireEvent.change(editor(), { target: { value: 'a saved' } });
    await userEvent.click(screen.getByRole('button', { name: /Save/ }));
    // The save ends once the draft is gone: opening a file before that asks
    // to discard the draft.
    await waitFor(() =>
      expect(
        screen.queryByRole('button', { name: /Discard/ })
      ).not.toBeInTheDocument()
    );
    expect(h.mutate).toHaveBeenCalled();

    await userEvent.click(screen.getByRole('button', { name: /b\.md/ }));
    await waitFor(() => expect(editor()).toHaveValue('b text'));
    await userEvent.click(screen.getByRole('button', { name: /a\.md/ }));
    await waitFor(() => expect(editor()).toHaveValue('a saved'));
  });

  // A reload drops the draft only once it has the text that replaces it.
  it('keeps the draft and the conflict when a reload cannot read the open file', async () => {
    h.get.mockResolvedValue(fileRead('form rules'));
    h.put.mockResolvedValue({
      error: { code: 'conflict', message: 'changed' },
      response: new Response(null, { status: 409 }),
    });
    renderPage();
    const editor = () => screen.getByRole('textbox', { name: 'Editor' });

    await userEvent.click(
      screen.getByRole('button', { name: /references\/forms\.md/ })
    );
    await waitFor(() => expect(editor()).toHaveValue('form rules'));
    fireEvent.change(editor(), { target: { value: 'mine' } });
    await userEvent.click(screen.getByRole('button', { name: /Save/ }));
    await screen.findByText(/The skill changed on the server/);

    let answer: (value: unknown) => void = () => undefined;
    h.get.mockImplementation((route: string) =>
      route === '/skills/{name}'
        ? new Promise((resolve) => {
            answer = resolve;
          })
        : Promise.reject(new Error('read failed'))
    );
    await userEvent.click(screen.getByRole('button', { name: 'Reload' }));
    // A second reload cannot start while the first one runs.
    expect(screen.getByRole('button', { name: 'Reload' })).toBeDisabled();

    answer({
      data: detail({ hash: NEW_HASH }),
      response: new Response(null, { status: 200 }),
    });

    expect(await screen.findByText('read failed')).toBeInTheDocument();
    expect(editor()).toHaveValue('mine');
    expect(
      screen.getByText(/The skill changed on the server/)
    ).toBeInTheDocument();
  });

  // Undo back to the text that the edit started from is no change, also
  // when a revalidation brought a newer version meanwhile.
  it('drops a draft whose text is back at the version it started from', async () => {
    const original = (h.detail as SkillDetail).content;
    const rerender = renderPage();
    const editor = await screen.findByRole('textbox', { name: 'Editor' });

    fireEvent.change(editor, { target: { value: 'mine' } });
    h.detail = detail({ hash: NEW_HASH, content: 'theirs' });
    rerender();
    fireEvent.change(editor, { target: { value: original } });

    expect(screen.getByRole('button', { name: /Save/ })).toBeDisabled();
    expect(
      screen.queryByRole('button', { name: /Discard/ })
    ).not.toBeInTheDocument();
  });

  it('addresses the namespace that the link names and keeps it on the way back', async () => {
    render(
      <WithNamespacesOn>
        <MemoryRouter initialEntries={['/skills/pdf?namespace=team']}>
          <AppBarContext.Provider
            value={{ setTitle: vi.fn(), selectedRemoteNode: 'local' } as never}
          >
            <Routes>
              <Route path="/skills/:name" element={<SkillPage />} />
            </Routes>
          </AppBarContext.Provider>
        </MemoryRouter>
      </WithNamespacesOn>
    );

    expect(
      await screen.findByRole('link', { name: /Back to skills/ })
    ).toHaveAttribute('href', '/skills?namespace=team');
    expect(h.namespaces.length).toBeGreaterThan(0);
    expect(new Set(h.namespaces)).toEqual(new Set(['team']));
  });

  it('keeps a file read without its version read-only', async () => {
    h.get.mockResolvedValue({
      data: 'form rules',
      response: new Response(null, { status: 200 }),
    });
    renderPage();

    await userEvent.click(
      screen.getByRole('button', { name: /references\/forms\.md/ })
    );
    await waitFor(() =>
      expect(screen.getByRole('textbox', { name: 'Editor' })).toHaveValue(
        'form rules'
      )
    );
    expect(screen.getByRole('textbox', { name: 'Editor' })).toHaveAttribute(
      'readonly'
    );
  });

  it('shows the issues of a refused save', async () => {
    h.put.mockResolvedValue({
      error: {
        code: 'bad_request',
        message: 'invalid',
        issues: [
          {
            severity: 'error',
            rule: 'body-empty',
            file: 'SKILL.md',
            message: 'the body is empty',
          },
        ],
      },
      response: new Response(null, { status: 400 }),
    });
    renderPage();

    await editSkill('---');
    await userEvent.click(screen.getByRole('button', { name: /Save/ }));

    expect(
      await screen.findByText('The server refused the change.')
    ).toBeInTheDocument();
    expect(screen.getByText(/the body is empty/)).toBeInTheDocument();
  });

  it('asks before a link leaves an unsaved change', async () => {
    renderPage();

    await editSkill('unsaved');
    await userEvent.click(screen.getByRole('link', { name: /Back to skills/ }));

    expect(
      await screen.findByText('Leave without saving?')
    ).toBeInTheDocument();
    expect(screen.queryByText('skill list')).not.toBeInTheDocument();
    fireEvent.keyDown(document, { key: 's', ctrlKey: true });
    expect(h.put).not.toHaveBeenCalled();

    await userEvent.click(screen.getByRole('button', { name: /Leave/ }));
    expect(await screen.findByText('skill list')).toBeInTheDocument();
  });

  it('follows a click made while a save is running', async () => {
    let finish: (value: ReturnType<typeof writeResult>) => void = () => {};
    h.put.mockImplementation(
      () =>
        new Promise((resolve) => {
          finish = resolve;
        })
    );
    renderPage();

    await editSkill('new text');
    await userEvent.click(screen.getByRole('button', { name: /Save/ }));
    await waitFor(() => expect(h.put).toHaveBeenCalled());
    await userEvent.click(screen.getByRole('link', { name: /Back to skills/ }));
    expect(
      await screen.findByText('Leave without saving?')
    ).toBeInTheDocument();

    finish(writeResult(NEW_HASH));
    expect(await screen.findByText('skill list')).toBeInTheDocument();
  });

  it('opens a text file and saves it as bytes with the hash of its read', async () => {
    h.get.mockResolvedValue({
      data: 'form rules',
      response: new Response(null, {
        status: 200,
        headers: { ETag: `"${HASH}"` },
      }),
    });
    h.put.mockResolvedValue(writeResult(NEW_HASH));
    renderPage();

    await userEvent.click(
      screen.getByRole('button', { name: /references\/forms\.md/ })
    );
    await waitFor(() =>
      expect(screen.getByRole('textbox', { name: 'Editor' })).toHaveValue(
        'form rules'
      )
    );
    await editSkill('new rules');
    await userEvent.click(screen.getByRole('button', { name: /Save/ }));

    await waitFor(() => expect(h.put).toHaveBeenCalled());
    const [route, init] = h.put.mock.calls[0]!;
    expect(route).toBe('/skills/{name}/files');
    expect(init.params.query.path).toBe('references/forms.md');
    expect(init.params.header).toEqual({ 'If-Match': `"${HASH}"` });
    expect(init.headers).toEqual({
      'Content-Type': 'application/octet-stream',
    });
    expect(await (init.body as Blob).text()).toBe('new rules');
  });

  it('deletes the skill after a confirmation that names it', async () => {
    h.del.mockResolvedValue({
      response: new Response(null, { status: 204 }),
    });
    renderPage();

    await userEvent.click(
      await screen.findByRole('button', { name: /Delete skill/ })
    );
    expect(await screen.findByText('Delete skill pdf?')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: /^Delete$/ }));

    expect(await screen.findByText('skill list')).toBeInTheDocument();
    expect(h.del).toHaveBeenCalledWith(
      '/skills/{name}',
      expect.objectContaining({
        params: expect.objectContaining({ header: { 'If-Match': HASH } }),
      })
    );
  });
});
