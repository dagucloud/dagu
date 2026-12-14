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
import { useClient } from '@/hooks/api';
import { useI18n } from '@/i18n/I18nProvider';
import { writeSkill } from './api';

/** The longest name that the Agent Skills format accepts, in characters. */
const NAME_MAX = 64;

/**
 * The name rule of the Agent Skills format: lower case letters and digits,
 * in groups that single hyphens join. The server checks it too.
 */
const NAME_PATTERN = /^[\p{Ll}\p{Nd}]+(?:-[\p{Ll}\p{Nd}]+)*$/u;

/**
 * The SKILL.md of a new skill. The name is quoted, so that a name such as
 * 123 or true stays a string.
 */
function newSkillText(name: string): string {
  return `---
name: ${JSON.stringify(name)}
description: Say what this skill does and when a step should use it.
---
# Instructions

Write the steps that the model follows.
`;
}

/** Asks for the name of a new skill and creates it. */
export function NewSkillDialog({
  remoteNode,
  existing,
  onClose,
  onConflict,
  onCreated,
}: {
  remoteNode: string;
  existing: ReadonlySet<string>;
  onClose: () => void;
  /** Reads the list again after a create met a skill of the name. */
  onConflict: () => Promise<unknown>;
  onCreated: (name: string) => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const client = useClient();
  const [text, setText] = React.useState('');
  const [busy, setBusy] = React.useState(false);
  const [failure, setFailure] = React.useState<string | null>(null);

  const name = text.trim();
  let problem: string | null = null;
  if ([...name].length > NAME_MAX) {
    problem = ts('Use at most {max} characters.', { max: NAME_MAX });
  } else if (name !== '' && !NAME_PATTERN.test(name)) {
    problem = ts(
      'Use lower case letters and digits, joined by single hyphens.'
    );
  } else if (existing.has(name)) {
    problem = ts('A skill named {name} exists.', { name });
  }
  const canCreate = name !== '' && problem === null && !busy;

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    if (!canCreate) return;
    setBusy(true);
    setFailure(null);
    const outcome = await writeSkill(
      client,
      { name, remoteNode },
      newSkillText(name),
      'create',
      ts('The skill was not created.')
    );
    if (outcome.ok) {
      setBusy(false);
      onCreated(name);
      return;
    }
    // The list shows the skill that won before another attempt.
    if (outcome.kind === 'conflict') await onConflict();
    setBusy(false);
    setFailure(outcome.message);
  };

  return (
    <Dialog open onOpenChange={(open) => !open && !busy && onClose()}>
      <DialogContent className="sm:max-w-[425px]">
        <form onSubmit={(event) => void submit(event)}>
          <DialogHeader>
            <DialogTitle>{ts('New skill')}</DialogTitle>
            <DialogDescription>
              {ts('The name of the skill folder. It cannot change later.')}
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-1 py-4">
            <Label htmlFor="new-skill-name">{ts('Name')}</Label>
            <Input
              id="new-skill-name"
              value={text}
              autoFocus
              autoComplete="off"
              spellCheck={false}
              disabled={busy}
              aria-invalid={problem ? true : undefined}
              className="font-mono"
              onChange={(event) => {
                setText(event.target.value);
                setFailure(null);
              }}
            />
            {(problem || failure) && (
              <p role="alert" className="text-xs text-destructive">
                {problem || failure}
              </p>
            )}
          </div>
          <DialogFooter>
            <Button type="button" variant="ghost" onClick={onClose}>
              {ts('Cancel')}
            </Button>
            <Button type="submit" variant="primary" disabled={!canCreate}>
              {ts('Create')}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
