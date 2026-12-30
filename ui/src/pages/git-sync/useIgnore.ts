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
 * it when there is none. Each save sends the hash of the text it read, so a
 * save of someone else in between is read again and kept.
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

  // Reports whether line was added, false when it is the last rule already.
  const addLine = async (line: string): Promise<boolean> => {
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
      const next = appendIgnoreLine(content, line);
      if (next === content) return false;
      const write = await client.PUT('/files/content', {
        params: { query },
        body: { content: next, hash },
      });
      if (!write.error) return true;
      if (write.response.status !== 409) throw new Error(write.error.message);
    }
    throw new Error(
      ts('Someone else kept changing the .gitignore. Try again.')
    );
  };

  const handleIgnore = async (line: string) => {
    setIsIgnoring(true);
    try {
      if (await addLine(line)) {
        showToast(ts('Added {line} to .gitignore', { line }));
      } else {
        // The page changes in no other way, so the note says why.
        showToast(
          ts('{line} is the last rule of .gitignore already', { line }),
          {
            variant: 'info',
          }
        );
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
