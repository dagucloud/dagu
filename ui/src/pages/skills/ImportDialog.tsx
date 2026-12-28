// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import React, { useEffect, useRef, useState } from 'react';
import type { components } from '@/api/v1/schema';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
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
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { formatBytes } from '@/lib/formatBytes';
import { importSkill } from './api';
import {
  reviewSkill,
  reviewSource,
  type ImportCandidate,
  type ReviewedSkill,
} from './importReview';
import { githubSource, type LoadSource } from './importSources';
import { SkillIssues } from './SkillIssues';

type Selection = {
  label: string;
  rows: ImportCandidate[];
  suggested: Set<string>;
};

function message(error: unknown) {
  return error instanceof Error
    ? error.message
    : 'Could not read the selection.';
}

export function ImportDialog({
  source,
  existing,
  remoteNode,
  namespace,
  onClose,
  onImported,
}: {
  source: LoadSource | 'github';
  existing: components['schemas']['SkillSummary'][];
  remoteNode: string;
  namespace: string;
  onClose: () => void;
  onImported: (names: string[]) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const [current] = useState(
    () => new Map(existing.map((skill) => [skill.name, skill]))
  );
  const [url, setURL] = useState('');
  const [load, setLoad] = useState<LoadSource | null>(() =>
    source === 'github' ? null : source
  );
  const [selection, setSelection] = useState<Selection>();
  const [picked, setPicked] = useState(new Set<string>());
  const [review, setReview] = useState<Map<string, ReviewedSkill>>();
  const [error, setError] = useState('');
  const [progress, setProgress] = useState('');
  const saving = !!review && !!progress;
  const [partial, setPartial] = useState<string[]>([]);
  const active = useRef<AbortController | null>(null);

  useEffect(() => {
    if (!load) return;
    const controller = new AbortController();
    active.current = controller;
    const { signal } = controller;
    async function open(read: LoadSource) {
      try {
        const source = await read(signal);
        const rows = await reviewSource(source, signal);
        signal.throwIfAborted();
        const suggested = new Set(
          rows
            .filter((row) => !row.issue && !current.has(row.name))
            .map((row) => row.name)
        );
        setSelection({ label: source.label, rows, suggested });
        setPicked(suggested);
      } catch (error) {
        if (!signal.aborted) setError(message(error));
      }
    }
    void open(load);
    return () => controller.abort();
  }, [load, current]);

  const loading = !!load && !selection && !error;
  const selected =
    selection?.rows.filter((row) => !row.issue && picked.has(row.name)) ?? [];
  const rows = review ? selected : (selection?.rows ?? []);
  const finished = partial.length > 0;
  const replacing = selected.some((row) => current.has(row.name));
  const removed =
    review && [...review.values()].some((plan) => plan.removed.length);
  const githubForm = source === 'github' && !selection;
  const closeOnly = finished || (!githubForm && !selection && !!error);

  function choose(names: Set<string>) {
    setPicked(names);
    setError('');
  }

  async function submit() {
    const signal = active.current?.signal;
    if (!signal || !selected.length || progress) return;
    const prepared = new Map<string, ReviewedSkill>();
    const imported: string[] = [];
    setError('');
    for (const row of selected) {
      const name = row.name;
      setProgress(
        review
          ? ts('Importing {name}…', { name })
          : ts('Checking {name}…', { name })
      );
      try {
        signal.throwIfAborted();
        if (review) {
          await importSkill(client, review.get(name)!.payload, false, signal);
          imported.push(name);
        } else {
          prepared.set(
            name,
            await reviewSkill(
              client,
              remoteNode,
              row,
              current.get(name)?.hash,
              signal
            )
          );
        }
      } catch (error) {
        if (signal.aborted) return;
        setProgress('');
        setError(name + ' — ' + ts(message(error)));
        setPartial(imported);
        onImported(imported);
        return;
      }
    }
    if (signal.aborted) return;
    if (review) {
      onImported(imported);
      onClose();
    } else {
      setReview(prepared);
      setProgress('');
    }
  }

  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open && !saving) onClose();
      }}
    >
      <DialogContent
        hideCloseButton={saving}
        className="flex max-h-[90dvh] w-[calc(100%-1.5rem)] max-w-xl flex-col rounded-xl p-5"
      >
        <DialogHeader className="min-w-0 pr-6 text-left">
          <DialogTitle>
            {review
              ? ts('Review changes')
              : githubForm
                ? ts('Import from GitHub')
                : ts('Import skills')}
          </DialogTitle>
          <DialogDescription className="break-words">
            {[
              selection?.label ??
                (githubForm
                  ? ts(
                      'Your browser downloads a snapshot directly from GitHub.'
                    )
                  : ts('Choose the skills to import.')),
              namespace,
              remoteNode !== 'local' && remoteNode,
            ]
              .filter(Boolean)
              .join(' · ')}
          </DialogDescription>
        </DialogHeader>
        {githubForm && (
          <form
            id="github-source"
            className="space-y-2"
            onSubmit={(event) => {
              event.preventDefault();
              if (loading || !url.trim()) return;
              setError('');
              setLoad(() => (signal: AbortSignal) => githubSource(url, signal));
            }}
          >
            <Label htmlFor="github-url">
              {ts('Public repository or folder URL')}
            </Label>
            <Input
              type="url"
              id="github-url"
              placeholder="https://github.com/owner/repo/tree/main/skills"
              autoFocus
              autoComplete="off"
              spellCheck={false}
              value={url}
              disabled={loading}
              onChange={(event) => setURL(event.target.value)}
            />
          </form>
        )}
        {selection && !review && selection.suggested.size > 1 && (
          <div className="flex items-center justify-between text-xs text-muted-foreground">
            {ts('Selected ({count})', { count: selected.length })}
            <Button
              variant="link"
              size="xs"
              disabled={!!progress}
              onClick={() =>
                choose(picked.size ? new Set() : selection.suggested)
              }
            >
              {picked.size ? ts('Clear selection') : ts('Select new skills')}
            </Button>
          </div>
        )}
        {selection && !finished && (
          <div className="min-h-0 overflow-y-auto rounded-md border divide-y">
            {rows.map((row) => (
              <ImportRow
                key={row.path + '\0' + row.name}
                row={row}
                plan={review?.get(row.name)}
                replace={current.has(row.name)}
                checked={!row.issue && picked.has(row.name)}
                disabled={!!row.issue || !!progress}
                onChange={(on) => {
                  const next = new Set(picked);
                  if (on) next.add(row.name);
                  else next.delete(row.name);
                  choose(next);
                }}
              />
            ))}
          </div>
        )}
        {removed && !finished && (
          <p className="text-xs text-warning">
            {ts('Replacement deletes files missing from the import.')}
          </p>
        )}
        {finished && (
          <p className="break-words text-sm">
            {ts('Already imported')} · {partial.join(', ')}
          </p>
        )}
        {(loading || progress) && (
          <p role="status" className="text-sm text-muted-foreground">
            {progress || ts('Loading…')}
          </p>
        )}
        {error && (
          <p
            role="alert"
            className="max-h-32 overflow-y-auto whitespace-pre-wrap break-words text-sm text-destructive"
          >
            {ts(error)}
          </p>
        )}
        <DialogFooter>
          {review && !finished && (
            <Button
              variant="ghost"
              disabled={saving}
              onClick={() => {
                setReview(undefined);
                setError('');
              }}
            >
              {ts('Back')}
            </Button>
          )}
          <Button variant="ghost" disabled={saving} onClick={onClose}>
            {closeOnly ? ts('Close') : ts('Cancel')}
          </Button>
          {githubForm && (
            <Button
              form="github-source"
              type="submit"
              variant="primary"
              disabled={loading || !url.trim()}
            >
              {ts('Find skills')}
            </Button>
          )}
          {selection && !finished && (
            <Button
              variant={review && replacing ? 'destructive' : 'primary'}
              disabled={!selected.length || !!progress}
              onClick={() => void submit()}
            >
              {review
                ? ts('Import ({count})', { count: selected.length })
                : ts('Review changes')}
            </Button>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function ImportRow({
  row,
  plan,
  replace,
  checked,
  disabled,
  onChange,
}: {
  row: ImportCandidate;
  plan?: ReviewedSkill;
  replace: boolean;
  checked: boolean;
  disabled: boolean;
  onChange: (on: boolean) => void;
}) {
  const { ts } = useI18n();
  const id = React.useId();
  const [expanded, setExpanded] = useState(false);
  const skipped = ts('Skipped') + ' (' + row.skipped.length + ')';
  const title =
    replace && !row.issue
      ? ts('Replace {path}', { path: row.name })
      : row.name || row.path;
  return (
    <div className="flex items-start gap-2.5 p-3 text-sm [overflow-wrap:anywhere]">
      {!plan && (
        <Checkbox
          className="mt-0.5"
          id={id}
          checked={checked}
          disabled={disabled}
          onCheckedChange={(value) => onChange(value === true)}
        />
      )}
      <div className="min-w-0 flex-1 space-y-1">
        {plan ? (
          <p className="font-medium">{title}</p>
        ) : (
          <Label htmlFor={id}>{title}</Label>
        )}
        {row.issue ? (
          <p className="text-xs text-destructive">
            {row.name ? row.path + ' — ' + ts(row.issue) : ts(row.issue)}
          </p>
        ) : (
          <>
            <p className="line-clamp-2 text-xs text-muted-foreground">
              {row.description}
            </p>
            <details
              className="text-xs"
              onToggle={(event) => setExpanded(event.currentTarget.open)}
            >
              <summary className="cursor-pointer text-muted-foreground hover:text-foreground">
                {ts('Files')} ({row.files.length}) ·{' '}
                {formatBytes(
                  row.files.reduce((n, f) => n + f.size, 0),
                  0
                )}
                {!!row.skipped.length && ' · ' + skipped}
              </summary>
              {expanded && (
                <>
                  <ul className="my-2 font-mono">
                    {row.files.map((file) => (
                      <li key={file.path}>
                        {plan?.changed.has(file.path)
                          ? ts('Replace {path}', { path: file.path })
                          : file.path}
                      </li>
                    ))}
                  </ul>
                  {!!row.skipped.length && (
                    <div className="mb-2 text-muted-foreground">
                      {skipped}
                      <pre className="max-h-32 overflow-auto whitespace-pre-wrap">
                        {row.skipped.join('\n')}
                      </pre>
                    </div>
                  )}
                  <pre className="max-h-56 overflow-auto whitespace-pre-wrap rounded bg-muted p-2">
                    {row.instructions}
                  </pre>
                </>
              )}
            </details>
          </>
        )}
        {plan && (
          <>
            <SkillIssues issues={plan.warnings} />
            {!!plan.removed.length && (
              <ul className="text-xs text-destructive">
                {plan.removed.map((path) => (
                  <li key={path}>{ts('Delete {path}', { path })}</li>
                ))}
              </ul>
            )}
          </>
        )}
      </div>
    </div>
  );
}
