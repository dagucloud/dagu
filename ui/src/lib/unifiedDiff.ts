// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * Reads a unified diff: the output of git diff, git show, and git
 * format-patch, the combined diff of a merge included, and of diff -u, and
 * quotes a path of one as git does, for a person to read.
 *
 * @module lib/unifiedDiff
 */

/** The diffs of the files of a text and the lines around them, in order. */
export interface UnifiedDiff {
  parts: DiffPart[];
}

/** The diff of one file, or lines between such diffs that are none. */
export type DiffPart =
  | { kind: 'file'; file: FileDiff }
  | { kind: 'text'; lines: string[] };

/** What a diff does to its file. */
export type FileChange =
  | 'modified'
  | 'added'
  | 'deleted'
  | 'renamed'
  | 'copied';

export interface FileDiff {
  /** The path before the change, without a prefix such as a/; null for a new file. */
  oldPath: string | null;
  /** The path after the change, without a prefix such as b/; null for a deleted file. */
  newPath: string | null;
  change: FileChange;
  /**
   * The mode of the file before the change as git writes it, such as 100644,
   * 100755 for an executable, or 120000 for a symbolic link; null where the
   * diff gives none. In a combined diff, the modes of the parents with commas
   * between them, or the one mode that they share.
   */
  oldMode: string | null;
  /** The mode of the file after the change; null where the diff gives none. */
  newMode: string | null;
  /** Whether the diff says only that a binary file changed. */
  binary: boolean;
  /**
   * The versions that the result is compared with: one, or each parent of a
   * merge in a combined diff, which gives each line a sign for each.
   */
  parents: number;
  hunks: Hunk[];
  /** The lines that the hunks add. */
  added: number;
  /** The lines that the hunks remove. */
  removed: number;
}

export interface Hunk {
  /** The line that starts it, such as "@@ -1,3 +1,4 @@ main". */
  header: string;
  lines: DiffLine[];
}

export interface DiffLine {
  /** A note, such as "\ No newline at end of file", is about the line before it. */
  kind: 'context' | 'added' | 'removed' | 'note';
  /** The signs of the line, one for each parent; empty for a note. */
  signs: string;
  /** The line without its signs. */
  text: string;
  /** The number of the line before the change; null where it has none, and in a combined diff. */
  oldLine: number | null;
  /** The number of the line after the change; null where it has none. */
  newLine: number | null;
}

/**
 * Reads the diffs of files in text. Lines that are no part of such a diff,
 * such as the message of a patch, are kept in order between them. Returns
 * null when the text holds no diff of a file.
 */
export function parseUnifiedDiff(text: string): UnifiedDiff | null {
  const reader = new LineReader(splitLines(text));
  const parts: DiffPart[] = [];
  let lines: string[] = [];
  while (!reader.done()) {
    const file = readFile(reader);
    if (!file) {
      lines.push(reader.next());
      continue;
    }
    if (lines.length > 0) {
      parts.push({ kind: 'text', lines });
      lines = [];
    }
    parts.push({ kind: 'file', file });
  }
  if (lines.length > 0) {
    parts.push({ kind: 'text', lines });
  }
  return parts.some((part) => part.kind === 'file') ? { parts } : null;
}

class LineReader {
  private at = 0;

  constructor(private readonly lines: string[]) {}

  done(): boolean {
    return this.at >= this.lines.length;
  }

  /** The line offset lines ahead, or an empty string past the end. */
  peek(offset = 0): string {
    return this.lines[this.at + offset] ?? '';
  }

  next(): string {
    return this.lines[this.at++] ?? '';
  }

  /** The place of the next line, which rewind returns to. */
  place(): number {
    return this.at;
  }

  rewind(place: number): void {
    this.at = place;
  }
}

// A text whose every line ends in CR LF splits there, so that no line keeps
// the CR. In a text that mixes both, a CR belongs to the line of a file.
function splitLines(text: string): string[] {
  if (text === '') {
    return [];
  }
  const crlf = text.includes('\r\n') && !/(?:^|[^\r])\n/.test(text);
  const lines = text.split(crlf ? '\r\n' : '\n');
  if (lines[lines.length - 1] === '') {
    lines.pop();
  }
  return lines;
}

const GIT_HEADERS = ['diff --git ', 'diff --cc ', 'diff --combined '];
const DEV_NULL = '/dev/null';

// The lines that git writes between "diff --git" and the hunks. A combined
// diff writes "mode" for the modes of the parents and of the result.
const EXTENDED_HEADERS = [
  'old mode ',
  'new mode ',
  'deleted file mode ',
  'new file mode ',
  'copy from ',
  'copy to ',
  'rename from ',
  'rename to ',
  'similarity index ',
  'dissimilarity index ',
  'index ',
  'mode ',
] as const;

type ExtendedHeader = (typeof EXTENDED_HEADERS)[number];

// The diff of a file that starts at the next line. Null, with no line read,
// where none does.
function readFile(reader: LineReader): FileDiff | null {
  const start = reader.place();
  const line = reader.peek();
  const gitHeader = GIT_HEADERS.find((header) => line.startsWith(header));
  let file: FileDiff | null = null;
  if (gitHeader) {
    file = readGitFile(reader, gitHeader);
  } else if (line.startsWith('--- ') && reader.peek(1).startsWith('+++ ')) {
    file = readPlainFile(reader);
  }
  if (!file) {
    reader.rewind(start);
  }
  return file;
}

// The diff of a file that git writes: "diff --git", or "diff --cc" for a
// merge, its extended headers, and the binary note or the hunks. As for git
// apply, it names the file before the change unless the file is new, and
// after it unless the file is deleted: in its first line, its lines of a
// rename or a copy, or its "---" and "+++" lines. After its first line it
// has an extended header, the binary note, or a hunk, as git always writes.
// Null where it lacks either.
function readGitFile(reader: LineReader, gitHeader: string): FileDiff | null {
  const rest = reader.next().slice(gitHeader.length);
  const combined = gitHeader !== GIT_HEADERS[0];
  const headers = new Map<ExtendedHeader, string>();
  for (;;) {
    const line = reader.peek();
    const header = EXTENDED_HEADERS.find((prefix) => line.startsWith(prefix));
    if (!header) {
      break;
    }
    headers.set(header, line.slice(header.length));
    reader.next();
  }

  let binary = false;
  let minus: string | null | undefined;
  let plus: string | null | undefined;
  let hunks: HunkList = { hunks: [], parents: 1 };
  const line = reader.peek();
  if (line.startsWith('Binary files ') && line.endsWith(' differ')) {
    binary = true;
    reader.next();
  } else if (line === 'GIT binary patch') {
    binary = true;
    reader.next();
    skipBinaryPatch(reader);
  } else {
    if (line.startsWith('--- ') && reader.peek(1).startsWith('+++ ')) {
      minus = lineName(reader.next().slice(4));
      plus = lineName(reader.next().slice(4));
    }
    hunks = readHunks(reader, combined ? undefined : 1);
  }
  if (headers.size === 0 && !binary && hunks.hunks.length === 0) {
    return null;
  }

  const headerPath = combined ? wholeName(rest) : gitHeaderPath(rest);
  const added = headers.has('new file mode ') || minus === null;
  const deleted = headers.has('deleted file mode ') || plus === null;
  const renamed = headers.has('rename from ') || headers.has('rename to ');
  const copied = headers.has('copy from ') || headers.has('copy to ');
  const named = (header: ExtendedHeader) => {
    const value = headers.get(header);
    return value === undefined ? null : wholeName(value);
  };
  const oldPath = added
    ? null
    : (named('rename from ') ??
      named('copy from ') ??
      headerPath ??
      minus ??
      null);
  const newPath = deleted
    ? null
    : (named('rename to ') ?? named('copy to ') ?? headerPath ?? plus ?? null);
  if ((!added && oldPath === null) || (!deleted && newPath === null)) {
    return null;
  }
  return fileDiff({
    oldPath,
    newPath,
    change: added
      ? 'added'
      : deleted
        ? 'deleted'
        : renamed
          ? 'renamed'
          : copied
            ? 'copied'
            : 'modified',
    ...modesOf(headers),
    binary,
    ...hunks,
  });
}

// The diff of a file that diff -u writes: "---", "+++", and the hunks. Null
// where no hunk follows.
function readPlainFile(reader: LineReader): FileDiff | null {
  const oldPath = lineName(reader.next().slice(4));
  const newPath = lineName(reader.next().slice(4));
  const hunks = readHunks(reader, 1);
  if (hunks.hunks.length === 0) {
    return null;
  }
  return fileDiff({
    oldPath,
    newPath,
    change:
      oldPath === null ? 'added' : newPath === null ? 'deleted' : 'modified',
    oldMode: null,
    newMode: null,
    binary: false,
    ...hunks,
  });
}

function fileDiff(file: Omit<FileDiff, 'added' | 'removed'>): FileDiff {
  let added = 0;
  let removed = 0;
  for (const hunk of file.hunks) {
    for (const line of hunk.lines) {
      if (line.kind === 'added') added++;
      if (line.kind === 'removed') removed++;
    }
  }
  return { ...file, added, removed };
}

// The modes that the extended headers of a file give. The index line of a
// file whose mode stays ends with that mode.
function modesOf(
  headers: Map<ExtendedHeader, string>
): Pick<FileDiff, 'oldMode' | 'newMode'> {
  const kept = /^\S+ ([0-7]+)$/.exec(headers.get('index ') ?? '')?.[1] ?? null;
  // "mode 100644,100644..100755" in a combined diff: the parents, then the
  // result.
  const combined = /^([0-7,]+)\.\.([0-7]+)$/.exec(headers.get('mode ') ?? '');
  const oldModes =
    headers.get('old mode ') ??
    headers.get('deleted file mode ') ??
    combined?.[1];
  return {
    oldMode: oldModes === undefined ? kept : sharedMode(oldModes),
    newMode:
      headers.get('new mode ') ??
      headers.get('new file mode ') ??
      combined?.[2] ??
      kept,
  };
}

// The modes of the parents in a combined diff, or the one that they share.
function sharedMode(modes: string): string {
  const [first, ...others] = modes.split(',');
  return others.every((mode) => mode === first) ? first! : modes;
}

// "literal 18" or "delta 16" and the lines of its data, which an empty line
// ends: once for the new content, and once more for the old.
const BINARY_CHUNK = /^(?:literal|delta) \d+$/;
// A line of data: a letter for its length, then base 85.
const BINARY_DATA = /^[A-Za-z][0-9A-Za-z!#$%&()*+;<=>?@^_`{|}~-]+$/;

function skipBinaryPatch(reader: LineReader): void {
  while (!reader.done() && BINARY_CHUNK.test(reader.peek())) {
    reader.next();
    while (!reader.done() && BINARY_DATA.test(reader.peek())) {
      reader.next();
    }
    if (!reader.done() && reader.peek() === '') {
      reader.next();
    }
  }
}

// "@@ -1,3 +1,4 @@", or "@@@ -1,3 -1,3 +1,4 @@@" in a combined diff: one @
// more than there are parents, the range of each parent, and the range of
// the result. A range without a count has one line.
const HUNK_HEADER = /^(@@+) ((?:-\d+(?:,\d+)? )+)\+(\d+)(?:,(\d+))? \1(?: |$)/;

type HunkList = Pick<FileDiff, 'hunks' | 'parents'>;

// The hunks that follow, which all have the parents of the first. Those of a
// combined diff are unknown before it.
function readHunks(reader: LineReader, parents: number | undefined): HunkList {
  const hunks: Hunk[] = [];
  for (;;) {
    const hunk = readHunk(reader, parents);
    if (!hunk) {
      return { hunks, parents: parents ?? 1 };
    }
    hunks.push(hunk.hunk);
    parents = hunk.parents;
  }
}

function readHunk(
  reader: LineReader,
  expectedParents: number | undefined
): { hunk: Hunk; parents: number } | null {
  const header = reader.peek();
  const match = HUNK_HEADER.exec(header);
  if (!match) {
    return null;
  }
  const parents = match[1]!.length - 1;
  const ranges = match[2]!.trim().split(' ');
  if (
    ranges.length !== parents ||
    (expectedParents !== undefined && parents !== expectedParents)
  ) {
    return null;
  }
  reader.next();

  // The lines that each parent and the result still lack.
  const oldStart = Number(/^-(\d+)/.exec(ranges[0]!)![1]);
  const oldLeft = ranges.map((range) => {
    const count = /,(\d+)$/.exec(range);
    return count ? Number(count[1]) : 1;
  });
  const newStart = Number(match[3]);
  let newLeft = match[4] === undefined ? 1 : Number(match[4]);
  let oldLine = oldStart;
  let newLine = newStart;

  const lines: DiffLine[] = [];
  while (!reader.done()) {
    const line = reader.peek();
    if (line.startsWith('\\')) {
      lines.push({
        kind: 'note',
        signs: '',
        text: line,
        oldLine: null,
        newLine: null,
      });
      reader.next();
      continue;
    }
    if (newLeft === 0 && oldLeft.every((left) => left === 0)) {
      break;
    }
    // A blank line in a two-way hunk is an empty context line without its
    // space, which GNU diff can write and git apply reads. A line of a
    // combined hunk holds a sign for each parent, so reading it costs no
    // more than its length.
    const signs = line === '' && parents === 1 ? ' ' : line.slice(0, parents);
    if (signs.length < parents || !/^[ +-]+$/.test(signs)) {
      break;
    }
    const removed = signs.includes('-');
    if (removed && signs.includes('+')) {
      break;
    }
    // A line is in a parent that has no + for it, or that removes it.
    const inParent = [...signs].map((sign) =>
      removed ? sign === '-' : sign === ' '
    );
    if (
      (!removed && newLeft === 0) ||
      inParent.some((has, index) => has && oldLeft[index] === 0)
    ) {
      break;
    }
    inParent.forEach((has, index) => {
      if (has) oldLeft[index]!--;
    });
    const inOld = parents === 1 && inParent[0]!;
    lines.push({
      kind: removed ? 'removed' : signs.includes('+') ? 'added' : 'context',
      signs,
      text: line.slice(parents),
      oldLine: inOld ? oldLine++ : null,
      newLine: removed ? null : newLine++,
    });
    if (!removed) {
      newLeft--;
    }
    reader.next();
  }
  return { hunk: { header, lines }, parents };
}

// The name on a line "--- name" or "+++ name": in quotes where git quoted
// it, and without the date that diff -u writes after a tab. /dev/null is
// the side of a new or a deleted file.
function lineName(rest: string): string | null {
  const quoted = rest.startsWith('"') ? readQuoted(rest, 0) : null;
  const name = quoted ? quoted.value : rest.split('\t', 1)[0]!;
  return name === DEV_NULL ? null : name;
}

// The path of "diff --git a/path b/path". Git writes the path twice, each
// time with a prefix, a/ and b/ by default and none with --no-prefix. It
// quotes a name that holds a quote or a special character, so a name that
// it leaves bare holds no quote. Two names that differ, as those of a rename
// do, give null: the headers of a rename or a copy name them.
function gitHeaderPath(rest: string): string | null {
  if (rest.startsWith('"')) {
    const a = readQuoted(rest, 0);
    if (!a || rest[a.end] !== ' ') {
      return null;
    }
    const b = wholeName(rest.slice(a.end + 1));
    return b === null ? null : samePath(a.value, b);
  }
  const quote = rest.indexOf(' "');
  if (quote !== -1) {
    const b = wholeName(rest.slice(quote + 1));
    return b === null ? null : samePath(rest.slice(0, quote), b);
  }
  return bareHeaderPath(rest);
}

// The path of two bare names, either of which may hold spaces. Without
// prefixes the names are alike, so the space between them is the one in the
// middle. With prefixes they are alike past the first slash of each, so
// those parts are as long. That holds at one space at most: the part before
// a later space is longer, and the part after it no longer.
function bareHeaderPath(rest: string): string | null {
  const middle = (rest.length - 1) / 2;
  const half = rest.slice(0, middle);
  if (rest[middle] === ' ' && half === rest.slice(middle + 1)) {
    return half;
  }
  const slashA = rest.indexOf('/');
  if (slashA <= 0) {
    return null;
  }
  let slashB = slashA;
  for (
    let space = rest.indexOf(' ', slashA + 2);
    space !== -1;
    space = rest.indexOf(' ', space + 1)
  ) {
    if (slashB <= space) {
      slashB = rest.indexOf('/', space + 1);
      if (slashB === -1) {
        return null;
      }
    }
    const lengthA = space - slashA - 1;
    const lengthB = rest.length - slashB - 1;
    if (slashB > space + 1 && lengthA >= lengthB) {
      const pathA = rest.slice(slashA + 1, space);
      return lengthA === lengthB && pathA === rest.slice(slashB + 1)
        ? pathA
        : null;
    }
  }
  return null;
}

// The path that two names share: the same name, or the same past the first
// slash of each, which ends its prefix.
function samePath(a: string, b: string): string | null {
  if (a === b) {
    return a;
  }
  const pathA = a.slice(a.indexOf('/') + 1);
  return a.indexOf('/') > 0 &&
    b.indexOf('/') > 0 &&
    pathA !== '' &&
    pathA === b.slice(b.indexOf('/') + 1)
    ? pathA
    : null;
}

// A name that is all of text: quoted, or as it is. Null for text that opens
// a quote that it does not close at its end.
function wholeName(text: string): string | null {
  if (!text.startsWith('"')) {
    return text;
  }
  const quoted = readQuoted(text, 0);
  return quoted && quoted.end === text.length ? quoted.value : null;
}

const ESCAPES: Record<string, number> = {
  a: 7,
  b: 8,
  t: 9,
  n: 10,
  v: 11,
  f: 12,
  r: 13,
  '"': 34,
  '\\': 92,
};
const utf8 = new TextDecoder();
const encoder = new TextEncoder();

// A name in double quotes from start, with the escapes of C, as git writes
// a name with special characters: \t, \", \\, and \ooo for each byte of a
// character beyond ASCII. Null when the quote does not close.
function readQuoted(
  text: string,
  start: number
): { value: string; end: number } | null {
  const bytes: number[] = [];
  for (let at = start + 1; at < text.length; at++) {
    const char = String.fromCodePoint(text.codePointAt(at)!);
    if (char === '"') {
      return { value: utf8.decode(new Uint8Array(bytes)), end: at + 1 };
    }
    if (char !== '\\') {
      bytes.push(...encoder.encode(char));
      at += char.length - 1;
      continue;
    }
    const octal = /^[0-7]{3}/.exec(text.slice(at + 1, at + 4));
    const escaped = octal ? parseInt(octal[0], 8) : ESCAPES[text[at + 1]!];
    if (escaped === undefined) {
      return null;
    }
    bytes.push(escaped);
    at += octal ? 3 : 1;
  }
  return null;
}

// The characters that git escapes in a name, and those beyond ASCII that do
// not show as themselves:
//   - controls, and formats such as U+202E, which turns the direction of text
//   - private-use and unassigned ones, which have no standard glyph
//   - those that show as nothing, such as U+034F and variation selectors
//   - separators other than the space, and the blank of braille, U+2800,
//     which show as a space or break the line
const MUST_ESCAPE =
  /["\\\p{C}\p{Default_Ignorable_Code_Point}\u2800]|(?! )\p{Z}/gu;
const ESCAPE_NAMES = new Map(
  Object.entries(ESCAPES).map(([name, code]) => [
    String.fromCharCode(code),
    name,
  ])
);

/**
 * A path as a person can read it: as it is, or in quotes with the escapes
 * of git when it holds a quote, a backslash, or a character that does not
 * show as itself, such as a tab, U+202E, or a space other than U+0020.
 * Other characters beyond ASCII show as themselves.
 */
export function quotePath(path: string): string {
  const escaped = path.replace(MUST_ESCAPE, (char) => {
    const name = ESCAPE_NAMES.get(char);
    if (name !== undefined) {
      return `\\${name}`;
    }
    return Array.from(
      encoder.encode(char),
      (byte) => `\\${byte.toString(8).padStart(3, '0')}`
    ).join('');
  });
  return escaped === path ? path : `"${escaped}"`;
}
