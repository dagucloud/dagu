// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { FileCode, FileText, X } from 'lucide-react';
import React from 'react';
import type { components } from '@/api/v1/schema';
import { Dialog, DialogContent, DialogTitle } from '@/components/ui/dialog';
import { IconButton } from '@/components/ui/icon-button';
import {
  SettingsLeaveGuardProvider,
  useSettingsLeaveGuard,
} from '@/features/workflow-workspace/settings/useSettingsLeaveGuard';
import { stepDefinitionOf } from '@/features/workflow-workspace/step/stepDefinition';
import { useI18n } from '@/i18n/I18nProvider';
import { dagDirLinks } from './dagDirLinks';
import { FileEditor } from './FileEditor';

type DAGDetails = components['schemas']['DAGDetails'];
type CommandEntry = components['schemas']['CommandEntry'];

// A panel at the right edge, beside the graph.
const PANEL_CLASS =
  'left-auto right-0 top-0 flex h-[100dvh] max-h-[100dvh] w-full max-w-none translate-x-0 translate-y-0 flex-col gap-0 overflow-hidden p-0 focus:outline-none sm:w-[min(56rem,calc(100vw-2rem))] sm:rounded-l-md sm:rounded-r-none';

interface DagFiles {
  folder: string;
  dags: ReadonlyMap<string, DAGDetails>;
  open(path: string): void;
}

const DagFilesContext = React.createContext<DagFiles | null>(null);

/**
 * Lets the steps of the DAGs of one file open the files beside it, one at a
 * time, in the editor of the Files page. fileName is the DAG file of the
 * page; an open file closes when the page shows another one. folder is the
 * folder of the file in the DAG directory, which DAG_DIR leads to, or null
 * when it is not known. dags are the DAGs that the file defines, as it is
 * now.
 */
export function DagFilesProvider({
  fileName,
  folder,
  dags,
  children,
}: {
  fileName: string;
  folder: string | null;
  dags: readonly DAGDetails[];
  children: React.ReactNode;
}): React.ReactElement {
  const [opened, setOpened] = React.useState<{
    fileName: string;
    path: string;
  } | null>(null);
  // Adjusted during render: the file belongs to the page it was opened from.
  if (opened && opened.fileName !== fileName) setOpened(null);
  const files = React.useMemo(
    () =>
      folder === null
        ? null
        : {
            folder,
            dags: new Map(dags.map((dag) => [dag.name, dag])),
            open: (path: string) => setOpened({ fileName, path }),
          },
    [fileName, folder, dags]
  );
  return (
    <DagFilesContext.Provider value={files}>
      {children}
      {opened && (
        // A guard of its own asks about the text of this file alone.
        <SettingsLeaveGuardProvider>
          <FileDialog path={opened.path} onClosed={() => setOpened(null)} />
        </SettingsLeaveGuardProvider>
      )}
    </DagFilesContext.Provider>
  );
}

function FileDialog({
  path,
  onClosed,
}: {
  path: string;
  onClosed: () => void;
}): React.ReactElement {
  const { ts } = useI18n();
  const { guard } = useSettingsLeaveGuard();
  const content = React.useRef<HTMLDivElement>(null);
  const close = () => guard(onClosed);
  return (
    <Dialog open onOpenChange={(open) => !open && close()}>
      <DialogContent
        ref={content}
        hideCloseButton
        aria-describedby={undefined}
        className={PANEL_CLASS}
        // The panel has the focus, not the tooltip of its close button, so
        // that the first Escape closes it.
        onOpenAutoFocus={(event) => {
          event.preventDefault();
          content.current?.focus();
        }}
      >
        <header className="flex h-11 shrink-0 items-center gap-2 border-b px-4">
          <FileText
            className="size-4 shrink-0 text-muted-foreground"
            aria-hidden
          />
          <DialogTitle
            className="min-w-0 flex-1 truncate font-mono text-sm font-medium"
            title={path}
          >
            {path}
          </DialogTitle>
          <IconButton icon={X} label={ts('Close')} onClick={close} />
        </header>
        <div className="min-h-0 flex-1">
          <FileEditor path={path} />
        </div>
      </DialogContent>
    </Dialog>
  );
}

/**
 * Buttons that open the files beside the DAG that a step names through
 * DAG_DIR, by the DAG and step names. The step is read as the DAG file
 * has it now: a run keeps its command with the values of that run, and the
 * button opens the file of today.
 */
export function StepFileLinks({
  dagName,
  stepName,
}: {
  dagName: string;
  stepName: string;
}): React.ReactElement | null {
  const { ts } = useI18n();
  const files = React.useContext(DagFilesContext);
  const folder = files?.folder;
  const step = stepDefinitionOf(files?.dags.get(dagName), stepName);
  const paths = React.useMemo(() => {
    if (folder === undefined || !step) return [];
    const texts = (step.commands ?? []).map(shellText);
    if (step.script) texts.push(step.script);
    return [...new Set(texts.flatMap((text) => dagDirLinks(text, folder)))];
  }, [folder, step]);
  if (!files || paths.length === 0) return null;
  return (
    <ul
      aria-label={ts('Files beside the DAG')}
      className="flex min-w-0 flex-wrap gap-x-2 gap-y-0.5"
    >
      {paths.map((path) => (
        <li key={path} className="min-w-0">
          <button
            type="button"
            aria-haspopup="dialog"
            onClick={() => files.open(path)}
            className="inline-flex max-w-full items-start gap-1 rounded-sm text-left font-mono text-xs text-primary underline-offset-2 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
          >
            <FileCode className="mt-px size-3.5 shrink-0" aria-hidden />
            <span className="min-w-0 whitespace-normal break-words">
              {path}
            </span>
          </button>
        </li>
      ))}
    </ul>
  );
}

// In an argument without quotes: a character that only quotes can have put
// there, and one that may have been an operator that ended the word.
const QUOTED_CHAR = /[\s()|]/;
const OPERATOR_CHAR = /[;&<>]/;

/**
 * The command of an entry as a shell reads it. The server took the quotes
 * off each whole argument and kept those inside one. An argument that needed
 * quotes gets them back. One that may have held an operator, or whose
 * apostrophes may have been quotes or not, is left out, as it is not known
 * which.
 */
function shellText(entry: CommandEntry): string {
  return [entry.command, ...(entry.args ?? [])]
    .flatMap((word) => {
      if (/["']/.test(word)) {
        if (word.includes('"')) return closesQuotes(word) ? [word] : [];
        // An apostrophe may have been in double quotes around the argument.
        // A lone one was; a pair may have been quotes instead.
        return closesQuotes(word) ? [] : [`"${word}"`];
      }
      if (OPERATOR_CHAR.test(word)) return [];
      return [QUOTED_CHAR.test(word) ? `"${word}"` : word];
    })
    .join(' ');
}

/** Whether a word, read as shell text, ends outside quotes. */
function closesQuotes(word: string): boolean {
  let quote: string | null = null;
  for (let i = 0; i < word.length; i++) {
    const char = word[i];
    if (char === '\\' && quote !== "'") i++;
    else if (quote === null && (char === '"' || char === "'")) quote = char;
    else if (char === quote) quote = null;
  }
  return quote === null;
}
