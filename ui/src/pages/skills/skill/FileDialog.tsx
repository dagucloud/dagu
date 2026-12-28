// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React from 'react';
import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { useI18n } from '@/i18n/I18nProvider';
import { SkillIssues } from '../SkillIssues';
import { formatBytes } from '@/lib/formatBytes';
import {
  SKILL_FILE_MAX_BYTES,
  type SkillIssue,
  type SkillWriteResult,
  type WriteOutcome,
} from '../api';

/** The folders of a skill that hold its files, besides SKILL.md. */
const FILE_FOLDERS = ['references/', 'assets/', 'scripts/'];

/**
 * Adds a file to a skill, or, with `path`, replaces that file. The content is
 * a file of the computer; a new file without one is empty.
 */
export function FileDialog({
  path: fixedPath,
  existing,
  onWrite,
  onClose,
}: {
  /** The file to replace. Absent to add a file. */
  path?: string;
  /** The paths of the files of the skill. */
  existing: ReadonlySet<string>;
  /** Writes the content to the path; a conflict closes the dialog. */
  onWrite: (
    path: string,
    content: Blob
  ) => Promise<WriteOutcome<SkillWriteResult>>;
  onClose: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const [text, setText] = React.useState(fixedPath ?? 'references/');
  const [file, setFile] = React.useState<File | null>(null);
  const [busy, setBusy] = React.useState(false);
  const [failure, setFailure] = React.useState<{
    message: string;
    issues: SkillIssue[];
  } | null>(null);

  // A replacement writes the path as the API listed it, never a trimmed one.
  const path = fixedPath ?? text.trim();
  const inFolder = FILE_FOLDERS.some(
    (folder) => path.startsWith(folder) && path.length > folder.length
  );
  const replacing = fixedPath !== undefined || existing.has(path);
  const tooLarge = !!file && file.size > SKILL_FILE_MAX_BYTES;
  const canWrite =
    inFolder && !busy && !tooLarge && (fixedPath === undefined || !!file);

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    if (!canWrite) return;
    setBusy(true);
    setFailure(null);
    const outcome = await onWrite(path, file ?? new Blob([]));
    setBusy(false);
    if (!outcome.ok && outcome.kind !== 'conflict') {
      setFailure({
        message: outcome.message,
        issues: outcome.kind === 'invalid' ? outcome.issues : [],
      });
    }
  };

  return (
    <Dialog open onOpenChange={(open) => !open && !busy && onClose()}>
      <DialogContent className="sm:max-w-[480px]">
        <form onSubmit={(event) => void submit(event)}>
          <DialogHeader>
            <DialogTitle>
              {fixedPath === undefined
                ? ts('Add a file')
                : ts('Replace {path}', { path: fixedPath })}
            </DialogTitle>
            <DialogDescription>
              {fixedPath === undefined
                ? ts(
                    'A file lives in references/, assets/ or scripts/. Without a file from the computer, the new file is empty.'
                  )
                : ts('Pick the file whose content replaces this file.')}
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-3 py-4">
            {fixedPath === undefined && (
              <div className="space-y-1">
                <Label htmlFor="skill-file-path">{ts('Path')}</Label>
                <Input
                  id="skill-file-path"
                  value={text}
                  autoFocus
                  autoComplete="off"
                  spellCheck={false}
                  disabled={busy}
                  className="font-mono"
                  onChange={(event) => {
                    setText(event.target.value);
                    setFailure(null);
                  }}
                />
                {path !== '' && !inFolder && (
                  <p className="text-xs text-destructive">
                    {ts(
                      'Start the path with references/, assets/ or scripts/.'
                    )}
                  </p>
                )}
                {inFolder && existing.has(path) && (
                  <p className="text-xs text-warning">
                    {ts('A file with this path exists. Saving replaces it.')}
                  </p>
                )}
              </div>
            )}
            <div className="space-y-1">
              <Label htmlFor="skill-file-content">
                {ts('File from the computer')}
              </Label>
              <Input
                id="skill-file-content"
                type="file"
                disabled={busy}
                onChange={(event) => {
                  setFile(event.target.files?.[0] ?? null);
                  setFailure(null);
                }}
              />
              {tooLarge && (
                <p className="text-xs text-destructive">
                  {ts('A file can hold at most {max}.', {
                    max: formatBytes(SKILL_FILE_MAX_BYTES),
                  })}
                </p>
              )}
            </div>
            {failure && (
              <div role="alert" className="space-y-1">
                {failure.issues.length > 0 ? (
                  <SkillIssues issues={failure.issues} />
                ) : (
                  <p className="text-xs text-destructive">{failure.message}</p>
                )}
              </div>
            )}
          </div>
          <DialogFooter>
            <Button type="button" variant="ghost" onClick={onClose}>
              {ts('Cancel')}
            </Button>
            <Button type="submit" variant="primary" disabled={!canWrite}>
              {replacing ? ts('Replace') : ts('Add')}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
