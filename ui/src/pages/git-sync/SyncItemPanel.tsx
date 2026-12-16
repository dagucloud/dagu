// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ArrowRightLeft,
  ArrowUpFromLine,
  Columns2,
  EyeOff,
  MoreHorizontal,
  Rows2,
  Trash2,
  Undo2,
  X,
} from 'lucide-react';
import React from 'react';
import { SyncStatus } from '@/api/v1/schema';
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
import { useQuery } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nTemplate } from '@/i18n/I18nTemplate';
import { cn } from '@/lib/utils';
import { SyncDiff, type DiffView } from './SyncDiff';
import type { SyncRow } from './SyncItemList';
import { syncKindIcons, syncKindLabels } from './sync-kind';
import { statusMeta } from './sync-status';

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
};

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

/**
 * One sync item: what its status means, the actions it allows, and its
 * content in the repository beside its content here. The content is read
 * again when the item's state changes.
 */
export function SyncItemPanel({
  row,
  remoteNode,
  actions,
  onClose,
}: {
  row: SyncRow;
  remoteNode: string;
  actions: SyncItemActions;
  /** Shows a close button, as in a dialog. */
  onClose?: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const { itemId, item, kind } = row;
  const [view, setView] = useDiffView();
  const { data, error, mutate } = useQuery('/sync/items/{itemId}/diff', {
    params: { path: { itemId }, query: { remoteNode } },
  });

  // A pull, a publish or an edit changes what the diff shows.
  const version = [
    item.status,
    item.localHash,
    item.baseCommit,
    item.remoteCommit,
  ].join('|');
  const seen = React.useRef(version);
  React.useEffect(() => {
    if (seen.current === version) return;
    seen.current = version;
    void mutate();
  }, [version, mutate]);

  const diff = data?.itemId === itemId ? data : undefined;
  const twoSided =
    !!diff &&
    !diff.binary &&
    !diff.remoteDeleted &&
    diff.status !== SyncStatus.untracked &&
    diff.status !== SyncStatus.missing &&
    diff.status !== SyncStatus.synced;
  const Icon = syncKindIcons[kind];
  const meta = statusMeta[item.status];

  let body: React.ReactNode;
  if (diff) {
    body = <SyncDiff diff={diff} view={view} />;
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
    <div className="flex h-full min-h-0 flex-col">
      <header className="shrink-0 space-y-1 border-b px-4 py-2.5">
        <div className="flex min-w-0 items-center gap-2">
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
          <div className="ml-auto flex shrink-0 items-center gap-1.5">
            <ItemActions itemId={itemId} status={item.status} {...actions} />
            {onClose && (
              <IconButton icon={X} label={ts('Close')} onClick={onClose} />
            )}
          </div>
        </div>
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
      <div className="min-h-0 flex-1 overflow-auto">{body}</div>
    </div>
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
  switch (item.status) {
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
            text="Changed here and in the repository by {author} at {commit}"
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
  return <p className="min-w-0 truncate">{line}</p>;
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
 * The actions of an item's status, the usual ones as buttons and the rest
 * in a menu. Those that write to the repository need publishing on.
 */
function ItemActions({
  itemId,
  status,
  canWrite,
  pushEnabled,
  onPublish,
  onDiscard,
  onForget,
  onDelete,
  onMove,
}: SyncItemActions & {
  itemId: string;
  status: SyncStatus;
}): React.ReactElement | null {
  const { ts } = useI18n();
  if (!canWrite) return null;

  const publish = pushEnabled && (
    <Button variant="primary" size="xs" onClick={() => onPublish(itemId)}>
      <ArrowUpFromLine />
      {status === SyncStatus.conflict ? ts('Publish mine') : ts('Publish')}
    </Button>
  );
  const discard = (
    <Button variant="outline" size="xs" onClick={() => onDiscard(itemId)}>
      <Undo2 />
      {status === SyncStatus.conflict
        ? ts('Use the repository version')
        : ts('Discard changes')}
    </Button>
  );
  const forget = {
    label: ts('Stop tracking'),
    icon: EyeOff,
    run: () => onForget(itemId),
  };
  const move = pushEnabled && {
    label: ts('Move or rename'),
    icon: ArrowRightLeft,
    run: () => onMove(itemId),
  };
  const remove = pushEnabled && {
    label: ts('Delete from the repository'),
    icon: Trash2,
    run: () => onDelete(itemId),
    destructive: true,
  };

  switch (status) {
    case SyncStatus.modified:
      return (
        <>
          {discard}
          {publish}
          <MoreMenu items={[move, remove]} />
        </>
      );
    case SyncStatus.untracked:
      return (
        <>
          {publish}
          <MoreMenu items={[forget]} />
        </>
      );
    case SyncStatus.conflict:
      return (
        <>
          {discard}
          {publish}
          <MoreMenu items={[move, remove, forget]} />
        </>
      );
    case SyncStatus.missing:
      return (
        <>
          <Button variant="outline" size="xs" onClick={forget.run}>
            <EyeOff />
            {forget.label}
          </Button>
          {remove && (
            <Button
              variant="outline"
              size="xs"
              className="text-destructive hover:text-destructive"
              onClick={remove.run}
            >
              <Trash2 />
              {remove.label}
            </Button>
          )}
          <MoreMenu items={[move]} />
        </>
      );
    default:
      return <MoreMenu items={[move, remove]} />;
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
  items: (MenuAction | false)[];
}): React.ReactElement | null {
  const { ts } = useI18n();
  const shown = items.filter((item): item is MenuAction => !!item);
  if (shown.length === 0) return null;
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
        {shown.map(({ label, icon: Icon, run, destructive }) => (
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
