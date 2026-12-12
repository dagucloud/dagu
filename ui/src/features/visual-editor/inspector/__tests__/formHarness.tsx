// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import Form from '@rjsf/shadcn';
import type { RJSFSchema, UiSchema } from '@rjsf/utils';
import validator from '@rjsf/validator-ajv8';
import { render } from '@testing-library/react';
import { useState, type ReactNode } from 'react';
import { MemoryRouter } from 'react-router-dom';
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
 * a router for the links of the fields, and in project while one is given.
 * The form keeps its data and gives it to its fields in the form context,
 * as the parameters section does. `onChange` receives the form data of each
 * change; `setConnections` renders the form again with other connections.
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
  const wrapper = ({ children }: { children: ReactNode }) => (
    <MemoryRouter>
      {projects ? (
        <ProjectContext.Provider value={projects}>
          {children}
        </ProjectContext.Provider>
      ) : (
        children
      )}
    </MemoryRouter>
  );
  const uiSchema = {
    ...(options.uiSchema ?? buildUiSchema(schema)),
    'ui:submitButtonOptions': { norender: true },
  };
  function InspectorForm({ connections }: { connections: EditorConnections }) {
    const [data, setData] = useState(formData);
    return (
      <Form
        tagName="div"
        schema={schema as RJSFSchema}
        formData={data}
        validator={validator}
        widgets={inspectorWidgets}
        fields={inspectorFields}
        templates={{ ...schemaFormTemplates, ...inspectorTemplates }}
        uiSchema={uiSchema}
        formContext={{
          candidates: options.candidates ?? [],
          connections,
          formData: data,
        }}
        disabled={options.disabled}
        noHtml5Validate
        showErrorList={false}
        onChange={(event) => {
          setData(event.formData);
          onChange(event.formData);
        }}
      />
    );
  }
  const form = (connections = options.connections ?? NO_CONNECTIONS) => (
    <InspectorForm connections={connections} />
  );
  const view = render(form(), { wrapper });
  return {
    ...view,
    onChange,
    setConnections: (connections: EditorConnections) =>
      view.rerender(form(connections)),
  };
}
