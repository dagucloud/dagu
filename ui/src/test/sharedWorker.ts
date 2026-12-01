// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

/*
 * The test files of a worker run one after another in one process, one DOM,
 * and one module graph (vitest.config.ts). These helpers give each file the
 * globals, document, and modules that a fresh worker gives it.
 */

// The objects whose own properties a test stubs, as in
// `Object.defineProperty(window, 'matchMedia', ...)`.
function stubbable(): object[] {
  return [
    globalThis,
    document,
    navigator,
    URL,
    Element.prototype,
    HTMLElement.prototype,
    SVGElement.prototype,
    Range.prototype,
  ];
}

type Key = string | symbol;

// Libraries set these once and rely on them in the next files: React marks
// the document that it listens on, user-event patches focus and blur and
// marks the document and the prototype that it patched.
function setOnceByLibrary(target: object, key: Key): boolean {
  if (typeof key === 'symbol') return true;
  if (key.startsWith('_reactListening') || key === 'IS_REACT_ACT_ENVIRONMENT') {
    return true;
  }
  return (
    target === HTMLElement.prototype && (key === 'focus' || key === 'blur')
  );
}

/** The state of the globals and the document when a file starts. */
export interface Globals {
  href: string;
  properties: Map<object, Map<Key, PropertyDescriptor>>;
  // The jsdom environment puts each property of the window on globalThis as
  // an accessor whose setter keeps the assigned value apart, so an
  // assignment such as `window.matchMedia = ...` leaves the descriptor as
  // it was. These are the values that such accessors return.
  windowValues: Map<Key, unknown>;
}

function windowAccessors(): Key[] {
  return Reflect.ownKeys(globalThis).filter((key) => {
    const descriptor = Object.getOwnPropertyDescriptor(globalThis, key)!;
    return descriptor.get !== undefined && descriptor.set !== undefined;
  });
}

/** Records the globals as a file finds them when it starts. */
export function captureGlobals(): Globals {
  const properties = new Map<object, Map<Key, PropertyDescriptor>>();
  for (const target of stubbable()) {
    const own = new Map<Key, PropertyDescriptor>();
    for (const key of Reflect.ownKeys(target)) {
      own.set(key, Object.getOwnPropertyDescriptor(target, key)!);
    }
    properties.set(target, own);
  }
  const windowValues = new Map<Key, unknown>();
  for (const key of windowAccessors()) {
    windowValues.set(key, Reflect.get(globalThis, key));
  }
  return { href: window.location.href, properties, windowValues };
}

function sameDescriptor(a: PropertyDescriptor, b: PropertyDescriptor) {
  return a.value === b.value && a.get === b.get && a.set === b.set;
}

// Puts back each property that the file added, changed, or removed, and
// returns the properties that cannot be put back.
function restoreProperties(globals: Globals): Key[] {
  const stuck: Key[] = [];
  for (const [target, own] of globals.properties) {
    for (const key of Reflect.ownKeys(target)) {
      if (setOnceByLibrary(target, key)) continue;
      const before = own.get(key);
      const now = Object.getOwnPropertyDescriptor(target, key)!;
      const restored = !before
        ? Reflect.deleteProperty(target, key)
        : sameDescriptor(before, now) ||
          Reflect.defineProperty(target, key, before);
      if (!restored) stuck.push(key);
    }
    for (const [key, before] of own) {
      if (!Object.prototype.hasOwnProperty.call(target, key)) {
        Object.defineProperty(target, key, before);
      }
    }
  }
  for (const [key, before] of globals.windowValues) {
    if (
      !setOnceByLibrary(globalThis, key) &&
      Reflect.get(globalThis, key) !== before &&
      !Reflect.set(globalThis, key, before)
    ) {
      stuck.push(key);
    }
  }
  return stuck;
}

function clearAttributes(element: Element): void {
  for (const name of element.getAttributeNames()) {
    element.removeAttribute(name);
  }
}

function clearCookies(): void {
  for (const cookie of document.cookie.split(';')) {
    const name = cookie.split('=')[0]?.trim();
    if (name) {
      document.cookie = `${name}=; expires=Thu, 01 Jan 1970 00:00:00 GMT`;
    }
  }
}

/**
 * Gives the next file the globals and an empty document. It throws when the
 * file left a global that cannot be put back, so the file that leaks fails
 * rather than a file that runs after it.
 */
export function restoreGlobals(globals: Globals): void {
  clearAttributes(document.documentElement);
  clearAttributes(document.body);
  document.head.replaceChildren();
  document.body.replaceChildren();
  window.history.replaceState(null, '', globals.href);
  localStorage.clear();
  sessionStorage.clear();
  clearCookies();
  const stuck = restoreProperties(globals);
  if (stuck.length > 0) {
    throw new Error(
      `The file leaves ${stuck.map(String).join(', ')} stubbed for the next ` +
        'file: stub it with vi.stubGlobal or vi.spyOn, or define it as ' +
        'configurable.'
    );
  }
}

interface ModuleNode {
  meta?: object;
}

interface WorkerState {
  evaluatedModules: {
    idToModuleMap: Map<string, ModuleNode>;
    urlToIdModuleMap: Map<string, ModuleNode>;
    invalidateModule(node: ModuleNode): void;
  };
}

/**
 * vi.resetModules keeps what each module was fetched as, and a module that
 * a file mocked with a factory was fetched as the stand-in of its mock.
 * Such a module is fetched again, and so is the original that a factory
 * imported, or the next file that imports either gets an empty module.
 * Vitest has no public API for this, so a change of its worker state fails
 * here first.
 */
export function forgetMockedModules(): void {
  const state = (globalThis as { __vitest_worker__?: WorkerState })
    .__vitest_worker__;
  if (!state?.evaluatedModules?.urlToIdModuleMap) {
    throw new Error('vitest worker state is not where the setup expects it');
  }
  const { evaluatedModules } = state;
  for (const node of evaluatedModules.idToModuleMap.values()) {
    if (node.meta && 'mockedModule' in node.meta) {
      evaluatedModules.invalidateModule(node);
    }
  }
  for (const url of evaluatedModules.urlToIdModuleMap.keys()) {
    if (url.includes('_vitest_original')) {
      evaluatedModules.urlToIdModuleMap.delete(url);
    }
  }
}
