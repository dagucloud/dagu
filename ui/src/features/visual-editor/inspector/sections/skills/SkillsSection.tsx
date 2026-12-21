// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { ExternalLink, X } from 'lucide-react';
import { useId, useMemo, useState, type ReactElement } from 'react';
import { Link } from 'react-router-dom';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { useRequestNamespace } from '@/contexts/NamespaceContext';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import { skillsPath } from '@/pages/skills/paths';
import { RefusedBadge } from '@/pages/skills/SkillIssues';
import type { ValidationIssue } from '../../../contracts';
import { stepFieldMerged, stepFieldShared } from '../../../doc';
import {
  MAX_STEP_SKILLS,
  readStepSkills,
  SKILL_NAME_MAX,
  skillNameProblem,
  SKILLS_PROPERTY,
  type SkillChoice,
} from '../../../tools/skills';
import {
  useSkillChoices,
  type SkillChoicesState,
} from '../../../tools/useSkillChoices';
import { FieldIssues } from '../../FieldIssues';
import { issuesUnder } from '../../issues';
import { SearchPicker } from '../../SearchPicker';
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
  // A partial list cannot tell that the namespace lacks a skill.
  const missing =
    choices.state === 'ready' && !choices.truncated && choice === undefined;
  return (
    <li
      className="space-y-0.5 rounded-md border border-border p-2 outline-none focus:ring-2 focus:ring-ring"
      data-field-path={`${FIELD_PATH}[${index}]`}
      data-field-entry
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
            text="This namespace has no skill named {name}."
            values={{ name }}
          />
        </p>
      )}
      <FieldIssues issues={issues} />
    </li>
  );
}

/**
 * A text field that adds the skill it names, for a list that is not whole.
 * It takes a name that follows the name rule of Spec 096 and that the
 * known skills do not mark as refused.
 */
function NameField({
  named,
  known,
  onAdd,
}: {
  named: string[];
  known: SkillChoice[];
  onAdd(name: string): void;
}): ReactElement {
  const { ts } = useI18n();
  const problemId = useId();
  const [text, setText] = useState('');
  const name = text.trim();
  let problem: string | null = null;
  if (name !== '') {
    const rule = skillNameProblem(name);
    const refused = known.find((skill) => skill.name === name && !skill.usable);
    if (rule === 'length') {
      problem = ts('Use at most {max} characters.', { max: SKILL_NAME_MAX });
    } else if (rule === 'charset') {
      problem = ts(
        'Use lower case letters and digits, joined by single hyphens.'
      );
    } else if (refused) {
      problem = refused.reason || ts('Refused');
    }
  }
  const addable = name !== '' && problem === null && !named.includes(name);
  const add = () => {
    if (!addable) return;
    onAdd(name);
    setText('');
  };
  return (
    <div className="space-y-0.5">
      <div className="flex items-center gap-1">
        <Input
          className="h-7 flex-1 px-2 text-xs"
          aria-label={ts('Skill name')}
          aria-invalid={problem !== null || undefined}
          aria-describedby={problem !== null ? problemId : undefined}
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
      {problem !== null && (
        <p
          id={problemId}
          className="whitespace-normal break-words text-xs text-destructive"
        >
          {problem}
        </p>
      )}
    </div>
  );
}

/**
 * The control that adds a skill: a picker of the namespace's skills that the
 * step does not name yet, where a skill with an error shows its reason and
 * cannot be picked. Its trigger stays the same element and can take the
 * focus while the list loads; until a press opens it, nothing is read. A
 * list that holds part of the skills adds a text field, and so does a list
 * that cannot be read.
 */
function AddSkill({
  choices,
  named,
  onWant,
  onAdd,
}: {
  choices: SkillChoicesState;
  named: string[];
  onWant(): void;
  onAdd(name: string): void;
}): ReactElement {
  const { ts } = useI18n();
  const placeholder = ts('Add a skill');
  const ready = choices.state === 'ready';
  const offered = ready
    ? choices.skills.filter((skill) => !named.includes(skill.name))
    : [];
  const want = () => {
    if (choices.state === 'idle') onWant();
  };
  return (
    <div className="space-y-1">
      {/* A press that opens the list asks for it. */}
      <div
        onClickCapture={want}
        onKeyDownCapture={(event) => {
          if (event.key === 'ArrowDown' || event.key === 'ArrowUp') want();
        }}
      >
        <SearchPicker<SkillChoice>
          label={{ text: placeholder }}
          value={
            <span className="truncate text-muted-foreground">
              {placeholder}
            </span>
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
          noMatch={
            <I18nText
              text={
                ready
                  ? 'No matching skills'
                  : choices.state === 'failed'
                    ? "Couldn't load the skills"
                    : 'Loading skills…'
              }
            />
          }
        />
      </div>
      {choices.state === 'failed' && (
        <>
          <p className="text-xs text-muted-foreground">
            <I18nText text="Couldn't load the skills" />
          </p>
          <NameField named={named} known={[]} onAdd={onAdd} />
        </>
      )}
      {ready && choices.truncated && (
        <>
          <p className="text-xs text-muted-foreground">
            <I18nText
              text="Only the first {count} skills are listed."
              values={{ count: choices.skills.length }}
            />
          </p>
          <NameField named={named} known={choices.skills} onAdd={onAdd} />
        </>
      )}
    </div>
  );
}

/**
 * The skills of an AI step (Spec 090 UI contract): an entry for each name
 * of `with.skills`, with the description of the skill, and a control that
 * adds one of the skills that `GET /skills` lists for the namespace of the
 * page, up to the limit of a step. A name that the list lacks is flagged.
 * The list is read only for a form that can add a skill, and for a step
 * with no skill only once the author asks to add one. A list that shares
 * YAML nodes, that a merge key also gives, or that holds more than names
 * is edited in YAML.
 */
export function SkillsSection({
  step,
  readOnly,
  onEdit,
  fieldIssues,
  docText,
}: SkillsSectionProps): ReactElement {
  const { t } = useI18n();
  const namespace = useRequestNamespace();
  const names = readStepSkills(step.value.with);
  const shared = useMemo(() => {
    const path = ['with', SKILLS_PROPERTY];
    return (
      docText !== undefined &&
      (stepFieldShared(docText, step.key, path) ||
        stepFieldMerged(docText, step.key, path))
    );
  }, [docText, step.key]);
  const editable = !readOnly && !shared && names !== null;
  const [wanted, setWanted] = useState(false);
  const choices = useSkillChoices(editable && (names.length > 0 || wanted));
  const full = names !== null && new Set(names).size >= MAX_STEP_SKILLS;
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
          {/* Add comes first: the canvas focuses the first control here. */}
          {editable &&
            (full ? (
              <p className="text-xs text-muted-foreground">
                <I18nText
                  text="A step can use at most {max} skills."
                  values={{ max: MAX_STEP_SKILLS }}
                />
              </p>
            ) : (
              <AddSkill
                choices={choices}
                named={names}
                onWant={() => setWanted(true)}
                onAdd={(name) => write([names.length], name)}
              />
            ))}
          {names.length > 0 && (
            <ul className="space-y-1">
              {names.map((name, index) => (
                <SkillEntry
                  key={index}
                  index={index}
                  name={name}
                  choices={choices}
                  locked={!editable}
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
        </>
      )}
      <FieldIssues
        issues={
          names === null
            ? issuesUnder(fieldIssues, FIELD_PATH)
            : fieldIssues[FIELD_PATH]
        }
      />
      <Link
        to={skillsPath(namespace)}
        target="_blank"
        rel="noreferrer"
        className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground hover:underline"
      >
        {t('navigation.manageSkills')}
        <ExternalLink className="size-3" aria-hidden />
      </Link>
    </div>
  );
}
