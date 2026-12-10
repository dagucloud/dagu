// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, fireEvent, render, screen } from '@testing-library/react';
import { useEffect } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import {
  WikiPageTabProvider,
  useWikiPageTabContext,
} from '@/contexts/WikiPageTabContext';
import { UnsavedChangesProvider } from '@/contexts/UnsavedChangesContext';
import { attachmentUploadName } from '../../lib/wiki-page-attachments';
import WikiPageEditor from '../WikiPageEditor';

const testState = vi.hoisted(() => ({
  page: {
    content: 'server content',
    title: 'Runbook',
  },
  mutate: vi.fn(),
  put: vi.fn(),
  patch: vi.fn(),
  showToast: vi.fn(),
  canWrite: true,
}));

vi.mock('@/components/editors/MarkdownEditor', async () => {
  const React = await import('react');
  return {
    default: ({
      value,
      onChange,
      onEditorMount,
    }: {
      value: string;
      onChange: (value: string) => void;
      onEditorMount?: (editor: {
        getContainerDomNode: () => HTMLDivElement;
        getSelection: () => null;
        onDidDispose: (callback: () => void) => void;
        updateOptions: () => void;
      }) => void;
    }) => {
      const containerRef = React.useRef<HTMLDivElement>(null);
      const initialOnEditorMount = React.useRef(onEditorMount);
      React.useEffect(() => {
        const disposeCallbacks: Array<() => void> = [];
        initialOnEditorMount.current?.({
          getContainerDomNode: () => containerRef.current!,
          getSelection: () => null,
          onDidDispose: (callback) => disposeCallbacks.push(callback),
          updateOptions: () => {},
        });
        return () => disposeCallbacks.forEach((callback) => callback());
      }, []);
      return (
        <div ref={containerRef} data-testid="markdown-editor-container">
          <textarea
            aria-label="Markdown editor"
            value={value}
            onChange={(event) => onChange(event.target.value)}
          />
        </div>
      );
    },
  };
});

vi.mock('@/components/ui/wiki-page-markdown-preview', () => ({
  WikiPageMarkdownPreview: () => null,
}));

vi.mock('@/components/ui/simple-toast', () => ({
  useSimpleToast: () => ({ showToast: testState.showToast }),
}));

vi.mock('@/contexts/AuthContext', () => ({
  useCanWrite: () => testState.canWrite,
  useCanWriteForWorkspace: () => testState.canWrite,
}));

vi.mock('@/hooks/api', () => ({
  useClient: () => ({ PUT: testState.put, PATCH: testState.patch }),
  useQuery: () => ({ data: testState.page, mutate: testState.mutate }),
}));

vi.mock('@/hooks/useWikiPageSSE', () => ({
  useWikiPageSSE: () => ({}),
}));

vi.mock('@/components/wiki-live/WikiLiveProvider', () => ({
  WikiLiveProvider: ({ children }: { children: React.ReactNode }) => children,
}));

vi.mock('@/hooks/useSSECacheSync', () => ({
  sseFallbackOptions: () => ({}),
  useSSECacheSync: () => undefined,
}));

vi.mock('../WikiPageHistoryModal', () => ({
  WikiPageHistoryModal: () => null,
}));

vi.mock('../WikiPageExternalChangeDialog', () => ({
  default: ({
    visible,
    onDiscard,
  }: {
    visible: boolean;
    onDiscard: () => void;
  }) =>
    visible ? (
      <button type="button" onClick={onDiscard}>
        Discard conflict
      </button>
    ) : null,
}));

const storageKey = 'dagu_wiki_tabs:page-editor-test';

function EditorHarness({
  wikiPagePath = 'runbook',
}: {
  wikiPagePath?: string;
}) {
  const { tabs, openWikiPage } = useWikiPageTabContext();

  useEffect(() => {
    if (tabs.length === 0) openWikiPage('runbook', 'Runbook');
  }, [openWikiPage, tabs.length]);

  const tab = tabs[0];
  return tab ? (
    <WikiPageEditor
      tabId={tab.id}
      wikiPagePath={wikiPagePath}
      workspace={null}
    />
  ) : null;
}

function renderEditor() {
  return render(
    <UnsavedChangesProvider>
      <WikiPageTabProvider storageKey={storageKey}>
        <EditorHarness />
      </WikiPageTabProvider>
    </UnsavedChangesProvider>
  );
}

describe('WikiPageEditor', () => {
  beforeEach(() => {
    localStorage.clear();
    testState.page = {
      content: 'server content',
      title: 'Runbook',
    };
    testState.mutate.mockReset();
    testState.put.mockReset();
    testState.patch.mockReset();
    testState.showToast.mockReset();
    testState.canWrite = true;
    testState.put.mockResolvedValue({
      data: { name: 'logo.png' },
      error: undefined,
    });
    vi.useFakeTimers();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  // A success shows no toast, so a failure must say that it is one.
  it('reports a failed save as an error', async () => {
    testState.patch.mockResolvedValue({ error: { message: 'denied' } });
    renderEditor();

    fireEvent.change(screen.getByLabelText('Markdown editor'), {
      target: { value: 'edited' },
    });
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    });

    expect(testState.showToast).toHaveBeenCalledWith(
      'Failed to save Wiki page',
      { variant: 'error' }
    );
  });

  // A reader wants the rendered page, not its source, and the mode kept for
  // pages the user can edit must survive the visit.
  it('opens a page the user cannot edit in preview', () => {
    testState.canWrite = false;
    localStorage.setItem('wiki-page-editor-mode', 'edit');

    renderEditor();

    expect(screen.getByRole('button', { name: 'Preview' })).toHaveAttribute(
      'aria-pressed',
      'true'
    );
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull();
    expect(localStorage.getItem('wiki-page-editor-mode')).toBe('edit');
  });

  it('copies the legacy editor mode without deleting it', () => {
    localStorage.setItem('doc-editor-mode', 'preview');

    renderEditor();

    expect(screen.getByRole('button', { name: 'Preview' })).toHaveAttribute(
      'aria-pressed',
      'true'
    );
    expect(localStorage.getItem('wiki-page-editor-mode')).toBe('preview');
    expect(localStorage.getItem('doc-editor-mode')).toBe('preview');
  });

  it('does not restore a persisted draft after discarding a conflict', () => {
    const view = renderEditor();
    const editor = screen.getByLabelText('Markdown editor');

    fireEvent.change(editor, { target: { value: 'local draft' } });
    act(() => vi.advanceTimersByTime(300));

    let stored = JSON.parse(localStorage.getItem(storageKey) ?? '{}') as {
      drafts?: [string, string][];
    };
    expect(stored.drafts?.map(([, draft]) => draft)).toContain('local draft');

    testState.page = { ...testState.page, content: 'external content' };
    view.rerender(
      <UnsavedChangesProvider>
        <WikiPageTabProvider storageKey={storageKey}>
          <EditorHarness />
        </WikiPageTabProvider>
      </UnsavedChangesProvider>
    );
    fireEvent.click(screen.getByRole('button', { name: 'Discard conflict' }));

    stored = JSON.parse(localStorage.getItem(storageKey) ?? '{}') as {
      drafts?: [string, string][];
    };
    expect(stored.drafts).toEqual([]);

    view.unmount();
    renderEditor();
    expect(screen.getByLabelText('Markdown editor')).toHaveValue(
      'external content'
    );
  });

  it('uploads attachments to the current Wiki page after its path changes', async () => {
    const view = renderEditor();
    view.rerender(
      <UnsavedChangesProvider>
        <WikiPageTabProvider storageKey={storageKey}>
          <EditorHarness wikiPagePath="renamed-runbook" />
        </WikiPageTabProvider>
      </UnsavedChangesProvider>
    );

    await act(async () => {
      fireEvent.paste(screen.getByTestId('markdown-editor-container'), {
        clipboardData: {
          files: [new File(['png'], 'logo.png', { type: 'image/png' })],
        },
      });
      await Promise.resolve();
    });

    expect(testState.put).toHaveBeenCalledWith(
      '/wiki/page/attachment',
      expect.objectContaining({
        params: {
          query: expect.objectContaining({ path: 'renamed-runbook' }),
        },
      })
    );
  });

  it('uploads pasted files in order', async () => {
    let finishFirst: (value: {
      data: { name: string };
      error: undefined;
    }) => void = () => {};
    const firstUpload = new Promise<{
      data: { name: string };
      error: undefined;
    }>((resolve) => {
      finishFirst = resolve;
    });
    testState.put
      .mockImplementationOnce(() => firstUpload)
      .mockResolvedValueOnce({
        data: { name: 'second.png' },
        error: undefined,
      });
    renderEditor();

    fireEvent.paste(screen.getByTestId('markdown-editor-container'), {
      clipboardData: {
        files: [
          new File(['first'], 'first.png', { type: 'image/png' }),
          new File(['second'], 'second.png', { type: 'image/png' }),
        ],
      },
    });
    expect(testState.put).toHaveBeenCalledTimes(1);

    await act(async () => {
      finishFirst({ data: { name: 'first.png' }, error: undefined });
      await firstUpload;
    });
    expect(testState.put).toHaveBeenCalledTimes(2);
  });
});

describe('attachmentUploadName', () => {
  it('preserves names accepted by the attachment API', () => {
    expect(
      attachmentUploadName({
        name: 'monthly report.pdf',
        type: 'application/pdf',
      })
    ).toBe('monthly report.pdf');
  });

  it.each(['notes.md', 'CON.png', 'trailing.', 'folder/logo.png'])(
    'generates a valid replacement for %s',
    (name) => {
      const generated = attachmentUploadName({ name, type: 'image/svg+xml' });
      expect(generated).toMatch(/^pasted-\d+-\d+\.svg$/);
      expect(generated).not.toBe(name);
    }
  );

  it('generates unique names for concurrent uploads', () => {
    const file = { name: 'folder/logo.png', type: 'image/png' };
    expect(attachmentUploadName(file)).not.toBe(attachmentUploadName(file));
  });
});
