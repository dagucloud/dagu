// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { FileText, X } from 'lucide-react';
import React from 'react';
import { IconButton } from '@/components/ui/icon-button';
import { useCanWrite } from '@/contexts/AuthContext';
import { FileEditor } from '@/features/files/FileEditor';
import { useQuery } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import type { SyncRow } from './SyncItemList';
import {
  isHere,
  SyncItemPanel,
  type PanelView,
  type SyncItemActions,
} from './SyncItemPanel';

/**
 * The open file in the editor and, while Git sync tracks it, what Git sync
 * knows of it. A status that starts or stops listing the file leaves the
 * editor and its draft in place.
 */
export function FilePanel({
  path,
  row,
  remoteNode,
  actions,
  refreshKey,
  defaultView = 'diff',
  keeps,
  onClose,
}: {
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
}): React.ReactElement {
  const { ts } = useI18n();
  const here = !row || isHere(row);
  // Git sync takes every YAML file for a DAG. The file, as the editor reads
  // it, says whether Dagu loads it as one; every other file is edited here.
  // A failed read leaves the difference.
  const canEdit = useCanWrite();
  const { data: file } = useQuery(
    '/files/content',
    canEdit && here && row?.kind === 'dag'
      ? { params: { query: { remoteNode, path } } }
      : null,
    { onError: () => undefined }
  );
  const editable =
    here && (!row || row.kind === 'file' || (file !== undefined && !file.dag));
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
