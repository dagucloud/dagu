// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { components } from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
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
}));

vi.mock('@/hooks/api', () => {
  const client = {
    GET: (...args: unknown[]) => h.get(...args),
    PUT: (...args: unknown[]) => h.put(...args),
    DELETE: (...args: unknown[]) => h.del(...args),
  };
  return {
    useQuery: () => ({ data: h.detail, mutate: h.mutate }),
    useClient: () => client,
  };
});
vi.mock('@/contexts/AuthContext', () => ({
  useCanWrite: () => h.canWrite,
}));
vi.mock('@/components/editors/MarkdownEditor', () => ({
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

function renderPage() {
  render(
    <MemoryRouter initialEntries={['/skills/pdf']}>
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
    h.mutate.mockReset().mockResolvedValue(undefined);
    h.get.mockReset();
    h.put.mockReset();
    h.del.mockReset();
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
    expect(h.put).toHaveBeenCalledTimes(1);

    const current = detail({ hash: NEW_HASH });
    h.get.mockResolvedValue({
      data: current,
      response: new Response(null, { status: 200 }),
    });
    await userEvent.click(screen.getByRole('button', { name: 'Reload' }));

    await waitFor(() =>
      expect(h.mutate).toHaveBeenCalledWith(current, { revalidate: false })
    );
    expect(screen.getByRole('textbox', { name: 'Editor' })).toHaveValue(
      '---\nname: pdf\n---\nRead PDFs.\n'
    );
    expect(
      screen.queryByText(/The skill changed on the server/)
    ).not.toBeInTheDocument();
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

    await userEvent.click(screen.getByRole('button', { name: /Leave/ }));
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
