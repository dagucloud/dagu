// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import type { FieldProps } from '@rjsf/utils';
import {
  useEffect,
  useRef,
  useState,
  type FocusEvent,
  type ReactElement,
  type ReactNode,
  type RefObject,
} from 'react';
import { Button } from '@/components/ui/button';
import { I18nText } from '@/i18n/I18nText';
import { FieldLabel } from './ValueOrReference';

/** The text of a field's value: YAML reads a name such as 123 as a number. */
export function textOf(formData: unknown): string {
  return typeof formData === 'string'
    ? formData
    : formData === undefined || formData === null
      ? ''
      : String(formData);
}

/** Whether the focus is in the element of `ref`, with the handlers that track it. */
export interface FocusWithin<T extends HTMLElement> {
  ref: RefObject<T | null>;
  focused: boolean;
  onFocus(): void;
  onBlur(event: FocusEvent<T>): void;
}

/**
 * Tracks whether the focus is in an element, for a control that must not
 * change under the cursor. A focused control that unmounts sends no blur,
 * so each commit of the caller also checks where the focus is.
 */
export function useFocusWithin<T extends HTMLElement>(): FocusWithin<T> {
  const ref = useRef<T>(null);
  const [focused, setFocused] = useState(false);
  useEffect(() => {
    if (focused && !ref.current?.contains(document.activeElement)) {
      setFocused(false);
    }
  });
  return {
    ref,
    focused,
    onFocus: () => setFocused(true),
    onBlur: (event) => {
      if (!event.currentTarget.contains(event.relatedTarget as Node | null)) {
        setFocused(false);
      }
    },
  };
}

/**
 * A field's label and description, its control under them, and a note
 * under the control. required marks the label when the field's schema does
 * not.
 */
export function FieldFrame({
  labelId,
  props,
  required,
  children,
}: {
  labelId: string;
  props: FieldProps;
  required?: boolean;
  children: ReactNode;
}): ReactElement {
  const { schema, name } = props;
  return (
    <div className="space-y-1">
      <FieldLabel
        id={labelId}
        label={schema.title ?? name}
        required={required || props.required}
        description={schema.description}
      />
      {children}
    </div>
  );
}

/**
 * Why tools are missing, announced as it appears, with one button that
 * lists them again. The button stays, marked, while the list is read
 * again, so that the focus stays on it; a read that ends the errors takes
 * the button away and moves the focus to the element of focusId.
 */
export function ListingErrors({
  messages,
  retry,
  retrying,
  focusId,
}: {
  messages: ReactNode[];
  retry(): void;
  retrying: boolean;
  focusId: string;
}): ReactElement | null {
  const retried = useRef(false);
  useEffect(() => {
    if (retried.current && messages.length === 0) {
      retried.current = false;
      if (document.activeElement === document.body) {
        document.getElementById(focusId)?.focus();
      }
    }
  });
  if (messages.length === 0) {
    return null;
  }
  return (
    <div className="space-y-0.5">
      <div role="alert" className="space-y-0.5">
        {messages.map((message, index) => (
          <p
            key={index}
            className="whitespace-normal break-words text-xs text-error"
          >
            {message}
          </p>
        ))}
      </div>
      <Button
        type="button"
        variant="link"
        size="xs"
        className="h-auto px-0"
        aria-disabled={retrying || undefined}
        onClick={() => {
          if (!retrying) {
            retried.current = true;
            retry();
          }
        }}
      >
        <I18nText text={retrying ? 'Retrying...' : 'Try again'} />
      </Button>
    </div>
  );
}
