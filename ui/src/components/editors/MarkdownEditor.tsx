import FileTextEditor from '@/features/files/FileTextEditor';
import { loader } from '@monaco-editor/react';
import * as monaco from 'monaco-editor';
import { useId } from 'react';

// The revision history of a Wiki page shows its differences with the
// component of @monaco-editor/react, which has to use this Monaco as well.
loader.config({ monaco });

export type MarkdownEditorInstance = monaco.editor.IStandaloneCodeEditor;

const OPTIONS: monaco.editor.IEditorOptions = {
  glyphMargin: false,
  renderValidationDecorations: 'off',
  // Monaco's paste-as stops every paste on the container, so pasted
  // files would never reach the Wiki page's upload listener.
  pasteAs: { enabled: false },
};

type Props = {
  value: string;
  onChange: (value: string) => void;
  /** The accessible name of the text area. */
  label: string;
  readOnly?: boolean;
  onEditorMount?: (editor: MarkdownEditorInstance) => void;
};

function MarkdownEditor({
  value,
  onChange,
  label,
  readOnly = false,
  onEditorMount,
}: Props) {
  const id = useId();
  return (
    <FileTextEditor
      modelPath={`inmemory://markdown/${encodeURIComponent(id)}.md`}
      value={value}
      readOnly={readOnly}
      label={label}
      prose
      extraOptions={OPTIONS}
      onMount={(editor) => {
        editor.onKeyDown((e) => {
          if (e.code === 'KeyF' && !e.ctrlKey && !e.metaKey && !e.altKey) {
            e.stopPropagation();
          }
        });
        onEditorMount?.(editor);
      }}
      onChange={onChange}
    />
  );
}

export default MarkdownEditor;
