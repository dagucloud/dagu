// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, within } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { describe, expect, it, vi } from 'vitest';
import { parseUnifiedDiff } from '@/lib/unifiedDiff';
import { DiffArtifactPreview } from '../DiffArtifactPreview';

const threeFiles = [
  'diff --git a/src/app.py b/src/app.py',
  'index 35340d6..3f821d1 100644',
  '--- a/src/app.py',
  '+++ b/src/app.py',
  '@@ -4,3 +4,3 @@ import sys',
  ' def greet(name):',
  '-    return "Hello, " + name',
  '+    return f"Hello, {name}!"',
  ' ',
  'diff --git a/old.md b/new.md',
  'similarity index 100%',
  'rename from old.md',
  'rename to new.md',
  'diff --git a/logo.png b/logo.png',
  'index 029ace0..d186a24 100644',
  'Binary files a/logo.png and b/logo.png differ',
].join('\n');

function renderDiff(text: string) {
  const diff = parseUnifiedDiff(text);
  if (!diff) throw new Error('no diff');
  return render(<DiffArtifactPreview diff={diff} />);
}

// The header of a file, which folds it when it has lines.
function header(path: string): HTMLElement {
  const found = screen
    .getAllByText(path)
    .map((element) => element.closest('[data-diff-file-header]'))
    .find((element): element is HTMLElement => element !== null);
  if (!found) throw new Error(`no header of ${path}`);
  return found;
}

// The cells of the row of a line: the numbers, the signs, and the text.
function cellsOf(text: string): string[] {
  const row = screen.getByText(text, {
    normalizer: (value) => value,
  }).parentElement!;
  return [...row.children].map((cell) => cell.textContent ?? '');
}

describe('DiffArtifactPreview', () => {
  it('starts a diff of several files with a list of them', () => {
    renderDiff(threeFiles);
    const list = screen.getByRole('navigation', { name: '3 changed files' });
    expect(list).toHaveTextContent(/^3 changed files\+1 −1/);
    expect(
      within(list)
        .getAllByRole('button')
        .map((button) => button.textContent)
    ).toEqual([
      'src/app.py +1 −1',
      'old.md → new.md Renamed file +0 −0',
      'logo.png Binary file',
    ]);
  });

  it('shows no list for one file', () => {
    renderDiff(threeFiles.split('\ndiff --git a/old.md')[0]!);
    expect(screen.queryByRole('navigation')).not.toBeInTheDocument();
    expect(header('src/app.py')).toHaveTextContent('src/app.py +1 −1');
  });

  it('shows each line with the numbers of both sides and its sign', () => {
    renderDiff(threeFiles);
    expect(cellsOf('@@ -4,3 +4,3 @@ import sys')).toEqual([
      '',
      '',
      '',
      '@@ -4,3 +4,3 @@ import sys',
    ]);
    expect(cellsOf('def greet(name):')).toEqual([
      '4',
      '4',
      ' ',
      'def greet(name):',
    ]);
    expect(cellsOf('    return "Hello, " + name')).toEqual([
      '5',
      '',
      '-',
      '    return "Hello, " + name',
    ]);
    expect(cellsOf('    return f"Hello, {name}!"')).toEqual([
      '',
      '5',
      '+',
      '    return f"Hello, {name}!"',
    ]);
  });

  it('folds the lines of a file and shows them again', async () => {
    const user = userEvent.setup();
    const { rerender } = renderDiff(threeFiles);
    const appHeader = header('src/app.py');
    expect(appHeader).toHaveAttribute('aria-expanded', 'true');

    await user.click(appHeader);
    expect(appHeader).toHaveAttribute('aria-expanded', 'false');
    expect(screen.queryByText('def greet(name):')).not.toBeInTheDocument();

    // The same diff read again keeps the file folded.
    rerender(<DiffArtifactPreview diff={parseUnifiedDiff(threeFiles)!} />);
    expect(header('src/app.py')).toHaveAttribute('aria-expanded', 'false');

    await user.click(header('src/app.py'));
    expect(screen.getByText('def greet(name):')).toBeInTheDocument();
  });

  it('starts with a file folded that passes the lines shown at first', () => {
    const lines = Array.from({ length: 10_000 }, (_, i) => `+line ${i}`);
    renderDiff(
      [
        'diff --git a/package-lock.json b/package-lock.json',
        '--- a/package-lock.json',
        '+++ b/package-lock.json',
        '@@ -0,0 +1,10000 @@',
        ...lines,
        threeFiles,
      ].join('\n')
    );
    expect(header('package-lock.json')).toHaveAttribute(
      'aria-expanded',
      'false'
    );
    expect(screen.queryByText('line 0')).not.toBeInTheDocument();
    expect(header('src/app.py')).toHaveAttribute('aria-expanded', 'true');
  });

  it('leads from the list to a file, and opens it', async () => {
    const user = userEvent.setup();
    const scrollIntoView = vi.spyOn(Element.prototype, 'scrollIntoView');
    renderDiff(threeFiles);
    const appHeader = header('src/app.py');
    await user.click(appHeader);

    const list = screen.getByRole('navigation', { name: '3 changed files' });
    await user.click(within(list).getByText('src/app.py'));
    expect(appHeader).toHaveAttribute('aria-expanded', 'true');
    expect(appHeader).toHaveFocus();
    const { contexts } = scrollIntoView.mock;
    expect(contexts[contexts.length - 1]).toContainElement(appHeader);
    scrollIntoView.mockRestore();
  });

  it('has nothing to fold in a file without lines', () => {
    renderDiff(threeFiles);
    for (const path of ['old.md → new.md', 'logo.png']) {
      expect(header(path).tagName).toBe('DIV');
      expect(header(path)).not.toHaveAttribute('aria-expanded');
    }
  });

  it('numbers only the result of a combined diff', () => {
    renderDiff(
      [
        'diff --cc app.py',
        'index fbaff9d,e37489a..2b73212',
        '--- a/app.py',
        '+++ b/app.py',
        '@@@ -3,2 -3,2 +3,2 @@@',
        '  def greet(name):',
        '-     return "Hello there"',
        ' -    return "Hi"',
        '++    return "Hi there"',
      ].join('\n')
    );
    expect(cellsOf('    return "Hello there"')).toEqual([
      '',
      '- ',
      '    return "Hello there"',
    ]);
    expect(cellsOf('    return "Hi there"')).toEqual([
      '4',
      '++',
      '    return "Hi there"',
    ]);
  });

  it('shows the lines around the files as they are', () => {
    renderDiff(
      [
        'From 1234 Mon Sep 17 00:00:00 2001',
        'Subject: [PATCH] Say hi',
        '',
        'diff --git a/a.txt b/a.txt',
        '--- a/a.txt',
        '+++ b/a.txt',
        '@@ -1 +1 @@',
        '-hello',
        '+hi',
        'a line that no hunk counts',
        '',
      ].join('\n')
    );
    const message = screen.getByText(/Subject: \[PATCH\] Say hi/);
    expect(message).toHaveTextContent(
      'From 1234 Mon Sep 17 00:00:00 2001 Subject: [PATCH] Say hi'
    );
    const stray = screen.getByText('a line that no hunk counts');
    // The message comes before the diff, and the line after it.
    expect(
      message.compareDocumentPosition(header('a.txt')) &
        Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy();
    expect(
      header('a.txt').compareDocumentPosition(stray) &
        Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy();
  });

  it('keeps a note on the line before it', () => {
    renderDiff(
      [
        '--- a.txt',
        '+++ b.txt',
        '@@ -1 +1 @@',
        '-last',
        '\\ No newline at end of file',
        '+last',
      ].join('\n')
    );
    expect(header('a.txt → b.txt')).toBeInTheDocument();
    expect(cellsOf('\\ No newline at end of file')).toEqual([
      '',
      '',
      '',
      '\\ No newline at end of file',
    ]);
  });
});
