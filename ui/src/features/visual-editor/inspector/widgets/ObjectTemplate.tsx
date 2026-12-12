// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { Templates } from '@rjsf/shadcn';
import { getUiOptions, type ObjectFieldTemplateProps } from '@rjsf/utils';
import {
  createContext,
  useContext,
  useState,
  type ComponentType,
  type ReactElement,
} from 'react';

const BaseObjectFieldTemplate =
  Templates.ObjectFieldTemplate as ComponentType<ObjectFieldTemplateProps>;

const ObjectDataContext = createContext<unknown>(undefined);

/**
 * The data of the object whose template renders the calling field, as the
 * form shows it, from which a field reads the fields beside it.
 */
export function useObjectData(): unknown {
  return useContext(ObjectDataContext);
}

/**
 * The `ui:options` key of a field that shows only while its function, given
 * the data of the field's object and the form context, says so. A hidden
 * field takes no room in its object.
 */
export const SHOWN_WHEN_OPTION = 'shownWhen';

/** The function of `SHOWN_WHEN_OPTION`. */
export type ShownWhen = (data: unknown, formContext: unknown) => boolean;

function withShownFields(
  props: ObjectFieldTemplateProps
): ObjectFieldTemplateProps {
  const { properties, uiSchema, formData, registry } = props;
  return {
    ...props,
    properties: properties.map((property) => {
      const shownWhen = getUiOptions(uiSchema?.[property.name])[
        SHOWN_WHEN_OPTION
      ] as ShownWhen | undefined;
      return shownWhen && !shownWhen(formData, registry.formContext)
        ? { ...property, hidden: true }
        : property;
    }),
  };
}

function hasData(formData: unknown): boolean {
  return (
    typeof formData === 'object' &&
    formData !== null &&
    Object.values(formData).some((value) => value !== undefined)
  );
}

/**
 * Object template of the parameters form. The root object renders as in
 * the theme. A nested object renders in a collapsible block, which starts
 * closed when the object has no value. Either hides the fields that
 * `SHOWN_WHEN_OPTION` hides.
 */
export function CollapsibleObjectFieldTemplate(
  props: ObjectFieldTemplateProps
): ReactElement {
  const shown = withShownFields(props);
  return (
    <ObjectDataContext.Provider value={props.formData}>
      {props.fieldPathId.path.length === 0 ? (
        <BaseObjectFieldTemplate {...shown} />
      ) : (
        <NestedObjectFieldTemplate {...shown} />
      )}
    </ObjectDataContext.Provider>
  );
}

/**
 * Object template of a nested object whose field gives its own label: the
 * fields as in the theme, without a title or a block.
 */
export function PlainObjectFieldTemplate(
  props: ObjectFieldTemplateProps
): ReactElement {
  return (
    <ObjectDataContext.Provider value={props.formData}>
      <BaseObjectFieldTemplate {...props} title="" description={undefined} />
    </ObjectDataContext.Provider>
  );
}

function NestedObjectFieldTemplate(
  props: ObjectFieldTemplateProps
): ReactElement {
  const filled = hasData(props.formData);
  const [open, setOpen] = useState(filled);
  // A value that appears opens the block. A value that goes keeps it open,
  // so that clearing the last field does not hide it while the user types.
  const [seenFilled, setSeenFilled] = useState(filled);
  if (filled !== seenFilled) {
    setSeenFilled(filled);
    if (filled) {
      setOpen(true);
    }
  }
  const label =
    props.title ||
    String(props.fieldPathId.path[props.fieldPathId.path.length - 1] ?? '');
  return (
    <details
      className="rounded border border-border"
      open={open}
      onToggle={(event) => setOpen(event.currentTarget.open)}
    >
      <summary className="cursor-pointer select-none px-2 py-1 text-xs font-medium text-foreground">
        {label}
      </summary>
      <div className="px-2 pb-2">
        <BaseObjectFieldTemplate {...props} title="" />
      </div>
    </details>
  );
}
