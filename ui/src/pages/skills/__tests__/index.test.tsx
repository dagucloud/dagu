// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react';
import userEvent from '@/test/userEvent';
import React from 'react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { SkillIssueSeverity, type components } from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import { WithNamespacesOn } from '@/test/namespaces';
import SkillsPage from '..';

type SkillSummary = components['schemas']['SkillSummary'];

const h = vi.hoisted(() => ({
  list: undefined as unknown,
  canWrite: false,
  get: vi.fn(),
  post: vi.fn(),
  downloadBlob: vi.fn(),
  /** The namespace that the list read and the client address. */
  namespaces: [] as string[],
}));

// The real hooks name the namespace of useRequestNamespace in each request; the
// fakes record it.
vi.mock('@/hooks/api', async () => {
  const { useRequestNamespace } = await import('@/contexts/NamespaceContext');
  return {
    useQuery: () => {
      h.namespaces.push(useRequestNamespace());
      return { data: h.list, mutate: vi.fn() };
    },
    useClient: () => {
      h.namespaces.push(useRequestNamespace());
      return { GET: h.get, POST: h.post };
    },
  };
});
vi.mock('../useCanWriteSkills', () => ({
  useCanWriteSkills: () => h.canWrite,
}));
vi.mock('@/lib/download', () => ({ downloadBlob: h.downloadBlob }));

function summary(
  name: string,
  overrides: Partial<SkillSummary> = {}
): SkillSummary {
  return {
    name,
    description: '',
    hash: 'h',
    valid: true,
    errors: [],
    warnings: [],
    fileCount: 1,
    totalBytes: 10,
    bodyLines: 1,
    bodyTokens: 1,
    ...overrides,
  };
}

function renderPage(path = '/skills') {
  render(
    <WithNamespacesOn>
      <MemoryRouter initialEntries={[path]}>
        <AppBarContext.Provider
          value={{ setTitle: vi.fn(), selectedRemoteNode: 'local' } as never}
        >
          <SkillsPage />
        </AppBarContext.Provider>
      </MemoryRouter>
    </WithNamespacesOn>
  );
}

describe('SkillsPage', () => {
  beforeEach(() => {
    h.canWrite = false;
    h.get.mockReset();
    h.post.mockReset();
    h.downloadBlob.mockReset();
    h.namespaces = [];
    h.list = {
      truncated: false,
      skills: [
        summary('pdf', { description: 'Reads PDF files' }),
        summary('broken', {
          valid: false,
          errors: [
            {
              severity: SkillIssueSeverity.error,
              rule: 'name-folder',
              file: 'SKILL.md',
              message: 'name differs from the folder',
            },
          ],
          warnings: [
            {
              severity: SkillIssueSeverity.warning,
              rule: 'description-short',
              file: 'SKILL.md',
              message: 'description is short',
            },
          ],
        }),
      ],
    };
  });

  it('lists each skill with its description and its issues', () => {
    renderPage();

    expect(screen.getByRole('link', { name: 'pdf' })).toHaveAttribute(
      'href',
      '/skills/pdf?namespace=payments'
    );
    expect(screen.getByText('Reads PDF files')).toBeInTheDocument();
    expect(screen.getByText('Refused')).toBeInTheDocument();
    expect(
      screen.getByText(/name differs from the folder/)
    ).toBeInTheDocument();
    expect(screen.getByText(/description is short/)).toBeInTheDocument();
  });

  // A copied row link opens the skill of this namespace, never one of the
  // same name in the reader's namespace.
  // The address decides from the first render, before the selection
  // follows it; a copied row link opens the skill of that namespace.
  it('reads and links in the namespace that the address names', () => {
    renderPage('/skills?namespace=team');
    expect(new Set(h.namespaces)).toEqual(new Set(['team']));
    expect(screen.getByRole('link', { name: 'pdf' })).toHaveAttribute(
      'href',
      '/skills/pdf?namespace=team'
    );
  });

  it('refuses a download of more skills than one ZIP holds', async () => {
    h.list = {
      truncated: false,
      skills: Array.from({ length: 101 }, (_, i) => summary(`s${i}`)),
    };
    renderPage();

    await userEvent.click(
      screen.getByRole('checkbox', { name: 'Select all skills' })
    );

    expect(
      screen.getByRole('button', { name: /Download \(101\)/ })
    ).toBeDisabled();
    expect(screen.getByText(/at most 100 skills/)).toBeInTheDocument();
  });

  it('offers a new skill only to a user who may write', () => {
    renderPage();
    expect(
      screen.queryByRole('button', { name: /Add skill/ })
    ).not.toBeInTheDocument();
  });

  function definition(name: string) {
    return new File(
      ['---\nname: ' + name + '\ndescription: Read receipts\n---\nRead it.'],
      'SKILL.md'
    );
  }

  const ok = {
    data: {
      hash: 'new',
      warnings: [],
      errors: [],
      files: [{ path: 'SKILL.md', sha256: 'new' }],
    },
    response: new Response(null, { status: 200 }),
  };

  it('reviews the file before importing it into the linked namespace', async () => {
    h.canWrite = true;
    h.post.mockResolvedValue(ok);
    renderPage('/skills?namespace=team');
    const file = definition('receipt');
    fireEvent.change(screen.getByLabelText('Choose SKILL.md or ZIP…'), {
      target: { files: [file] },
    });
    expect(
      await screen.findByRole('checkbox', { name: 'receipt' })
    ).toBeChecked();
    expect(h.post).not.toHaveBeenCalled();
    await userEvent.click(
      screen.getByRole('button', { name: 'Review changes' })
    );
    const save = await screen.findByRole('button', { name: 'Import (1)' });
    expect(h.post).toHaveBeenCalledTimes(1);
    await userEvent.click(save);
    await waitFor(() =>
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    );
    expect(h.post).toHaveBeenCalledTimes(2);
    for (const [i, dryRun] of [true, false].entries()) {
      expect(h.post).toHaveBeenNthCalledWith(
        i + 1,
        '/skills/{name}/import',
        expect.objectContaining({
          params: {
            path: { name: 'receipt' },
            query: { remoteNode: 'local', dryRun },
            header: { 'If-None-Match': '*' },
          },
          body: {
            files: [{ path: 'SKILL.md', content: btoa(await file.text()) }],
          },
        })
      );
    }
    expect(new Set(h.namespaces)).toEqual(new Set(['team']));
  });

  it('requires a replacement choice and shows removed files before saving', async () => {
    h.canWrite = true;
    h.get.mockResolvedValue({
      data: { hash: 'h', files: [{ path: 'assets/old.png', sha256: 'old' }] },
      response: new Response(),
    });
    h.post.mockResolvedValue(ok);
    renderPage();
    fireEvent.change(screen.getByLabelText('Choose SKILL.md or ZIP…'), {
      target: { files: [definition('pdf')] },
    });
    const replace = await screen.findByRole('checkbox', {
      name: 'Replace pdf',
    });
    expect(replace).not.toBeChecked();
    const review = screen.getByRole('button', { name: 'Review changes' });
    expect(review).toBeDisabled();
    await userEvent.click(replace);
    await userEvent.click(review);
    expect(await screen.findByText(/assets\/old.png/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Import (1)' }));
    await waitFor(() => expect(h.post).toHaveBeenCalledTimes(2));
    expect(h.post.mock.calls[1]![1].params.header).toEqual({ 'If-Match': 'h' });
  });

  async function checkFolder(names: string[]) {
    const files = names.map((name) =>
      Object.defineProperty(definition(name), 'webkitRelativePath', {
        value: name + '/SKILL.md',
      })
    );
    fireEvent.change(screen.getByLabelText('Choose folder…'), {
      target: { files },
    });
    await userEvent.click(
      await screen.findByRole('button', { name: 'Review changes' })
    );
  }

  it('reports saved skills and stops on the first write conflict', async () => {
    h.canWrite = true;
    h.post
      .mockResolvedValueOnce(ok)
      .mockResolvedValueOnce(ok)
      .mockResolvedValueOnce(ok)
      .mockResolvedValueOnce(ok)
      .mockResolvedValueOnce({
        error: { message: 'Name taken' },
        response: new Response(null, { status: 409 }),
      });
    renderPage();
    await checkFolder(['a', 'b', 'c']);
    await userEvent.click(
      await screen.findByRole('button', { name: 'Import (3)' })
    );
    const dialog = within(screen.getByRole('dialog'));
    expect(await dialog.findByRole('alert')).toHaveTextContent(
      'b — Name taken'
    );
    expect(dialog.getByText('Already imported · a')).toBeInTheDocument();
    expect(
      h.post.mock.calls
        .filter(([, request]) => !request.params.query.dryRun)
        .map(([, request]) => request.params.path.name)
    ).toEqual(['a', 'b']);
  });

  it('cancels a folder preview without writing', async () => {
    h.canWrite = true;
    h.post.mockResolvedValue(ok);
    renderPage();
    await checkFolder(['one']);
    await screen.findByRole('button', { name: 'Import (1)' });
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(
      h.post.mock.calls.map(([, request]) => request.params.query.dryRun)
    ).toEqual([true]);
  });

  it('explains a missing import route on an older server', async () => {
    h.canWrite = true;
    h.post.mockResolvedValue({
      error: '404 page not found\n',
      response: new Response(null, { status: 404 }),
    });
    renderPage();
    await checkFolder(['dagu']);
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'dagu — This server does not support skill imports. Update the server and try again.'
    );
    expect(h.post).toHaveBeenCalledTimes(1);
  });

  it('publishes nothing when a later skill fails review', async () => {
    h.canWrite = true;
    h.post.mockResolvedValueOnce(ok).mockResolvedValueOnce({
      error: { message: 'Invalid instructions' },
      response: new Response(null, { status: 400 }),
    });
    renderPage();
    await checkFolder(['one', 'two']);
    const dialog = within(screen.getByRole('dialog'));
    expect(await dialog.findByRole('alert')).toHaveTextContent(
      'two — Invalid instructions'
    );
    expect(
      h.post.mock.calls.map((call) => call[1].params.query.dryRun)
    ).toEqual([true, true]);
  });

  it('downloads the picked skills as one ZIP', async () => {
    const zip = new Blob(['zip']);
    h.post.mockResolvedValue({
      data: zip,
      response: new Response(null, {
        status: 200,
        headers: {
          'Content-Disposition': 'attachment; filename="skills-2026-12-14.zip"',
        },
      }),
    });
    renderPage();
    const user = userEvent.setup();

    await user.click(screen.getByRole('checkbox', { name: 'Select pdf' }));
    await user.click(screen.getByRole('checkbox', { name: 'Select broken' }));
    await user.click(screen.getByRole('button', { name: /Download \(2\)/ }));

    await waitFor(() =>
      expect(h.downloadBlob).toHaveBeenCalledWith(zip, 'skills-2026-12-14.zip')
    );
    expect(h.post).toHaveBeenCalledWith(
      '/skills-download',
      expect.objectContaining({ body: { names: ['pdf', 'broken'] } })
    );
  });
});
