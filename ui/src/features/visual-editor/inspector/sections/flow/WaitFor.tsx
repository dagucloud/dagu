// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { Plus, X } from 'lucide-react';
import {
  useEffect,
  useMemo,
  useRef,
  useState,
  type ReactElement,
  type ReactNode,
} from 'react';
import { repeatInterval, type Translate } from '@/components/ui/repeat-summary';
import { Button } from '@/components/ui/button';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select';
import { useConfig } from '@/contexts/ConfigContext';
import { withoutBuildOutputs } from '@/features/visual-editor/references';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import { readContinueOn } from '../../../canvas/conditions';
import { loadedStepValue } from '../../../canvas/slotEntries';
import {
  canWait,
  HANDLER_WAIT_SEC,
  INTERNET,
  NO_WAIT,
  ON_WAIT_TIMEOUT,
  WAIT_FOR,
  WAIT_TIMEOUT,
  waitConditions,
  waitKind,
  waitName,
  waitSeconds,
  type WaitKind,
} from '../../../canvas/waitFor';
import type { WaitDefaults } from '../../../contracts';
import { dagValueMerged, readSchedule, stepFieldsInYaml } from '../../../doc';
import { shortestInterval } from '../../../launchers/nextRuns';
import { FieldIssues } from '../../FieldIssues';
import { issuesUnder } from '../../issues';
import { TextField, type TextFieldProps } from '../../TextField';
import type { FieldPath, SectionProps } from '../../types';
import { numberOrText } from './Timing';

const TITLE = 'Wait before each attempt';
const FIELDS = [WAIT_FOR, WAIT_TIMEOUT, ON_WAIT_TIMEOUT] as const;

/** The longest limit that the hint about the schedule offers, in seconds. */
const MAX_SUGGESTED_LIMIT = 3600;

type TextKind = Exclude<WaitKind, 'internet'>;

const LABEL: Record<WaitKind, string> = {
  internet: 'Internet',
  service: 'Service',
  file: 'File or folder',
};

/** Examples of a condition, which the empty field shows. */
const EXAMPLES: Record<TextKind, { first: string; second: string }> = {
  service: { first: 'https://api.github.com', second: 'tcp://db:5432' },
  file: { first: '/Volumes/nas/reports', second: './data.csv' },
};

const PROBLEM: Record<TextKind, string> = {
  service: 'Enter an address that starts with https://, http://, or tcp://.',
  file: 'Enter a path that starts with /, ~/, ./, or ../.',
};

interface FieldEdit {
  path: FieldPath;
  value: unknown;
}

export interface WaitForProps extends SectionProps {
  /** The text of the DAG, whose YAML nodes tell what the form can edit. */
  docText?: string;
  /** The fields of `defaults` that the step takes when it sets none. */
  waitDefaults?: WaitDefaults;
}

/**
 * What the step waits for before each attempt: the rows of `wait_for`, the
 * longest wait, and what the step does then. Conditions from `defaults` show
 * as text until the step gets its own. An edit never leaves a limit without
 * a condition, or an outcome without a limit, which the server refuses.
 * Fields that YAML nodes share, and a `wait_for` that is no list of texts,
 * are edited in the YAML.
 */
export function WaitFor({
  step,
  readOnly,
  onEdit,
  fieldIssues,
  candidates,
  docText,
  waitDefaults,
}: WaitForProps): ReactElement | null {
  const { ts } = useI18n();
  // The kind of the row that has no text yet.
  const [draft, setDraft] = useState<TextKind | null>(null);
  const draftRow = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (draft) draftRow.current?.querySelector('input')?.focus();
  }, [draft]);
  const shared = useMemo(
    () =>
      docText !== undefined &&
      stepFieldsInYaml(
        docText,
        step.key,
        FIELDS.map((key) => [key])
      ).some((field) => field.shared),
    [docText, step.key]
  );
  const own = useMemo(
    () => loadedStepValue(step, docText) ?? {},
    [step, docText]
  );

  const written = FIELDS.some((key) => own[key] != null);
  const waitable = canWait(own);
  const defaults = waitable ? waitDefaults : undefined;
  const inheritable = waitConditions(defaults?.wait_for) ?? [];
  const inherits = own.wait_for == null && inheritable.length > 0;
  const conditions = waitConditions(own.wait_for);
  const turnedOff = String(own.wait_for ?? '').trim() === NO_WAIT;
  const locked = readOnly || shared;
  if (!written && !inherits && (readOnly || !waitable)) return null;

  const set = (fields: FieldEdit[]) =>
    onEdit({ kind: 'setStepFields', step: step.key, fields });
  const setWaitFor = (value: unknown) => set([{ path: [WAIT_FOR], value }]);
  /** Sets `wait_for`, or removes it, with no limit or outcome of the step. */
  const stopWaiting = (value: typeof NO_WAIT | undefined) =>
    set([
      { path: [WAIT_FOR], value },
      { path: [WAIT_TIMEOUT], value: undefined },
      { path: [ON_WAIT_TIMEOUT], value: undefined },
    ]);

  const title = (
    <div className="text-xs font-medium text-muted-foreground">
      <I18nText text={TITLE} />
    </div>
  );
  if (!conditions) {
    return (
      <div className="space-y-0.5" data-field-path={WAIT_FOR}>
        {title}
        <pre className="max-h-24 overflow-auto rounded bg-muted p-1 text-xs">
          {JSON.stringify(own.wait_for, null, 2)}
        </pre>
        <Hint text={ts('Edit this field in YAML')} />
        <FieldIssues
          issues={FIELDS.flatMap((key) => issuesUnder(fieldIssues, key))}
        />
      </div>
    );
  }

  const isList = Array.isArray(own.wait_for);
  // The issues of a single text show under its field, which the internet lacks.
  const isText =
    !isList && conditions.length === 1 && conditions[0] !== INTERNET;
  const setCondition = (index: number, text: string) => {
    if (isList) {
      set([{ path: [WAIT_FOR, index], value: text }]);
    } else {
      setWaitFor(index === 0 ? text : [...conditions, text]);
    }
  };
  const addCondition = (text: string) => setCondition(conditions.length, text);
  const removeCondition = (index: number) => {
    if (conditions.length === 1) {
      stopWaiting(undefined);
    } else {
      set([{ path: [WAIT_FOR, index], value: undefined }]);
    }
  };

  const rows: { text: string; kind?: WaitKind }[] = conditions.map((text) => ({
    text,
    kind: waitKind(text),
  }));
  if (draft && !locked && !inherits) rows.push({ text: '', kind: draft });

  return (
    <div className="space-y-1" data-field-path={WAIT_FOR}>
      {title}
      {inherits && (
        <Choice
          text={ts('From the DAG defaults: {conditions}', {
            conditions: inheritable
              .map((text) => waitName(ts, text))
              .join(', '),
          })}
        >
          {!locked && (
            <>
              <Button
                type="button"
                variant="outline"
                size="xs"
                onClick={() => setWaitFor(defaults?.wait_for)}
              >
                <I18nText text="Change" />
              </Button>
              <Button
                type="button"
                variant="outline"
                size="xs"
                onClick={() => stopWaiting(NO_WAIT)}
              >
                <I18nText text="Don’t wait" />
              </Button>
            </>
          )}
        </Choice>
      )}
      {turnedOff && !draft && (
        <Choice text={ts('This step does not wait.')}>
          {!locked && inheritable.length > 0 && (
            <Button
              type="button"
              variant="outline"
              size="xs"
              onClick={() => stopWaiting(undefined)}
            >
              <I18nText text="Use the DAG defaults" />
            </Button>
          )}
        </Choice>
      )}
      {rows.map(({ text, kind }, index) => {
        const isDraft = index === conditions.length;
        return (
          <div
            key={index}
            ref={isDraft ? draftRow : undefined}
            className="flex items-start gap-1"
            data-field-path={`${WAIT_FOR}[${index}]`}
          >
            <div className="min-w-0 flex-1">
              {kind === 'internet' ? (
                <div className="flex h-7 items-center text-xs">
                  <I18nText text={LABEL.internet} />
                </div>
              ) : (
                <ConditionField
                  kind={kind}
                  text={text}
                  readOnly={locked}
                  issues={
                    isText && index === 0
                      ? fieldIssues[WAIT_FOR]
                      : fieldIssues[`${WAIT_FOR}[${index}]`]
                  }
                  candidates={withoutBuildOutputs(candidates)}
                  onCommit={(next) => {
                    setCondition(index, next);
                    if (isDraft) setDraft(null);
                  }}
                />
              )}
            </div>
            {!locked && (
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                // Level with the input, below its label.
                className={kind === 'internet' ? undefined : 'mt-[18px]'}
                aria-label={ts('Stop waiting for {name}', {
                  name:
                    isDraft && draft ? ts(LABEL[draft]) : waitName(ts, text),
                })}
                onClick={() =>
                  isDraft ? setDraft(null) : removeCondition(index)
                }
              >
                <X />
              </Button>
            )}
          </div>
        );
      })}
      {!locked && !inherits && waitable && (
        <div role="group" aria-label={ts(TITLE)} className="flex flex-wrap">
          {!conditions.includes(INTERNET) && (
            <AddButton
              label={LABEL.internet}
              onClick={() => addCondition(INTERNET)}
            />
          )}
          {(['service', 'file'] as const).map((kind) => (
            <AddButton
              key={kind}
              label={LABEL[kind]}
              onClick={() => setDraft(kind)}
            />
          ))}
        </div>
      )}
      {!isText && <FieldIssues issues={fieldIssues[WAIT_FOR]} />}
      {(inherits ||
        conditions.length > 0 ||
        own.wait_timeout_sec != null ||
        own.on_wait_timeout != null) && (
        <WaitLimit
          own={own}
          defaults={defaults}
          handler={step.handler !== undefined}
          readOnly={locked}
          fieldIssues={fieldIssues}
          docText={docText}
          onSet={set}
        />
      )}
      {shared && <Hint text={ts('Edit this in YAML')} />}
    </div>
  );
}

function Hint({ text }: { text: string }): ReactElement {
  return <p className="text-xs text-muted-foreground">{text}</p>;
}

/** A sentence about the wait, with the buttons that change it. */
function Choice({
  text,
  children,
}: {
  text: string;
  children?: ReactNode;
}): ReactElement {
  return (
    <div className="flex flex-wrap items-center gap-1 text-xs">
      <span className="min-w-0 break-words">{text}</span>
      {children}
    </div>
  );
}

function AddButton({
  label,
  onClick,
}: {
  label: string;
  onClick(): void;
}): ReactElement {
  return (
    <Button type="button" variant="ghost" size="xs" onClick={onClick}>
      <Plus />
      <I18nText text={label} />
    </Button>
  );
}

/**
 * Why a text cannot be a condition, or undefined. The server reports a wrong
 * address, and a reference decides the kind only when the step runs.
 */
function conditionProblem(
  ts: Translate,
  kind: TextKind,
  text: string
): string | undefined {
  return waitKind(text) || text.includes('$') ? undefined : ts(PROBLEM[kind]);
}

/** The text of a service or a file, or of a condition of unknown kind. */
function ConditionField({
  kind,
  text,
  onCommit,
  ...field
}: {
  kind?: TextKind;
  text: string;
  onCommit(text: string): void;
} & Pick<TextFieldProps, 'readOnly' | 'issues' | 'candidates'>): ReactElement {
  const { ts } = useI18n();
  return (
    <TextField
      {...field}
      label={<I18nText text={kind ? LABEL[kind] : 'Condition'} />}
      value={text}
      placeholder={
        kind && ts('e.g. {first} or {second}', { ...EXAMPLES[kind] })
      }
      validate={(next) => conditionProblem(ts, kind ?? 'service', next)}
      onCommit={(next) => onCommit(next.trim())}
    />
  );
}

/**
 * The longest wait and what the step does then, each from `defaults` when
 * the step does not set it.
 */
function WaitLimit({
  own,
  defaults,
  handler,
  readOnly,
  fieldIssues,
  docText,
  onSet,
}: {
  own: Record<string, unknown>;
  defaults?: WaitDefaults;
  handler: boolean;
  readOnly: boolean;
  fieldIssues: SectionProps['fieldIssues'];
  docText?: string;
  onSet(fields: FieldEdit[]): void;
}): ReactElement {
  const { ts } = useI18n();
  const limit = own.wait_timeout_sec ?? defaults?.wait_timeout_sec;
  // A handler always has a limit.
  const limited = handler || waitSeconds(limit) > 0;
  const defaultOutcome = defaults?.on_wait_timeout ?? 'fail';
  const outcome = own.on_wait_timeout ?? defaultOutcome;
  const setLimit = (value: number | string | undefined) => {
    const stays =
      handler || waitSeconds(value ?? defaults?.wait_timeout_sec) > 0;
    // The server takes an outcome from `defaults` on a wait without limit only
    // when a 0 says that no limit is meant.
    const needsZero =
      !stays &&
      defaults?.on_wait_timeout != null &&
      defaults.wait_timeout_sec == null;
    onSet([
      { path: [WAIT_TIMEOUT], value: value ?? (needsZero ? 0 : undefined) },
      ...(stays ? [] : [{ path: [ON_WAIT_TIMEOUT], value: undefined }]),
    ]);
  };
  const inheritedLimit =
    waitSeconds(defaults?.wait_timeout_sec) || (handler ? HANDLER_WAIT_SEC : 0);
  return (
    <>
      <div className="grid grid-cols-2 gap-2">
        <div data-field-path={WAIT_TIMEOUT}>
          <TextField
            label={<I18nText text="Give up after (seconds)" />}
            value={String(own.wait_timeout_sec ?? '')}
            placeholder={inheritedLimit ? `${inheritedLimit}` : ts('No limit')}
            readOnly={readOnly}
            issues={fieldIssues[WAIT_TIMEOUT]}
            validate={(text) =>
              /^\d*$/.test(text.trim())
                ? undefined
                : ts('Enter a whole number of seconds.')
            }
            onCommit={(text) => setLimit(numberOrText(text))}
          />
        </div>
        {(limited || own.on_wait_timeout != null) && (
          <Outcome
            value={outcome}
            readOnly={readOnly}
            onChange={(value) =>
              onSet([
                {
                  path: [ON_WAIT_TIMEOUT],
                  value: value === defaultOutcome ? undefined : value,
                },
              ])
            }
          />
        )}
      </div>
      <FieldIssues issues={fieldIssues[ON_WAIT_TIMEOUT]} />
      {limited &&
        !handler &&
        outcome === 'skip' &&
        !readContinueOn(own.continue_on)?.skipped && (
          <Hint text={ts('Steps that depend on this one are skipped too.')} />
        )}
      {!handler && limit == null && docText !== undefined && (
        <ScheduleHint
          docText={docText}
          onLimit={readOnly ? undefined : setLimit}
        />
      )}
    </>
  );
}

/** What the step does when a wait reaches its limit. */
function Outcome({
  value,
  readOnly,
  onChange,
}: {
  value: unknown;
  readOnly: boolean;
  onChange(value: string): void;
}): ReactElement {
  const { ts } = useI18n();
  return (
    <div className="space-y-0.5" data-field-path={ON_WAIT_TIMEOUT}>
      <div className="text-xs font-medium text-muted-foreground">
        <I18nText text="Then" />
      </div>
      <Select
        value={typeof value === 'string' ? value : 'fail'}
        disabled={readOnly}
        onValueChange={onChange}
      >
        <SelectTrigger
          aria-label={ts('Then')}
          className="h-7 w-full px-2 py-0 text-xs"
        >
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          <SelectItem value="fail">
            <I18nText text="Fail the step" />
          </SelectItem>
          <SelectItem value="skip">
            <I18nText text="Skip this step" />
          </SelectItem>
        </SelectContent>
      </Select>
    </div>
  );
}

/**
 * Tells that a wait without limit holds up the schedule of the DAG, and
 * offers a limit of half the time between two runs. Nothing for a DAG
 * without a cron schedule, or whose own timeout ends the wait.
 */
function ScheduleHint({
  docText,
  onLimit,
}: {
  docText: string;
  onLimit?(seconds: number): void;
}): ReactElement | null {
  const { ts } = useI18n();
  const { tz } = useConfig();
  const interval = useMemo(() => {
    if (waitSeconds(dagValueMerged(docText)?.timeout_sec) > 0) return undefined;
    return shortestInterval(
      readSchedule(docText).entries.flatMap(
        ({ schedule }) => schedule.expression || []
      ),
      new Date(),
      tz
    );
  }, [docText, tz]);
  if (interval === undefined) return null;
  const limit = Math.min(
    Math.max(Math.floor(interval / 2), 1),
    MAX_SUGGESTED_LIMIT
  );
  return (
    <div className="space-y-1 text-xs text-warning">
      <p>
        {ts(
          'This DAG can start every {interval}, but the schedule starts no other run while this step waits.',
          { interval: repeatInterval(interval) }
        )}
      </p>
      {onLimit && (
        <Button
          type="button"
          variant="outline"
          size="xs"
          onClick={() => onLimit(limit)}
        >
          {ts('Limit to {interval}', { interval: repeatInterval(limit) })}
        </Button>
      )}
    </div>
  );
}
