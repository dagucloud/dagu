// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  ChevronDown,
  FilePlus2,
  FolderOpen,
  Github,
  Plus,
  Upload,
} from 'lucide-react';
import React, { useEffect, useRef, useState } from 'react';
import type { components } from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu';
import { useI18n } from '@/i18n/I18nProvider';
import { droppedSource, pickedSource, type LoadSource } from './importSources';
import { ImportDialog } from './ImportDialog';

type Source = LoadSource | 'github';

/** The page accepts drops only while it can add a skill. */
export function AddSkill({
  onCreate,
  remoteNode,
  namespace,
  onImported,
  disabled,
  existing,
}: {
  existing: components['schemas']['SkillSummary'][];
  onCreate: () => void;
  remoteNode: string;
  namespace: string;
  onImported: (names: string[]) => void;
  disabled: boolean;
}): React.ReactElement {
  const { ts } = useI18n();
  const folder = useRef<HTMLInputElement>(null);
  const file = useRef<HTMLInputElement>(null);
  const [source, setSource] = useState<Source>();
  const [dragging, setDragging] = useState(false);

  useEffect(() => {
    const blocked = disabled || !!source;
    const over = (event: DragEvent) => {
      if (!event.dataTransfer?.types.includes('Files')) return;
      event.preventDefault();
      event.dataTransfer.dropEffect = blocked ? 'none' : 'copy';
      if (blocked) return;
      setDragging(true);
    };
    const leave = (event: DragEvent) => {
      if (!event.relatedTarget) setDragging(false);
    };
    const drop = (event: DragEvent) => {
      setDragging(false);
      if (!event.dataTransfer?.types.includes('Files')) return;
      event.preventDefault();
      if (blocked) return;
      const load = droppedSource(event.dataTransfer);
      setSource(() => load);
    };
    document.addEventListener('dragover', over);
    document.addEventListener('dragleave', leave);
    document.addEventListener('drop', drop);
    return () => {
      document.removeEventListener('dragover', over);
      document.removeEventListener('dragleave', leave);
      document.removeEventListener('drop', drop);
    };
  }, [disabled, source]);

  function pick(event: React.ChangeEvent<HTMLInputElement>) {
    const files = Array.from(event.currentTarget.files ?? []);
    event.currentTarget.value = '';
    if (files.length) setSource(() => async () => pickedSource(files));
  }

  return (
    <>
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button size="sm" variant="primary" disabled={disabled}>
            <Plus />
            {ts('Add skill')}
            <ChevronDown />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent
          align="end"
          className="[&_[role=menuitem]]:gap-2 [&_svg]:size-4"
        >
          <DropdownMenuItem onSelect={() => folder.current?.click()}>
            <FolderOpen />
            {ts('Choose folder…')}
          </DropdownMenuItem>
          <DropdownMenuItem onSelect={() => file.current?.click()}>
            <Upload />
            {ts('Choose SKILL.md or ZIP…')}
          </DropdownMenuItem>
          <DropdownMenuItem onSelect={() => setSource('github')}>
            <Github />
            {ts('Import from GitHub')}
          </DropdownMenuItem>
          <DropdownMenuSeparator />
          <DropdownMenuItem onSelect={onCreate}>
            <FilePlus2 />
            {ts('Create from scratch')}
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
      <input
        hidden
        ref={folder}
        type="file"
        multiple
        {...{ webkitdirectory: '' }}
        onChange={pick}
        aria-label={ts('Choose folder…')}
      />
      <input
        hidden
        ref={file}
        type="file"
        accept=".md,.zip"
        onChange={pick}
        aria-label={ts('Choose SKILL.md or ZIP…')}
      />
      {dragging && !source && !disabled && (
        <div
          role="status"
          className="pointer-events-none fixed inset-3 z-50 grid place-items-center rounded-xl border-2 border-dashed border-primary bg-background/95 text-foreground"
        >
          <div className="flex items-center gap-2 font-medium">
            <Upload className="size-5" />
            {ts('Drop a folder, SKILL.md or ZIP to review')}
          </div>
        </div>
      )}
      {source && (
        <ImportDialog
          source={source}
          existing={existing}
          namespace={namespace}
          remoteNode={remoteNode}
          onImported={onImported}
          onClose={() => setSource(undefined)}
        />
      )}
    </>
  );
}
