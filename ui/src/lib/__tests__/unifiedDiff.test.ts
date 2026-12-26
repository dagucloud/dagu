// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { readFileSync } from 'node:fs';
import path from 'node:path';
import { describe, expect, it } from 'vitest';
import {
  type DiffLine,
  type FileDiff,
  parseUnifiedDiff,
  quotePath,
  type UnifiedDiff,
} from '../unifiedDiff';

// Output of git 2.55 and of the diff of macOS, as each wrote it.
function fixture(name: string): string {
  return readFileSync(
    path.join(__dirname, 'fixtures', 'unified-diff', name),
    'utf8'
  );
}

function parse(text: string): UnifiedDiff {
  const diff = parseUnifiedDiff(text);
  if (!diff) throw new Error('no diff of a file');
  return diff;
}

function filesOf(diff: UnifiedDiff): FileDiff[] {
  return diff.parts.flatMap((part) =>
    part.kind === 'file' ? [part.file] : []
  );
}

function textsOf(diff: UnifiedDiff): string[][] {
  return diff.parts.flatMap((part) =>
    part.kind === 'text' ? [part.lines] : []
  );
}

function fileAt(diff: UnifiedDiff, newPath: string | null, oldPath?: string) {
  const file = filesOf(diff).find(
    (f) =>
      f.newPath === newPath && (oldPath === undefined || f.oldPath === oldPath)
  );
  if (!file) throw new Error(`no file ${newPath ?? oldPath}`);
  return file;
}

// A line as [kind, signs, old number, new number, text], to compare at once.
function row(line: DiffLine) {
  return [line.kind, line.signs, line.oldLine, line.newLine, line.text];
}

describe('parseUnifiedDiff', () => {
  it('reads what git diff says of each file', () => {
    const diff = parse(fixture('git-diff.diff'));
    expect(
      filesOf(diff).map((file) => [
        file.oldPath,
        file.newPath,
        file.change,
        file.binary,
        file.added,
        file.removed,
      ])
    ).toEqual([
      ['app.py', 'app.py', 'modified', false, 4, 2],
      ['build.sh', 'build.sh', 'modified', false, 0, 0],
      ['café.txt', 'café.txt', 'modified', false, 1, 1],
      ['logo.png', 'logo.png', 'modified', true, 0, 0],
      ['my notes.txt', 'my notes.txt', 'modified', false, 1, 1],
      [null, 'new file.txt', 'added', false, 2, 0],
      ['old_name.md', 'new_name.md', 'renamed', false, 1, 1],
      ['notes.txt', 'notes.txt', 'modified', false, 2, 2],
      ['obsolete.txt', null, 'deleted', false, 0, 1],
      [null, 'tab\there.txt', 'added', false, 1, 0],
    ]);
    expect(textsOf(diff)).toEqual([]);
  });

  it('numbers the lines of both sides', () => {
    const [hunk] = fileAt(parse(fixture('git-diff.diff')), 'app.py').hunks;
    expect(hunk!.header).toBe('@@ -2,11 +2,13 @@ import sys');
    expect(hunk!.lines.slice(0, 8).map(row)).toEqual([
      ['context', ' ', 2, 2, ''],
      ['context', ' ', 3, 3, ''],
      ['context', ' ', 4, 4, 'def greet(name):'],
      ['removed', '-', 5, null, '    return "Hello, " + name'],
      ['added', '+', null, 5, '    """Return a greeting for name."""'],
      ['added', '+', null, 6, '    return f"Hello, {name}!"'],
      ['context', ' ', 6, 7, ''],
      ['context', ' ', 7, 8, ''],
    ]);
    const last = hunk!.lines[hunk!.lines.length - 1]!;
    expect([last.oldLine, last.newLine]).toEqual([12, 14]);
  });

  it('keeps the note of a line without a newline at the end', () => {
    const [hunk] = fileAt(parse(fixture('git-diff.diff')), 'notes.txt').hunks;
    expect(hunk!.lines.map(row)).toEqual([
      ['context', ' ', 1, 1, 'line one'],
      ['removed', '-', 2, null, 'line two'],
      ['removed', '-', 3, null, 'last line without newline'],
      ['note', '', null, null, '\\ No newline at end of file'],
      ['added', '+', null, 2, 'line 2'],
      ['added', '+', null, 3, 'last line now with newline'],
    ]);
  });

  it('reads a change of mode, which has no hunk', () => {
    const file = fileAt(parse(fixture('git-diff.diff')), 'build.sh');
    expect([file.oldMode, file.newMode]).toEqual(['100644', '100755']);
    expect(file.hunks).toEqual([]);
  });

  it('reads the mode of a file that keeps it, is new, or is deleted', () => {
    expect(
      filesOf(parse(fixture('modes.diff'))).map((file) => [
        file.oldPath ?? file.newPath,
        file.change,
        file.oldMode,
        file.newMode,
      ])
    ).toEqual([
      // A file that becomes a link is deleted, and the link is new.
      ['config', 'deleted', '100644', null],
      ['config', 'added', null, '120000'],
      ['deploy.sh', 'added', null, '100755'],
      ['lib', 'added', null, '160000'],
      ['old.sh', 'deleted', '100755', null],
      ['passwd', 'added', null, '120000'],
      ['run.sh', 'modified', '100755', '100755'],
    ]);
  });

  it('reads the modes of the parents of a merge as one where they agree', () => {
    expect(
      filesOf(parse(fixture('merge-modes.diff'))).map((file) => [
        file.oldPath,
        file.change,
        file.oldMode,
        file.newMode,
      ])
    ).toEqual([
      ['gone.txt', 'deleted', '100644', null],
      ['run.sh', 'modified', '100644', '100755'],
    ]);
    const [, run] = filesOf(
      parse(
        fixture('merge-modes.diff').replace(
          'mode 100644,100644..100755',
          'mode 100644,100755..100755'
        )
      )
    );
    expect([run!.oldMode, run!.newMode]).toEqual(['100644,100755', '100755']);
  });

  it('reads a copy', () => {
    const [file] = filesOf(parse(fixture('copy.diff')));
    expect([file!.oldPath, file!.newPath, file!.change, file!.added]).toEqual([
      'app.py',
      'app_copy.py',
      'copied',
      1,
    ]);
  });

  it('drops the prefixes that git writes, whichever they are', () => {
    for (const name of ['no-prefix.diff', 'mnemonic-prefix.diff']) {
      const [file] = filesOf(parse(fixture(name)));
      expect([file!.oldPath, file!.newPath]).toEqual([
        'notes.txt',
        'notes.txt',
      ]);
    }
  });

  it('keeps the message of a patch before its diff', () => {
    const diff = parse(fixture('format-patch.patch'));
    expect(diff.parts[0]!.kind).toBe('text');
    const [message, signature] = textsOf(diff);
    expect(message!.slice(0, 7)).toEqual([
      'From e239ccc7b7d4b335f837fb59e2d8c719b3f4ef5c Mon Sep 17 00:00:00 2001',
      'From: Ada Lovelace <ada@example.com>',
      'Date: Sat, 26 Dec 2026 10:00:00 +0900',
      'Subject: [PATCH] Greet every name',
      '',
      'Print a greeting for each argument instead of the first one, and',
      'rename the notes.',
    ]);
    expect(message).toContain(
      ' 10 files changed, 12 insertions(+), 8 deletions(-)'
    );
    // The signature after the last hunk is no removed line.
    expect(signature).toEqual(['-- ', '2.55.0', '']);
    expect(filesOf(diff)).toHaveLength(10);
  });

  it('skips the data of a binary patch to the next file', () => {
    const diff = parse(fixture('format-patch.patch'));
    const paths = filesOf(diff).map((file) => file.newPath);
    expect(paths.slice(3, 5)).toEqual(['logo.png', 'my notes.txt']);
    expect(fileAt(diff, 'logo.png').binary).toBe(true);
    expect(fileAt(diff, 'my notes.txt').hunks).toHaveLength(1);
  });

  it('reads the combined diff of a merge, with a sign for each parent', () => {
    const diff = parse(fixture('merge.diff'));
    expect(textsOf(diff)[0]![0]).toBe(
      'commit 24815b5cd3519eb059563af3980ee4da03bdccb5'
    );
    const [file] = filesOf(diff);
    expect([file!.oldPath, file!.newPath, file!.parents]).toEqual([
      'app.py',
      'app.py',
      2,
    ]);
    expect(file!.hunks[0]!.header).toBe('@@@ -3,7 -3,7 +3,7 @@@ import sy');
    expect(file!.hunks[0]!.lines.slice(2, 6).map(row)).toEqual([
      ['context', '  ', null, 5, '    """Return a greeting for name."""'],
      ['removed', '- ', null, null, '    return f"Hello there, {name}!"'],
      ['removed', ' -', null, null, '    return f"Hi, {name}!"'],
      ['added', '++', null, 6, '    return f"Hi there, {name}!"'],
    ]);
    expect([file!.added, file!.removed]).toEqual([1, 2]);
  });

  it('reads the conflict markers of a merge in progress', () => {
    const [file] = filesOf(parse(fixture('conflict.diff')));
    const lines = file!.hunks[0]!.lines;
    expect(lines.map((line) => line.signs + line.text)).toEqual(
      fixture('conflict.diff').trimEnd().split('\n').slice(5)
    );
    expect(lines[lines.length - 1]!.newLine).toBe(13);
    expect([file!.added, file!.removed]).toEqual([5, 0]);
  });

  it('reads diff -u, and keeps the lines between its files', () => {
    const diff = parse(fixture('diff-ru.diff'));
    expect(textsOf(diff)).toEqual([
      [
        'Only in after: fresh.txt',
        'Only in before: old.txt',
        'diff -ru before/src/list.txt after/src/list.txt',
      ],
    ]);
    const [file] = filesOf(diff);
    expect([file!.oldPath, file!.newPath, file!.change]).toEqual([
      'before/src/list.txt',
      'after/src/list.txt',
      'modified',
    ]);
    expect([file!.added, file!.removed]).toEqual([2, 1]);
  });

  it('keeps a line after a hunk that its header does not count', () => {
    const diff = parse(
      [
        'diff --git a/x b/x',
        '--- a/x',
        '+++ b/x',
        '@@ -1,2 +1,2 @@',
        ' a',
        '-b',
        '+c',
        '+not counted',
        'trailing text',
      ].join('\n')
    );
    expect(fileAt(diff, 'x').hunks[0]!.lines).toHaveLength(3);
    expect(textsOf(diff)).toEqual([['+not counted', 'trailing text']]);
  });

  it('keeps what there is of a hunk that the text cuts off', () => {
    const diff = parse('--- a\n+++ b\n@@ -1,3 +1,3 @@\n one\n-two\n+tw');
    const [file] = filesOf(diff);
    expect(file!.hunks[0]!.lines.map(row)).toEqual([
      ['context', ' ', 1, 1, 'one'],
      ['removed', '-', 2, null, 'two'],
      ['added', '+', null, 2, 'tw'],
    ]);
  });

  it('takes a blank line in a hunk for a context line', () => {
    const diff = parse('--- a\n+++ b\n@@ -1,3 +1,3 @@\n one\n\n-two\n+2\n');
    expect(filesOf(diff)[0]!.hunks[0]!.lines.map(row)).toEqual([
      ['context', ' ', 1, 1, 'one'],
      ['context', ' ', 2, 2, ''],
      ['removed', '-', 3, null, 'two'],
      ['added', '+', null, 3, '2'],
    ]);
  });

  it('reads a text whose lines end in CR LF as one whose lines end in LF', () => {
    const text = fixture('git-diff.diff');
    expect(parse(text.split('\n').join('\r\n'))).toEqual(parse(text));
  });

  it('keeps a CR that ends a line of a file', () => {
    const diff = parse('--- a\n+++ b\n@@ -1 +1 @@\n-one\r\n+one\n');
    expect(filesOf(diff)[0]!.hunks[0]!.lines.map((line) => line.text)).toEqual([
      'one\r',
      'one',
    ]);
  });

  // A reading that tries each space in turn as the one between the names
  // takes longer than the timeout of the test for each of these lines: a
  // quoted one of 40,000 characters, and bare ones as long as the largest
  // preview, 2 MiB.
  it('reads a long header line that names no path in linear time', () => {
    const quoted = `"${'x '.repeat(20_000)}`;
    const bare = 'x '.repeat(1024 * 1024);
    for (const rest of [quoted, bare, `a/${bare}`]) {
      expect(parseUnifiedDiff(`diff --git ${rest}\n`)).toBeNull();
    }
  });

  // Read as a context line of each parent, each blank line costs as much as
  // the hunk header, and these take longer than the timeout of the test.
  it('reads blank lines after a hunk of many parents in linear time', () => {
    const parents = 40_000;
    const ats = '@'.repeat(parents + 1);
    const ranges = '-1,99999 '.repeat(parents);
    const diff = parse(
      `diff --cc f\n${ats} ${ranges}+1,99999 ${ats}\n${'\n'.repeat(parents)}`
    );
    expect(filesOf(diff)[0]!.hunks[0]!.lines).toEqual([]);
    expect(textsOf(diff)).toEqual([Array<string>(parents).fill('')]);
  });

  // A reading that tries each ".." in turn as the one between the modes
  // takes longer than the timeout of the test for this line, which ends in a
  // line separator.
  it('reads a long mode line in linear time', () => {
    const diff = parse(
      `diff --git a/x b/x\nmode ${'a..'.repeat(150_000)}\u2028\n`
    );
    expect(filesOf(diff)[0]).toMatchObject({ oldMode: null, newMode: null });
  });

  // As for git apply, a diff of a file names it, in its first line or in
  // the lines after it. Git writes more than the first line for each file.
  // Lines read for a diff that lacks either are text.
  it('keeps as text a header without a file or a body, and names without a hunk', () => {
    expect(parseUnifiedDiff('diff --git is useful\n')).toBeNull();
    expect(parseUnifiedDiff('diff --cc is useful\n')).toBeNull();
    expect(parseUnifiedDiff('--- a\n+++ b\n@@ not a hunk\n')).toBeNull();
    const hunk = ['@@ -1 +1 @@', '-x', '+y'];
    const diff = parse(
      [
        'diff --git is useful',
        'index 1..2',
        ...hunk,
        '--- a',
        '+++ b',
        ...hunk,
      ].join('\n')
    );
    expect(textsOf(diff)).toEqual([
      ['diff --git is useful', 'index 1..2', ...hunk],
    ]);
    expect(filesOf(diff).map((file) => [file.oldPath, file.newPath])).toEqual([
      ['a', 'b'],
    ]);
  });

  it('quotes a path that holds a character that does not show as itself', () => {
    expect(
      filesOf(parse(fixture('names.diff'))).map((file) =>
        quotePath(file.newPath!)
      )
    ).toEqual([
      // U+202E, which would show the name as "invoiceexe.pdf".
      '"invoice\\342\\200\\256fdp.exe"',
      '"line\\nbreak.txt"',
      // Characters that show as a space, as nothing, or with no standard
      // glyph: U+00A0, U+034F, U+2800, U+3000, U+3164, U+E000, U+FDD0, and
      // U+FE00.
      '"run\\302\\240.sh"',
      '"run\\315\\217.sh"',
      '"run\\342\\240\\200.sh"',
      '"run\\343\\200\\200.sh"',
      '"run\\343\\205\\244.sh"',
      '"run\\356\\200\\200.sh"',
      '"run\\357\\267\\220.sh"',
      '"run\\357\\270\\200.sh"',
      '"say \\"hi\\".txt"',
      'two  spaces.txt',
    ]);
    expect(quotePath('café.txt')).toBe('café.txt');
    expect(quotePath('tab\there.txt')).toBe('"tab\\there.txt"');
  });

  it('finds no diff in other text', () => {
    expect(parseUnifiedDiff('')).toBeNull();
    expect(parseUnifiedDiff('hello\nworld\n')).toBeNull();
    expect(
      parseUnifiedDiff('# Notes\n\n---\n\n- one\n+ two\n--- end\n')
    ).toBeNull();
  });
});
