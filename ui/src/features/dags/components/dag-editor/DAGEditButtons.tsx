// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * DAGEditButtons component provides icon buttons for renaming and deleting a DAG.
 *
 * @module features/dags/components/dag-editor
 */
import { useCanWrite } from '@/contexts/AuthContext';
import { Button } from '@/components/ui/button';
import ConfirmModal from '@/components/ui/confirm-dialog';
import { useErrorModal } from '@/components/ui/error-modal';
import { PencilLine, Trash2 } from 'lucide-react';
import React from 'react';
import { useNavigate } from 'react-router-dom';
import { useSWRConfig } from 'swr';
import { DAGNameInputModal } from '../../../../components/DAGNameInputModal';
import { useRequestNamespace } from '../../../../contexts/NamespaceContext';
import { useRemoteNode } from '../../../../contexts/RemoteNodeContext';
import type { operations } from '@/api/v1/schema';
import { buildDAGPageURL } from '@/features/dag-runs/lib/dagRunUrls';
import { useWorkflowOverlay } from '@/features/peek/WorkflowOverlay';
import { useSettingsLeaveGuard } from '@/features/workflow-workspace/settings/useSettingsLeaveGuard';
import { useClient } from '../../../../hooks/api';
import { I18nText } from '@/i18n/I18nText';
import { I18nProps } from '@/i18n/I18nProps';
import { useI18n } from '@/i18n/I18nProvider';

/**
 * Props for the DAGEditButtons component
 */
type Props = {
  /** DAG file name */
  fileName: string;
};

/** Rename and Delete of a DAG file, for any trigger (buttons or a menu). */
export interface DAGEditActions {
  /** The user may rename and delete the DAG in its namespace. */
  canWrite: boolean;
  openRename(): void;
  openDelete(): void;
  /** The rename and delete dialogs; render them once next to the triggers. */
  dialogs: React.ReactNode;
}

type DAGList =
  operations['listDAGs']['responses']['200']['content']['application/json'];

type DAGListInit = {
  params?: { query?: operations['listDAGs']['parameters']['query'] };
} | null;

/** Matches the cached DAG lists of every filter and page. */
function isDAGListKey(key: unknown): boolean {
  return Array.isArray(key) && key[1] === '/dags';
}

/** Matches those of one namespace of a node, which alone hold its DAGs. */
function isDAGListKeyOf(remoteNode: string, namespace: string) {
  return (key: unknown): boolean => {
    if (!isDAGListKey(key)) return false;
    const [, , init] = key as [string, string, DAGListInit];
    const query = init?.params?.query;
    return (
      query?.remoteNode === remoteNode && (query.namespace ?? '') === namespace
    );
  };
}

function withoutDAG(
  list: DAGList | undefined,
  fileName: string
): DAGList | undefined {
  return (
    list && {
      ...list,
      dags: list.dags.filter((dag) => dag.fileName !== fileName),
    }
  );
}

/**
 * Holds the rename and delete dialogs of a DAG and the requests that they
 * send. Both leave the page of the DAG, so a page with unsaved edits asks
 * before the request. After a rename the page shows the renamed DAG. After a
 * delete it shows the page below the workflow, or the DAG list. renameNotice
 * shows in the rename dialog, which mounts it when it opens.
 */
export function useDAGEditActions(
  fileName: string,
  renameNotice?: React.ReactNode
): DAGEditActions {
  const remoteNode = useRemoteNode();
  const namespace = useRequestNamespace();
  const canWrite = useCanWrite();
  const client = useClient();
  const { showError } = useErrorModal();
  const { ts } = useI18n();
  const navigate = useNavigate();
  const overlay = useWorkflowOverlay();
  const { mutate } = useSWRConfig();
  const { guardLeave, confirmDialog } = useSettingsLeaveGuard();
  const [isDeleteModalOpen, setIsDeleteModalOpen] = React.useState(false);
  const [isDeleteLoading, setIsDeleteLoading] = React.useState(false);
  const [isRenameModalOpen, setIsRenameModalOpen] = React.useState(false);
  const [renameError, setRenameError] = React.useState<string | null>(null);
  const [isRenameLoading, setIsRenameLoading] = React.useState(false);

  const openRename = React.useCallback(() => setIsRenameModalOpen(true), []);
  const openDelete = React.useCallback(() => setIsDeleteModalOpen(true), []);

  const handleRenameClose = () => {
    setIsRenameModalOpen(false);
    setRenameError(null);
  };

  // Reports whether the DAG has the new name.
  const rename = async (newFileName: string): Promise<boolean> => {
    setIsRenameLoading(true);
    setRenameError(null);

    try {
      const { error } = await client.POST('/dags/{fileName}/rename', {
        params: {
          path: {
            fileName: fileName,
          },
          query: {
            remoteNode,
          },
        },
        body: {
          newFileName: newFileName,
        },
      });

      if (error) {
        setRenameError(error.message || 'An error occurred');
        setIsRenameLoading(false);
        return false;
      }

      setIsRenameModalOpen(false);
      setIsRenameLoading(false);
      void mutate(isDAGListKey);
      overlay?.rename(newFileName);
      // Back would lead to the old name, which has no page any more.
      navigate(buildDAGPageURL({ fileName: newFileName, remoteNode }), {
        replace: true,
      });
      return true;
    } catch {
      setRenameError('An unexpected error occurred');
      setIsRenameLoading(false);
      return false;
    }
  };

  // Reports whether the DAG is gone.
  const deleteDAG = async (): Promise<boolean> => {
    setIsDeleteLoading(true);
    try {
      const { error } = await client.DELETE('/dags/{fileName}', {
        params: {
          path: {
            fileName: fileName,
          },
          query: {
            remoteNode,
          },
        },
      });
      if (error) {
        showError(
          error.message || ts('Failed to delete DAG'),
          ts('Please try again or check the server connection.')
        );
        return false;
      }

      setIsDeleteModalOpen(false);
      // A cached list would show the deleted DAG until it is read again.
      void mutate(isDAGListKeyOf(remoteNode, namespace), (list?: DAGList) =>
        withoutDAG(list, fileName)
      );
      if (overlay?.isOpen) {
        overlay.close();
      } else {
        navigate(`/dags/?${new URLSearchParams({ remoteNode })}`, {
          replace: true,
        });
      }
      return true;
    } catch {
      showError(
        ts('Failed to delete DAG'),
        ts('Please try again or check the server connection.')
      );
      return false;
    } finally {
      setIsDeleteLoading(false);
    }
  };

  const dialogs = canWrite ? (
    <>
      <I18nProps>
        <ConfirmModal
          title="Delete workflow"
          buttonText="Delete"
          visible={isDeleteModalOpen}
          dismissModal={() => {
            if (!isDeleteLoading) setIsDeleteModalOpen(false);
          }}
          submitDisabled={isDeleteLoading}
          onSubmit={() => {
            if (!isDeleteLoading) guardLeave(deleteDAG);
          }}
        >
          <div className="space-y-2 text-sm">
            <p>
              <I18nText text={'Do you really want to delete this workflow?'} />
            </p>
            <p className="font-mono text-xs">{fileName}</p>
            <p className="text-muted-foreground">
              <I18nText
                text={
                  'The definition file is removed; past run history is kept. This action cannot be undone.'
                }
              />
            </p>
          </div>
        </ConfirmModal>
      </I18nProps>

      <DAGNameInputModal
        isOpen={isRenameModalOpen}
        onClose={handleRenameClose}
        onSubmit={(newFileName) => guardLeave(() => rename(newFileName))}
        mode="rename"
        initialValue={fileName}
        isLoading={isRenameLoading}
        externalError={renameError}
        notice={renameNotice}
      />
      {confirmDialog}
    </>
  ) : null;

  return { canWrite, openRename, openDelete, dialogs };
}

/**
 * DAGEditButtons provides icon buttons for renaming and deleting a DAG
 */
function DAGEditButtons({ fileName }: Props) {
  const { ts } = useI18n();
  const { canWrite, openRename, openDelete, dialogs } =
    useDAGEditActions(fileName);

  if (!canWrite) {
    return null;
  }

  return (
    <div className="flex items-center gap-1">
      <Button
        variant="ghost"
        size="icon-sm"
        title={ts('Rename')}
        aria-label={ts('Rename')}
        onClick={openRename}
      >
        <PencilLine className="h-4 w-4" />
      </Button>

      <Button
        variant="ghost"
        size="icon-sm"
        className="text-destructive hover:bg-destructive/10 hover:text-destructive"
        title={ts('Delete')}
        aria-label={ts('Delete')}
        onClick={openDelete}
      >
        <Trash2 className="h-4 w-4" />
      </Button>

      {dialogs}
    </div>
  );
}

export default DAGEditButtons;
