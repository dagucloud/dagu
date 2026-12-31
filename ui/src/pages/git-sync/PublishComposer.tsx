// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { ArrowUpFromLine, MoreHorizontal, Trash2, X } from 'lucide-react';
import React from 'react';
import { Button } from '@/components/ui/button';
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu';
import { Kbd } from '@/components/ui/kbd';
import { Spinner } from '@/components/ui/spinner';
import { Textarea } from '@/components/ui/textarea';
import { useI18n } from '@/i18n/I18nProvider';

const IS_APPLE =
  typeof navigator !== 'undefined' &&
  /mac|iphone|ipad/i.test(navigator.platform || '');

/**
 * Commits the selected changes to the branch, with a message that defaults
 * to one naming them. Ctrl+Enter, or Cmd+Enter on a Mac, publishes from the
 * message. The files that the commit deletes are named above the button.
 * The menu acts on the whole selection, and stays when no file can be
 * published.
 */
export function PublishComposer({
  publishable,
  count,
  deletions,
  branch,
  defaultMessage,
  message,
  onMessageChange,
  publishing,
  onPublish,
  selectedCount,
  deletableCount,
  onDeleteSelected,
  onClearSelection,
}: {
  /** Whether any item can be published. */
  publishable: boolean;
  /** The selected items that can be published. */
  count: number;
  /** The files among them that publishing deletes from the repository. */
  deletions: string[];
  branch: string;
  defaultMessage: string;
  message: string;
  onMessageChange: (message: string) => void;
  publishing: boolean;
  onPublish: () => void;
  selectedCount: number;
  /** The selected items that can be deleted from the repository. */
  deletableCount: number;
  onDeleteSelected: () => void;
  onClearSelection: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const deletionsId = React.useId();
  const ready = count > 0 && !publishing;
  return (
    <div className="shrink-0 space-y-2 border-t bg-surface-variant/50 p-3">
      {publishable && (
        <Textarea
          value={message}
          onChange={(event) => onMessageChange(event.target.value)}
          onKeyDown={(event) => {
            if (
              event.key === 'Enter' &&
              (event.metaKey || event.ctrlKey) &&
              !event.nativeEvent.isComposing
            ) {
              event.preventDefault();
              if (ready) onPublish();
            }
          }}
          placeholder={defaultMessage}
          aria-label={ts('Commit message')}
          rows={2}
          spellCheck
          className="min-h-0 resize-none bg-card text-xs"
        />
      )}
      {publishable && deletions.length > 0 && (
        <p
          id={deletionsId}
          className="flex items-start gap-1.5 text-xs text-destructive"
        >
          <Trash2 className="mt-px size-3.5 shrink-0" aria-hidden />
          <span
            className="line-clamp-3 min-w-0 break-words"
            title={deletions.join('\n')}
          >
            {deletions.length === 1
              ? ts('Deletes {file} from {branch}', {
                  file: deletions[0] ?? '',
                  branch,
                })
              : ts('Deletes {count} files from {branch}: {files}', {
                  count: deletions.length,
                  branch,
                  files: deletions.join(', '),
                })}
          </span>
        </p>
      )}
      <div className="flex items-center gap-1.5">
        {publishable ? (
          <Button
            variant="primary"
            size="sm"
            className="min-w-0 flex-1"
            disabled={!ready}
            onClick={onPublish}
            aria-describedby={deletions.length > 0 ? deletionsId : undefined}
          >
            {publishing ? <Spinner /> : <ArrowUpFromLine />}
            <span className="truncate">
              {count === 0
                ? ts('Select files to publish')
                : ts(
                    count === 1
                      ? 'Publish {count} file to {branch}'
                      : 'Publish {count} files to {branch}',
                    { count, branch }
                  )}
            </span>
            {ready && (
              <Kbd className="ml-1 border-white/25 bg-white/15 text-primary-foreground">
                {IS_APPLE ? '⌘↵' : 'Ctrl+↵'}
              </Kbd>
            )}
          </Button>
        ) : (
          <p className="min-w-0 flex-1 truncate text-xs text-muted-foreground">
            {ts(
              selectedCount === 1
                ? '{count} file selected'
                : '{count} files selected',
              { count: selectedCount }
            )}
          </p>
        )}
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button
              variant="outline"
              size="icon-sm"
              className="size-8"
              disabled={selectedCount === 0}
              aria-label={ts('Selection actions')}
              title={ts('Selection actions')}
            >
              <MoreHorizontal />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end" side="top" className="min-w-56">
            <DropdownMenuItem
              className="gap-2 text-xs"
              onSelect={onClearSelection}
            >
              <X className="size-3.5" />
              {ts('Clear selection')}
            </DropdownMenuItem>
            <DropdownMenuItem
              className="gap-2 text-xs text-destructive focus:text-destructive"
              disabled={deletableCount === 0}
              onSelect={onDeleteSelected}
            >
              <Trash2 className="size-3.5" />
              {ts(
                deletableCount === 1
                  ? 'Delete {count} file from the repository…'
                  : 'Delete {count} files from the repository…',
                { count: deletableCount }
              )}
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
    </div>
  );
}
