// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import Form from '@rjsf/shadcn';
import type { RJSFSchema, UiSchema } from '@rjsf/utils';
import validator from '@rjsf/validator-ajv8';
import { render } from '@testing-library/react';
import type { ReactNode } from 'react';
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
 * connections.
 */
export function renderInspectorForm(
  schema: JSONSchema,
  formData: unknown,
  options: {
    disabled?: boolean;
    uiSchema?: UiSchema;
    candidates?: ReferenceCandidate[];
    connections?: EditorConnections;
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
  const form = (connections = options.connections ?? NO_CONNECTIONS) => (
    <Form
      tagName="div"
      schema={schema as RJSFSchema}
      formData={formData}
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
      onChange={(event) => onChange(event.formData)}
    />
  );
  const view = render(form(), { wrapper });
  return {
    ...view,
    onChange,
    setConnections: (connections: EditorConnections) =>
      view.rerender(form(connections)),
  };
}
