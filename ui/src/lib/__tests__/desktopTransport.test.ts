// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// In Dagu Desktop, fetch gets a response only once it ends, EventSource and
// WebSocket have no network, and the WebView saves no download that the
// page starts (Spec 110, Web UI in a Desktop Session). The UI reaches the
// app's transport through its entry points: openEventSource and
// openWebSocket, postStream, and downloadFile and downloadBlob. This test
// parses every other module and fails on a use of the browser APIs that
// bypass them, so a change that works in a browser cannot break the window
// unnoticed.

import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import ts from 'typescript';
import { describe, expect, it } from 'vitest';

const srcDir = path.resolve(
  path.dirname(fileURLToPath(import.meta.url)),
  '../..'
);

/** The modules that may use the browser APIs, relative to ui/src. */
const ENTRY_POINTS = new Set(['lib/desktopSession.ts', 'lib/download.ts']);
/** The constructors of streams that only the entry points open. */
const STREAM_CONSTRUCTORS = new Set(['EventSource', 'WebSocket']);
/** The methods that read a ReadableStream. */
const STREAM_READS = new Set(['getReader', 'pipeTo', 'pipeThrough', 'tee']);
/** The names of documents, whose body is an element, not a stream. */
const DOCUMENTS = new Set(['document', 'ownerDocument', 'contentDocument']);
/** The entry point whose response bodies the page reads as streams. */
const STREAMING_FETCH = 'postStream';

/** Returns the non-test TypeScript sources under ui/src/dir. */
function uiSources(dir = ''): string[] {
  return fs
    .readdirSync(path.join(srcDir, dir), { withFileTypes: true })
    .flatMap((entry) => {
      const file = dir ? `${dir}/${entry.name}` : entry.name;
      if (entry.isDirectory()) {
        return entry.name === '__tests__' ? [] : uiSources(file);
      }
      return /\.tsx?$/.test(entry.name) &&
        !/\.(test|spec|d)\.tsx?$/.test(entry.name)
        ? [file]
        : [];
    });
}

/** Returns each bypass in text, the source of file, as `file:line what`. */
function findBypasses(file: string, text: string): string[] {
  const source = ts.createSourceFile(
    file,
    text,
    ts.ScriptTarget.Latest,
    true,
    file.endsWith('.tsx') ? ts.ScriptKind.TSX : ts.ScriptKind.TS
  );
  const hits: string[] = [];
  const visit = (node: ts.Node): void => {
    const bypass = bypassOf(node);
    if (bypass) {
      const { line } = source.getLineAndCharacterOfPosition(
        node.getStart(source)
      );
      hits.push(`${file}:${line + 1} ${bypass}`);
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return hits;
}

/** Returns what node does that only an entry point may do, if anything. */
function bypassOf(node: ts.Node): string | undefined {
  if (ts.isNewExpression(node)) {
    const name = nameOf(node.expression);
    return name && STREAM_CONSTRUCTORS.has(name) ? `new ${name}` : undefined;
  }
  if (isFormSubmit(node)) {
    return 'submits a form';
  }
  if (isDownloadAttribute(node)) {
    return 'sets the download attribute';
  }
  if (
    ts.isPropertyAssignment(node) &&
    nameOf(node.name) === 'parseAs' &&
    ts.isStringLiteral(node.initializer) &&
    node.initializer.text === 'stream'
  ) {
    return 'reads a response body as a stream';
  }
  // A variable named body is often passed on, so only a stream read of one
  // counts.
  if (
    ((ts.isPropertyAccessExpression(node) && isStreamUse(node, true)) ||
      (ts.isIdentifier(node) && isStreamUse(node, false))) &&
    isResponseBody(node)
  ) {
    return 'reads a response body as a stream';
  }
  return undefined;
}

function nameOf(node: ts.Node): string | undefined {
  if (ts.isIdentifier(node) || ts.isStringLiteral(node)) {
    return node.text;
  }
  return ts.isPropertyAccessExpression(node) ? node.name.text : undefined;
}

/**
 * Reports whether node builds or submits a form in code. HTMLFormElement
 * submit takes no arguments and, unlike requestSubmit, skips the submit
 * handlers of a React form and navigates.
 */
function isFormSubmit(node: ts.Node): boolean {
  if (!ts.isCallExpression(node)) {
    return false;
  }
  const method = nameOf(node.expression);
  if (method === 'createElement') {
    const [tag] = node.arguments;
    return tag !== undefined && nameOf(tag) === 'form';
  }
  return (
    method === 'submit' &&
    ts.isPropertyAccessExpression(node.expression) &&
    node.arguments.length === 0
  );
}

/** Reports whether node gives a link the download attribute. */
function isDownloadAttribute(node: ts.Node): boolean {
  if (ts.isJsxAttribute(node)) {
    return nameOf(node.name) === 'download';
  }
  if (
    ts.isBinaryExpression(node) &&
    node.operatorToken.kind === ts.SyntaxKind.EqualsToken
  ) {
    return (
      ts.isPropertyAccessExpression(node.left) &&
      node.left.name.text === 'download'
    );
  }
  if (ts.isCallExpression(node) && nameOf(node.expression) === 'setAttribute') {
    const [attribute] = node.arguments;
    return attribute !== undefined && nameOf(attribute) === 'download';
  }
  return false;
}

function isDocument(node: ts.Expression): boolean {
  const name = nameOf(node);
  return name !== undefined && DOCUMENTS.has(name);
}

/**
 * Reports whether value is read as a stream, iterated, or, when passedOn
 * counts, passed on to code that may read it so.
 */
function isStreamUse(value: ts.Expression, passedOn: boolean): boolean {
  while (
    ts.isNonNullExpression(value.parent) ||
    ts.isParenthesizedExpression(value.parent) ||
    ts.isAsExpression(value.parent)
  ) {
    value = value.parent;
  }
  const parent = value.parent;
  if (ts.isPropertyAccessExpression(parent)) {
    return parent.expression === value && STREAM_READS.has(parent.name.text);
  }
  if (ts.isCallExpression(parent) || ts.isNewExpression(parent)) {
    return passedOn && (parent.arguments?.includes(value) ?? false);
  }
  return ts.isForOfStatement(parent) && parent.expression === value;
}

/**
 * Reports whether value is the body of a response that postStream did not
 * return: a `.body` access, or a variable declared from one, as in
 * `const body = response.body` or `const { body } = response`.
 */
function isResponseBody(value: ts.Expression): boolean {
  if (ts.isPropertyAccessExpression(value)) {
    return value.name.text === 'body' && isResponse(value.expression);
  }
  if (!ts.isIdentifier(value)) {
    return false;
  }
  const declared = declarationOf(value);
  if (!declared?.initializer) {
    return false;
  }
  if (declared.element) {
    const property = declared.element.propertyName ?? declared.element.name;
    return nameOf(property) === 'body' && isResponse(declared.initializer);
  }
  const initializer = unwrap(declared.initializer);
  return (
    ts.isPropertyAccessExpression(initializer) && isResponseBody(initializer)
  );
}

/** Reports whether value may be a response that postStream did not return. */
function isResponse(value: ts.Expression): boolean {
  value = unwrap(value);
  if (isDocument(value)) {
    return false;
  }
  if (ts.isCallExpression(value)) {
    return nameOf(value.expression) !== STREAMING_FETCH;
  }
  if (!ts.isIdentifier(value)) {
    return true;
  }
  const declared = declarationOf(value);
  return !(
    declared?.initializer &&
    !declared.element &&
    !isResponse(declared.initializer)
  );
}

/** Returns value without the await, non-null, and type wrappers around it. */
function unwrap(value: ts.Expression): ts.Expression {
  while (
    ts.isAwaitExpression(value) ||
    ts.isNonNullExpression(value) ||
    ts.isParenthesizedExpression(value) ||
    ts.isAsExpression(value)
  ) {
    value = value.expression;
  }
  return value;
}

/**
 * Returns the initializer of the variable that name refers to in the
 * nearest block that declares it, and the element of a destructuring that
 * declares it, if any.
 */
function declarationOf(
  name: ts.Identifier
): { initializer?: ts.Expression; element?: ts.BindingElement } | undefined {
  for (let scope = name.parent; scope; scope = scope.parent) {
    if (!ts.isBlock(scope) && !ts.isSourceFile(scope)) {
      continue;
    }
    for (const statement of scope.statements) {
      if (!ts.isVariableStatement(statement)) {
        continue;
      }
      for (const declaration of statement.declarationList.declarations) {
        const { initializer } = declaration;
        if (ts.isIdentifier(declaration.name)) {
          if (declaration.name.text === name.text) {
            return { initializer };
          }
        } else if (ts.isObjectBindingPattern(declaration.name)) {
          const element = declaration.name.elements.find(
            (candidate) => nameOf(candidate.name) === name.text
          );
          if (element) {
            return { initializer, element };
          }
        }
      }
    }
  }
  return undefined;
}

describe('desktop transport boundary', () => {
  // The scan parses every source; under a parallel run it can take longer
  // than the default 5 s.
  it('keeps every module but the entry points off the bypassing APIs', () => {
    const files = uiSources();
    expect(files).toContain('pages/nodes/nodeEvents.ts');

    const hits = files
      .filter((file) => !ENTRY_POINTS.has(file))
      .flatMap((file) =>
        findBypasses(file, fs.readFileSync(path.join(srcDir, file), 'utf8'))
      );

    expect(hits).toEqual([]);
  }, 30_000);

  it('finds each bypass, and lets a body of postStream stream', () => {
    const code = [
      'async function load(url: string, link: HTMLAnchorElement) {',
      '  const source = new EventSource(url);',
      '  const socket = new window.WebSocket(url);',
      "  const form = document.createElement('form');",
      '  form.submit();',
      "  link.download = 'run.log';",
      "  link.setAttribute('download', 'run.log');",
      '  const response = await fetch(url);',
      '  const reader = response.body!.getReader();',
      '  const copy = new Response(response.body);',
      '  for await (const chunk of response.body) {}',
      "  await client.GET('/logs', { parseAs: 'stream' });",
      '  const streamed = await postStream(url, {});',
      '  const events = streamed.body.getReader();',
      '  document.body.appendChild(link);',
      '  tree.submit(name);',
      '  const target = { bodyStep: url.body };',
      '  if (!response.body) return null;',
      '  const body = response.body;',
      '  body.pipeThrough(new TextDecoderStream());',
      '  const { body: raw } = await fetch(url);',
      '  raw.getReader();',
      '  const { body: allowed } = await postStream(url, {});',
      '  allowed.getReader();',
      '  return <a download="run.log" />;',
      '}',
    ].join('\n');

    expect(findBypasses('example.tsx', code)).toEqual([
      'example.tsx:2 new EventSource',
      'example.tsx:3 new WebSocket',
      'example.tsx:4 submits a form',
      'example.tsx:5 submits a form',
      'example.tsx:6 sets the download attribute',
      'example.tsx:7 sets the download attribute',
      'example.tsx:9 reads a response body as a stream',
      'example.tsx:10 reads a response body as a stream',
      'example.tsx:11 reads a response body as a stream',
      'example.tsx:12 reads a response body as a stream',
      'example.tsx:20 reads a response body as a stream',
      'example.tsx:22 reads a response body as a stream',
      'example.tsx:25 sets the download attribute',
    ]);
  });
});
