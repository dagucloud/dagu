// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Badge } from '@/components/ui/badge';
import { diffLineVariables } from '@/features/visual-editor/run/diffStyles';
import { useI18n } from '@/i18n/I18nProvider';
import {
  type DiffLine,
  type FileChange,
  type FileDiff,
  quotePath,
  type UnifiedDiff,
} from '@/lib/unifiedDiff';
import { cn } from '@/lib/utils';
import { ChevronRight } from 'lucide-react';
import React, { memo, useCallback, useId, useMemo, useState } from 'react';
import { flushSync } from 'react-dom';
import { LogChunks } from '../dag-execution/LogChunks';

type Props = {
  diff: UnifiedDiff;
};

// A file and the index of its part in the diff.
type FilePart = { file: FileDiff; index: number };

// Rows that the files open at first hold together, as many as the largest
// page of a log. A file that would pass them starts folded.
const OPEN_ROWS = 10_000;

/**
 * A diff artifact as a diff. Each file shows its path, what happened to it,
 * its mode where that is no regular one or changes, the counts of its added
 * and removed lines, and its hunks, which fold. A diff of several files
 * starts with a list of them that leads to each. Lines between the files,
 * such as the message of a patch, show as they are.
 */
export function DiffArtifactPreview({ diff }: Props) {
  const baseId = useId();
  const files = useMemo(
    () =>
      diff.parts.flatMap((part, index) =>
        part.kind === 'file' ? [{ file: part.file, index }] : []
      ),
    [diff]
  );
  // The parts of the folded files.
  const [folded, setFolded] = useState<ReadonlySet<number>>(() =>
    foldedAtFirst(files)
  );
  const partId = (index: number) => `${baseId}-part-${index}`;

  const toggle = useCallback((index: number) => {
    setFolded((current) => {
      const next = new Set(current);
      if (!next.delete(index)) next.add(index);
      return next;
    });
  }, []);

  const openFile = ({ index }: FilePart) => {
    // The lines of the file render before the scroll, which can then reach
    // a file near the end.
    flushSync(() =>
      setFolded((current) => {
        if (!current.has(index)) return current;
        const next = new Set(current);
        next.delete(index);
        return next;
      })
    );
    const section = document.getElementById(partId(index));
    section?.scrollIntoView({ block: 'start' });
    section
      ?.querySelector<HTMLElement>('[data-diff-file-header]')
      ?.focus({ preventScroll: true });
  };

  return (
    <div className="space-y-3" style={diffLineVariables}>
      {files.length > 1 ? <FileList files={files} onOpen={openFile} /> : null}
      {diff.parts.map((part, index) =>
        part.kind === 'file' ? (
          <FileSection
            key={index}
            id={partId(index)}
            index={index}
            file={part.file}
            open={!folded.has(index)}
            onToggle={toggle}
          />
        ) : (
          <TextLines key={index} lines={part.lines} />
        )
      )}
    </div>
  );
}

function foldedAtFirst(files: FilePart[]): Set<number> {
  const folded = new Set<number>();
  let rows = 0;
  for (const { file, index } of files) {
    const fileRows = file.hunks.reduce(
      (count, hunk) => count + 1 + hunk.lines.length,
      0
    );
    if (rows + fileRows > OPEN_ROWS) {
      folded.add(index);
    } else {
      rows += fileRows;
    }
  }
  return folded;
}

// The path of a file, or both paths of a rename, of a copy, and of two files
// that diff -u compares.
function filePath(file: FileDiff): string {
  const { oldPath, newPath } = file;
  return oldPath !== null && newPath !== null && oldPath !== newPath
    ? `${quotePath(oldPath)} → ${quotePath(newPath)}`
    : quotePath(newPath ?? oldPath ?? '');
}

function FileList({
  files,
  onOpen,
}: {
  files: FilePart[];
  onOpen: (file: FilePart) => void;
}) {
  const { ts } = useI18n();
  const titleId = useId();
  let added = 0;
  let removed = 0;
  for (const { file } of files) {
    added += file.added;
    removed += file.removed;
  }
  // The diffs of one path, as in a series of patches or for a file that
  // became a link, are of one file.
  const count = new Set(files.map(({ file }) => file.newPath ?? file.oldPath))
    .size;
  return (
    <nav
      aria-labelledby={titleId}
      className="rounded-md border border-border text-xs"
    >
      <div className="flex items-center gap-2 border-b border-border bg-surface-variant px-3 py-1.5">
        <p id={titleId} className="flex-1 font-medium">
          {ts(count === 1 ? '{count} changed file' : '{count} changed files', {
            count,
          })}
        </p>
        <LineCounts added={added} removed={removed} />
      </div>
      <ul className="max-h-60 overflow-auto py-1">
        {files.map((part) => (
          <li key={part.index}>
            <button
              type="button"
              onClick={() => onOpen(part)}
              className="flex w-full items-center gap-2 px-3 py-0.5 text-left hover:bg-muted focus-visible:bg-muted focus-visible:outline-none"
            >
              <FileSummary file={part.file} />
            </button>
          </li>
        ))}
      </ul>
    </nav>
  );
}

const FileSection = memo(function FileSection({
  id,
  index,
  file,
  open,
  onToggle,
}: {
  id: string;
  index: number;
  file: FileDiff;
  open: boolean;
  onToggle: (index: number) => void;
}) {
  // A file without hunks, such as a binary one, has nothing to fold.
  const foldable = file.hunks.length > 0;
  const linesId = `${id}-lines`;
  const headerClass = cn(
    'sticky top-0 z-10 flex w-full items-center gap-2 bg-surface-variant px-3 py-1.5 text-left text-xs focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring',
    foldable && open ? 'rounded-t-md border-b border-border' : 'rounded-md'
  );
  const header = (
    <>
      <ChevronRight
        aria-hidden
        className={cn(
          'size-3.5 shrink-0 text-muted-foreground transition-transform',
          open && 'rotate-90',
          !foldable && 'invisible'
        )}
      />
      <FileSummary file={file} />
    </>
  );

  return (
    <div id={id} className="rounded-md border border-border">
      {foldable ? (
        <button
          type="button"
          data-diff-file-header
          aria-expanded={open}
          aria-controls={linesId}
          onClick={() => onToggle(index)}
          className={headerClass}
        >
          {header}
        </button>
      ) : (
        <div data-diff-file-header tabIndex={-1} className={headerClass}>
          {header}
        </div>
      )}
      {foldable && open ? <FileLines id={linesId} file={file} /> : null}
    </div>
  );
});

const CHANGE_BADGES: Record<
  Exclude<FileChange, 'modified'>,
  { text: string; variant: 'success' | 'error' | 'info' }
> = {
  added: { text: 'New file', variant: 'success' },
  deleted: { text: 'Deleted file', variant: 'error' },
  renamed: { text: 'Renamed file', variant: 'info' },
  copied: { text: 'Copied file', variant: 'info' },
};

const REGULAR_MODE = '100644';
// The kinds of the files that are no regular ones, by their modes.
const MODE_KINDS = new Map([
  ['100755', 'Executable'],
  ['120000', 'Symbolic link'],
  ['160000', 'Submodule'],
]);

// The path of a file, what happened to it, its mode where that is no
// regular one or changes, and the counts of its lines.
function FileSummary({ file }: { file: FileDiff }) {
  const { ts } = useI18n();
  const change = file.change === 'modified' ? null : CHANGE_BADGES[file.change];
  const { oldMode, newMode } = file;
  const mode = newMode ?? oldMode;
  const parts = [
    <span
      key="path"
      className="min-w-0 flex-1 break-all whitespace-pre-wrap font-mono"
    >
      {filePath(file)}
    </span>,
  ];
  if (change) {
    parts.push(
      <Badge key="change" variant={change.variant}>
        {ts(change.text)}
      </Badge>
    );
  }
  if (oldMode !== null && newMode !== null && oldMode !== newMode) {
    parts.push(
      <Badge key="mode" variant="outline" className="font-mono">
        {oldMode} → {newMode}
      </Badge>
    );
  } else if (mode !== null && mode !== REGULAR_MODE) {
    const kind = MODE_KINDS.get(mode);
    parts.push(
      <Badge key="mode" variant="outline" className={cn(!kind && 'font-mono')}>
        {kind ? ts(kind) : mode}
      </Badge>
    );
  }
  parts.push(
    file.binary ? (
      <Badge key="binary">{ts('Binary file')}</Badge>
    ) : (
      <LineCounts key="counts" added={file.added} removed={file.removed} />
    )
  );
  // A space between the parts separates them in the name of a button. A
  // flex row gives it no room.
  return <>{parts.flatMap((part, index) => (index ? [' ', part] : [part]))}</>;
}

function LineCounts({ added, removed }: { added: number; removed: number }) {
  return (
    <span className="shrink-0 font-mono tabular-nums">
      <span className="text-(--diff-added-sign)">+{added}</span>{' '}
      <span className="text-(--diff-removed-sign)">−{removed}</span>
    </span>
  );
}

// The cells of a line. Numbers and signs stay out of a copy of the code.
const NUMBER_CELL =
  'w-(--diff-number-width) shrink-0 select-none px-2 text-right tabular-nums';
const SIGN_CELL =
  'w-(--diff-sign-width) shrink-0 select-none whitespace-pre pl-1.5';
const TEXT_CELL =
  'min-w-0 flex-1 whitespace-pre-wrap pr-3 [overflow-wrap:anywhere]';

const LINE_STYLES: Record<
  DiffLine['kind'],
  { line: string; number: string; sign: string; text: string }
> = {
  context: {
    line: '',
    number: 'bg-muted text-muted-foreground',
    sign: '',
    text: '',
  },
  added: {
    line: 'bg-(--diff-added-line)',
    number: 'bg-(--diff-added-number)',
    sign: 'text-(--diff-added-sign) [box-shadow:var(--diff-added-bar)]',
    text: '',
  },
  removed: {
    line: 'bg-(--diff-removed-line)',
    number: 'bg-(--diff-removed-number)',
    sign: 'text-(--diff-removed-sign) [box-shadow:var(--diff-removed-bar)]',
    text: '',
  },
  note: {
    line: '',
    number: 'bg-muted',
    sign: '',
    text: 'text-muted-foreground',
  },
};

// The hunks of a file, a row for the header of each and one for each line.
// The rows render in chunks that the browser lays out only near the view,
// as the lines of a log do.
function FileLines({ id, file }: { id: string; file: FileDiff }) {
  const rows = useMemo(
    () => file.hunks.flatMap((hunk) => [hunk.header, ...hunk.lines]),
    [file]
  );
  const style = useMemo(() => {
    let last = 0;
    for (const hunk of file.hunks) {
      for (const line of hunk.lines) {
        last = Math.max(last, line.oldLine ?? 0, line.newLine ?? 0);
      }
    }
    return {
      '--diff-number-width': `calc(${String(last).length}ch + 1rem)`,
      '--diff-sign-width': `calc(${file.parents}ch + 0.75rem)`,
    } as React.CSSProperties;
  }, [file]);
  // A combined diff has no single old side to number.
  const oldNumbers = file.parents === 1;

  return (
    <div id={id} className="font-mono text-xs leading-5" style={style}>
      <LogChunks
        count={rows.length}
        renderLine={(index) => {
          const row = rows[index]!;
          return typeof row === 'string' ? (
            <HunkHeader key={index} text={row} oldNumbers={oldNumbers} />
          ) : (
            <LineRow key={index} line={row} oldNumbers={oldNumbers} />
          );
        }}
      />
    </div>
  );
}

function HunkHeader({
  text,
  oldNumbers,
}: {
  text: string;
  oldNumbers: boolean;
}) {
  return (
    <div className="flex bg-muted text-muted-foreground">
      {oldNumbers ? <span className={NUMBER_CELL} /> : null}
      <span className={NUMBER_CELL} />
      <span className={SIGN_CELL} />
      <span className={TEXT_CELL}>{text}</span>
    </div>
  );
}

function LineRow({
  line,
  oldNumbers,
}: {
  line: DiffLine;
  oldNumbers: boolean;
}) {
  const styles = LINE_STYLES[line.kind];
  return (
    <div className={cn('flex', styles.line)}>
      {oldNumbers ? (
        <span className={cn(NUMBER_CELL, styles.number)}>{line.oldLine}</span>
      ) : null}
      <span className={cn(NUMBER_CELL, styles.number)}>{line.newLine}</span>
      <span className={cn(SIGN_CELL, styles.sign)}>{line.signs}</span>
      <span className={cn(TEXT_CELL, styles.text)}>{line.text}</span>
    </div>
  );
}

// Lines between files, without the blank lines around them.
function TextLines({ lines }: { lines: string[] }) {
  let start = 0;
  let end = lines.length;
  while (start < end && lines[start]!.trim() === '') start++;
  while (end > start && lines[end - 1]!.trim() === '') end--;
  if (start === end) {
    return null;
  }
  return (
    <pre className="overflow-auto rounded-md border border-border bg-muted/20 p-4 text-sm leading-6 whitespace-pre-wrap">
      {lines.slice(start, end).join('\n')}
    </pre>
  );
}
