// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import React, { useCallback, useId, useRef, useState } from 'react';
import { Input } from '@/components/ui/input';
import ConfirmModal from '@/components/ui/confirm-dialog';
import { Folders, Plus, Trash2 } from 'lucide-react';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select';
import type { components } from '@/api/v1/schema';
import { cn } from '@/lib/utils';
import {
  sanitizeWorkspaceName,
  sanitizeWorkspaceSelection,
  WorkspaceKind,
  type WorkspaceSelection,
} from '@/lib/workspace';
import { useI18n } from '@/i18n/I18nProvider';

type WorkspaceResponse = components['schemas']['WorkspaceResponse'];

const ALL_VALUE = '__all__';
const DEFAULT_VALUE = '__default__';
const NEW_VALUE = '__new__';
const WORKSPACE_VALUE_PREFIX = 'workspace:';

interface Props {
  workspaces: WorkspaceResponse[];
  workspaceSelection: WorkspaceSelection;
  onSelectWorkspace: (selection: WorkspaceSelection) => void;
  /** Rejects with the reason shown to the user when the create fails. */
  onCreate: (name: string) => Promise<void>;
  /** Rejects with the reason shown to the user when the delete fails. */
  onDelete: (id: string) => Promise<void>;
  canWrite?: boolean;
  variant?: 'toolbar' | 'sidebar';
  collapsed?: boolean;
}

export function WorkspaceSelector({
  workspaces,
  workspaceSelection,
  onSelectWorkspace,
  onCreate,
  onDelete,
  canWrite = true,
  variant = 'toolbar',
  collapsed = false,
}: Props): React.ReactElement {
  const { t } = useI18n();
  const [isCreating, setIsCreating] = useState(false);
  const [createError, setCreateError] = useState<string | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<string | null>(null);
  const [deleting, setDeleting] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const createErrorId = useId();
  const inputRef = useRef<HTMLInputElement>(null);
  const createStateRef = useRef<'idle' | 'submitted' | 'cancelled'>('idle');
  // Identifies the current create attempt. A request that completes after
  // its input was cancelled or reopened must not change the newer one.
  const createAttemptRef = useRef(0);
  const selection = sanitizeWorkspaceSelection(workspaceSelection);
  const selectedValue =
    selection.kind === WorkspaceKind.workspace && selection.workspace
      ? `${WORKSPACE_VALUE_PREFIX}${selection.workspace}`
      : selection.kind === WorkspaceKind.default
        ? DEFAULT_VALUE
        : ALL_VALUE;

  const failureMessage = useCallback(
    (err: unknown) =>
      err instanceof Error && err.message
        ? err.message
        : t('common.requestFailed'),
    [t]
  );

  const closeCreate = useCallback(() => {
    setIsCreating(false);
    setCreateError(null);
  }, []);

  const openCreate = useCallback(() => {
    createAttemptRef.current += 1;
    createStateRef.current = 'idle';
    setCreateError(null);
    setIsCreating(true);
  }, []);

  const cancelCreate = useCallback(() => {
    createAttemptRef.current += 1;
    createStateRef.current = 'cancelled';
    closeCreate();
  }, [closeCreate]);

  // A failed create keeps the input open with the reason, so the name can be
  // corrected and submitted again.
  const handleCreate = useCallback(async () => {
    if (createStateRef.current !== 'idle') return;
    createStateRef.current = 'submitted';
    const name = sanitizeWorkspaceName(inputRef.current?.value ?? '');
    if (!name) {
      closeCreate();
      return;
    }
    const attempt = ++createAttemptRef.current;
    setCreateError(null);
    try {
      await onCreate(name);
    } catch (err) {
      if (createAttemptRef.current !== attempt) return;
      createStateRef.current = 'idle';
      setCreateError(failureMessage(err));
      inputRef.current?.focus();
      return;
    }
    if (createAttemptRef.current === attempt) closeCreate();
  }, [closeCreate, failureMessage, onCreate]);

  const handleKeyDown = useCallback(
    (e: React.KeyboardEvent) => {
      if (e.key === 'Enter') {
        e.preventDefault();
        void handleCreate();
      }
      if (e.key === 'Escape') {
        e.preventDefault();
        cancelCreate();
      }
    },
    [cancelCreate, handleCreate]
  );

  // Leaving the input after a failure dismisses it rather than sending the
  // same name again.
  const handleBlur = useCallback(() => {
    if (createError) {
      cancelCreate();
      return;
    }
    void handleCreate();
  }, [cancelCreate, createError, handleCreate]);

  const dismissDelete = useCallback(() => {
    if (deleting) return;
    setDeleteTarget(null);
    setDeleteError(null);
  }, [deleting]);

  // A failed delete keeps the dialog open with the reason.
  const handleDelete = useCallback(async () => {
    if (!deleteTarget || deleting) return;
    setDeleting(true);
    setDeleteError(null);
    try {
      await onDelete(deleteTarget);
      setDeleteTarget(null);
    } catch (err) {
      setDeleteError(failureMessage(err));
    } finally {
      setDeleting(false);
    }
  }, [deleteTarget, deleting, failureMessage, onDelete]);

  const selectedWs =
    selection.kind === WorkspaceKind.workspace
      ? workspaces.find((ws) => ws.name === selection.workspace)
      : undefined;
  const selectionLabel =
    selection.kind === WorkspaceKind.workspace
      ? selection.workspace
      : selection.kind === WorkspaceKind.default
        ? t('common.defaultWorkspace')
        : t('common.allWorkspaces');
  const handleSelect = (nextSelection: WorkspaceSelection) => {
    onSelectWorkspace(sanitizeWorkspaceSelection(nextSelection));
  };

  if (isCreating) {
    return (
      <div
        className={cn('flex flex-col gap-1', variant === 'sidebar' && 'px-1')}
      >
        <Input
          ref={inputRef}
          autoFocus
          className={cn(
            'px-2 text-xs',
            variant === 'sidebar' ? 'w-full h-9' : 'w-40'
          )}
          placeholder={t('common.workspaceName')}
          aria-invalid={!!createError}
          aria-describedby={createError ? createErrorId : undefined}
          onChange={() => setCreateError(null)}
          onKeyDown={handleKeyDown}
          onBlur={handleBlur}
        />
        {createError && (
          <p
            id={createErrorId}
            role="alert"
            className="text-xs text-destructive whitespace-normal break-words"
          >
            {createError}
          </p>
        )}
      </div>
    );
  }

  return (
    <>
      <div
        className={cn(
          'flex items-center gap-1',
          variant === 'sidebar' && 'px-1'
        )}
      >
        <Select
          value={selectedValue}
          onValueChange={(v) => {
            if (v === NEW_VALUE) {
              openCreate();
            } else if (v === ALL_VALUE) {
              handleSelect({ kind: WorkspaceKind.all });
            } else if (v === DEFAULT_VALUE) {
              handleSelect({ kind: WorkspaceKind.default });
            } else if (v.startsWith(WORKSPACE_VALUE_PREFIX)) {
              handleSelect({
                kind: WorkspaceKind.workspace,
                workspace: v.slice(WORKSPACE_VALUE_PREFIX.length),
              });
            } else {
              handleSelect({ kind: WorkspaceKind.all });
            }
          }}
        >
          <SelectTrigger
            aria-label={t('common.workspace')}
            className={cn(
              'text-xs',
              variant === 'sidebar'
                ? 'h-9 text-sidebar-foreground rounded-md bg-sidebar-hover border-sidebar-border hover:bg-sidebar-active'
                : 'w-40 py-1',
              collapsed &&
                'w-9 bg-transparent border-transparent hover:bg-sidebar-hover px-2 [&>svg:last-child]:hidden'
            )}
            style={
              variant === 'sidebar'
                ? {
                    transition:
                      'width 280ms cubic-bezier(0.4, 0, 0.2, 1), background-color 150ms ease, border-color 150ms ease, padding 280ms cubic-bezier(0.4, 0, 0.2, 1)',
                    width: collapsed ? '36px' : '100%',
                    paddingLeft: collapsed ? '9px' : '12px',
                    paddingRight: collapsed ? '9px' : '12px',
                  }
                : undefined
            }
            title={collapsed ? selectionLabel : undefined}
          >
            {variant === 'sidebar' ? (
              <div className="flex items-center gap-2 min-w-0">
                <Folders
                  size={18}
                  className="text-sidebar-foreground flex-shrink-0"
                />
                <span
                  className="overflow-hidden whitespace-nowrap min-w-0"
                  style={{
                    transition:
                      'opacity 200ms cubic-bezier(0.4, 0, 0.2, 1), max-width 280ms cubic-bezier(0.4, 0, 0.2, 1)',
                    opacity: collapsed ? 0 : 1,
                    maxWidth: collapsed ? '0px' : '150px',
                  }}
                >
                  <SelectValue placeholder={t('common.selectWorkspace')} />
                </span>
              </div>
            ) : (
              <SelectValue placeholder={t('common.selectWorkspace')} />
            )}
          </SelectTrigger>
          <SelectContent>
            <SelectItem value={ALL_VALUE}>
              {t('common.allWorkspaces')}
            </SelectItem>
            <SelectItem value={DEFAULT_VALUE}>
              {t('common.defaultWorkspace')}
            </SelectItem>
            {workspaces.map((ws) => (
              <SelectItem
                key={ws.id}
                value={`${WORKSPACE_VALUE_PREFIX}${ws.name}`}
              >
                {ws.name}
              </SelectItem>
            ))}
            {canWrite && !collapsed && (
              <SelectItem value={NEW_VALUE}>
                <span className="flex items-center gap-1 text-primary">
                  <Plus size={12} /> {t('common.newWorkspace')}
                </span>
              </SelectItem>
            )}
          </SelectContent>
        </Select>
        {canWrite && !collapsed && selectedWs && (
          <button
            onClick={() => setDeleteTarget(selectedWs.id)}
            className="p-1 text-muted-foreground hover:text-destructive rounded"
            title={t('common.deleteWorkspace')}
          >
            <Trash2 size={14} />
          </button>
        )}
      </div>
      <ConfirmModal
        title={t('common.deleteWorkspace')}
        buttonText={t('common.delete')}
        visible={!!deleteTarget}
        dismissModal={dismissDelete}
        cancelDisabled={deleting}
        submitDisabled={deleting}
        onSubmit={() => void handleDelete()}
      >
        <p className="text-sm">{t('common.deleteWorkspaceConfirm')}</p>
        {deleteError && (
          <p role="alert" className="text-sm text-destructive">
            {deleteError}
          </p>
        )}
      </ConfirmModal>
    </>
  );
}
