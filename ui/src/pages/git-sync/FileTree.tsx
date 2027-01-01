// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ChevronRight,
  FileText,
  Folder,
  FolderOpen,
  Network,
} from 'lucide-react';
import React from 'react';
import { SyncStatus, type components } from '@/api/v1/schema';
import { InlineLoadError } from '@/components/PageStates';
import { useQuery } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { cn } from '@/lib/utils';
import type { SyncRow } from './SyncItemList';
import { syncKindIcons } from './sync-kind';
import { statusMeta } from './sync-status';

type FileEntry = components['schemas']['FileEntry'];

/** A file or folder of the tree. */
interface Node {
  /** The path relative to the DAG directory, or the path of an item in the repository. */
  path: string;
  name: string;
  dir: boolean;
  ignored?: boolean;
  /** The DAG that Dagu loads from the file. */
  dag?: string;
  /** The files of a folder that only Git sync knows, which needs no read. */
  children?: Node[];
}

interface Tree {
  remoteNode: string;
  selected: string | null;
  tabStop: string | null;
  expanded: ReadonlySet<string>;
  rowByPath: ReadonlyMap<string, SyncRow>;
  toggle: (path: string) => void;
  onFocus: (path: string) => void;
  onOpen: (path: string) => void;
  /** Gives the first row the tab stop when no row has it. */
  claimTabStop: () => void;
}

const TreeContext = React.createContext<Tree | null>(null);

/** The keys that move to the next or previous row. */
const ROW_STEP: Record<string, 1 | -1> = {
  ArrowDown: 1,
  ArrowUp: -1,
  j: 1,
  k: -1,
};

/** The folders above a path, outermost first. */
function folders(path: string): string[] {
  const parts = path.split('/');
  return parts.slice(0, -1).map((_, i) => parts.slice(0, i + 1).join('/'));
}

function join(folder: string, name: string): string {
  return folder ? `${folder}/${name}` : name;
}

// Folders first, each group by name, as the server lists them.
function byFolderThenName(a: Node, b: Node): number {
  if (a.dir !== b.dir) return a.dir ? -1 : 1;
  return a.name < b.name ? -1 : a.name > b.name ? 1 : 0;
}

/**
 * The files of the DAG directory, folder by folder. A folder is read when it
 * opens, and nothing is read again unless the page asks. Ignored files are
 * grey, and a file that Git sync tracks shows its status. Items that Git
 * sync keeps outside the DAG directory, such as calendars, show under the
 * folder of their path in the repository.
 *
 * As a WAI-ARIA tree, the tree is one tab stop: the arrow keys, j, k, Home
 * and End move between rows, Right and Left open and close a folder, and
 * Enter or Space opens a file.
 */
export function FileTree({
  remoteNode,
  selected,
  onOpen,
  rows,
  label,
}: {
  remoteNode: string;
  /** The open file. */
  selected: string | null;
  onOpen: (path: string) => void;
  /** The items of Git sync, empty while it is off. */
  rows: readonly SyncRow[];
  label: string;
}): React.ReactElement {
  const [expanded, setExpanded] = React.useState<ReadonlySet<string>>(
    () => new Set(selected ? folders(selected) : [])
  );
  const [focused, setFocused] = React.useState<string | null>(null);
  const treeRef = React.useRef<HTMLUListElement>(null);

  // The folders above a file that a link names open, so that it shows.
  React.useEffect(() => {
    if (!selected) return;
    setExpanded((current) => {
      const missing = folders(selected).filter((path) => !current.has(path));
      return missing.length ? new Set([...current, ...missing]) : current;
    });
  }, [selected]);

  const rowByPath = React.useMemo(
    () => new Map(rows.map((row) => [row.item.filePath, row] as const)),
    [rows]
  );

  const toggle = React.useCallback((path: string) => {
    setExpanded((current) => {
      const next = new Set(current);
      if (!next.delete(path)) next.add(path);
      return next;
    });
  }, []);

  // A row that a folder closed over, or that is gone, leaves the tree with
  // no tab stop, as does a tab stop named before the rows came.
  const claimTabStop = React.useCallback(() => {
    const root = treeRef.current;
    if (!root || root.querySelector('[role="treeitem"][tabindex="0"]')) {
      return;
    }
    const first = root.querySelector<HTMLElement>('[role="treeitem"]');
    if (first?.dataset.path) setFocused(first.dataset.path);
  }, []);

  const tree = React.useMemo<Tree>(
    () => ({
      remoteNode,
      selected,
      tabStop: focused ?? selected,
      expanded,
      rowByPath,
      toggle,
      onFocus: setFocused,
      onOpen,
      claimTabStop,
    }),
    [
      remoteNode,
      selected,
      focused,
      expanded,
      rowByPath,
      toggle,
      onOpen,
      claimTabStop,
    ]
  );

  const onKeyDown = (event: React.KeyboardEvent<HTMLUListElement>) => {
    if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) {
      return;
    }
    const item = event.target as HTMLElement;
    if (item.getAttribute('role') !== 'treeitem') return;
    const items = Array.from(
      event.currentTarget.querySelectorAll<HTMLElement>('[role="treeitem"]')
    );
    const index = items.indexOf(item);
    const path = item.dataset.path ?? '';
    const dir = item.hasAttribute('aria-expanded');
    const open = item.getAttribute('aria-expanded') === 'true';
    const parent =
      item.parentElement?.closest<HTMLElement>('[role="treeitem"]');
    let target: HTMLElement | null | undefined;
    const step = ROW_STEP[event.key];
    if (step !== undefined) {
      target = items[index + step];
    } else if (event.key === 'Home') {
      target = items[0];
    } else if (event.key === 'End') {
      target = items[items.length - 1];
    } else if (event.key === 'ArrowRight') {
      if (dir && !open) toggle(path);
      else if (dir) {
        const next = items[index + 1];
        if (next?.parentElement?.closest('[role="treeitem"]') === item) {
          target = next;
        }
      }
    } else if (event.key === 'ArrowLeft') {
      if (open) toggle(path);
      else target = parent;
    } else if (event.key === 'Enter' || event.key === ' ') {
      if (dir) toggle(path);
      else onOpen(path);
    } else {
      return;
    }
    event.preventDefault();
    target?.focus();
  };

  return (
    <TreeContext.Provider value={tree}>
      <ul
        ref={treeRef}
        role="tree"
        aria-label={label}
        onKeyDown={onKeyDown}
        className="py-1"
      >
        <FolderRows folder="" level={1} />
      </ul>
    </TreeContext.Provider>
  );
}

/**
 * The rows of a folder of the DAG directory, read when it shows. The top
 * folder also shows the items that Git sync keeps elsewhere.
 */
function FolderRows({
  folder,
  level,
}: {
  folder: string;
  level: number;
}): React.ReactElement {
  const { ts } = useI18n();
  const tree = React.useContext(TreeContext)!;
  // The folder shows a failed read itself.
  const { data, error, mutate } = useQuery(
    '/files',
    {
      params: {
        query: {
          remoteNode: tree.remoteNode,
          ...(folder ? { path: folder } : {}),
        },
      },
    },
    { onError: () => undefined }
  );

  const nodes = React.useMemo(() => {
    if (!data) return [];
    const listed: Node[] = data.entries.map((entry: FileEntry) => ({
      path: join(folder, entry.name),
      name: entry.name,
      dir: entry.type === 'dir',
      ignored: entry.ignored,
      dag: entry.dag,
    }));
    if (folder) return listed;
    const elsewhere = outsideNodes(
      tree.rowByPath,
      new Set(listed.map((node) => node.name))
    );
    return elsewhere.length
      ? [...listed, ...elsewhere].sort(byFolderThenName)
      : listed;
  }, [data, folder, tree.rowByPath]);

  // A folder renders its rows without the tree, so it checks the tab stop
  // after each render.
  React.useLayoutEffect(() => tree.claimTabStop());

  if (error && !data) {
    return (
      <li role="none" className="px-3 py-1.5">
        <InlineLoadError error={error} onRetry={() => void mutate()} />
      </li>
    );
  }
  if (!data) {
    return (
      <li role="none" className="px-3 py-1.5 text-xs text-muted-foreground">
        <span role="status">{ts('Loading...')}</span>
      </li>
    );
  }
  if (nodes.length === 0) {
    return (
      <li
        role="none"
        className="py-1.5 text-xs text-muted-foreground"
        style={{ paddingLeft: indent(level) }}
      >
        {folder ? ts('Empty folder') : ts('The DAG directory is empty.')}
      </li>
    );
  }
  return <Rows nodes={nodes} level={level} />;
}

/**
 * The items of Git sync whose folder in the repository the DAG directory
 * does not have, such as calendars kept in the folder of the server's
 * settings, under a folder of that name.
 */
function outsideNodes(
  rowByPath: ReadonlyMap<string, SyncRow>,
  names: ReadonlySet<string>
): Node[] {
  const top = new Map<string, Node>();
  for (const [path, row] of rowByPath) {
    if (row.kind === 'dag' || row.kind === 'file') continue;
    if (row.status === SyncStatus.missing) continue;
    const [first = '', ...rest] = path.split('/');
    if (names.has(first)) continue;
    if (rest.length === 0) {
      top.set(path, { path, name: path, dir: false });
      continue;
    }
    const folder = top.get(first) ?? {
      path: first,
      name: first,
      dir: true,
      children: [],
    };
    folder.children?.push({ path, name: rest.join('/'), dir: false });
    top.set(first, folder);
  }
  for (const node of top.values()) node.children?.sort(byFolderThenName);
  return [...top.values()];
}

function Rows({
  nodes,
  level,
}: {
  nodes: Node[];
  level: number;
}): React.ReactElement {
  return (
    <>
      {nodes.map((node) => (
        <TreeRow key={node.path} node={node} level={level} />
      ))}
    </>
  );
}

function indent(level: number): number {
  return 12 + (level - 1) * 14;
}

function TreeRow({
  node,
  level,
}: {
  node: Node;
  level: number;
}): React.ReactElement {
  const { ts } = useI18n();
  const tree = React.useContext(TreeContext)!;
  const open = node.dir && tree.expanded.has(node.path);
  const active = !node.dir && tree.selected === node.path;
  const row = tree.rowByPath.get(node.path);
  const changed = row && row.status !== SyncStatus.synced ? row : undefined;
  // The listing, not git sync, knows which file is a DAG.
  const Icon = node.dir
    ? open
      ? FolderOpen
      : Folder
    : node.dag
      ? Network
      : row && row.kind !== 'dag' && row.kind !== 'file'
        ? syncKindIcons[row.kind]
        : FileText;
  const name = [
    node.name,
    node.ignored && ts('Ignored'),
    changed && ts(statusMeta[changed.status].label),
  ]
    .filter(Boolean)
    .join(', ');

  return (
    <li
      role="treeitem"
      data-path={node.path}
      aria-label={name}
      aria-level={level}
      aria-expanded={node.dir ? open : undefined}
      aria-selected={node.dir ? undefined : active}
      tabIndex={node.path === tree.tabStop ? 0 : -1}
      onFocus={(event) => {
        if (event.target === event.currentTarget) tree.onFocus(node.path);
      }}
      className="outline-none [&:focus-visible>div:first-child]:ring-1 [&:focus-visible>div:first-child]:ring-inset [&:focus-visible>div:first-child]:ring-ring"
    >
      {/* The row takes the click, so that one in a folder's rows stays there. */}
      <div
        onClick={() =>
          node.dir ? tree.toggle(node.path) : tree.onOpen(node.path)
        }
        className={cn(
          'relative flex h-7 cursor-default items-center gap-1.5 pr-3 text-xs',
          active
            ? 'bg-primary/10 before:absolute before:inset-y-0 before:left-0 before:w-0.5 before:bg-primary'
            : 'hover:bg-muted/60',
          node.ignored ? 'text-muted-foreground' : 'text-foreground'
        )}
        style={{ paddingLeft: indent(level) }}
        // The whole name, which a narrow tree cuts.
        title={name}
      >
        {node.dir ? (
          <ChevronRight
            className={cn(
              'size-3.5 shrink-0 text-muted-foreground transition-transform',
              open && 'rotate-90'
            )}
            aria-hidden
          />
        ) : (
          <span className="w-3.5 shrink-0" aria-hidden />
        )}
        <Icon className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
        <span className="min-w-0 flex-1 truncate font-mono">{node.name}</span>
        {changed && (
          <span
            className={cn(
              'size-1.5 shrink-0 rounded-full',
              statusMeta[changed.status].dot
            )}
            title={ts(statusMeta[changed.status].label)}
            aria-hidden
          />
        )}
      </div>
      {open && (
        <ul role="group">
          {node.children ? (
            <Rows nodes={node.children} level={level + 1} />
          ) : (
            <FolderRows folder={node.path} level={level + 1} />
          )}
        </ul>
      )}
    </li>
  );
}
