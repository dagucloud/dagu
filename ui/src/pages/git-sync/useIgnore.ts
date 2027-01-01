// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useState } from 'react';
import { useErrorModal } from '@/components/ui/error-modal';
import { useSimpleToast } from '@/components/ui/simple-toast';
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { appendIgnoreLine, GITIGNORE_PATH } from './gitignore';

// How many times Ignore reads the .gitignore again after a save of someone
// else came first.
const IGNORE_ATTEMPTS = 3;

/**
 * Adds lines to the .gitignore at the top of the DAG directory, and creates
 * it when there is none. A file or folder that a .gitignore ignores already
 * gets no line. Each save sends the hash of the text it read, so a save of
 * someone else in between is read again and kept.
 */
export function useIgnore({
  remoteNode,
  onSuccess,
}: {
  remoteNode: string;
  onSuccess: () => void;
}) {
  const client = useClient();
  const { ts } = useI18n();
  const { showToast } = useSimpleToast();
  const { showError } = useErrorModal();
  const [isIgnoring, setIsIgnoring] = useState(false);

  // Reports whether a .gitignore ignores the file or folder at path, as the
  // server reads them by the rules of Git.
  const isIgnored = async (path: string): Promise<boolean> => {
    const slash = path.lastIndexOf('/');
    const list = await client.GET('/files', {
      params: {
        query: { remoteNode, path: path.slice(0, Math.max(slash, 0)) },
      },
    });
    if (list.error) throw new Error(list.error.message);
    const name = path.slice(slash + 1);
    return list.data.entries.some(
      (entry) => entry.name === name && entry.ignored
    );
  };

  // Reports whether line was added, false when path is ignored already.
  const addLine = async (path: string, line: string): Promise<boolean> => {
    if (await isIgnored(path)) return false;
    const query = { remoteNode, path: GITIGNORE_PATH };
    for (let attempt = 0; attempt < IGNORE_ATTEMPTS; attempt++) {
      const read = await client.GET('/files/content', { params: { query } });
      let content = '';
      let hash: string | undefined;
      if (read.data) {
        if (read.data.content === undefined) {
          throw new Error(
            ts(
              'The .gitignore is over 1 MiB or is not UTF-8 text. Add the line to it in the repository.'
            )
          );
        }
        content = read.data.content;
        hash = read.data.hash;
      } else if (read.response.status !== 404) {
        throw new Error(read.error?.message);
      }
      const write = await client.PUT('/files/content', {
        params: { query },
        body: { content: appendIgnoreLine(content, line), hash },
      });
      if (!write.error) return true;
      if (write.response.status !== 409) throw new Error(write.error.message);
    }
    throw new Error(
      ts('Someone else kept changing the .gitignore. Try again.')
    );
  };

  const handleIgnore = async (path: string, line: string) => {
    setIsIgnoring(true);
    try {
      if (await addLine(path, line)) {
        showToast(ts('Added {line} to .gitignore', { line }));
      } else {
        // The page changes in no other way, so the note says why.
        showToast(ts('{path} is ignored already', { path }), {
          variant: 'info',
        });
      }
      onSuccess();
    } catch (err) {
      showError(
        err instanceof Error ? err.message : String(err),
        undefined,
        ts('Could not add {line} to .gitignore', { line })
      );
    } finally {
      setIsIgnoring(false);
    }
  };

  return { isIgnoring, handleIgnore };
}
