// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { X } from 'lucide-react';
import { useId, useMemo, useState, type ReactElement } from 'react';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import { RefusedBadge } from '@/pages/skills/SkillIssues';
import type { ValidationIssue } from '../../../contracts';
import { stepFieldShared } from '../../../doc';
import {
  readStepSkills,
  SKILLS_PROPERTY,
  type SkillChoice,
} from '../../../tools/skills';
import {
  useSkillChoices,
  type SkillChoicesState,
} from '../../../tools/useSkillChoices';
import { FieldIssues } from '../../FieldIssues';
import { issuesUnder } from '../../issues';
import { SearchPicker, WaitingTrigger } from '../../SearchPicker';
import type { SectionProps } from '../../types';

const FIELD_PATH = `with.${SKILLS_PROPERTY}`;

export interface SkillsSectionProps
  extends Pick<SectionProps, 'step' | 'readOnly' | 'onEdit' | 'fieldIssues'> {
  /** The text of the DAG, whose YAML nodes tell what the form can edit. */
  docText?: string;
}

/** An entry of `with.skills`: its name, its description and a remove button. */
function SkillEntry({
  index,
  name,
  choices,
  locked,
  issues,
  remove,
}: {
  index: number;
  name: string;
  choices: SkillChoicesState;
  locked: boolean;
  issues: ValidationIssue[];
  remove(): void;
}): ReactElement {
  const { ts } = useI18n();
  const choice =
    choices.state === 'ready'
      ? choices.skills.find((skill) => skill.name === name)
      : undefined;
  // A partial list cannot tell that the project lacks a skill.
  const missing =
    choices.state === 'ready' && !choices.truncated && choice === undefined;
  return (
    <li
      className="space-y-0.5 rounded-md border border-border p-2"
      data-field-path={`${FIELD_PATH}[${index}]`}
    >
      <div className="flex items-center gap-2">
        <span className="min-w-0 flex-1 truncate font-mono text-xs font-medium text-foreground">
          {name}
        </span>
        {choice && !choice.usable && <RefusedBadge />}
        {!locked && (
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label={ts('Remove {key}', { key: name })}
            onClick={remove}
          >
            <X />
          </Button>
        )}
      </div>
      {choice?.description ? (
        <p className="whitespace-normal break-words text-xs text-muted-foreground">
          {choice.description}
        </p>
      ) : null}
      {choice && !choice.usable && (
        <p className="whitespace-normal break-words text-xs text-destructive">
          {choice.reason}
        </p>
      )}
      {missing && (
        <p className="text-xs text-warning">
          <I18nText
            text="This project has no skill named {name}."
            values={{ name }}
          />
        </p>
      )}
      <FieldIssues issues={issues} />
    </li>
  );
}

/** A text field that adds the skill it names, for a list that is not whole. */
function NameField({
  named,
  onAdd,
}: {
  named: string[];
  onAdd(name: string): void;
}): ReactElement {
  const { ts } = useI18n();
  const [text, setText] = useState('');
  const name = text.trim();
  const addable = name !== '' && !named.includes(name);
  const add = () => {
    if (!addable) return;
    onAdd(name);
    setText('');
  };
  return (
    <div className="flex items-center gap-1">
      <Input
        className="h-7 flex-1 px-2 text-xs"
        aria-label={ts('Skill name')}
        placeholder={ts('Skill name')}
        value={text}
        onChange={(event) => setText(event.target.value)}
        onKeyDown={(event) => {
          if (event.key === 'Enter' && !event.nativeEvent.isComposing) {
            event.preventDefault();
            add();
          }
        }}
      />
      <Button
        type="button"
        variant="outline"
        className="h-7 px-2 text-xs"
        disabled={!addable}
        onClick={add}
      >
        {ts('Add')}
      </Button>
    </div>
  );
}

/**
 * The control that adds a skill: a picker of the project's skills that the
 * step does not name yet, where a skill with an error shows its reason and
 * cannot be picked. A list that holds part of the skills adds a text field,
 * and a list that cannot be read is a text field alone.
 */
function AddSkill({
  choices,
  named,
  onAdd,
}: {
  choices: SkillChoicesState;
  named: string[];
  onAdd(name: string): void;
}): ReactElement {
  const { ts } = useI18n();
  const id = useId();
  const placeholder = ts('Add a skill');
  if (choices.state === 'loading') {
    return (
      <WaitingTrigger id={id} labelId={id} value="" waiting={placeholder} />
    );
  }
  if (choices.state === 'failed') {
    return (
      <div className="space-y-1">
        <p className="text-xs text-muted-foreground">
          <I18nText text="Couldn't load the skills" />
        </p>
        <NameField named={named} onAdd={onAdd} />
      </div>
    );
  }
  const offered = choices.skills.filter((skill) => !named.includes(skill.name));
  return (
    <div className="space-y-1">
      <SearchPicker<SkillChoice>
        id={id}
        label={{ text: placeholder }}
        value={
          <span className="truncate text-muted-foreground">{placeholder}</span>
        }
        disabled={false}
        searchLabel={ts('Search skills')}
        listLabel={ts('Skills')}
        search={(query) => {
          const needle = query.trim().toLowerCase();
          return offered.filter(
            (skill) =>
              skill.name.includes(needle) ||
              skill.description.toLowerCase().includes(needle)
          );
        }}
        rowKey={(skill) => skill.name}
        renderRow={(skill) => (
          <span className="min-w-0 flex-1 space-y-0.5">
            <span className="flex items-center gap-2">
              <span className="min-w-0 flex-1 truncate font-mono text-foreground">
                {skill.name}
              </span>
              {!skill.usable && <RefusedBadge />}
            </span>
            {skill.usable ? (
              skill.description && (
                <span className="block truncate text-muted-foreground">
                  {skill.description}
                </span>
              )
            ) : (
              <span className="block whitespace-normal break-words text-destructive">
                {skill.reason}
              </span>
            )}
          </span>
        )}
        isCurrent={() => false}
        isDisabled={(skill) => !skill.usable}
        onPick={(skill) => onAdd(skill.name)}
        rowClassName="py-1"
        noMatch={<I18nText text="No matching skills" />}
      />
      {choices.truncated && (
        <>
          <p className="text-xs text-muted-foreground">
            <I18nText
              text="Only the first {count} skills are listed."
              values={{ count: choices.skills.length }}
            />
          </p>
          <NameField named={named} onAdd={onAdd} />
        </>
      )}
    </div>
  );
}

/**
 * The skills of an AI step (Spec 090 UI contract): an entry for each name
 * of `with.skills`, with the description of the skill, and a control that
 * adds one of the skills that `GET /skills` lists for the project of the
 * page. A name that the list lacks is flagged. A list that shares YAML
 * nodes, or that holds more than names, is edited in YAML.
 */
export function SkillsSection({
  step,
  readOnly,
  onEdit,
  fieldIssues,
  docText,
}: SkillsSectionProps): ReactElement {
  const choices = useSkillChoices();
  const names = readStepSkills(step.value.with);
  const shared = useMemo(
    () =>
      docText !== undefined &&
      stepFieldShared(docText, step.key, ['with', SKILLS_PROPERTY]),
    [docText, step.key]
  );
  const locked = readOnly || shared;
  const write = (path: (string | number)[], value: unknown) =>
    onEdit({
      kind: 'setStepField',
      step: step.key,
      path: ['with', SKILLS_PROPERTY, ...path],
      value,
    });

  return (
    <div className="space-y-1" data-field-path={FIELD_PATH}>
      {names === null ? (
        <p className="text-xs text-muted-foreground">
          <I18nText text="Edit this in YAML" />
        </p>
      ) : (
        <>
          {shared && (
            <p className="text-xs text-muted-foreground">
              <I18nText text="These skills share YAML through an anchor or alias. Edit them in YAML." />
            </p>
          )}
          {names.length > 0 && (
            <ul className="space-y-1">
              {names.map((name, index) => (
                <SkillEntry
                  key={index}
                  index={index}
                  name={name}
                  choices={choices}
                  locked={locked}
                  issues={issuesUnder(fieldIssues, `${FIELD_PATH}[${index}]`)}
                  remove={() =>
                    // The last name takes the key with it.
                    names.length === 1
                      ? write([], undefined)
                      : write([index], undefined)
                  }
                />
              ))}
            </ul>
          )}
          {!locked && (
            <AddSkill
              choices={choices}
              named={names}
              onAdd={(name) => write([names.length], name)}
            />
          )}
        </>
      )}
      <FieldIssues
        issues={
          names === null
            ? issuesUnder(fieldIssues, FIELD_PATH)
            : fieldIssues[FIELD_PATH]
        }
      />
    </div>
  );
}
