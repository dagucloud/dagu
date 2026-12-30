// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import MonacoEditor, { loader } from '@monaco-editor/react';
import * as monaco from 'monaco-editor';
import type { ReactElement } from 'react';
import { useResolvedTheme } from '@/contexts/UserPreference';
import {
  EDITOR_FONT_FAMILY,
  EDITOR_UNICODE_HIGHLIGHT,
} from '@/lib/monaco-look';
import { KILN_DARK, KILN_LIGHT, registerKilnThemes } from '@/lib/monaco-theme';

loader.config({ monaco });
registerKilnThemes();

/**
 * The text of one file in Monaco. Monaco picks the language from the
 * extension of modelPath; a file of a language it does not have shows as
 * plain text. The chunk of this module holds Monaco: load it lazily.
 */
export default function FileTextEditor({
  modelPath,
  value,
  readOnly,
  label,
  onChange,
}: {
  /** The URI of the model, which ends with the name of the file. */
  modelPath: string;
  value: string;
  readOnly: boolean;
  /** The accessible name of the text area. */
  label: string;
  onChange: (value: string) => void;
}): ReactElement {
  const dark = useResolvedTheme() === 'dark';
  return (
    <MonacoEditor
      height="100%"
      path={modelPath}
      value={value}
      theme={dark ? KILN_DARK : KILN_LIGHT}
      onMount={(editor) => {
        // Monaco gives text without a line break the line ending of the
        // browser's system. A CRLF from Windows breaks a script on Linux.
        const model = editor.getModel();
        if (model?.getLineCount() === 1) {
          model.setEOL(monaco.editor.EndOfLineSequence.LF);
        }
      }}
      onChange={(text) => onChange(text ?? '')}
      options={{
        readOnly,
        ariaLabel: label,
        minimap: { enabled: false },
        scrollBeyondLastLine: false,
        fontFamily: EDITOR_FONT_FAMILY,
        fontSize: 13,
        unicodeHighlight: EDITOR_UNICODE_HIGHLIGHT,
        padding: { top: 8, bottom: 8 },
      }}
    />
  );
}
