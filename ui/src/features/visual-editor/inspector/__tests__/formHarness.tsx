// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import Form from '@rjsf/shadcn';
import type { RJSFSchema, UiSchema } from '@rjsf/utils';
import validator from '@rjsf/validator-ajv8';
import { render } from '@testing-library/react';
import { useState, type ReactNode } from 'react';
import { MemoryRouter } from 'react-router-dom';
import { SWRConfig } from 'swr';
import { vi } from 'vitest';
import {
  ProjectContext,
  type ProjectContextValue,
} from '@/contexts/ProjectContext';
import { NO_CONNECTIONS } from '@/features/dags/components/dag-editor/connectionSchema';
import { schemaFormTemplates } from '@/features/dags/components/dag-execution/schemaFormTemplates';
import type {
  EditorConnections,
  JSONSchema,
  ReferenceCandidate,
} from '../../contracts';
import {
  buildUiSchema,
  inspectorFields,
  inspectorTemplates,
  inspectorWidgets,
} from '../widgets';

/**
 * Renders an rjsf form with the inspector widgets, fields and templates, in
 * a router for the links of the fields, an empty request cache for their
 * dialogs, and in project while one is given. `onChange` receives the form
 * data of each change; `setConnections` renders the form again with other
 * connections, and `setFormData` with other data, as a change from outside
 * the form, such as undo, does. `useConnections` reads the connections on
 * each render, as
 * the editor does, in place of `connections`; the form's data is then kept
 * as the editor keeps it, since rjsf sets it from its props again on any
 * change of them.
 */
export function renderInspectorForm(
  schema: JSONSchema,
  formData: unknown,
  options: {
    disabled?: boolean;
    uiSchema?: UiSchema;
    candidates?: ReferenceCandidate[];
    connections?: EditorConnections;
    useConnections?: () => EditorConnections;
    project?: string;
  } = {}
) {
  const onChange = vi.fn();
  const { project } = options;
  const projects: ProjectContextValue | null = project
    ? {
        enabled: true,
        projects: [],
        loaded: true,
        error: null,
        project,
        selectProject: () => undefined,
        refresh: () => undefined,
      }
    : null;
  const cache = new Map();
  const wrapper = ({ children }: { children: ReactNode }) => (
    <SWRConfig value={{ provider: () => cache, dedupingInterval: 0 }}>
      <MemoryRouter>
        {projects ? (
          <ProjectContext.Provider value={projects}>
            {children}
          </ProjectContext.Provider>
        ) : (
          children
        )}
      </MemoryRouter>
    </SWRConfig>
  );
  const form = (
    connections = options.connections ?? NO_CONNECTIONS,
    data: unknown = formData,
    keep?: (data: unknown) => void
  ) => (
    <Form
      tagName="div"
      schema={schema as RJSFSchema}
      formData={data}
      validator={validator}
      widgets={inspectorWidgets}
      fields={inspectorFields}
      templates={{ ...schemaFormTemplates, ...inspectorTemplates }}
      uiSchema={{
        ...(options.uiSchema ?? buildUiSchema(schema)),
        'ui:submitButtonOptions': { norender: true },
      }}
      formContext={{ candidates: options.candidates ?? [], connections }}
      disabled={options.disabled}
      noHtml5Validate
      showErrorList={false}
      onChange={(event) => {
        keep?.(event.formData);
        onChange(event.formData);
      }}
    />
  );
  const { useConnections } = options;
  type Shown = { connections?: EditorConnections; data: unknown };
  const Live = ({ connections, data }: Shown) => {
    const [kept, setKept] = useState(data);
    const live = useConnections?.();
    return live ? form(live, kept, setKept) : form(connections, data);
  };
  let shown: Shown = { data: formData };
  const view = render(<Live {...shown} />, { wrapper });
  const show = (next: Partial<Shown>) => {
    shown = { ...shown, ...next };
    view.rerender(<Live {...shown} />);
  };
  return {
    ...view,
    onChange,
    setConnections: (connections: EditorConnections) => show({ connections }),
    setFormData: (data: unknown) => show({ data }),
  };
}
