// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ArrowRightLeft,
  ArrowUpFromLine,
  ArrowUpRight,
  Columns2,
  EyeOff,
  FileX,
  FolderX,
  MoreHorizontal,
  Rows2,
  Trash2,
  Undo2,
  X,
} from 'lucide-react';
import React from 'react';
import { Link } from 'react-router-dom';
import { ErrorCode, SyncStatus } from '@/api/v1/schema';
import { InlineLoadError } from '@/components/PageStates';
import { Button } from '@/components/ui/button';
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu';
import { IconButton } from '@/components/ui/icon-button';
import { RelativeTime } from '@/components/ui/relative-time';
import { Spinner } from '@/components/ui/spinner';
import { ToggleButton, ToggleGroup } from '@/components/ui/toggle-group';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import { useQuery } from '@/hooks/api';
import { useMediaQuery } from '@/hooks/useMediaQuery';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nTemplate } from '@/i18n/I18nTemplate';
import { WIDE_QUERY } from '@/lib/breakpoints';
import { getQueryErrorCode } from '@/lib/queryErrors';
import { cn } from '@/lib/utils';
import { ignoreLine } from './gitignore';
import { SyncDiff, type DiffView } from './SyncDiff';
import type { SyncRow } from './SyncItemList';
import {
  ownPage,
  syncKindIcons,
  syncKindLabels,
  type SyncKind,
} from './sync-kind';
import { isDeletionConflict, STATUS_POLL_MS, statusMeta } from './sync-status';

const DIFF_VIEW_KEY = 'dagu.gitSync.diffView';
const SHORT_COMMIT = 7;

/** What the reader may do with an item, and how. */
export type SyncItemActions = {
  /** Whether the reader may change sync items at all. */
  canWrite: boolean;
  /** Whether the settings let this server change the repository. */
  pushEnabled: boolean;
  onPublish: (itemId: string) => void;
  onDiscard: (itemId: string) => void;
  onForget: (itemId: string) => void;
  onDelete: (itemId: string) => void;
  onMove: (itemId: string) => void;
  /**
   * Adds the line that ignores the file or folder at path to the .gitignore
   * at the top of the DAG directory.
   */
  onIgnore: (path: string, line: string) => void;
  /** Whether a line is being added to the .gitignore. */
  ignoring: boolean;
  /** Runs after the editor saved the file of an item. */
  onFileSaved: () => void;
  /** Runs after the editor deleted the file of an item. */
  onFileDeleted: () => void;
};

/** What the panel shows of a file: the editor, or its difference. */
export type PanelView = 'edit' | 'diff';

function readDiffView(): DiffView {
  try {
    return localStorage.getItem(DIFF_VIEW_KEY) === 'unified'
      ? 'unified'
      : 'split';
  } catch {
    return 'split';
  }
}

function useDiffView(): [DiffView, (view: DiffView) => void] {
  const [view, setView] = React.useState<DiffView>(readDiffView);
  const choose = React.useCallback((next: DiffView) => {
    setView(next);
    try {
      localStorage.setItem(DIFF_VIEW_KEY, next);
    } catch {
      // The choice then lasts until the page reloads.
    }
  }, []);
  return [view, choose];
}

/** Whether the file of an item is here: not missing, nor deleted in a conflict. */
export function isHere({ item, status }: SyncRow): boolean {
  return status !== SyncStatus.missing && !isDeletionConflict(item);
}

/**
 * What Git sync knows of one item: what its status means, the actions it
 * allows, and its content in the repository beside its content here, which
 * gives way to the editor of its file. The content is read again when the
 * item's state changes. An item with a page of its own links to it.
 */
export function SyncItemPanel({
  row,
  remoteNode,
  actions,
  refreshKey,
  panelView,
  onPanelViewChange,
  editing,
  offersEdit,
  dag,
  onClose,
}: {
  row: SyncRow;
  remoteNode: string;
  actions: SyncItemActions;
  /** Changes when the reader asks for fresh data. */
  refreshKey: number;
  panelView: PanelView;
  onPanelViewChange: (view: PanelView) => void;
  /** Whether the editor of the file shows in place of the difference. */
  editing: boolean;
  /** Whether the reader may switch to the editor. */
  offersEdit: boolean;
  /** The DAG that the file is, when Dagu loads it as one. */
  dag?: string;
  /** Shows a close button, as in a dialog. */
  onClose?: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const { itemId, item, kind, status } = row;
  const [chosenView, setView] = useDiffView();
  // A phone has no room for two columns.
  const roomy = useMediaQuery(WIDE_QUERY, true);
  const view = roomy ? chosenView : 'unified';
  const deleted = isDeletionConflict(item);
  const { buttons, menu } = useItemActions({
    itemId,
    kind,
    status,
    filePath: item.filePath,
    deleted,
    ...actions,
  });
  const namespace = useRequestNamespace();
  const page = !isHere(row)
    ? null
    : dag
      ? { to: `/dags/${encodeURIComponent(dag)}`, label: 'Open the DAG' }
      : ownPage(kind, itemId, namespace);
  // The status tracks no hash of an untracked or conflicting file, so the
  // file follows the status poll to show edits made since.
  const { data, error, mutate } = useQuery(
    '/sync/items/{itemId}/diff',
    editing ? null : { params: { path: { itemId }, query: { remoteNode } } },
    { refreshInterval: STATUS_POLL_MS }
  );

  // A pull, a publish, an edit or a refresh changes what the diff shows.
  const version = [
    item.status,
    item.localHash,
    item.baseCommit,
    item.remoteCommit,
    refreshKey,
  ].join('|');
  const seen = React.useRef(version);
  React.useEffect(() => {
    if (seen.current === version) return;
    seen.current = version;
    void mutate();
  }, [version, mutate]);

  const diff = data?.itemId === itemId ? data : undefined;
  const twoSided =
    !editing &&
    roomy &&
    !!diff &&
    !diff.binary &&
    !diff.remoteDeleted &&
    diff.status !== SyncStatus.untracked &&
    diff.status !== SyncStatus.missing &&
    diff.status !== SyncStatus.synced;
  const Icon = syncKindIcons[kind];
  const meta = statusMeta[status];
  // Beside the name, the actions wrap under it when the two do not fit. A
  // dialog, which may be as narrow as a phone, gives them a row of their own.
  const actionRow = (buttons || page || offersEdit) && (
    <div
      className={cn(
        'flex flex-wrap items-center gap-1.5',
        !onClose && 'ml-auto'
      )}
    >
      {offersEdit && (
        <ToggleGroup aria-label={item.displayName}>
          <ToggleButton
            value="edit"
            groupValue={panelView}
            className="h-6 px-2"
            onClick={() => onPanelViewChange('edit')}
          >
            {ts('Edit')}
          </ToggleButton>
          <ToggleButton
            value="diff"
            groupValue={panelView}
            className="h-6 px-2"
            onClick={() => onPanelViewChange('diff')}
          >
            {ts('Diff')}
          </ToggleButton>
        </ToggleGroup>
      )}
      {page && (
        <Button asChild variant="outline" size="xs">
          <Link to={page.to}>
            {ts(page.label)}
            <ArrowUpRight />
          </Link>
        </Button>
      )}
      {buttons}
    </div>
  );

  let body: React.ReactNode;
  if (diff) {
    body = <SyncDiff diff={diff} view={view} />;
  } else if (
    kind === 'base-config' &&
    getQueryErrorCode(error) === ErrorCode.forbidden
  ) {
    // It may hold credentials, so not everyone who sees this page reads it.
    body = (
      <p className="p-4 text-xs text-muted-foreground">
        {ts('You do not have permission to read the base config.')}
      </p>
    );
  } else if (
    getQueryErrorCode(error) === ErrorCode.forbidden &&
    (status === SyncStatus.untracked || !item.lastSyncedAt)
  ) {
    // A file never synced, also one in conflict with a file that a pull
    // brought, may hold a password until someone who may edit DAGs
    // publishes it.
    body = (
      <p className="p-4 text-xs text-muted-foreground">
        {ts(
          'A new file can be read before it is published only by those who may edit DAGs.'
        )}
      </p>
    );
  } else if (error) {
    body = (
      <div className="p-6">
        <InlineLoadError error={error} onRetry={() => void mutate()} />
      </div>
    );
  } else {
    body = (
      <p role="status" className="p-4 text-xs text-muted-foreground">
        {ts('Loading the file...')}
      </p>
    );
  }

  return (
    <>
      <header className="shrink-0 space-y-1 border-b px-4 py-2.5">
        <div className="flex items-start gap-2">
          <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-1.5">
            <div className="flex h-7 min-w-0 flex-[1_1_10rem] items-center gap-2">
              <Icon
                className="size-4 shrink-0 text-muted-foreground"
                aria-label={ts(syncKindLabels[kind].singular)}
                role="img"
              />
              <h2
                className="min-w-0 truncate font-mono text-sm font-medium"
                title={item.filePath}
              >
                {item.displayName}
              </h2>
              <span
                className={cn(
                  'shrink-0 rounded px-1.5 py-px text-[11px] font-medium',
                  meta.tag
                )}
              >
                {ts(meta.label)}
              </span>
            </div>
            {!onClose && actionRow}
          </div>
          <MoreMenu items={menu} />
          {onClose && (
            <IconButton icon={X} label={ts('Close')} onClick={onClose} />
          )}
        </div>
        {onClose && actionRow}
        <div className="flex min-h-6 items-center gap-3 text-xs text-muted-foreground">
          <StatusLine row={row} />
          {twoSided && (
            <div
              role="group"
              aria-label={ts('Diff layout')}
              className="ml-auto flex shrink-0 items-center"
            >
              <IconButton
                size="sm"
                icon={Columns2}
                label={ts('Side by side')}
                pressed={view === 'split'}
                onClick={() => setView('split')}
              />
              <IconButton
                size="sm"
                icon={Rows2}
                label={ts('Inline')}
                pressed={view === 'unified'}
                onClick={() => setView('unified')}
              />
            </div>
          )}
        </div>
      </header>
      {!editing && <div className="min-h-0 flex-1 overflow-auto">{body}</div>}
    </>
  );
}

/** What an item's status means for it, with the commit and time it names. */
function StatusLine({ row }: { row: SyncRow }): React.ReactElement {
  const { ts } = useI18n();
  const { item } = row;
  const commit = (hash?: string) => (hash ? <CommitHash hash={hash} /> : null);
  const time = (timestamp?: string) => (
    <RelativeTime timestamp={timestamp} fallback={ts('earlier')} />
  );

  // The first line of the commit message, as git log --oneline shows it.
  const remoteSubject = item.remoteMessage?.trim().split('\n')[0];

  let line: React.ReactNode;
  switch (row.status) {
    case SyncStatus.modified:
      line = item.baseCommit ? (
        <I18nTemplate
          text="Changed here {time}, from {commit} in the repository"
          values={{
            time: time(item.modifiedAt),
            commit: commit(item.baseCommit),
          }}
        />
      ) : (
        <I18nTemplate
          text="Changed here {time}"
          values={{ time: time(item.modifiedAt) }}
        />
      );
      break;
    case SyncStatus.untracked:
      line = ts('Not in the repository yet. Publish it to add it.');
      break;
    case SyncStatus.conflict:
      line = (
        <>
          <I18nTemplate
            text={
              isDeletionConflict(item)
                ? 'Deleted here and changed in the repository by {author} at {commit}'
                : 'Changed here and in the repository by {author} at {commit}'
            }
            values={{
              author: (
                <span className="text-foreground">
                  {item.remoteAuthor || ts('someone')}
                </span>
              ),
              commit: commit(item.remoteCommit) ?? '—',
            }}
          />
          {remoteSubject && (
            <span className="ml-1.5 text-foreground" title={item.remoteMessage}>
              {remoteSubject}
            </span>
          )}
        </>
      );
      break;
    case SyncStatus.missing:
      line = (
        <I18nTemplate
          text="Deleted here {time}. The repository still has it."
          values={{ time: time(item.missingAt) }}
        />
      );
      break;
    default:
      line = (
        <I18nTemplate
          text="Same as the repository at {commit}, synced {time}"
          values={{
            commit: commit(item.baseCommit) ?? '—',
            time: time(item.lastSyncedAt),
          }}
        />
      );
  }
  return <p className="min-w-0">{line}</p>;
}

/** The short form of a commit hash, with the full one in its tooltip. */
export function CommitHash({ hash }: { hash: string }): React.ReactElement {
  return (
    <code
      className="rounded bg-muted px-1 py-px font-mono text-[11px] text-foreground"
      title={hash}
    >
      {hash.slice(0, SHORT_COMMIT)}
    </code>
  );
}

/**
 * The actions of an item's status: the usual ones as buttons, the rest for
 * a menu. Those that write to the repository need publishing on. A
 * conflict whose file was deleted here has no file to publish: its deletion
 * goes to the repository as a delete. A new file of the DAG directory, or
 * its folder, can be ignored.
 */
function useItemActions({
  itemId,
  kind,
  status,
  filePath,
  deleted,
  canWrite,
  pushEnabled,
  onPublish,
  onDiscard,
  onForget,
  onDelete,
  onMove,
  onIgnore,
  ignoring,
}: SyncItemActions & {
  itemId: string;
  kind: SyncKind;
  status: SyncStatus;
  /** The path of the item's file, relative to the synced folder. */
  filePath: string;
  deleted: boolean;
}): { buttons: React.ReactNode; menu: MenuAction[] } {
  const { ts } = useI18n();
  if (!canWrite) return { buttons: null, menu: [] };

  const publish = pushEnabled && (
    <Button variant="primary" size="xs" onClick={() => onPublish(itemId)}>
      <ArrowUpFromLine />
      {status === SyncStatus.conflict ? ts('Publish mine') : ts('Publish')}
    </Button>
  );
  const discard = (
    <Button variant="outline" size="xs" onClick={() => onDiscard(itemId)}>
      <Undo2 />
      {status === SyncStatus.conflict || status === SyncStatus.missing
        ? ts('Use the repository version')
        : ts('Discard changes')}
    </Button>
  );
  const forget: MenuAction = {
    label: ts('Stop tracking'),
    icon: EyeOff,
    run: () => onForget(itemId),
  };
  // A base config has one name only.
  const move: MenuAction | false = pushEnabled && kind !== 'base-config' && {
    label: ts('Move or rename'),
    icon: ArrowRightLeft,
    run: () => onMove(itemId),
  };
  const remove: MenuAction | false = pushEnabled && {
    label: ts('Delete from the repository'),
    icon: Trash2,
    run: () => onDelete(itemId),
    destructive: true,
  };
  // Wiki pages, skills, calendars, and A2A agents have pages of their own,
  // and some lie outside the DAG directory. A server that only pulls writes
  // no .gitignore.
  const ignorable = pushEnabled && (kind === 'dag' || kind === 'file');
  const fileLine = ignorable && ignoreLine(filePath, false);
  const slash = filePath.lastIndexOf('/');
  const folderLine =
    ignorable && slash > 0 && ignoreLine(filePath.slice(0, slash), true);
  const ignore = fileLine && (
    <Button
      variant="outline"
      size="xs"
      disabled={ignoring}
      onClick={() => onIgnore(filePath, fileLine)}
    >
      {ignoring ? <Spinner /> : <FileX />}
      {ts('Ignore')}
    </Button>
  );
  const ignoreFolder: MenuAction | false = folderLine
    ? {
        label: ts('Ignore the folder {folder}', {
          folder: filePath.slice(0, slash + 1),
        }),
        icon: FolderX,
        run: () => onIgnore(filePath.slice(0, slash), folderLine),
      }
    : false;
  const menu = (...items: (MenuAction | false)[]) =>
    items.filter((item): item is MenuAction => !!item);
  const removeButton = remove && (
    <Button
      variant="outline"
      size="xs"
      className="text-destructive hover:text-destructive"
      onClick={remove.run}
    >
      <Trash2 />
      {remove.label}
    </Button>
  );

  switch (status) {
    case SyncStatus.modified:
      return {
        buttons: (
          <>
            {discard}
            {publish}
          </>
        ),
        menu: menu(move, remove),
      };
    case SyncStatus.untracked:
      return {
        buttons: (ignore || publish) && (
          <>
            {ignore}
            {publish}
          </>
        ),
        menu: menu(ignoreFolder, forget),
      };
    case SyncStatus.conflict:
      if (deleted) {
        return {
          buttons: (
            <>
              {discard}
              {removeButton}
            </>
          ),
          menu: [forget],
        };
      }
      return {
        buttons: (
          <>
            {discard}
            {publish}
          </>
        ),
        menu: menu(move, remove, forget),
      };
    case SyncStatus.missing:
      // A pull keeps the deletion, so the file comes back by a discard.
      return {
        buttons: (
          <>
            {discard}
            {removeButton}
          </>
        ),
        menu: menu(move, forget),
      };
    default:
      return { buttons: null, menu: menu(move, remove) };
  }
}

type MenuAction = {
  label: string;
  icon: React.ComponentType<{ className?: string }>;
  run: () => void;
  destructive?: boolean;
};

function MoreMenu({
  items,
}: {
  items: MenuAction[];
}): React.ReactElement | null {
  const { ts } = useI18n();
  if (items.length === 0) return null;
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button
          variant="ghost"
          size="icon-sm"
          aria-label={ts('More actions')}
          title={ts('More actions')}
        >
          <MoreHorizontal />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="min-w-44">
        {items.map(({ label, icon: Icon, run, destructive }) => (
          <DropdownMenuItem
            key={label}
            onSelect={run}
            className={cn(
              'gap-2 text-xs',
              destructive && 'text-destructive focus:text-destructive'
            )}
          >
            <Icon className="size-3.5" />
            {label}
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
