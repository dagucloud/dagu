// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import * as monaco from 'monaco-editor';
import { useLayoutEffect, useMemo, useRef, type ReactElement } from 'react';
import { useResolvedTheme } from '@/contexts/UserPreference';
import {
  EDITOR_FONT_FAMILY,
  EDITOR_UNICODE_HIGHLIGHT,
} from '@/lib/monaco-look';
import { KILN_DARK, KILN_LIGHT, registerKilnThemes } from '@/lib/monaco-theme';

registerKilnThemes();

// More lines than a tall window shows at once.
const FIRST_LINES = 120;

/**
 * The text of one file in Monaco. Monaco picks the language from the
 * extension of modelPath; a file of a language it does not have shows as
 * plain text. The chunk of this module holds Monaco: load it lazily.
 *
 * The editor of a file is there in the commit that shows the file. The
 * component of @monaco-editor/react makes it some frames later, behind a
 * loading text, which flickers each time that another file opens.
 */
export default function FileTextEditor({
  modelPath,
  value,
  readOnly,
  label,
  prose = false,
  extraOptions,
  onMount,
  onChange,
}: {
  /** The URI of the model, which ends with the name of the file. */
  modelPath: string;
  value: string;
  readOnly: boolean;
  /** The accessible name of the text area. */
  label: string;
  /** Wraps long lines and suggests no words, as fits running text. */
  prose?: boolean;
  /** More options of Monaco. A constant: a new object sets them again. */
  extraOptions?: monaco.editor.IEditorOptions;
  /** Gets the editor of each model, before the reader can use it. */
  onMount?: (editor: monaco.editor.IStandaloneCodeEditor) => void;
  onChange: (value: string) => void;
}): ReactElement {
  const theme = useResolvedTheme() === 'dark' ? KILN_DARK : KILN_LIGHT;
  const options = useMemo<monaco.editor.IEditorOptions>(
    () => ({
      readOnly,
      ariaLabel: label,
      ...(prose && { wordWrap: 'on', quickSuggestions: false }),
      minimap: { enabled: false },
      scrollBeyondLastLine: false,
      fontFamily: EDITOR_FONT_FAMILY,
      fontSize: 13,
      unicodeHighlight: EDITOR_UNICODE_HIGHLIGHT,
      padding: { top: 8, bottom: 8 },
      ...extraOptions,
    }),
    [readOnly, label, prose, extraOptions]
  );
  const host = useRef<HTMLDivElement>(null);
  const editor = useRef<monaco.editor.IStandaloneCodeEditor | null>(null);
  // The value that the editor got last, and whether it takes one now, which
  // is no change by the reader.
  const given = useRef(value);
  const taking = useRef(false);
  const latest = useRef({ value, options, theme, onMount, onChange });
  useLayoutEffect(() => {
    latest.current = { value, options, theme, onMount, onChange };
  });

  useLayoutEffect(() => {
    const { value, options, theme } = latest.current;
    const uri = monaco.Uri.parse(modelPath);
    const model =
      monaco.editor.getModel(uri) ??
      monaco.editor.createModel(value, undefined, uri);
    // Monaco gives text without a line break the line ending of the
    // browser's system. A CRLF from Windows breaks a script on Linux.
    if (model.getLineCount() === 1) {
      model.setEOL(monaco.editor.EndOfLineSequence.LF);
    }
    // Monaco colors a new text a frame after it shows it, unless the lines
    // have their colors by then.
    monaco.editor.colorizeModelLine(
      model,
      Math.min(model.getLineCount(), FIRST_LINES)
    );
    const created = monaco.editor.create(host.current!, {
      ...options,
      model,
      theme,
      automaticLayout: true,
    });
    created.onDidChangeModelContent(() => {
      if (!taking.current) latest.current.onChange(created.getValue());
    });
    given.current = value;
    editor.current = created;
    latest.current.onMount?.(created);
    return () => {
      editor.current = null;
      created.dispose();
      model.dispose();
    };
  }, [modelPath]);

  useLayoutEffect(() => {
    editor.current?.updateOptions(options);
  }, [options]);

  useLayoutEffect(() => {
    monaco.editor.setTheme(theme);
  }, [theme]);

  useLayoutEffect(() => {
    const shown = editor.current;
    const model = shown?.getModel();
    if (!shown || !model || value === given.current) return;
    given.current = value;
    if (value === shown.getValue()) return;
    taking.current = true;
    if (readOnly) {
      shown.setValue(value);
    } else {
      // An edit, so that an undo brings the text before back.
      shown.executeEdits('', [
        {
          range: model.getFullModelRange(),
          text: value,
          forceMoveMarkers: true,
        },
      ]);
      shown.pushUndoStop();
    }
    taking.current = false;
  }, [value, readOnly]);

  return <div ref={host} className="h-full w-full" />;
}
