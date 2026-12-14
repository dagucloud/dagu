// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import React from 'react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { SkillIssueSeverity, type components } from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import SkillsPage from '..';

type SkillSummary = components['schemas']['SkillSummary'];

const h = vi.hoisted(() => ({
  list: undefined as unknown,
  canWrite: false,
  post: vi.fn(),
  downloadBlob: vi.fn(),
}));

vi.mock('@/hooks/api', () => ({
  useQuery: () => ({ data: h.list, mutate: vi.fn() }),
  useClient: () => ({ POST: h.post }),
}));
vi.mock('@/contexts/AuthContext', () => ({
  useCanWrite: () => h.canWrite,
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

function renderPage() {
  render(
    <MemoryRouter>
      <AppBarContext.Provider
        value={{ setTitle: vi.fn(), selectedRemoteNode: 'local' } as never}
      >
        <SkillsPage />
      </AppBarContext.Provider>
    </MemoryRouter>
  );
}

describe('SkillsPage', () => {
  beforeEach(() => {
    h.canWrite = false;
    h.post.mockReset();
    h.downloadBlob.mockReset();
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
      '/skills/pdf'
    );
    expect(screen.getByText('Reads PDF files')).toBeInTheDocument();
    expect(screen.getByText('Refused')).toBeInTheDocument();
    expect(
      screen.getByText(/name differs from the folder/)
    ).toBeInTheDocument();
    expect(screen.getByText(/description is short/)).toBeInTheDocument();
  });

  it('offers a new skill only to a user who may write', () => {
    renderPage();
    expect(
      screen.queryByRole('button', { name: /New skill/ })
    ).not.toBeInTheDocument();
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
