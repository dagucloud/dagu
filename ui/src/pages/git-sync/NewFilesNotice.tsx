// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { SyncNewFilesLimit, type components } from '@/api/v1/schema';
import { I18nTemplate } from '@/i18n/I18nTemplate';
import { Fragment } from 'react';

type SyncNewFiles = components['schemas']['SyncNewFiles'];

/** Says which new files of the DAG directory the list leaves out, and why. */
export function NewFilesNotice({ newFiles }: { newFiles: SyncNewFiles }) {
  const gitignore = <code className="font-mono">.gitignore</code>;
  // A long notice scrolls, so that the list of items below stays in view.
  return (
    <div className="max-h-24 overflow-y-auto whitespace-normal break-words">
      {newFiles.limit && (
        <p>
          <I18nTemplate
            text={
              newFiles.limit === SyncNewFilesLimit.folders
                ? 'Some new files are not listed: Git sync stopped looking after too many folders. Add the folders that do not belong in Git to {gitignore}.'
                : 'Some new files are not listed: Git sync stopped looking after too many files. Add the folders that do not belong in Git to {gitignore}.'
            }
            values={{ gitignore }}
          />
        </p>
      )}
      {newFiles.sameName?.map((group) => (
        <p key={group.join('\n')}>
          <I18nTemplate
            text="{files} have one name in Git sync, and a pull fails while the branch has more than one of them, so the new ones are not listed. Rename one of them."
            values={{ files: <Paths paths={group} /> }}
          />
        </p>
      ))}
      {newFiles.unreadable && newFiles.unreadable.length > 0 && (
        <p>
          <I18nTemplate
            text="Not listed, since Git sync cannot read them: {paths}"
            values={{ paths: <Paths paths={newFiles.unreadable} /> }}
          />
        </p>
      )}
    </div>
  );
}

function Paths({ paths }: { paths: string[] }) {
  return paths.map((path, index) => (
    <Fragment key={path}>
      {index > 0 && ', '}
      <code className="font-mono">{path}</code>
    </Fragment>
  ));
}
