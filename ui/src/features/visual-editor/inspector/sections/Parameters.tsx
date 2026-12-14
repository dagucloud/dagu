// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import Form, { Templates } from '@rjsf/shadcn';
import type { IChangeEvent } from '@rjsf/core';
import type { FieldTemplateProps, RJSFSchema, UiSchema } from '@rjsf/utils';
import validator from '@rjsf/validator-ajv8';
import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ComponentType,
  type ReactElement,
} from 'react';
import {
  connectionNamePattern,
  NO_CONNECTIONS,
} from '@/features/dags/components/dag-editor/connectionSchema';
import { schemaFormTemplates } from '@/features/dags/components/dag-execution/schemaFormTemplates';
import { useI18n } from '@/i18n/I18nProvider';
import { I18nText } from '@/i18n/I18nText';
import { cn } from '@/lib/utils';
import type {
  EditorConnections,
  EditorCustomActionHint,
  JSONSchema,
  ModelDefaults,
} from '../../contracts';
import { stepFieldMerged, stepFieldShared, stepValueMerged } from '../../doc';
import { FieldIssues } from '../FieldIssues';
import { diffFormData, sameValue, toFieldOps } from '../formDiff';
import { issuesUnder } from '../issues';
import {
  formSchemaOf,
  isPlainObject,
  issuesToErrorSchema,
  splitWithValue,
} from '../paramsForm';
import type { FieldChange, FieldPath, SectionProps } from '../types';
import {
  buildUiSchema,
  inspectorFields,
  inspectorTemplates,
  inspectorWidgets,
  RouteTable,
  type InspectorFormContext,
} from '../widgets';
import { isModelAction } from '../widgets/modelStep';
import { YAML_ONLY_OPTION } from '../widgets/SwitchWidget';
import { SANDBOX_PROPERTY } from '../widgets/uiSchema';
import {
  getActionWithSchema,
  isLargeActionSchema,
  reduceToEssentialFields,
} from '../withSchema';
import { dagToolsShowTools, DAGS_KEY, TOOLS_KEY } from '../../tools/parse';
import { McpServersSection } from './McpServers';
import { MCP_SERVERS_PROPERTY, mcpServersRefusal } from './mcpServerEntries';
import { BuiltinTools, TOOLS_PROPERTY } from './tools/BuiltinTools';
import { DagToolsSection } from './tools/DagTools';

export interface ParametersSectionProps extends SectionProps {
  schema: JSONSchema;
  customActions: EditorCustomActionHint[];
  /** The connections that the connection fields offer. Absent: they take text. */
  connections?: EditorConnections;
  /** The DAG-level keys that a model step inherits, from the draft. */
  modelDefaults?: ModelDefaults;
  /** The text of the DAG, whose YAML nodes tell what the form can edit. */
  docText?: string;
  /**
   * The keys of `with` that the form edits, for one section of a form that
   * has several. The caller then shows the keys that the schema lacks.
   */
  keys?: readonly string[];
}

/** Time between the last form change and the field edits that it sends. */
export const PARAMETERS_DEBOUNCE_MS = 400;

/** rjsf must not write defaults: opening a form must not change the step. */
const NO_DEFAULTS = {
  emptyObjectFields: 'skipDefaults',
  arrayMinItems: { populate: 'never' },
  allOf: 'skipDefaults',
  constAsDefaults: 'never',
} as const;

/**
 * One height for the text, number and select controls of the form, and a gap
 * under the description of a group. The widgets of the theme set their own.
 */
export const FORM_CONTROLS =
  '[&_input:not([type=checkbox]):not([type=radio])]:h-7 [&_[data-slot=select-trigger]]:h-7 [&_textarea]:min-h-7 [&_[id$=__description]]:mb-2';

/** Field path of a form value in the step: `with.url`, `with.items[0]`. */
export function withFieldPath(path: (string | number)[]): string {
  return path.reduce<string>(
    (text, part) =>
      typeof part === 'number' ? `${text}[${part}]` : `${text}.${part}`,
    'with'
  );
}

const BaseFieldTemplate =
  Templates.FieldTemplate as ComponentType<FieldTemplateProps>;

/**
 * The field template of the theme in a box that names the field path, so
 * that a host can find the field. It also tells whether the field is
 * required and empty.
 */
function PathFieldTemplate(props: FieldTemplateProps): ReactElement {
  const path = props.fieldPathId.path;
  if (path.length === 0) {
    return <BaseFieldTemplate {...props} />;
  }
  const empty =
    props.formData === undefined ||
    props.formData === null ||
    props.formData === '';
  return (
    <div
      data-field-path={withFieldPath(path)}
      data-required={props.required ? 'true' : undefined}
      data-empty={empty ? 'true' : undefined}
    >
      <BaseFieldTemplate {...props} />
    </div>
  );
}

const formTemplates = {
  ...schemaFormTemplates,
  ...inspectorTemplates,
  FieldTemplate: PathFieldTemplate,
};

/**
 * value as rjsf holds it in its form data. rjsf copies objects key by key,
 * and the copy drops an own `__proto__` key, but it keeps the items of a
 * list as they are: the form neither shows such a key of an object nor
 * removes it from the step, and writes a list with the keys of its items.
 */
function asFormData(value: unknown): unknown {
  if (isPlainObject(value)) {
    return Object.fromEntries(
      Object.entries(value)
        .filter(([key]) => key !== '__proto__')
        .map(([key, item]) => [key, asFormData(item)])
    );
  }
  return value;
}

/** The value at path of data, or undefined where the path leads nowhere. */
function valueAt(data: unknown, path: FieldPath): unknown {
  let value = data;
  for (const part of path) {
    if (
      typeof value !== 'object' ||
      value === null ||
      !Object.prototype.hasOwnProperty.call(value, part)
    ) {
      return undefined;
    }
    value = (value as Record<string | number, unknown>)[part];
  }
  return value;
}

/** Tells if value is an object without keys. */
function isKeyless(value: unknown): boolean {
  return isPlainObject(value) && Object.keys(value).length === 0;
}

/** Tells if path starts with prefix. */
function startsWith(path: FieldPath, prefix: FieldPath): boolean {
  return (
    prefix.length <= path.length && prefix.every((part, i) => part === path[i])
  );
}

/**
 * The changes from prev to next: one for each changed leaf, but one for
 * the whole value at each of wholes, the paths of values that a field owns
 * whole, such as a JSON editor. Written key by key, such a value could end
 * in the step other than the field shows it, since the step drops a map
 * that a removal empties.
 *
 * A map without keys at one of emptied, the paths of maps whose last row
 * the form removed, is removed rather than written as `{}`, unless it is a
 * list item, so the step drops the maps that its removal empties too.
 */
function formChanges(
  prev: Record<string, unknown>,
  next: Record<string, unknown>,
  wholes: Iterable<FieldPath>,
  emptied: Iterable<FieldPath>
): FieldChange[] {
  // The outermost path wins where one holds another.
  const roots = [...wholes].sort((a, b) => a.length - b.length);
  const merged = new Set<FieldPath>();
  const changes: FieldChange[] = [];
  for (const change of diffFormData(prev, next)) {
    const root = roots.find(
      (path) =>
        path.length < change.path.length &&
        path.every((part, i) => part === change.path[i])
    );
    if (!root) {
      changes.push(change);
    } else if (!merged.has(root)) {
      merged.add(root);
      changes.push({ path: root, value: valueAt(next, root) });
    }
  }
  const emptiedKeys = new Set([...emptied].map((path) => JSON.stringify(path)));
  const written = changes.flatMap((change) => {
    const { path, value } = change;
    const removesMap =
      isKeyless(value) &&
      typeof path[path.length - 1] === 'string' &&
      emptiedKeys.has(JSON.stringify(path));
    if (!removesMap) {
      return [change];
    }
    // Where the step holds no map, the rows came and went within the send.
    return isPlainObject(valueAt(prev, path))
      ? [{ path, value: undefined }]
      : [];
  });
  // Removals come last, as in diffFormData.
  return [
    ...written.filter((change) => change.value !== undefined),
    ...written.filter((change) => change.value === undefined),
  ];
}

/** The keys of `with` that the schema lacks, read-only, each a focus target. */
export function OtherKeys({
  entries,
}: {
  entries: [string, unknown][];
}): ReactElement | null {
  if (entries.length === 0) {
    return null;
  }
  return (
    <div className="space-y-0.5" data-testid="ve-other-keys">
      <div className="text-xs font-medium text-muted-foreground">
        <I18nText text="Other keys" />
      </div>
      <ul className="space-y-0.5 text-xs">
        {entries.map(([key, value]) => (
          <li key={key} className="flex gap-1" data-field-path={`with.${key}`}>
            <span className="font-mono text-foreground">{key}</span>
            <span className="truncate text-muted-foreground">
              {JSON.stringify(value)}
            </span>
          </li>
        ))}
      </ul>
    </div>
  );
}

/**
 * Form of the `with` block of an action step, built from the `with`
 * schema of the action. Changes are sent after a short pause, on blur and
 * on unmount, as one `setStepField` for each changed leaf, or for each
 * changed value that a field owns whole (`sendWhole`). Keys that the
 * schema does not know are shown read-only and kept. Large schemas show
 * their essential fields only; `router.route` shows `value` and a route
 * table. An AI step shows its MCP servers below the form, and an agent
 * step its built-in tools. With `keys`, the form edits those keys alone.
 */
export function ParametersSection({
  step,
  readOnly,
  onEdit,
  fieldIssues,
  schema,
  customActions,
  connections = NO_CONNECTIONS,
  modelDefaults,
  docText,
  candidates,
  keys,
}: ParametersSectionProps): ReactElement {
  const { ts } = useI18n();
  const action =
    typeof step.value.action === 'string'
      ? step.value.action
      : (step.action ?? '');
  const isRouter = action === 'router.route';
  const large = isLargeActionSchema(action);
  const trimmedAction = action.trim();
  const modelAction = isModelAction(trimmedAction) ? trimmedAction : null;

  const fullSchema = useMemo(
    () => (action ? getActionWithSchema(schema, action, customActions) : null),
    [schema, action, customActions]
  );
  // The DAG tools of an AI step, and the list form of `tools` with them,
  // have a block of their own.
  const showsDags =
    modelAction !== null &&
    fullSchema?.properties?.[DAGS_KEY] !== undefined &&
    (!keys || keys.includes(DAGS_KEY));
  const showsTools =
    showsDags && dagToolsShowTools(trimmedAction, step.value.with);
  const formSchema = useMemo(() => {
    if (!fullSchema?.properties) {
      return null;
    }
    const base = large ? reduceToEssentialFields(fullSchema) : fullSchema;
    const form = formSchemaOf(
      base,
      keys ? [...keys] : isRouter ? ['value'] : undefined
    );
    // The description of the action belongs to the whole form.
    if (keys) {
      delete form.description;
    }
    // The MCP servers and the DAG tools of an AI step, and the built-in
    // tools of an agent step, have blocks of their own.
    if (modelAction && form.properties) {
      const properties = { ...form.properties };
      delete properties[MCP_SERVERS_PROPERTY];
      delete properties[DAGS_KEY];
      if (modelAction === 'agent.run' || showsTools) {
        delete properties[TOOLS_PROPERTY];
      }
      form.properties = properties;
    }
    return form;
  }, [fullSchema, large, isRouter, modelAction, keys, showsTools]);

  const showsBuiltinTools =
    modelAction === 'agent.run' && (!keys || keys.includes(TOOLS_PROPERTY));
  const builtinToolsShared = useMemo(
    () =>
      showsBuiltinTools &&
      docText !== undefined &&
      // Removing the last local tool would bring merged tools back.
      (stepFieldShared(docText, step.key, ['with', TOOLS_PROPERTY]) ||
        stepFieldMerged(docText, step.key, ['with', TOOLS_PROPERTY])),
    [showsBuiltinTools, docText, step.key]
  );

  const showsMcpServers =
    modelAction !== null && (!keys || keys.includes(MCP_SERVERS_PROPERTY));
  const mcpServersShared = useMemo(
    () =>
      showsMcpServers &&
      docText !== undefined &&
      stepFieldShared(docText, step.key, ['with', MCP_SERVERS_PROPERTY]),
    [showsMcpServers, docText, step.key]
  );
  // The gate reads the provider that a merge key gives, as the loader and
  // the canvas do.
  const mcpRefusal = useMemo(() => {
    if (!modelAction || !showsMcpServers) return null;
    const merged =
      docText !== undefined && docText.includes('<<')
        ? stepValueMerged(docText, step.key)?.with
        : undefined;
    return mcpServersRefusal(modelAction, merged ?? step.value.with);
  }, [modelAction, showsMcpServers, docText, step.key, step.value.with]);

  // DAG tools that YAML nodes share or a merge key gives are edited in YAML.
  const dagsShared = useMemo(() => {
    if (!showsDags || docText === undefined) return false;
    const inYaml = (key: string) =>
      stepFieldShared(docText, step.key, ['with', key]) ||
      stepFieldMerged(docText, step.key, ['with', key]);
    return inYaml(DAGS_KEY) || (showsTools && inYaml(TOOLS_KEY));
  }, [showsDags, showsTools, docText, step.key]);

  const known = useMemo(
    () => Object.keys(fullSchema?.properties ?? {}),
    [fullSchema]
  );
  const shown = useMemo(
    () => Object.keys(formSchema?.properties ?? {}),
    [formSchema]
  );
  const { formData: withValue, other } = useMemo(
    () => splitWithValue(step.value.with, known, shown),
    [step.value.with, known, shown]
  );
  const base = useMemo(
    () => asFormData(withValue) as Record<string, unknown>,
    [withValue]
  );

  const [draft, setDraft] = useState(base);
  const [revision, setRevision] = useState(0);
  const sent = useRef(base);
  const pending = useRef<Record<string, unknown> | null>(null);
  // The paths of the values that fields wrote whole since the last send.
  const wholes = useRef(new Map<string, FieldPath>());
  // The paths of the maps whose last row the form removed. Each holds
  // until a later change at, under, or over its path, or a value from
  // outside, so such a map counts as absent also in a later send when the
  // step never held it.
  const emptied = useRef(new Map<string, FieldPath>());
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);

  // A value other than the one last sent counts as from outside: undo, an
  // edit of the YAML, and also an own write that the step stores in another
  // shape, such as a list item without a value as null, or a map that its
  // fields emptied not at all.
  useEffect(() => {
    if (!sameValue(base, sent.current)) {
      sent.current = base;
      pending.current = null;
      wholes.current.clear();
      emptied.current.clear();
      setDraft(base);
      setRevision((count) => count + 1);
    }
  }, [base]);

  const flush = useCallback(() => {
    if (timer.current) {
      clearTimeout(timer.current);
      timer.current = null;
    }
    const next = pending.current;
    pending.current = null;
    const owned = [...wholes.current.values()];
    wholes.current.clear();
    if (!next || readOnly) {
      return;
    }
    // A record holds only while its map has no keys: a removal that left
    // rows records nothing.
    for (const [key, map] of emptied.current) {
      if (!isKeyless(valueAt(next, map))) {
        emptied.current.delete(key);
      }
    }
    const changes = formChanges(
      sent.current,
      next,
      owned,
      emptied.current.values()
    );
    if (changes.length > 0) {
      sent.current = next;
      const ops = toFieldOps(
        step.key,
        changes.map(({ path, value }) => ({ path: ['with', ...path], value }))
      );
      for (const op of ops) {
        onEdit(op);
      }
    }
  }, [readOnly, step.key, onEdit]);

  // The pending form changes go first, in the same task, which the editor's
  // history keeps as one undo step with the changes. The changes apply
  // together or not at all.
  // With listForm, the list form of `tools` becomes `dags` in the same edit.
  const editAtOnce = useCallback(
    (changes: FieldChange[], listForm = false) => {
      flush();
      if (readOnly) {
        return;
      }
      onEdit({
        kind: listForm ? 'convertToolsListForm' : 'setStepFields',
        step: step.key,
        fields: changes.map(({ path, value }) => ({
          path: ['with', ...path],
          value,
        })),
      });
    },
    [flush, readOnly, onEdit, step.key]
  );

  const writesWhole = useCallback((path: FieldPath) => {
    wholes.current.set(JSON.stringify(path), path);
  }, []);

  const changesAt = useCallback((path: FieldPath, removesRow: boolean) => {
    for (const [key, map] of emptied.current) {
      if (startsWith(map, path) || startsWith(path, map)) {
        emptied.current.delete(key);
      }
    }
    if (removesRow) {
      const map = path.slice(0, -1);
      emptied.current.set(JSON.stringify(map), map);
    }
  }, []);

  const flushRef = useRef(flush);
  flushRef.current = flush;
  useEffect(() => () => flushRef.current(), []);

  const onChange = (event: IChangeEvent) => {
    if (readOnly) {
      return;
    }
    const next = isPlainObject(event.formData) ? event.formData : {};
    setDraft(next);
    pending.current = next;
    if (timer.current) {
      clearTimeout(timer.current);
    }
    timer.current = setTimeout(
      () => flushRef.current(),
      PARAMETERS_DEBOUNCE_MS
    );
  };

  const sandboxShared = useMemo(
    () =>
      modelAction === 'agent.run' &&
      docText !== undefined &&
      formSchema?.properties?.[SANDBOX_PROPERTY] !== undefined &&
      stepFieldShared(docText, step.key, ['with', SANDBOX_PROPERTY]),
    [modelAction, docText, formSchema, step.key]
  );
  const uiSchema = useMemo(() => {
    const built: UiSchema = formSchema
      ? buildUiSchema(
          formSchema,
          connectionNamePattern(schema),
          action.trim(),
          ts
        )
      : {};
    // A sandbox that YAML nodes share or a merge key gives is edited in YAML.
    if (sandboxShared) {
      built[SANDBOX_PROPERTY] = {
        ...built[SANDBOX_PROPERTY],
        'ui:options': { [YAML_ONLY_OPTION]: true },
      };
    }
    return { ...built, 'ui:submitButtonOptions': { norender: true } };
  }, [formSchema, schema, action, ts, sandboxShared]);
  const extraErrors = useMemo(
    () => issuesToErrorSchema(fieldIssues),
    [fieldIssues]
  );
  const formContext: InspectorFormContext = useMemo(
    () => ({
      candidates,
      connections,
      revision,
      writesWhole,
      changesAt,
      editAtOnce,
      modelDefaults,
    }),
    [
      candidates,
      connections,
      revision,
      writesWhole,
      changesAt,
      editAtOnce,
      modelDefaults,
    ]
  );
  const routes = isPlainObject(step.value.with)
    ? step.value.with.routes
    : undefined;

  if (!formSchema) {
    return (
      <div className="space-y-1" data-field-path="with">
        <p className="text-xs text-muted-foreground">
          <I18nText text="No form for the parameters of this action. Edit them in the YAML section." />
        </p>
        <FieldIssues issues={issuesUnder(fieldIssues, 'with')} />
        <OtherKeys
          entries={
            isPlainObject(step.value.with)
              ? Object.entries(step.value.with)
              : []
          }
        />
      </div>
    );
  }

  return (
    <div
      className={cn('space-y-2', FORM_CONTROLS)}
      data-field-path={keys ? undefined : 'with'}
      onBlur={flush}
    >
      {large && (
        <p className="text-xs text-muted-foreground">
          <I18nText text="Edit the other fields in YAML" />
        </p>
      )}
      {showsDags && (
        <DagToolsSection
          value={step.value.with}
          shared={dagsShared}
          docText={docText ?? ''}
          showsTools={showsTools}
          readOnly={readOnly}
          dagsIssues={issuesUnder(fieldIssues, `with.${DAGS_KEY}`)}
          // The built-in tools show the issues of `tools` of an agent step.
          toolsIssues={
            modelAction === 'agent.run'
              ? null
              : issuesUnder(fieldIssues, `with.${TOOLS_KEY}`)
          }
          edit={editAtOnce}
        />
      )}
      <Form
        tagName="div"
        schema={formSchema as RJSFSchema}
        formData={draft}
        validator={validator}
        widgets={inspectorWidgets}
        fields={inspectorFields}
        templates={formTemplates}
        uiSchema={uiSchema}
        formContext={formContext}
        extraErrors={extraErrors}
        experimental_defaultFormStateBehavior={NO_DEFAULTS}
        disabled={readOnly}
        readonly={readOnly}
        noHtml5Validate
        showErrorList={false}
        onChange={onChange}
      />
      {showsBuiltinTools && (
        <BuiltinTools
          value={step.value.with}
          shared={builtinToolsShared}
          readOnly={readOnly}
          fieldIssues={fieldIssues}
          edit={editAtOnce}
        />
      )}
      {modelAction && showsMcpServers && (
        <McpServersSection
          action={modelAction}
          refusal={mcpRefusal}
          shared={mcpServersShared}
          value={
            isPlainObject(step.value.with)
              ? step.value.with[MCP_SERVERS_PROPERTY]
              : undefined
          }
          connections={connections}
          readOnly={readOnly}
          issues={issuesUnder(fieldIssues, `with.${MCP_SERVERS_PROPERTY}`)}
          edit={editAtOnce}
        />
      )}
      {isRouter && (
        <div className="space-y-0.5" data-field-path="with.routes">
          <div className="text-xs font-medium text-muted-foreground">
            <I18nText text="Routes" />
          </div>
          <RouteTable
            routes={
              isPlainObject(routes) ? (routes as Record<string, string[]>) : {}
            }
            readOnly={readOnly}
            onSetTargets={(pattern, targets) =>
              onEdit({
                kind: 'setRouteTargets',
                step: step.key,
                pattern,
                targets,
              })
            }
          />
          <FieldIssues issues={issuesUnder(fieldIssues, 'with.routes')} />
        </div>
      )}
      {!keys && <OtherKeys entries={other} />}
    </div>
  );
}
