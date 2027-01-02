// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { FileCode, X } from 'lucide-react';
import { useEffect, useMemo, useRef, useState, type ReactElement } from 'react';
import { Button } from '@/components/ui/button';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import { cn } from '@/lib/utils';
import type {
  DagDocModel,
  StepInspectorProps,
  StepView,
  ValidationIssue,
} from '../contracts';
import { FieldIssues } from './FieldIssues';
import {
  useInspectorView,
  useStepMemory,
  type InspectorSegment,
} from './InspectorViewContext';
import { NoticeLine } from '@/features/dags/components/dag-editor/NoticeLine';
import { issuesUnder, stepIssues } from './issues';
import { Section } from './Section';
import { ActionSection, isRunStep } from './sections/Action';
import { AiSections } from './sections/ai/AiSections';
import {
  aiActionOf,
  aiSectionOfPath,
  aiSections,
  OUTPUT_SCHEMA_KEY,
  type AiAction,
  type AiSectionId,
} from './sections/ai/sections';
import { FlowSection } from './sections/Flow';
import { GeneralSection } from './sections/General';
import { ParametersSection } from './sections/Parameters';
import { SandboxSection } from './sections/sandbox/SandboxSection';
import { SANDBOX_KEY } from './sections/sandbox/stepSandbox';
import { StepYamlSection } from './sections/StepYaml';

const GENERAL_FIELDS = ['name', 'id', 'description'];
const ACTION_FIELDS = ['action', 'run', 'shell'];
const FLOW_FIELDS = [
  'depends',
  'wait_for',
  'wait_timeout_sec',
  'on_wait_timeout',
  'timeout_sec',
  'retry_policy',
  'continue_on',
  'fail_on',
  'preconditions',
  'env',
  'outputs',
];

type SectionId =
  | 'general'
  | 'action'
  | 'parameters'
  | 'sandbox'
  | 'flow'
  | AiSectionId;

/**
 * The section that shows a field path relative to the step, or null. A
 * step of an AI action, ai, has the sections of its action in place of
 * Parameters, which keeps the keys of `with` that no section shows.
 */
export function sectionOfPath(
  path: string,
  ai: AiAction | null = null
): SectionId | null {
  const head = path.split(/[.[]/)[0] ?? '';
  if (GENERAL_FIELDS.includes(head)) return 'general';
  if (ACTION_FIELDS.includes(head)) return 'action';
  const section = ai ? aiSectionOfPath(ai, path) : null;
  if (section) return section;
  if (head === 'with') return 'parameters';
  if (head === SANDBOX_KEY) return 'sandbox';
  if (FLOW_FIELDS.includes(head)) return 'flow';
  return null;
}

/** The segment of the split form that holds a section. */
export function segmentOfSection(section: SectionId): InspectorSegment {
  return section === 'sandbox' || section === 'flow'
    ? 'settings'
    : 'parameters';
}

/** A field path and its ancestors, nearest first: `with.a[0]`, `with.a`, `with`. */
export function fieldPathAncestors(path: string): string[] {
  const paths = [path];
  let rest = path;
  for (;;) {
    const cut = Math.max(rest.lastIndexOf('.'), rest.lastIndexOf('['));
    if (cut <= 0) return paths;
    rest = rest.slice(0, cut);
    paths.push(rest);
  }
}

const FOCUSABLE = [
  'input:not([disabled]):not([type="hidden"])',
  'textarea:not([disabled])',
  'select:not([disabled])',
  'button:not([disabled])',
  '[tabindex]:not([tabindex="-1"])',
  // The frame of a code field that waits for Monaco: it hands the focus on.
  '[data-monaco-pending]',
].join(',');

/** The box of a field path, else of its nearest ancestor that has one. */
function fieldBox(root: HTMLElement, path: string): HTMLElement | null {
  const boxes = Array.from(
    root.querySelectorAll<HTMLElement>('[data-field-path]')
  );
  for (const candidate of fieldPathAncestors(path)) {
    const box = boxes.find((item) => item.dataset.fieldPath === candidate);
    if (box) return box;
  }
  return null;
}

const PARAMETER_BOX = '[data-field-path^="with."]';

/** The `data-field-entry` mark of the box of an entry of a list. */
const ENTRY_ATTRIBUTE = 'fieldEntry';

/** True when the parameter and every object that holds it are required. */
function requiredToTop(box: HTMLElement): boolean {
  for (
    let item: HTMLElement | null = box;
    item;
    item = item.parentElement?.closest<HTMLElement>(PARAMETER_BOX) ?? null
  ) {
    if (item.dataset.required !== 'true') return false;
  }
  return true;
}

/** The field that a new step starts in: an empty required parameter, else the name. */
function newStepBox(
  root: HTMLElement,
  naming: 'id' | 'name'
): HTMLElement | null {
  const empty = Array.from(
    root.querySelectorAll<HTMLElement>(`${PARAMETER_BOX}[data-empty="true"]`)
  );
  return (
    empty.find(requiredToTop) ??
    root.querySelector<HTMLElement>(`[data-field-path="${naming}"]`)
  );
}

/**
 * Focuses the first control in the box, or the box itself when it has none
 * or `whole` is set.
 */
function focusBox(box: HTMLElement, whole = false): () => void {
  for (let parent = box.parentElement; parent; parent = parent.parentElement) {
    if (parent instanceof HTMLDetailsElement) parent.open = true;
  }
  const target = whole
    ? box
    : (box.querySelector<HTMLElement>(FOCUSABLE) ?? box);
  if (target === box && !box.hasAttribute('tabindex')) box.tabIndex = -1;
  target.focus();
  target.scrollIntoView?.({ block: 'nearest' });
  if (target !== box || whole) return () => {};
  // A control that loads, such as the model picker, is disabled at first:
  // the box keeps the focus until the control can take it.
  const observer = new MutationObserver(() => {
    const control = box.querySelector<HTMLElement>(FOCUSABLE);
    if (document.activeElement !== box) observer.disconnect();
    else if (control) {
      observer.disconnect();
      control.focus();
    }
  });
  observer.observe(box, {
    subtree: true,
    childList: true,
    attributeFilter: ['disabled'],
  });
  return () => observer.disconnect();
}

/** What identifies a step across edits that move its key. */
function stepIdentity(step: StepView): string {
  return step.explicitName ?? step.id ?? step.key;
}

function stepIdentities(model: DagDocModel): Set<string> {
  return new Set([...model.steps, ...model.handlers].map(stepIdentity));
}

/** A request to open sections and focus a field (null path: a new step). */
interface Reveal {
  sections: SectionId[];
  path: string | null;
  seq: number;
  /** The field that names a new step: its id when it has no name. */
  naming?: 'id' | 'name';
}

function findStep(props: StepInspectorProps): StepView | undefined {
  return (
    props.model.steps.find((step) => step.key === props.step) ??
    props.model.handlers.find((step) => step.key === props.step)
  );
}

function countUnder(
  fieldIssues: Record<string, ValidationIssue[]>,
  fields: string[]
): number {
  return fields.reduce(
    (total, field) => total + issuesUnder(fieldIssues, field).length,
    0
  );
}

/**
 * Side panel that edits one step with forms. Every change goes out through
 * `onEdit` as the smallest edit operation. The panel is read-only when
 * `readOnly` is set or when the YAML has syntax errors (`model.ok` false).
 * `issues` are the issues of this step; field issues show next to their
 * field, the others at the top.
 *
 * In a split view (`InspectorViewContext`) the sections are in two
 * segments, Parameters and Settings, and the YAML section is left out.
 * Both segments stay mounted, and a step that was not in the last model
 * starts with focus in its form. In any view, a focus path shows and
 * focuses its field.
 */
export function StepInspector(props: StepInspectorProps): ReactElement {
  const { ts } = useI18n();
  const view = useInspectorView();
  const memory = useStepMemory();
  const step = findStep(props);
  const stepKey = step?.key ?? null;
  const ai = step && !isRunStep(step) ? aiActionOf(step) : null;
  const split = view.split;
  const grouped = useMemo(
    () =>
      step ? stepIssues(props.issues, step, ts) : { byField: {}, general: [] },
    [props.issues, step, ts]
  );
  const rootRef = useRef<HTMLDivElement>(null);
  const [reveal, setReveal] = useState<Reveal | null>(null);
  const shownKey = useRef<string | null>(null);

  // A field to show, from the host.
  useEffect(() => {
    if (stepKey === null || view.focusPath === null) return;
    const path = view.focusPath;
    const section = sectionOfPath(path, ai);
    view.clearFocus();
    if (section) view.setSegment(segmentOfSection(section));
    setReveal((last) => ({
      sections: section ? [section] : [],
      path,
      seq: (last?.seq ?? 0) + 1,
    }));
  }, [stepKey, view, ai]);

  // A step that the last model did not have was just inserted. A plain
  // selection of an existing step leaves the focus alone.
  useEffect(() => {
    if (!memory) return;
    const known = memory.current;
    memory.current = stepIdentities(props.model);
    if (!step || shownKey.current === step.key) return;
    shownKey.current = step.key;
    if (!split || !known || known.has(stepIdentity(step))) return;
    if (view.focusPath !== null) return;
    view.setSegment('parameters');
    setReveal((last) => ({
      sections: [
        'general',
        'parameters',
        ...(ai ? aiSections(ai).map((section) => section.id) : []),
      ],
      path: null,
      seq: (last?.seq ?? 0) + 1,
      naming:
        step.explicitName === undefined && step.id !== undefined
          ? 'id'
          : 'name',
    }));
  }, [memory, props.model, step, split, view, ai]);

  useEffect(() => {
    const root = rootRef.current;
    if (!reveal || !root) return;
    const box =
      reveal.path === null
        ? newStepBox(root, reveal.naming ?? 'name')
        : fieldBox(root, reveal.path);
    if (!box) return undefined;
    // The box of an entry of a list takes the focus itself: its first
    // control, such as Remove, must not be one key away.
    const entry =
      box.dataset.fieldPath === reveal.path && ENTRY_ATTRIBUTE in box.dataset;
    return focusBox(box, entry);
  }, [reveal]);
  const revealKey = (section: SectionId) =>
    reveal?.sections.includes(section) ? reveal.seq : undefined;

  const closeButton = (
    <Button
      type="button"
      variant="ghost"
      size="icon-sm"
      aria-label={ts('Close')}
      onClick={props.onClose}
    >
      <X />
    </Button>
  );

  if (!step) {
    return (
      <aside
        className="flex h-full min-h-0 flex-col bg-card"
        aria-label={ts('Step inspector')}
      >
        <header className="flex h-8 items-center justify-between border-b border-border px-2">
          <span className="text-xs text-muted-foreground">
            <I18nText text="This step no longer exists." />
          </span>
          {closeButton}
        </header>
      </aside>
    );
  }

  const locked = props.readOnly || !props.model.ok || step.broken !== undefined;
  const label =
    step.explicitName ?? step.id ?? props.serverStep?.name ?? step.key;
  const fieldIssues = grouped.byField;
  const total =
    grouped.general.length +
    Object.values(fieldIssues).reduce((sum, list) => sum + list.length, 0);
  const hasAction =
    !isRunStep(step) &&
    (typeof step.value.action === 'string' || Boolean(step.action));
  const common = {
    step,
    readOnly: locked,
    onEdit: props.onEdit,
    fieldIssues,
    derivedName: props.serverStep?.name,
    candidates: props.candidates,
  };
  const counts = {
    general: countUnder(fieldIssues, GENERAL_FIELDS),
    action: countUnder(fieldIssues, ACTION_FIELDS),
    parameters: hasAction
      ? countUnder(fieldIssues, ai ? ['with', OUTPUT_SCHEMA_KEY] : ['with'])
      : 0,
    sandbox: countUnder(fieldIssues, [SANDBOX_KEY]),
    flow: countUnder(fieldIssues, FLOW_FIELDS),
  };

  const generalSection = (
    <Section
      title={<I18nText text="General" />}
      count={counts.general}
      revealKey={revealKey('general')}
    >
      <GeneralSection {...common} />
    </Section>
  );
  const actionSection = (
    <Section
      title={<I18nText text="What it does" />}
      count={counts.action}
      revealKey={revealKey('action')}
    >
      <ActionSection {...common} catalog={props.catalog} />
    </Section>
  );
  const parametersProps = {
    ...common,
    schema: props.schema,
    customActions: props.customActions,
    connections: props.connections,
    modelDefaults: props.model.modelDefaults,
    docText: props.model.text,
  };
  const parametersSection =
    hasAction &&
    (ai ? (
      <AiSections {...parametersProps} action={ai} revealKey={revealKey} />
    ) : (
      <Section
        title={<I18nText text="Parameters" />}
        count={counts.parameters}
        revealKey={revealKey('parameters')}
      >
        <ParametersSection {...parametersProps} />
      </Section>
    ));
  const sandboxSection = (
    <Section
      title={<I18nText text="Where it runs" />}
      count={counts.sandbox}
      revealKey={revealKey('sandbox')}
    >
      <SandboxSection
        {...common}
        model={props.model}
        schema={props.schema}
        serverStep={props.serverStep}
      />
    </Section>
  );
  const flowSection = (
    <Section
      title={<I18nText text="Flow" />}
      count={counts.flow}
      revealKey={revealKey('flow')}
    >
      <FlowSection
        {...common}
        docText={props.model.text}
        waitDefaults={props.model.waitDefaults}
      />
    </Section>
  );
  const segments: { id: InspectorSegment; label: string; count: number }[] = [
    {
      id: 'parameters',
      label: ts('Parameters'),
      count: counts.general + counts.action + counts.parameters,
    },
    {
      id: 'settings',
      label: ts('Settings'),
      count: counts.sandbox + counts.flow,
    },
  ];

  return (
    <aside
      className="flex h-full min-h-0 flex-col bg-card"
      aria-label={ts('Step inspector')}
    >
      {!props.embedded && (
        <header className="flex h-8 shrink-0 items-center gap-2 border-b border-border px-3">
          <h2 className="min-w-0 flex-1 truncate text-sm font-semibold text-foreground">
            {label}
          </h2>
          <span className="rounded bg-muted px-1.5 py-0.5 text-[10px] uppercase text-muted-foreground">
            {step.handler ?? step.kind}
          </span>
          {total > 0 && (
            <span
              className="rounded bg-destructive/10 px-1.5 py-0.5 text-[10px] font-medium text-destructive"
              aria-label={ts('{count} issues', { count: total })}
            >
              {total}
            </span>
          )}
          {props.onShowYaml && (
            <Button
              type="button"
              variant="ghost"
              className="h-6 gap-1 px-1.5 text-xs"
              title={ts('Show the YAML of this step')}
              onClick={props.onShowYaml}
            >
              <FileCode className="h-3.5 w-3.5" aria-hidden="true" />
              {ts('YAML')}
            </Button>
          )}
          {closeButton}
        </header>
      )}
      {split && (
        <div
          role="group"
          aria-label={ts('Part of the form to show')}
          className="flex shrink-0 gap-1 border-b border-border px-3 py-1"
        >
          {segments.map((segment) => (
            <button
              key={segment.id}
              type="button"
              aria-pressed={view.segment === segment.id}
              onClick={() => view.setSegment(segment.id)}
              className={cn(
                'flex h-6 items-center gap-1 rounded px-2 text-xs',
                view.segment === segment.id
                  ? 'bg-muted font-medium text-foreground'
                  : 'text-muted-foreground hover:text-foreground'
              )}
            >
              {segment.label}
              {segment.count > 0 && (
                <span
                  className="rounded bg-destructive/10 px-1 text-[10px] font-medium text-destructive"
                  aria-label={ts(
                    segment.count === 1 ? '{count} issue' : '{count} issues',
                    { count: segment.count }
                  )}
                >
                  {segment.count}
                </span>
              )}
            </button>
          ))}
        </div>
      )}
      <div
        key={step.key}
        ref={rootRef}
        className="min-h-0 flex-1 overflow-auto"
      >
        {(!props.model.ok || step.broken !== undefined) && (
          <NoticeLine
            className="p-1"
            notices={[
              {
                id: 'step-broken',
                tone: 'warning',
                priority: 0,
                message: (
                  <>
                    <I18nText text="Fix the YAML errors to edit this step." />
                    {step.broken !== undefined && ` ${step.broken}`}
                  </>
                ),
              },
            ]}
          />
        )}
        <FieldIssues
          issues={grouped.general}
          className="border-b border-border px-3 py-1"
        />
        {split ? (
          <>
            {/* Both segments stay mounted, so that their state survives a switch. */}
            <div
              data-segment="parameters"
              hidden={view.segment !== 'parameters'}
            >
              {generalSection}
              {actionSection}
              {parametersSection}
            </div>
            <div data-segment="settings" hidden={view.segment !== 'settings'}>
              {sandboxSection}
              {flowSection}
            </div>
          </>
        ) : (
          <>
            {generalSection}
            {actionSection}
            {parametersSection}
            {sandboxSection}
            {flowSection}
            <Section title={<I18nText text="YAML" />} defaultOpen={false}>
              <StepYamlSection
                model={props.model}
                step={step}
                schema={props.schema}
                readOnly={locked}
                onEdit={props.onEdit}
                candidatesAtPath={
                  props.candidatesAtPath ?? (() => props.candidates)
                }
              />
            </Section>
          </>
        )}
        {props.runPanel}
      </div>
    </aside>
  );
}
