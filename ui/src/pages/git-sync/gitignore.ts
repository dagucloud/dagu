// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/** The .gitignore at the top of the DAG directory, which Ignore adds to. */
export const GITIGNORE_PATH = '.gitignore';

/**
 * Returns the .gitignore line that matches, under the rules of Git, the file
 * at path and nothing else, or with folder set the folder at path. path is
 * relative to the DAG directory, with slashes. Returns null for a path with
 * a line break, which no line can hold.
 */
export function ignoreLine(path: string, folder: boolean): string | null {
  if (/[\r\n]/.test(path)) return null;
  // The leading slash anchors the line to the top, so that it matches no
  // file of the same name deeper down, and starts no comment or negation.
  let line = '/' + path.replace(/[\\*?[]/g, '\\$&');
  if (folder) return line + '/';
  // Git drops the spaces at the end of a line that no backslash quotes.
  if (line.endsWith(' ')) line = line.slice(0, -1) + '\\ ';
  return line;
}

/**
 * Returns content with line added as its last rule, in the line ending of
 * its last line, and every other character as it was. Content whose last
 * rule is line already comes back unchanged, since a copy would change
 * nothing.
 */
export function appendIgnoreLine(content: string, line: string): string {
  const lines = content.split('\n').map((text) => text.replace(/\r$/, ''));
  const rules = lines.filter((text) => text.trim() && !text.startsWith('#'));
  if (rules[rules.length - 1] === line) return content;
  const lastBreak = content.lastIndexOf('\n');
  const eol = content[lastBreak - 1] === '\r' ? '\r\n' : '\n';
  const separator = content === '' || content.endsWith('\n') ? '' : eol;
  return content + separator + line + eol;
}
