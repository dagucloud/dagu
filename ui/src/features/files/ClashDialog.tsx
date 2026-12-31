// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useState, type ReactElement } from 'react';
import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { DiffLayoutToggle } from '@/features/visual-editor/run/DiffLayoutToggle';
import { TextDiffView } from '@/features/visual-editor/run/TextDiffView';
import { useI18n } from '@/i18n/I18nProvider';

/**
 * What stands in the way of a save: another version of the file, with its
 * hash and its text when it is text, or no file at all.
 */
export type Clash =
  | { kind: 'changed'; hash: string; theirs?: string }
  | { kind: 'deleted' };

/**
 * Shows the version of a file that another save left beside the text of the
 * reader, who keeps one of them. Closing it decides nothing: the text of the
 * reader stays in the editor, and its next save asks again.
 */
export function ClashDialog({
  path,
  clash,
  mine,
  onKeepMine,
  onTakeTheirs,
  onClose,
}: {
  path: string;
  clash: Clash | null;
  /** The text of the reader. */
  mine: string;
  /** Keeps the text of the reader, which the next save writes. */
  onKeepMine: () => void;
  /** Drops the text of the reader for the version on the server. */
  onTakeTheirs: () => void;
  onClose: () => void;
}): ReactElement {
  const { ts } = useI18n();
  const [split, setSplit] = useState(true);
  const deleted = clash?.kind === 'deleted';
  const theirs = clash?.kind === 'changed' ? clash.theirs : undefined;

  return (
    <Dialog open={!!clash} onOpenChange={(open) => !open && onClose()}>
      <DialogContent
        hideCloseButton
        className="flex max-h-[85vh] max-w-5xl flex-col gap-0 overflow-hidden p-0"
      >
        <DialogHeader className="space-y-1 border-b border-border/40 p-3">
          <div className="flex items-center justify-between gap-2">
            <DialogTitle className="min-w-0 break-all text-sm">
              {deleted
                ? ts('{path} was deleted', { path })
                : ts('{path} changed on the server', { path })}
            </DialogTitle>
            {theirs !== undefined && (
              <DiffLayoutToggle split={split} onSplitChange={setSplit} />
            )}
          </div>
          <DialogDescription className="text-xs">
            {deleted
              ? ts(
                  'Someone deleted the file after you opened it. Your text is not lost: keep it, and Save creates the file again.'
                )
              : theirs === undefined
                ? ts(
                    'Someone saved the file after you opened it, and the new version is not text. Your text is not lost: keep it to replace that version with Save.'
                  )
                : ts(
                    'Someone saved the file after you opened it. Your text is not lost: compare the two versions, then keep yours to replace theirs with Save, or use theirs.'
                  )}
          </DialogDescription>
        </DialogHeader>
        {clash && theirs !== undefined && (
          <TextDiffView
            original={theirs}
            modified={mine}
            originalTitle={ts('Saved version')}
            modifiedTitle={ts('Your changes')}
            split={split}
          />
        )}
        <DialogFooter className="border-t border-border/40 p-3">
          <Button variant="ghost" size="xs" onClick={onTakeTheirs}>
            {deleted ? ts('Discard my changes') : ts('Use the saved version')}
          </Button>
          <Button variant="primary" size="xs" onClick={onKeepMine}>
            {ts('Keep my changes')}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
