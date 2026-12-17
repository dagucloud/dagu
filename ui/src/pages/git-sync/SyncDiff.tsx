// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import type { ReactNode } from 'react';
import ReactDiffViewer, {
  DiffMethod,
  type ReactDiffViewerStylesOverride,
} from 'react-diff-viewer-continued';
import { SyncStatus, type components } from '@/api/v1/schema';
import { useResolvedTheme } from '@/contexts/UserPreference';
import { useI18n } from '@/i18n/I18nProvider';

type SyncItemDiffResponse = components['schemas']['SyncItemDiffResponse'];

export type DiffView = 'split' | 'unified';

// Lines of context kept around each change; the rest fold.
const CONTEXT_LINES = 3;
const SHORT_COMMIT = 7;

// Tints of the status tokens, so the diff matches the rest of the UI.
const DIFF_STYLES: ReactDiffViewerStylesOverride = {
  variables: {
    light: {
      diffViewerBackground: 'var(--card)',
      diffViewerColor: 'var(--foreground)',
      diffViewerTitleBackground: 'var(--surface-variant)',
      diffViewerTitleColor: 'var(--muted-foreground)',
      diffViewerTitleBorderColor: 'var(--border)',
      gutterBackground: 'var(--card)',
      gutterBackgroundDark: 'var(--surface-variant)',
      gutterColor: 'var(--muted-foreground)',
      addedBackground: 'rgba(23, 138, 68, 0.08)',
      addedGutterBackground: 'rgba(23, 138, 68, 0.14)',
      addedColor: 'var(--foreground)',
      removedBackground: 'rgba(200, 56, 47, 0.07)',
      removedGutterBackground: 'rgba(200, 56, 47, 0.13)',
      removedColor: 'var(--foreground)',
      wordAddedBackground: 'rgba(23, 138, 68, 0.24)',
      wordRemovedBackground: 'rgba(200, 56, 47, 0.22)',
      emptyLineBackground: 'var(--surface-variant)',
      codeFoldBackground: 'var(--surface-variant)',
      codeFoldGutterBackground: 'var(--surface-variant)',
      codeFoldContentColor: 'var(--muted-foreground)',
      highlightBackground: 'var(--accent)',
      highlightGutterBackground: 'var(--accent)',
    },
    dark: {
      diffViewerBackground: 'var(--card)',
      diffViewerColor: 'var(--foreground)',
      diffViewerTitleBackground: 'var(--surface-variant)',
      diffViewerTitleColor: 'var(--muted-foreground)',
      diffViewerTitleBorderColor: 'var(--border)',
      gutterBackground: 'var(--card)',
      gutterBackgroundDark: 'var(--surface-variant)',
      gutterColor: 'var(--muted-foreground)',
      addedBackground: 'rgba(34, 197, 94, 0.09)',
      addedGutterBackground: 'rgba(34, 197, 94, 0.15)',
      addedColor: 'var(--foreground)',
      removedBackground: 'rgba(239, 83, 80, 0.09)',
      removedGutterBackground: 'rgba(239, 83, 80, 0.15)',
      removedColor: 'var(--foreground)',
      wordAddedBackground: 'rgba(34, 197, 94, 0.28)',
      wordRemovedBackground: 'rgba(239, 83, 80, 0.28)',
      emptyLineBackground: 'var(--surface-variant)',
      codeFoldBackground: 'var(--surface-variant)',
      codeFoldGutterBackground: 'var(--surface-variant)',
      codeFoldContentColor: 'var(--muted-foreground)',
      highlightBackground: 'var(--accent)',
      highlightGutterBackground: 'var(--accent)',
    },
  },
  diffContainer: { minWidth: 0, borderCollapse: 'collapse' },
  contentText: {
    fontFamily:
      'ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace',
    fontSize: '12px',
    lineHeight: '20px',
  },
  gutter: { minWidth: '40px', padding: '0 8px', fontSize: '11px' },
  marker: { width: '20px', paddingLeft: '6px' },
  line: { padding: 0 },
  titleBlock: { padding: '6px 12px' },
  codeFold: {
    fontSize: '12px',
    height: '28px',
    '& a': { textDecoration: 'none', fontWeight: 400 },
    '& a:hover': { textDecoration: 'underline' },
  },
};

function formatBytes(size: number | undefined, ts: (s: string) => string) {
  return size === undefined ? '—' : `${size.toLocaleString()} ${ts('bytes')}`;
}

/**
 * The content of a sync item in the repository beside its content on this
 * server. A side that has no file shows as one column of added or removed
 * lines whatever the view; a synced item shows its content alone.
 */
export function SyncDiff({
  diff,
  view,
}: {
  diff: SyncItemDiffResponse;
  view: DiffView;
}) {
  const { ts } = useI18n();
  const isDarkMode = useResolvedTheme() === 'dark';
  const commit = diff.remoteCommit?.slice(0, SHORT_COMMIT);
  const repositoryTitle = commit
    ? ts('Repository at {commit}', { commit })
    : ts('Repository');
  const modeChanged =
    diff.localExecutable !== undefined &&
    diff.remoteExecutable !== undefined &&
    diff.localExecutable !== diff.remoteExecutable;

  const notes = (
    <>
      {diff.remoteDeleted && (
        <DiffNote>{ts('Deleted in the repository.')}</DiffNote>
      )}
      {modeChanged && (
        <DiffNote>
          {ts('Mode: remote {remoteMode}, local {localMode}', {
            remoteMode: ts(diff.remoteExecutable ? 'executable' : 'regular'),
            localMode: ts(diff.localExecutable ? 'executable' : 'regular'),
          })}
        </DiffNote>
      )}
    </>
  );

  if (diff.binary) {
    return (
      <div className="text-xs">
        {notes}
        <div className="p-4">
          <p className="mb-3 text-muted-foreground">
            {ts('Binary file. Content comparison is not available.')}
          </p>
          <dl className="grid w-fit grid-cols-[auto_auto] gap-x-6 gap-y-1">
            <dt className="text-muted-foreground">{repositoryTitle}</dt>
            <dd className="font-mono">{formatBytes(diff.remoteSize, ts)}</dd>
            <dt className="text-muted-foreground">{ts('This server')}</dt>
            <dd className="font-mono">{formatBytes(diff.localSize, ts)}</dd>
          </dl>
        </div>
      </div>
    );
  }

  if (diff.status === SyncStatus.synced) {
    return (
      <div className="min-w-0">
        {notes}
        <FileContent text={diff.localContent ?? ''} />
      </div>
    );
  }

  const oldValue = diff.remoteDeleted ? '' : (diff.remoteContent ?? '');
  const newValue =
    diff.status === SyncStatus.missing ? '' : (diff.localContent ?? '');
  // A file on one side only shows as one column.
  const split = view === 'split' && oldValue !== '' && newValue !== '';
  return (
    <div className="min-w-0">
      {notes}
      <ReactDiffViewer
        oldValue={oldValue}
        newValue={newValue}
        splitView={split}
        leftTitle={split ? <DiffTitle>{repositoryTitle}</DiffTitle> : undefined}
        rightTitle={
          split ? <DiffTitle>{ts('This server')}</DiffTitle> : undefined
        }
        useDarkTheme={isDarkMode}
        compareMethod={DiffMethod.WORDS}
        showDiffOnly
        extraLinesSurroundingDiff={CONTEXT_LINES}
        codeFoldMessageRenderer={(lines) => (
          <span>
            {ts(
              lines === 1
                ? 'Show {count} unchanged line'
                : 'Show {count} unchanged lines',
              { count: lines }
            )}
          </span>
        )}
        styles={DIFF_STYLES}
      />
    </div>
  );
}

/** The lines of a file, numbered, as the diff shows them. */
function FileContent({ text }: { text: string }) {
  const lines = text.replace(/\n$/, '').split('\n');
  return (
    <table className="w-full border-collapse font-mono text-xs leading-5">
      <tbody>
        {lines.map((line, index) => (
          <tr key={index}>
            <td className="w-12 select-none pr-3 text-right align-top text-[11px] text-muted-foreground">
              {index + 1}
            </td>
            <td className="whitespace-pre-wrap break-all pr-4">{line}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

// The viewer sets a title in its code font; a title reads as a label.
function DiffTitle({ children }: { children: ReactNode }) {
  return <span className="font-sans text-xs font-medium">{children}</span>;
}

function DiffNote({ children }: { children: ReactNode }) {
  return (
    <p className="border-b bg-surface-variant px-4 py-1.5 text-xs text-muted-foreground">
      {children}
    </p>
  );
}
