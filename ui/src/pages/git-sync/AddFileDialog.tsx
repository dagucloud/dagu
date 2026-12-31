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
import { Spinner } from '@/components/ui/spinner';
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { getQueryErrorMessage } from '@/lib/queryErrors';

/**
 * Adds an empty file to the DAG directory, with the folders above it that
 * are missing. A file that exists at the path stays as it is.
 */
export function AddFileDialog({
  folder,
  remoteNode,
  onAdded,
  onClose,
}: {
  /** The folder that the path starts in. */
  folder: string;
  remoteNode: string;
  onAdded: (path: string) => void;
  onClose: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const [text, setText] = React.useState(folder ? `${folder}/` : '');
  const [busy, setBusy] = React.useState(false);
  const [failure, setFailure] = React.useState<string | null>(null);
  const path = text.trim();
  const ready = path !== '' && !path.endsWith('/') && !busy;

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    if (!ready) return;
    setBusy(true);
    setFailure(null);
    try {
      const { data, error, response } = await client.PUT('/files/content', {
        params: { query: { remoteNode, path } },
        body: { content: '' },
      });
      if (response.status === 409) {
        setFailure(ts('{path} already exists.', { path }));
      } else if (!data) {
        setFailure(getQueryErrorMessage(error, ts('The file was not saved.')));
      } else {
        onAdded(path);
      }
    } catch (error) {
      setFailure(getQueryErrorMessage(error, ts('The file was not saved.')));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog open onOpenChange={(open) => !open && !busy && onClose()}>
      <DialogContent className="sm:max-w-[480px]">
        <form onSubmit={(event) => void submit(event)}>
          <DialogHeader>
            <DialogTitle>{ts('Add file')}</DialogTitle>
            <DialogDescription>
              {ts(
                'A path in the DAG directory, such as scripts/load.sh. The file starts empty, and missing folders are made.'
              )}
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-1 py-4">
            <Label htmlFor="add-file-path">{ts('Path')}</Label>
            <Input
              id="add-file-path"
              value={text}
              autoFocus
              autoComplete="off"
              spellCheck={false}
              disabled={busy}
              className="font-mono"
              aria-invalid={!!failure}
              aria-describedby={failure ? 'add-file-failure' : undefined}
              onChange={(event) => {
                setText(event.target.value);
                setFailure(null);
              }}
            />
            {failure && (
              <p
                id="add-file-failure"
                role="alert"
                className="text-xs text-destructive"
              >
                {failure}
              </p>
            )}
          </div>
          <DialogFooter>
            <Button
              type="button"
              variant="ghost"
              disabled={busy}
              onClick={onClose}
            >
              {ts('Cancel')}
            </Button>
            <Button type="submit" variant="primary" disabled={!ready}>
              {busy && <Spinner />}
              {ts('Add')}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
