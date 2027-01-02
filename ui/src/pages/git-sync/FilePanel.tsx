// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { FileText, X } from 'lucide-react';
import React from 'react';
import { HeldContent } from '@/components/HeldContent';
import { IconButton } from '@/components/ui/icon-button';
import { useCanWrite } from '@/contexts/AuthContext';
import { FileEditor } from '@/features/files/FileEditor';
import { useQuery } from '@/hooks/api';
import { useLastReady } from '@/hooks/useLastReady';
import { useI18n } from '@/i18n/I18nProvider';
import type { SyncRow } from './SyncItemList';
import {
  isHere,
  SyncItemPanel,
  type PanelView,
  type SyncItemActions,
} from './SyncItemPanel';

interface FilePanelProps {
  /** The file, relative to the DAG directory, with slashes. */
  path: string;
  /** The item of Git sync at the path, while it tracks one. */
  row?: SyncRow;
  remoteNode: string;
  actions: SyncItemActions;
  /** Changes when the reader asks for fresh data. */
  refreshKey: number;
  /** What a file that Git sync tracks and that can be edited shows first. */
  defaultView?: PanelView;
  /** Whether a move to a URL of the page keeps the file open. */
  keeps: (url: URL) => boolean;
  /** Shows a close button, as in a dialog. */
  onClose?: () => void;
}

/**
 * The open file in the editor and, while Git sync tracks it, what Git sync
 * knows of it. A status that starts or stops listing the file leaves the
 * editor and its draft in place. The file before stays until the one that
 * opens is read.
 */
export function FilePanel(props: FilePanelProps): React.ReactElement {
  const [shownPath, setShownPath] = React.useState(props.path);
  const opening = props.path !== shownPath;
  const read = useFirstRead(opening ? props : null);
  if (opening && read) setShownPath(props.path);
  const shown = useLastReady(props, !opening || read);
  return (
    <HeldContent held={shown.path !== props.path} className="h-full min-h-0">
      <OpenFile key={shown.path} {...shown} />
    </HeldContent>
  );
}

/**
 * Reads what the panel of file shows first, so that the panel finds it in the
 * cache, and returns whether it is read or failed to. Null reads nothing.
 */
function useFirstRead(file: FilePanelProps | null): boolean {
  const canEdit = useCanWrite();
  const { path = '', row, remoteNode = '', defaultView = 'diff' } = file ?? {};
  const edits = !row || defaultView === 'edit';
  const wantsText =
    !!file &&
    canEdit &&
    (!row || isHere(row)) &&
    (!row || row.kind === 'dag' || (row.kind === 'file' && edits));
  const text = useQuery(
    '/files/content',
    wantsText ? { params: { query: { remoteNode, path } } } : null,
    { onError: () => undefined }
  );
  const textRead = !wantsText || !!text.data || !!text.error;
  const wantsDiff =
    !!file && !!row && textRead && !(edits && isEditable(row, text.data));
  const diff = useQuery(
    '/sync/items/{itemId}/diff',
    wantsDiff
      ? { params: { path: { itemId: row.itemId }, query: { remoteNode } } }
      : null,
    { onError: () => undefined }
  );
  return textRead && (!wantsDiff || !!diff.data || !!diff.error);
}

/**
 * Whether the file is edited here. Git sync takes every YAML file for a DAG.
 * The file, as the editor reads it, says whether Dagu loads it as one; every
 * other file is edited here. A failed read leaves the difference.
 */
function isEditable(
  row: SyncRow | undefined,
  file: { dag?: string } | undefined
): boolean {
  if (!row) return true;
  return isHere(row) && (row.kind === 'file' || (!!file && !file.dag));
}

function OpenFile({
  path,
  row,
  remoteNode,
  actions,
  refreshKey,
  defaultView = 'diff',
  keeps,
  onClose,
}: FilePanelProps): React.ReactElement {
  const { ts } = useI18n();
  const canEdit = useCanWrite();
  const { data: file } = useQuery(
    '/files/content',
    canEdit && row?.kind === 'dag' && isHere(row)
      ? { params: { query: { remoteNode, path } } }
      : null,
    { onError: () => undefined }
  );
  const editable = isEditable(row, file);
  const [panelView, setPanelView] = React.useState<PanelView>(defaultView);
  // The editor stays once opened, until the file is left: a look at the
  // difference or a status that finds the file gone keeps its draft. A file
  // that Git sync does not track has no difference to look at.
  const [editorOpen, setEditorOpen] = React.useState(false);
  const wanted = !row || panelView === 'edit';
  if (editable && wanted && !editorOpen) setEditorOpen(true);
  const editing = editorOpen && wanted;

  return (
    <div className="flex h-full min-h-0 flex-col">
      {row ? (
        <SyncItemPanel
          row={row}
          remoteNode={remoteNode}
          actions={actions}
          refreshKey={refreshKey}
          panelView={panelView}
          onPanelViewChange={setPanelView}
          editing={editing}
          offersEdit={editorOpen || editable}
          dag={file?.dag}
          onClose={onClose}
        />
      ) : (
        <header className="flex h-11 shrink-0 items-center gap-2 border-b px-4">
          <FileText
            className="size-4 shrink-0 text-muted-foreground"
            aria-hidden
          />
          <h2
            className="min-w-0 flex-1 truncate font-mono text-sm font-medium"
            title={path}
          >
            {path}
          </h2>
          {onClose && (
            <IconButton icon={X} label={ts('Close')} onClick={onClose} />
          )}
        </header>
      )}
      {editorOpen && (
        <div hidden={!editing} className="min-h-0 flex-1">
          <FileEditor
            path={path}
            onSaved={actions.onFileSaved}
            onDeleted={actions.onFileDeleted}
            keeps={keeps}
          />
        </div>
      )}
    </div>
  );
}
