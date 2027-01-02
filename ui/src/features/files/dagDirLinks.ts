// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * The forms that lead to the folder of the DAG file: those of sh, of
 * PowerShell and of cmd, and the reference of Dagu. A plain name ends before
 * a name character, so $DAG_DIRECTORY is another variable.
 */
const REFERENCE =
  /\$DAG_DIR(?!\w)|\$\{DAG_DIR\}|\$\{context\.paths\.dag_dir\}|\$[Ee][Nn][Vv]:DAG_DIR(?!\w)|%DAG_DIR%/y;

/** Ends a word outside quotes. */
const WORD_END = /[\s;&|<>()]/;

/** Makes the path depend on the shell: a reference, a glob, an expansion. */
const SHELL_CHARS = /[$`*?[\]{}%\n]/;

/** May follow a backslash that separates folders, as on Windows. */
const NAME_CHAR = /[\w.-]/;

/**
 * Returns the files of the DAG directory that a command or script names
 * through DAG_DIR, each once, in the order of the text. folder is the folder
 * of the DAG file in the DAG directory, with slashes, and '' at its top. A
 * path counts only when the shell would read it as written: it starts a word,
 * is not in single quotes or escaped, and has no other reference, glob or
 * escape. It must name a file in the DAG directory.
 */
export function dagDirLinks(command: string, folder: string): string[] {
  if (!/DAG_DIR|dag_dir/.test(command)) return [];
  const links = new Set<string>();
  let quote: '"' | "'" | null = null;
  // Nothing but quotes since the word began.
  let wordStart = true;
  for (let i = 0; i < command.length; i++) {
    const c = command[i]!;
    if (quote === "'") {
      if (c === "'") quote = null;
      else wordStart = false;
      continue;
    }
    if (c === '"' || (c === "'" && quote === null)) {
      quote = quote === c ? null : c;
      continue;
    }
    if (c === '\\') {
      i++;
      wordStart = false;
      continue;
    }
    if (quote === null && wordStart && c === '#') {
      // A comment, whose quotes do not count.
      const end = command.indexOf('\n', i);
      i = end === -1 ? command.length : end;
      continue;
    }
    if (quote === null && (WORD_END.test(c) || c === '=')) {
      wordStart = true;
      continue;
    }
    if (wordStart) {
      REFERENCE.lastIndex = i;
      const reference = REFERENCE.exec(command);
      const path =
        reference && readPath(command, i + reference[0].length, quote);
      const link = path && inDAGsDir(folder, path);
      if (link) links.add(link);
    }
    wordStart = false;
  }
  return [...links];
}

/**
 * Reads the rest of the word from start, inside quote, as a path with
 * slashes, or null when the shell may read it otherwise.
 */
function readPath(
  command: string,
  start: number,
  quote: '"' | "'" | null
): string | null {
  let path = '';
  for (let i = start; i < command.length; i++) {
    const c = command[i]!;
    if (quote === "'") {
      if (c === "'") quote = null;
      else path += c;
    } else if (c === '"' || (c === "'" && quote === null)) {
      quote = quote === c ? null : c;
    } else if (quote === null && WORD_END.test(c)) {
      break;
    } else if (c === '\\') {
      if (!NAME_CHAR.test(command[i + 1] ?? '')) return null;
      path += '/';
    } else if (SHELL_CHARS.test(c)) {
      return null;
    } else {
      path += c;
    }
  }
  return path;
}

/**
 * Returns path, the rest of a path after DAG_DIR, as a file of the DAG
 * directory, or null when it leaves the directory or names a folder.
 */
function inDAGsDir(folder: string, path: string): string | null {
  const names = path.split('/');
  const last = names[names.length - 1];
  if (names[0] !== '' || last === '' || last === '.' || last === '..') {
    return null;
  }
  const parts = folder ? folder.split('/') : [];
  for (const name of names) {
    if (name === '..') {
      if (parts.pop() === undefined) return null;
    } else if (name !== '' && name !== '.') {
      parts.push(name);
    }
  }
  return parts.join('/');
}

/** DAG_DIR outside a reference, such as a key of env or a secret. */
const OWN_DAG_DIR = /(?<!\$|\$\{|%|\$[Ee][Nn][Vv]:)\bDAG_DIR\b/;

/**
 * Returns the folder in the DAG directory that DAG_DIR leads to, with
 * slashes and '' at its top, or null when it is not known. filePath is the
 * DAG file in the DAG directory, spec its text, and env the variables of
 * the DAG with those of the base config. A file that names DAG_DIR outside
 * a reference may give it a value of its own.
 */
export function dagDirFolder(
  filePath: string | undefined,
  spec: string | undefined,
  env: readonly string[]
): string | null {
  if (
    filePath === undefined ||
    !spec ||
    OWN_DAG_DIR.test(spec) ||
    env.some((entry) => entry.startsWith('DAG_DIR='))
  ) {
    return null;
  }
  const end = filePath.lastIndexOf('/');
  return end === -1 ? '' : filePath.slice(0, end);
}
