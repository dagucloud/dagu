// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, fireEvent, render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { UnsavedChangesProvider } from '@/contexts/UnsavedChangesContext';
import {
  useWikiPageTabContext,
  WikiPageTabProvider,
} from '@/contexts/WikiPageTabContext';
import WikiPageTabEditorPanel from '../WikiPageTabEditorPanel';

const wiki = vi.hoisted(() => ({
  /** The pages that are read, by path. */
  pages: {} as Record<string, { content: string; title: string }>,
  /** Each text that the editor got. */
  texts: [] as string[],
}));

vi.mock('@/components/editors/MarkdownEditor', () => ({
  default: ({
    value,
    onChange,
  }: {
    value: string;
    onChange: (value: string) => void;
  }) => {
    wiki.texts.push(value);
    return (
      <textarea
        aria-label="Markdown editor"
        value={value}
        onChange={(event) => onChange(event.target.value)}
      />
    );
  },
}));
vi.mock('@/components/ui/wiki-page-markdown-preview', () => ({
  WikiPageMarkdownPreview: () => null,
}));
vi.mock('@/components/ui/simple-toast', () => ({
  useSimpleToast: () => ({ showToast: vi.fn() }),
}));
vi.mock('@/contexts/AuthContext', () => ({ useCanWrite: () => true }));
vi.mock('@/hooks/api', () => ({
  useClient: () => ({}),
  useQuery: (
    _path: string,
    init: { params: { query: { path: string } } } | null
  ) => ({
    data: init ? wiki.pages[init.params.query.path] : undefined,
    mutate: vi.fn(),
  }),
}));
vi.mock('@/hooks/useWikiPageSSE', () => ({ useWikiPageSSE: () => ({}) }));
vi.mock('@/hooks/useSSECacheSync', () => ({
  sseFallbackOptions: () => ({}),
  useSSECacheSync: () => undefined,
}));
vi.mock('../WikiPageHistoryModal', () => ({
  WikiPageHistoryModal: () => null,
}));

function Panel() {
  const { openWikiPage } = useWikiPageTabContext();
  return (
    <>
      {['setup', 'deploy'].map((path) => (
        <button key={path} onClick={() => openWikiPage(path, path)}>
          Open {path}
        </button>
      ))}
      <WikiPageTabEditorPanel />
    </>
  );
}

const tree = () => (
  <UnsavedChangesProvider>
    <WikiPageTabProvider storageKey="dagu_wiki_tabs:panel-test">
      <Panel />
    </WikiPageTabProvider>
  </UnsavedChangesProvider>
);
const open = (path: string) =>
  fireEvent.click(screen.getByRole('button', { name: `Open ${path}` }));
const editor = () =>
  screen.getByRole('textbox', { name: 'Markdown editor', hidden: true });

describe('WikiPageTabEditorPanel', () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    wiki.pages = { setup: { content: '# Setup', title: 'Setup' } };
    wiki.texts = [];
  });

  // An empty editor between two pages would show as a flicker.
  it('keeps the page before until the next one is read', async () => {
    const view = render(tree());
    open('setup');
    expect(editor()).toHaveValue('# Setup');
    wiki.texts = [];

    open('deploy');
    expect(editor()).toHaveValue('# Setup');
    expect(editor().closest('[inert]')).not.toBeNull();

    wiki.pages.deploy = { content: '# Deploy', title: 'Deploy' };
    await act(async () => view.rerender(tree()));
    expect(editor()).toHaveValue('# Deploy');
    expect(editor().closest('[inert]')).toBeNull();
    expect(wiki.texts).not.toContain('');
  });

  it('opens a page with unsaved edits on those edits', () => {
    wiki.pages.deploy = { content: '# Deploy', title: 'Deploy' };
    render(tree());
    open('setup');
    fireEvent.change(editor(), { target: { value: '# Setup, edited' } });
    open('deploy');
    expect(editor()).toHaveValue('# Deploy');
    wiki.texts = [];

    open('setup');
    expect(editor()).toHaveValue('# Setup, edited');
    expect(new Set(wiki.texts)).toEqual(new Set(['# Setup, edited']));
  });
});
