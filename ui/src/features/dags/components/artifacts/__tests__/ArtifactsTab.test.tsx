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
import React from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ToastProvider } from '@/components/ui/simple-toast';
import { AppBarContext } from '@/contexts/AppBarContext';
import { ConfigContext } from '@/contexts/ConfigContext';
import { useClient } from '@/hooks/api';
import ArtifactsTab from '../ArtifactsTab';

vi.mock('@/hooks/api', () => ({
  useClient: vi.fn(),
}));

const getMock = vi.fn();
const clipboardWriteTextMock = vi.fn();
const useClientMock = vi.mocked(useClient);

const appBarValue = {
  title: 'DAG Runs',
  setTitle: vi.fn(),
  remoteNodes: ['local'],
  setRemoteNodes: vi.fn(),
  selectedRemoteNode: 'local',
  selectRemoteNode: vi.fn(),
};

const dagRun = {
  name: 'example-dag',
  dagRunId: 'run-1',
  artifactsAvailable: true,
} as never;

function renderArtifactsTab(run = dagRun) {
  return render(
    <ConfigContext.Provider value={{ apiURL: '/api/v1' } as never}>
      <AppBarContext.Provider value={appBarValue}>
        <ArtifactsTab dagRun={run} artifactEnabled />
      </AppBarContext.Provider>
    </ConfigContext.Provider>,
    { wrapper: ToastProvider }
  );
}

function mockNavigationArtifacts({
  preview,
  download,
}: { preview?: object; download?: object } = {}) {
  getMock.mockImplementation(
    (endpoint: string, init?: { params?: { query?: { path?: string } } }) => {
      if (endpoint.endsWith('/artifacts')) {
        return Promise.resolve({
          data: {
            items: [
              {
                name: 'out',
                path: 'out',
                type: 'directory',
                children: [
                  { name: 'a.txt', path: 'out/a.txt', type: 'file', size: 12 },
                  { name: 'b.txt', path: 'out/b.txt', type: 'file', size: 12 },
                ],
              },
              {
                name: 'other',
                path: 'other',
                type: 'directory',
                children: [
                  {
                    name: 'c.txt',
                    path: 'other/c.txt',
                    type: 'file',
                    size: 12,
                  },
                ],
              },
            ],
          },
        });
      }
      const path = init?.params?.query?.path;
      if (endpoint.endsWith('/preview') && path) {
        return Promise.resolve({
          data: {
            name: path.split('/').pop(),
            path,
            kind: 'text',
            mimeType: 'text/plain',
            size: 12,
            tooLarge: false,
            truncated: false,
            content: `contents of ${path}`,
            ...preview,
          },
        });
      }
      if (endpoint.endsWith('/download') && download) {
        return Promise.resolve(download);
      }
      throw new Error(`Unhandled request: ${endpoint}`);
    }
  );
}

// One artifact file, whose preview has the given fields.
function mockArtifact(name: string, preview: object) {
  getMock.mockImplementation((endpoint: string) => {
    if (endpoint.endsWith('/artifacts')) {
      return Promise.resolve({
        data: { items: [{ name, path: name, type: 'file', size: 64 }] },
      });
    }
    if (endpoint.endsWith('/preview')) {
      return Promise.resolve({
        data: {
          name,
          path: name,
          kind: 'text',
          mimeType: 'text/plain',
          size: 64,
          tooLarge: false,
          truncated: false,
          ...preview,
        },
      });
    }
    throw new Error(`Unhandled request: ${endpoint}`);
  });
}

const appDiff = [
  'diff --git a/app.py b/app.py',
  'index 35340d6..3f821d1 100644',
  '--- a/app.py',
  '+++ b/app.py',
  '@@ -1,2 +1,2 @@',
  ' import sys',
  '-print("hello")',
  '+print("hi")',
  '',
].join('\n');

describe('ArtifactsTab', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  beforeEach(() => {
    vi.clearAllMocks();
    clipboardWriteTextMock.mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: {
        writeText: clipboardWriteTextMock,
      },
    });

    useClientMock.mockReturnValue({
      GET: getMock,
    } as never);
  });

  it('returns to the file after reading its preview', async () => {
    mockNavigationArtifacts();
    const user = userEvent.setup();
    renderArtifactsTab();
    await user.click(await screen.findByRole('treeitem', { name: 'a.txt' }));
    await user.keyboard('j{Enter}');
    const preview = screen.getByRole('region', { name: 'b.txt' });
    expect(preview).toHaveFocus();
    expect(
      await screen.findByText('contents of out/b.txt')
    ).toBeInTheDocument();
    await user.keyboard('j{ArrowDown}');
    expect(preview).toHaveFocus();
    expect(screen.getByRole('treeitem', { name: 'b.txt' })).toHaveAttribute(
      'aria-selected',
      'true'
    );

    await user.keyboard('{Escape}');
    expect(screen.getByRole('treeitem', { name: 'b.txt' })).toHaveFocus();
    await user.keyboard('k{Enter}');
    await user.click(screen.getByRole('button', { name: 'Back to files' }));
    expect(screen.getByRole('treeitem', { name: 'a.txt' })).toHaveFocus();
  });

  // An empty pane between two files would show as a flicker.
  it('keeps the file before until the next one is read', async () => {
    mockNavigationArtifacts();
    const user = userEvent.setup();
    renderArtifactsTab();
    await user.click(await screen.findByRole('treeitem', { name: 'a.txt' }));
    const before = await screen.findByText('contents of out/a.txt');
    const answer = getMock.getMockImplementation()!;
    let read = () => {};
    getMock.mockImplementation(
      (...request: unknown[]) =>
        new Promise((resolve) => {
          read = () => resolve(answer(...request));
        })
    );

    await user.click(screen.getByRole('treeitem', { name: 'b.txt' }));
    expect(before).toBeVisible();
    expect(before.closest('[inert]')).not.toBeNull();

    await act(async () => read());
    const next = await screen.findByText('contents of out/b.txt');
    expect(next.closest('[inert]')).toBeNull();
    expect(before).not.toHaveTextContent('contents of out/a.txt');
  });

  it('keeps the file before until the next image is read', async () => {
    vi.stubGlobal(
      'URL',
      class extends URL {
        static createObjectURL = () => 'blob:chart';
        static revokeObjectURL = vi.fn();
      }
    );
    let readImage = () => {};
    mockNavigationArtifacts();
    const user = userEvent.setup();
    renderArtifactsTab();
    await user.click(await screen.findByRole('treeitem', { name: 'a.txt' }));
    const before = await screen.findByText('contents of out/a.txt');
    mockNavigationArtifacts({
      preview: { kind: 'image', mimeType: 'image/png', content: undefined },
      download: new Promise((resolve) => {
        readImage = () =>
          resolve({ data: new Blob(['png']), response: new Response() });
      }),
    });

    await user.click(screen.getByRole('treeitem', { name: 'b.txt' }));
    await act(async () => {});
    expect(before).toBeVisible();

    await act(async () => readImage());
    expect(await screen.findByRole('img', { name: 'b.txt' })).toHaveAttribute(
      'src',
      'blob:chart'
    );
  });

  it('preserves collapsed folders on reload', async () => {
    mockNavigationArtifacts();
    const user = userEvent.setup();
    renderArtifactsTab();
    await user.click(await screen.findByRole('treeitem', { name: 'a.txt' }));
    await user.keyboard('{ArrowLeft} ');
    expect(screen.getByRole('treeitem', { name: 'out' })).toHaveAttribute(
      'aria-expanded',
      'false'
    );
    await user.click(screen.getByTitle('Reload artifacts'));
    expect(
      await screen.findByRole('treeitem', { name: 'out' })
    ).toHaveAttribute('aria-expanded', 'false');
    expect(screen.getByTitle('Reload artifacts')).toHaveFocus();
    expect(
      await screen.findByText('contents of out/a.txt')
    ).toBeInTheDocument();
  });

  it('resets file selection when the run changes', async () => {
    mockNavigationArtifacts();
    const user = userEvent.setup();
    const view = renderArtifactsTab();
    await user.click(await screen.findByRole('treeitem', { name: 'b.txt' }));
    expect(
      await screen.findByText('contents of out/b.txt')
    ).toBeInTheDocument();
    getMock.mockClear();
    view.rerender(
      <AppBarContext.Provider value={appBarValue}>
        <ArtifactsTab
          dagRun={
            {
              name: 'example-dag',
              dagRunId: 'run-2',
              artifactsAvailable: true,
            } as never
          }
          artifactEnabled
        />
      </AppBarContext.Provider>
    );
    expect(
      await screen.findByText('contents of out/a.txt')
    ).toBeInTheDocument();
    expect(screen.getByRole('treeitem', { name: 'a.txt' })).toHaveAttribute(
      'aria-selected',
      'true'
    );
    expect(
      getMock.mock.calls
        .filter(([endpoint]) => endpoint.endsWith('/preview'))
        .map(([, init]) => ({
          run: init.params.path.dagRunId,
          path: init.params.query.path,
        }))
    ).toEqual([{ run: 'run-2', path: 'out/a.txt' }]);
  });

  it('lets users switch markdown artifacts between preview and raw modes', async () => {
    getMock.mockImplementation(
      (path: string, init?: { params?: { query?: { path?: string } } }) => {
        if (path === '/dag-runs/{name}/{dagRunId}/artifacts') {
          return Promise.resolve({
            data: {
              items: [
                {
                  name: 'notes.md',
                  path: 'notes.md',
                  type: 'file',
                  size: 32,
                },
              ],
            },
          });
        }

        if (
          path === '/dag-runs/{name}/{dagRunId}/artifacts/preview' &&
          init?.params?.query?.path === 'notes.md'
        ) {
          return Promise.resolve({
            data: {
              name: 'notes.md',
              path: 'notes.md',
              kind: 'markdown',
              mimeType: 'text/markdown',
              size: 32,
              tooLarge: false,
              truncated: false,
              content: '# Heading\n\n**bold** text',
            },
          });
        }

        throw new Error(`Unhandled request: ${path}`);
      }
    );

    const user = userEvent.setup();
    renderArtifactsTab();

    expect(
      await screen.findByRole('button', { name: 'Preview' })
    ).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Raw' })).toBeInTheDocument();
    expect(await screen.findByText('Heading')).toBeInTheDocument();
    expect(
      screen.queryByText((content) => content.includes('**bold** text'))
    ).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Raw' }));

    expect(
      await screen.findByText((content) => content.includes('**bold** text'))
    ).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Preview' }));

    await waitFor(() => {
      expect(
        screen.queryByText((content) => content.includes('**bold** text'))
      ).not.toBeInTheDocument();
    });
  });

  it('shows a diff artifact as a diff, and its raw text', async () => {
    mockArtifact('changes.diff', { content: appDiff });
    const user = userEvent.setup();
    renderArtifactsTab();

    const preview = await screen.findByRole('region', {
      name: 'changes.diff',
    });
    expect(
      await within(preview).findByRole('button', { name: 'app.py +1 −1' })
    ).toHaveAttribute('aria-expanded', 'true');
    expect(within(preview).getByText('print("hi")')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Raw' }));
    expect(preview.querySelector('pre')).toHaveTextContent(
      'diff --git a/app.py b/app.py'
    );
    expect(
      within(preview).queryByRole('button', { name: 'app.py +1 −1' })
    ).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Preview' }));
    expect(
      within(preview).getByRole('button', { name: 'app.py +1 −1' })
    ).toBeInTheDocument();
  });

  it('shows what there is of a patch that the preview cuts off', async () => {
    mockArtifact('fix.patch', {
      truncated: true,
      content: appDiff.slice(0, appDiff.indexOf('+print')),
    });
    renderArtifactsTab();

    expect(
      await screen.findByText(
        'Inline preview is truncated. Use Copy or Download for the full file.'
      )
    ).toBeInTheDocument();
    expect(
      screen.getByRole('button', { name: 'app.py +0 −1' })
    ).toBeInTheDocument();
    expect(screen.getByText('print("hello")')).toBeInTheDocument();
  });

  it('shows an artifact named as a diff that holds none as text', async () => {
    mockArtifact('notes.diff', { content: 'Nothing changed today.' });
    renderArtifactsTab();

    expect(
      await screen.findByText('Nothing changed today.')
    ).toBeInTheDocument();
    expect(
      screen.queryByRole('button', { name: 'Raw' })
    ).not.toBeInTheDocument();
  });

  it('copies the full contents of truncated text artifacts', async () => {
    const downloadedArtifact = {
      text: vi.fn().mockResolvedValue('full artifact contents'),
    } as unknown as Blob;

    getMock.mockImplementation(
      (path: string, init?: { params?: { query?: { path?: string } } }) => {
        if (path === '/dag-runs/{name}/{dagRunId}/artifacts') {
          return Promise.resolve({
            data: {
              items: [
                {
                  name: 'output.txt',
                  path: 'output.txt',
                  type: 'file',
                  size: 4096,
                },
              ],
            },
          });
        }

        if (
          path === '/dag-runs/{name}/{dagRunId}/artifacts/preview' &&
          init?.params?.query?.path === 'output.txt'
        ) {
          return Promise.resolve({
            data: {
              name: 'output.txt',
              path: 'output.txt',
              kind: 'text',
              mimeType: 'text/plain',
              size: 4096,
              tooLarge: false,
              truncated: true,
              content: 'partial preview',
            },
          });
        }

        if (
          path === '/dag-runs/{name}/{dagRunId}/artifacts/download' &&
          init?.params?.query?.path === 'output.txt'
        ) {
          return Promise.resolve({
            data: downloadedArtifact,
            response: new Response('full artifact contents'),
          });
        }

        throw new Error(`Unhandled request: ${path}`);
      }
    );

    renderArtifactsTab();

    expect(await screen.findByText('partial preview')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: 'Copy' }));

    await waitFor(() => {
      expect(clipboardWriteTextMock).toHaveBeenCalledWith(
        'full artifact contents'
      );
    });
  });

  it('renders html artifacts in a sandboxed iframe with raw mode', async () => {
    const htmlContent =
      '<section><h1>Report</h1><a href="/next">Next</a></section>';
    getMock.mockImplementation(
      (path: string, init?: { params?: { query?: { path?: string } } }) => {
        if (path === '/dag-runs/{name}/{dagRunId}/artifacts') {
          return Promise.resolve({
            data: {
              items: [
                {
                  name: 'report.html',
                  path: 'report.html',
                  type: 'file',
                  size: htmlContent.length,
                },
              ],
            },
          });
        }

        if (
          path === '/dag-runs/{name}/{dagRunId}/artifacts/preview' &&
          init?.params?.query?.path === 'report.html'
        ) {
          return Promise.resolve({
            data: {
              name: 'report.html',
              path: 'report.html',
              kind: 'html',
              mimeType: 'text/html',
              size: htmlContent.length,
              tooLarge: false,
              truncated: false,
              content: htmlContent,
            },
          });
        }

        throw new Error(`Unhandled request: ${path}`);
      }
    );

    const user = userEvent.setup();
    renderArtifactsTab();

    const iframe = (await screen.findByTitle(
      'HTML artifact preview'
    )) as HTMLIFrameElement;
    const srcDoc = iframe.srcdoc || iframe.getAttribute('srcdoc') || '';
    expect(iframe).toHaveAttribute('sandbox', '');
    expect(iframe).toHaveAttribute('referrerpolicy', 'no-referrer');
    expect(srcDoc).toContain('<meta http-equiv="Content-Security-Policy"');
    expect(srcDoc.indexOf('Content-Security-Policy')).toBeLessThan(
      srcDoc.indexOf('<h1>Report</h1>')
    );
    expect(srcDoc).toContain('data-dagu-preview-href="/next"');

    await user.click(screen.getByRole('button', { name: 'Raw' }));

    expect(
      screen.queryByTitle('HTML artifact preview')
    ).not.toBeInTheDocument();
    expect(
      await screen.findByText((_, element) =>
        Boolean(
          element?.tagName.toLowerCase() === 'pre' &&
            element.textContent?.includes('<h1>Report</h1>')
        )
      )
    ).toBeInTheDocument();
  });

  it('copies inline html artifact contents', async () => {
    const htmlContent = '<section><strong>Report</strong></section>';
    getMock.mockImplementation(
      (path: string, init?: { params?: { query?: { path?: string } } }) => {
        if (path === '/dag-runs/{name}/{dagRunId}/artifacts') {
          return Promise.resolve({
            data: {
              items: [
                {
                  name: 'report.html',
                  path: 'report.html',
                  type: 'file',
                  size: htmlContent.length,
                },
              ],
            },
          });
        }

        if (
          path === '/dag-runs/{name}/{dagRunId}/artifacts/preview' &&
          init?.params?.query?.path === 'report.html'
        ) {
          return Promise.resolve({
            data: {
              name: 'report.html',
              path: 'report.html',
              kind: 'html',
              mimeType: 'text/html',
              size: htmlContent.length,
              tooLarge: false,
              truncated: false,
              content: htmlContent,
            },
          });
        }

        throw new Error(`Unhandled request: ${path}`);
      }
    );

    renderArtifactsTab();

    expect(
      await screen.findByTitle('HTML artifact preview')
    ).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: 'Copy' }));

    await waitFor(() => {
      expect(clipboardWriteTextMock).toHaveBeenCalledWith(htmlContent);
    });
  });

  it('says so and shows no check mark when a copy fails', async () => {
    mockNavigationArtifacts();
    clipboardWriteTextMock.mockRejectedValue(new Error('denied'));
    document.execCommand = vi.fn(() => false);
    renderArtifactsTab();
    await screen.findByText('contents of out/a.txt');

    const copy = screen.getByRole('button', { name: 'Copy' });
    fireEvent.click(copy);

    expect(await screen.findByRole('alert')).toHaveTextContent('Copy failed');
    expect(copy.querySelector('.lucide-check')).toBeNull();
  });

  it('keeps the preview when the full contents to copy cannot be read', async () => {
    mockNavigationArtifacts({
      preview: { truncated: true },
      download: { error: { message: 'artifact is gone' } },
    });
    renderArtifactsTab();
    await screen.findByText('contents of out/a.txt');

    fireEvent.click(screen.getByRole('button', { name: 'Copy' }));

    expect(await screen.findByRole('alert')).toHaveTextContent('Copy failed');
    expect(screen.getByText('contents of out/a.txt')).toBeInTheDocument();
    expect(clipboardWriteTextMock).not.toHaveBeenCalled();
  });

  it('offers no copy of an empty artifact', async () => {
    mockNavigationArtifacts({ preview: { size: 0, content: '' } });
    renderArtifactsTab();

    expect(await screen.findByRole('button', { name: 'Copy' })).toBeDisabled();
  });

  // An artifact can be larger than the memory of Dagu Desktop: the page must
  // not read it.
  it.each([
    [dagRun, 'example-dag/run-1'],
    [
      {
        name: 'child',
        dagRunId: 'sub-1',
        rootDAGRunName: 'root dag',
        rootDAGRunId: 'run-1',
        parentDAGRunId: 'run-1',
        artifactsAvailable: true,
      } as never,
      'root%20dag/run-1/sub-dag-runs/sub-1',
    ],
  ])('has the desktop app save an artifact (%#)', async (run, runPath) => {
    const saveDownload = vi.fn(async () => 'saved');
    vi.stubGlobal('daguDesktop', {
      openEventSource: vi.fn(),
      openWebSocket: vi.fn(),
      saveDownload,
    });
    mockNavigationArtifacts();
    renderArtifactsTab(run);
    await screen.findByText('contents of out/a.txt');

    fireEvent.click(screen.getByRole('button', { name: 'Download' }));

    await waitFor(() =>
      expect(saveDownload).toHaveBeenCalledExactlyOnceWith(
        `${window.location.origin}/api/v1/dag-runs/${runPath}/artifacts/download?remoteNode=local&path=out%2Fa.txt`,
        expect.anything(),
        'a.txt'
      )
    );
  });

  it('says why a download failed and keeps the preview', async () => {
    mockNavigationArtifacts();
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => ({
        ok: false,
        status: 404,
        json: async () => ({ message: 'artifact is gone' }),
      }))
    );
    renderArtifactsTab();
    await screen.findByText('contents of out/a.txt');

    fireEvent.click(screen.getByRole('button', { name: 'Download' }));

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'artifact is gone'
    );
    expect(screen.getByText('contents of out/a.txt')).toBeInTheDocument();
  });

  it('shows no check mark on another artifact after a copy', async () => {
    mockNavigationArtifacts();
    renderArtifactsTab();
    await screen.findByText('contents of out/a.txt');
    const copy = screen.getByRole('button', { name: 'Copy' });
    fireEvent.click(copy);
    await waitFor(() =>
      expect(copy.querySelector('.lucide-check')).not.toBeNull()
    );

    fireEvent.click(screen.getByRole('treeitem', { name: 'b.txt' }));

    // The preview still holds the contents of the first file here.
    expect(copy).toBeDisabled();
    await screen.findByText('contents of out/b.txt');
    expect(copy).toBeEnabled();
    expect(copy.querySelector('.lucide-check')).toBeNull();
  });

  it('drops a copy still being read when another artifact is selected', async () => {
    let finishRead: (text: string) => void = () => {};
    const text = () =>
      new Promise<string>((resolve) => {
        finishRead = resolve;
      });
    mockNavigationArtifacts({
      preview: { truncated: true },
      download: { data: { text }, response: new Response() },
    });
    renderArtifactsTab();
    await screen.findByText('contents of out/a.txt');
    const copy = screen.getByRole('button', { name: 'Copy' });
    fireEvent.click(copy);
    fireEvent.click(screen.getByRole('treeitem', { name: 'b.txt' }));
    await screen.findByText('contents of out/b.txt');

    await act(async () => finishRead('all of out/a.txt'));

    expect(clipboardWriteTextMock).not.toHaveBeenCalled();
    expect(copy.querySelector('.lucide-check')).toBeNull();
  });
});
