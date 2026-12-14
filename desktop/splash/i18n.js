// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// The texts of a panel in the language of Dagu Desktop (RFC 033 §Language).
// An element names its text by key in a data-i18n attribute, its title in
// data-i18n-title, its label in data-i18n-aria-label, and markup in
// data-i18n-html; a script reads a text with t. Until the texts load, the
// page shows the English of its markup.
'use strict';

const desktopText = (() => {
  let messages = {};
  let locale = 'en';
  const changes = [];

  // Returns the text of key with each {name} mark filled from values.
  function t(key, values = {}) {
    const text = messages[key] ?? key;
    return text.replace(/\{(\w+)\}/g, (mark, name) =>
      name in values ? String(values[name]) : mark,
    );
  }

  function apply() {
    for (const element of document.querySelectorAll('[data-i18n]')) {
      element.textContent = t(element.dataset.i18n);
    }
    // The catalogs come with the app, so their markup is the app's own.
    for (const element of document.querySelectorAll('[data-i18n-html]')) {
      element.innerHTML = t(element.dataset.i18nHtml);
    }
    for (const element of document.querySelectorAll('[data-i18n-title]')) {
      element.title = t(element.dataset.i18nTitle);
    }
    for (const element of document.querySelectorAll('[data-i18n-aria-label]')) {
      element.setAttribute('aria-label', t(element.dataset.i18nAriaLabel));
    }
  }

  async function load() {
    try {
      const read = await window.__TAURI_INTERNALS__.invoke('read_messages');
      if (read && typeof read.messages === 'object') {
        messages = read.messages;
        locale = read.locale;
        document.documentElement.lang = read.locale;
        apply();
      }
    } catch {
      // The page keeps the English of its markup.
    }
  }

  const ready = load();
  // The app tells the panel once the user picks another language.
  window.addEventListener('dagu:locale', async () => {
    await load();
    for (const change of changes) change();
  });

  return {
    t,
    // The language of the texts.
    locale: () => locale,
    // Resolves once the texts loaded, or failed to.
    ready,
    // Calls change once the texts change to another language.
    onChange: (change) => changes.push(change),
  };
})();
